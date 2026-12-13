package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/andreisugu/tektifin/internal/admin"
	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/jellyfin"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
	"github.com/andreisugu/tektifin/internal/web"
)

var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	switch cmd {
	case "serve":
		runServe(os.Args[2:])
	case "scan":
		runScan(os.Args[2:])
	case "user":
		runUser(os.Args[2:])
	case "apikey":
		runAPIKey(os.Args[2:])
	case "backup":
		runBackup(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("tekt %s\n", version)
	default:
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `Tektifin — Ultra-Lightweight Zero-Transcode Jellyfin 10.10 Direct-Play Server

Usage:
  tekt serve [-config /etc/tektifin/config.yml]
  tekt scan  [-config /etc/tektifin/config.yml] [-force-meta]
  tekt user add    [-config ...] [-admin] [-stream auto|redirect|proxy] <username>
  tekt user passwd [-config ...] <username>
  tekt user list   [-config ...]
  tekt user delete [-config ...] <username>
  tekt apikey add  [-config ...] [-user <admin>] <label>
  tekt backup      [-config ...] [-nas] [-out /path/tektifin.db.gz]
  tekt version`)
}

func openCore(cfgPath string) (*config.Config, *store.Store, string) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	st, err := store.Open(cfg.DBPath())
	if err != nil {
		log.Fatalf("open store %s: %v", cfg.DBPath(), err)
	}
	serverID, err := st.GetOrCreateServerID()
	if err != nil {
		log.Fatalf("server id: %v", err)
	}
	libs := make([]store.Library, 0, len(cfg.Libraries))
	for _, l := range cfg.Libraries {
		libs = append(libs, store.Library{
			ID:             store.DeterministicID("library:" + l.Prefix),
			Name:           l.Name,
			CollectionType: l.CollectionType,
			Prefix:         l.Prefix,
			IsAnime:        l.IsAnime,
		})
	}
	if err := st.SyncLibraries(libs); err != nil {
		log.Fatalf("sync libraries: %v", err)
	}
	return cfg, st, serverID
}

// openStorage returns the configured media backend: a local filesystem root when
// media_dir is set, otherwise the WebDAV share.
func openStorage(cfg *config.Config) storage.Backend {
	if dir := cfg.GetMediaDir(); dir != "" {
		local, err := storage.NewLocalFS(dir)
		if err != nil {
			log.Fatalf("init local storage: %v", err)
		}
		log.Printf("[tektifin] media backend: local filesystem at %s", local.Root())
		return local
	}
	u, usr, pass := cfg.GetWebDAV()
	dav, err := storage.NewClient(u, usr, pass, cfg.StreamBaseURL, cfg.GetStreamSecret(), time.Duration(cfg.StreamTTLSeconds)*time.Second)
	if err != nil {
		log.Fatalf("init webdav storage: %v", err)
	}
	return dav
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/tektifin/config.yml", "path to config.yml")
	_ = fs.Parse(args)

	cfg, st, serverID := openCore(*cfgPath)
	defer st.Close()
	dav := openStorage(cfg)

	fetcher := metadata.NewFetcher(cfg.ImagesDir(), cfg.GetTMDBKey)
	scanner := metadata.NewScanner(st, dav, fetcher)
	jfHandler := jellyfin.NewHandler(cfg, st, dav, fetcher, scanner, serverID)
	scanner.SetNotifyFunc(func(added []string) {
		if len(added) == 0 {
			return
		}
		// Connected clients refresh on LibraryChanged, so new episodes and movies
		// appear without waiting for the next app reload.
		jfHandler.WSHub().BroadcastLibraryChanged([]string{}, []string{}, []string{})
		hook := cfg.GetDiscordWebhook()
		if hook == "" {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		title := fmt.Sprintf("Tektifin Added %d New Title(s)", len(added))
		if err := metadata.SendDiscordEmbed(ctx, hook, title, metadata.FormatAddedSummary(added)); err != nil {
			log.Printf("[notify] discord error: %v", err)
		}
	})
	adminHandler := admin.NewHandler(cfg, st, dav, scanner, jfHandler.QuickConnect(), jfHandler.ActiveSessions(), serverID)
	webHandler := web.NewHandler(cfg.DataDir)

	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/internal/rescan":
			adminHandler.HandleInternalRescan(w, r)
		case p == "/admin" || strings.HasPrefix(p, "/admin/"):
			adminHandler.ServeHTTP(w, r)
		case p == "/" || p == "/web" || strings.HasPrefix(p, "/web/") || p == "/app" || strings.HasPrefix(p, "/app/") || strings.HasPrefix(p, "/wasm/"):
			webHandler.ServeHTTP(w, r)
		default:
			jfHandler.ServeHTTP(w, r)
		}
	})

	srv := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           root,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	// Auto-backfill BlurHashes for already-cached artwork on disk (<0.5s, zero network)
	go func() {
		if n := scanner.BackfillBlurHashes(); n > 0 {
			log.Printf("[tektifin] computed BlurHashes for %d cached items", n)
		}
	}()

	// Background periodic incremental scanner (skips unchanged files -> near-zero idle overhead).
	stopScan := make(chan struct{})
	if cfg.ScanIntervalMin > 0 {
		go func() {
			// Run an initial background scan 5s after startup if DB is empty.
			if c, err := st.GetCounts(); err == nil && c.SeriesCount == 0 && c.MovieCount == 0 {
				time.Sleep(5 * time.Second)
				scanner.TriggerAsync(false)
			}
			ticker := time.NewTicker(time.Duration(cfg.ScanIntervalMin) * time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					scanner.TriggerAsync(false)
				case <-stopScan:
					return
				}
			}
		}()
	}

	go func() {
		log.Printf("[tektifin] %s listening on %s (server_id=%s signed_302=%v tmdb=%v)",
			version, cfg.ListenAddr, serverID, dav.CanSignStream(), cfg.GetTMDBKey() != "")
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("listen: %v", err)
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh
	close(stopScan)
	log.Printf("[tektifin] shutting down cleanly...")
	// Hang up live /socket clients before draining HTTP so they reconnect at once
	// instead of waiting out their keepalive on a half-closed server.
	jfHandler.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}

func runScan(args []string) {
	fs := flag.NewFlagSet("scan", flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/tektifin/config.yml", "path to config.yml")
	forceMeta := fs.Bool("force-meta", false, "force metadata/artwork refresh")
	forceReprobe := fs.Bool("reprobe", false, "re-probe media headers & MKV chapters")
	_ = fs.Parse(args)

	cfg, st, _ := openCore(*cfgPath)
	defer st.Close()
	dav := openStorage(cfg)
	fetcher := metadata.NewFetcher(cfg.ImagesDir(), cfg.GetTMDBKey)
	scanner := metadata.NewScanner(st, dav, fetcher)

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	if err := scanner.ScanSyncOpts(ctx, *forceMeta, *forceReprobe); err != nil {
		log.Fatalf("scan failed: %v", err)
	}
	st2 := scanner.Status()
	fmt.Printf("Scan complete: files=%d probed=%d metadata=%d removed=%d\n",
		st2.ScannedFiles, st2.ProbedFiles, st2.MetadataFetched, st2.RemovedItems)
}

func runUser(args []string) {
	if len(args) < 1 {
		usage()
		os.Exit(1)
	}
	sub := args[0]
	fs := flag.NewFlagSet("user "+sub, flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/tektifin/config.yml", "path to config.yml")
	isAdmin := fs.Bool("admin", false, "grant admin privileges")
	streamMode := fs.String("stream", "auto", "stream mode: auto|redirect|proxy")
	_ = fs.Parse(args[1:])

	_, st, _ := openCore(*cfgPath)
	defer st.Close()

	switch sub {
	case "list":
		users, err := st.ListUsers()
		if err != nil {
			log.Fatal(err)
		}
		for _, u := range users {
			role := "user"
			if u.IsAdmin {
				role = "admin"
			}
			fmt.Printf("%-18s %-6s stream=%-8s id=%s\n", u.Username, role, u.StreamMode, u.ID)
		}
	case "add":
		if fs.NArg() < 1 {
			log.Fatal("missing username")
		}
		pw := readPasswordFromStdin()
		if len(pw) < 4 {
			log.Fatal("password must be at least 4 characters (provide via stdin)")
		}
		u, err := st.CreateUser(fs.Arg(0), pw, *isAdmin, *streamMode)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("Created user %s (id=%s admin=%v stream=%s)\n", u.Username, u.ID, u.IsAdmin, u.StreamMode)
	case "passwd":
		if fs.NArg() < 1 {
			log.Fatal("missing username")
		}
		u, err := st.GetUserByUsername(fs.Arg(0))
		if err != nil {
			log.Fatal(err)
		}
		pw := readPasswordFromStdin()
		if len(pw) < 4 {
			log.Fatal("password must be at least 4 characters")
		}
		if err := st.UpdateUserPassword(u.ID, pw); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("Updated password for %s\n", u.Username)
	case "delete":
		if fs.NArg() < 1 {
			log.Fatal("missing username")
		}
		u, err := st.GetUserByUsername(fs.Arg(0))
		if err != nil {
			log.Fatal(err)
		}
		if err := st.DeleteUser(u.ID); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("Deleted user %s\n", u.Username)
	default:
		usage()
		os.Exit(1)
	}
}

func runAPIKey(args []string) {
	if len(args) < 1 || args[0] != "add" {
		usage()
		os.Exit(1)
	}
	fs := flag.NewFlagSet("apikey add", flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/tektifin/config.yml", "path to config.yml")
	userName := fs.String("user", "", "admin username (defaults to first admin)")
	_ = fs.Parse(args[1:])

	_, st, _ := openCore(*cfgPath)
	defer st.Close()

	var target *store.User
	if *userName != "" {
		var err error
		target, err = st.GetUserByUsername(*userName)
		if err != nil {
			log.Fatal(err)
		}
	} else {
		users, _ := st.ListUsers()
		for i := range users {
			if users[i].IsAdmin {
				target = &users[i]
				break
			}
		}
	}
	if target == nil {
		log.Fatal("no admin user found — create one first with `tekt user add -admin <name>`")
	}
	label := "Seerr"
	if fs.NArg() >= 1 {
		label = fs.Arg(0)
	}
	sess, err := st.CreateSession(target.ID, label, label, "apikey-"+store.NewRandomID()[:8], "1.0", true, label)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("API Key (%s): %s\n", label, sess.Token)
}

func runBackup(args []string) {
	fs := flag.NewFlagSet("backup", flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/tektifin/config.yml", "path to config.yml")
	toNAS := fs.Bool("nas", true, "upload compressed tektifin.db.gz to a remote NAS via WebDAV")
	outPath := fs.String("out", "", "optional local output file path for tektifin.db.gz")
	_ = fs.Parse(args)

	cfg, st, _ := openCore(*cfgPath)
	defer st.Close()

	gzBytes, err := st.SnapshotGzipBytes()
	if err != nil {
		log.Fatalf("snapshot failed: %v", err)
	}
	if *outPath != "" {
		if err := os.WriteFile(*outPath, gzBytes, 0600); err != nil {
			log.Fatalf("write %s: %v", *outPath, err)
		}
		fmt.Printf("Wrote %s (%d bytes)\n", *outPath, len(gzBytes))
	}
	if *toNAS {
		dav := openStorage(cfg)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := dav.PutRootPath(ctx, "MediaServerData/Backups/tektifin.db.gz", gzBytes, "application/gzip"); err != nil {
			log.Fatalf("NAS WebDAV upload failed: %v", err)
		}
		_ = st.SetMeta("last_backup_at", time.Now().UTC().Format(time.RFC3339))
		fmt.Printf("Uploaded MediaServerData/Backups/tektifin.db.gz (%d bytes)\n", len(gzBytes))
	}
}

func readPasswordFromStdin() string {
	sc := bufio.NewScanner(os.Stdin)
	if sc.Scan() {
		return strings.TrimRight(sc.Text(), "\r\n")
	}
	return ""
}
