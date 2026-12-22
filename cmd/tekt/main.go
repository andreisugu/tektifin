package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/andreisugu/tektifin/internal/admin"
	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/jellyfin"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/metrics"
	"github.com/andreisugu/tektifin/internal/notify"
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
	case "healthcheck":
		os.Exit(runHealthcheck(os.Args[2:]))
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
  tekt scan  [-config ...] [-path <file|dir>]... [-json] [-async] [-offline] [-force-meta] [-reprobe] [path...]
  tekt user add    [-config ...] [-admin] [-stream auto|redirect|proxy] <username>
  tekt user passwd [-config ...] <username>
  tekt user list   [-config ...]
  tekt user delete [-config ...] <username>
  tekt user totp-reset [-config ...] <username>
  tekt apikey add  [-config ...] [-user <admin>] <label>
  tekt backup      [-config ...] [-nas] [-out /path/tektifin.db.gz]
  tekt healthcheck [-url http://127.0.0.1:8096/health] [-timeout 3s]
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

	startedAt := time.Now()
	fetcher := metadata.NewFetcher(cfg.ImagesDir(), cfg.GetTMDBKey)
	scanner := metadata.NewScanner(st, dav, fetcher)
	scanner.SetMediaRoot(cfg.GetMediaDir())
	jfHandler := jellyfin.NewHandler(cfg, st, dav, fetcher, scanner, serverID)

	// Optional outbound webhook + Apprise notification dispatcher.
	var dispatcher *notify.Dispatcher
	{
		rawHooks := cfg.GetWebhooks()
		targets := make([]notify.WebhookTarget, 0, len(rawHooks))
		for _, h := range rawHooks {
			targets = append(targets, notify.WebhookTarget{URL: h.URL, Secret: h.Secret, Events: h.Events})
		}
		appriseURL, appriseTags := cfg.GetApprise()
		if len(targets) > 0 || appriseURL != "" {
			var err error
			dispatcher, err = notify.NewDispatcher(targets, notify.AppriseConfig{URL: appriseURL, Tags: appriseTags})
			if err != nil {
				log.Printf("[notify] invalid webhook/apprise config (disabled): %v", err)
				dispatcher = nil
			}
		}
	}

	// Optional pure-stdlib Prometheus /metrics collector (zero background goroutines).
	var metricsCol *metrics.Collector
	var metricsHandler http.HandlerFunc
	trustedProxies := jellyfin.ParseIPNets(cfg.GetTrustedProxies())
	adminAllowedNets := jellyfin.ParseIPNets(cfg.GetAdminAllowedCIDRs())
	if cfg.GetMetricsEnabled() {
		metricsCol = metrics.NewCollector(func() metrics.Snapshot {
			snap := metrics.Snapshot{ItemsByType: map[string]int{}}
			if c, err := st.GetCounts(); err == nil {
				snap.ItemsByType["Movie"] = c.MovieCount
				snap.ItemsByType["Series"] = c.SeriesCount
				snap.ItemsByType["Episode"] = c.EpisodeCount
			}
			if users, err := st.ListUsers(); err == nil {
				snap.UsersTotal = len(users)
			}
			snap.ActiveSessions = len(jfHandler.ActiveSessions().List())
			snap.SyncPlayGroups = jfHandler.SyncPlayGroupCount()
			return snap
		})
		jfHandler.SetAuthFailureHook(metricsCol.IncAuthFailure)
		metricsHandler = metricsCol.Handler(version, func(r *http.Request) bool {
			if wantTok := cfg.GetInternalToken(); wantTok != "" {
				gotTok := strings.TrimSpace(r.Header.Get("X-Tektifin-Token"))
				if subtle.ConstantTimeCompare([]byte(gotTok), []byte(wantTok)) == 1 {
					return true
				}
			}
			clientIP := jellyfin.ClientIPForRequest(r, trustedProxies)
			if len(adminAllowedNets) > 0 {
				return jellyfin.IPInNets(clientIP, adminAllowedNets)
			}
			ip := net.ParseIP(clientIP)
			return ip != nil && ip.IsLoopback()
		})
	}

	scanner.SetNotifyFunc(func(added []string) {
		if metricsCol != nil {
			metricsCol.SetLastScan(time.Now())
		}
		if len(added) == 0 {
			return
		}
		// LibraryChanged is broadcast by the handler's change callback with the
		// exact added/updated/removed IDs, so this callback handles Discord,
		// generic webhooks, and Apprise.
		title := fmt.Sprintf("Tektifin Added %d New Title(s)", len(added))
		summary := metadata.FormatAddedSummary(added)
		if hook := cfg.GetDiscordWebhook(); hook != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			if err := metadata.SendDiscordEmbed(ctx, hook, title, summary); err != nil {
				log.Printf("[notify] discord error: %v", err)
			}
			cancel()
		}
		if dispatcher != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			if err := dispatcher.Dispatch(ctx, notify.Event{
				Type:       notify.EventLibraryAdded,
				Timestamp:  time.Now().UTC().Format(time.RFC3339),
				ServerName: cfg.ServerName,
				Title:      title,
				Message:    summary,
				Data:       map[string]any{"count": len(added), "titles": added},
			}); err != nil {
				log.Printf("[notify] dispatch error: %v", err)
			}
			cancel()
		}
	})
	adminHandler := admin.NewHandler(cfg, st, dav, scanner, jfHandler.QuickConnect(), jfHandler.ActiveSessions(), serverID)
	adminHandler.SetServerInfo(version, startedAt)
	webHandler := web.NewHandlerWithVersion(cfg.DataDir, version)

	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if metricsCol != nil {
			metricsCol.IncHTTPRequest()
		}
		p := r.URL.Path
		switch {
		case p == "/metrics" && metricsHandler != nil:
			metricsHandler(w, r)
		case p == "/api/setup/status":
			adminHandler.HandleSetupStatus(w, r)
		case p == "/api/setup/admin":
			adminHandler.HandleSetupAdmin(w, r)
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

	rootWithHeaders := securityHeadersMiddleware(root, cfg, trustedProxies)
	srv := hardenedServerConfig(cfg.ListenAddr, rootWithHeaders)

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
		log.Printf("[tektifin] %s listening on %s (server_id=%s signed_302=%v tmdb=%v tls=%v)",
			version, cfg.ListenAddr, serverID, dav.CanSignStream(), cfg.GetTMDBKey() != "", cfg.TLSEnabled())
		ln, err := net.Listen("tcp", cfg.ListenAddr)
		if err != nil {
			log.Fatalf("listen: %v", err)
		}
		maxConns := cfg.GetMaxConcurrentConnections()
		if maxConns > 0 {
			ln = newLimitedListener(ln, maxConns)
		}
		if err := serveWithTLS(srv, ln, cfg); err != nil && err != http.ErrServerClosed {
			log.Fatalf("serve: %v", err)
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

// stringSliceFlag accumulates a repeated flag (-path a -path b) instead of
// letting the last occurrence win.
type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ", ") }

func (s *stringSliceFlag) Set(v string) error {
	if v = strings.TrimSpace(v); v != "" {
		*s = append(*s, v)
	}
	return nil
}

// scanOptions carries the parsed `tekt scan` flags into both routes, so the
// live-daemon handoff and the offline direct scan agree on every input.
type scanOptions struct {
	paths        []string
	forceMeta    bool
	forceReprobe bool
	async        bool
	offline      bool
	jsonOut      bool
	serverURL    string
}

// scanRequest is the JSON body /internal/rescan accepts.
type scanRequest struct {
	Paths        []string `json:"paths"`
	Wait         bool     `json:"wait"`
	ForceMeta    bool     `json:"force_meta"`
	ForceReprobe bool     `json:"force_reprobe"`
}

// scanResponse mirrors the /internal/rescan reply: a waiting scan answers with
// result (targeted) or scan (whole library), a queued one with started+paths.
type scanResponse struct {
	OK      bool                 `json:"ok"`
	Started bool                 `json:"started"`
	Paths   []string             `json:"paths"`
	Result  *metadata.ScanResult `json:"result"`
	Scan    *metadata.ScanStatus `json:"scan"`
	Error   string               `json:"error"`
}

// scanReport is the machine-readable document -json writes.
type scanReport struct {
	OK      bool                 `json:"ok"`
	Mode    string               `json:"mode"`
	Result  *metadata.ScanResult `json:"result,omitempty"`
	Scan    *metadata.ScanStatus `json:"scan,omitempty"`
	Started *bool                `json:"started,omitempty"`
	Paths   []string             `json:"paths,omitempty"`
	Error   string               `json:"error,omitempty"`
}

// emitScanJSON writes one JSON document, so a script can parse a scan tick.
func emitScanJSON(w io.Writer, rep scanReport) {
	if err := json.NewEncoder(w).Encode(rep); err != nil {
		log.Fatalf("encode json: %v", err)
	}
}

// daemonBaseURL resolves where the live daemon listens. An empty result means
// "no daemon to talk to": listen_addr carries an ephemeral port (tests) or is
// not host:port at all, so the caller falls through to the offline scan.
func daemonBaseURL(cfg *config.Config, override string) string {
	if override != "" {
		return strings.TrimRight(strings.TrimSpace(override), "/")
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(cfg.ListenAddr))
	if err != nil || port == "" || port == "0" {
		return ""
	}
	switch host {
	case "", "0.0.0.0", "::", "[::]":
		host = "127.0.0.1"
	}
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		host = "[" + host + "]" // a bare IPv6 literal needs brackets in a URL
	}
	scheme := "http"
	if cfg.TLSEnabled() {
		scheme = "https"
	}
	return scheme + "://" + host + ":" + port
}

func isLoopbackHTTPSURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return ip != nil && ip.IsLoopback()
}

// tryDaemonScan hands the scan to a running daemon over /internal/rescan and
// reports whether it did. It returns false only when the offline direct scan
// should run instead: -offline was asked for, there is no address to call, or
// nothing answered there and no -url pinned one.
func tryDaemonScan(cfg *config.Config, o scanOptions) bool {
	if o.offline {
		return false
	}
	base := daemonBaseURL(cfg, o.serverURL)
	if base == "" {
		return false
	}
	payload, err := json.Marshal(scanRequest{
		Paths:        o.paths,
		Wait:         !o.async,
		ForceMeta:    o.forceMeta,
		ForceReprobe: o.forceReprobe,
	})
	if err != nil {
		log.Fatalf("encode rescan request: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/internal/rescan", bytes.NewReader(payload))
	if err != nil {
		log.Fatalf("build rescan request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := cfg.GetInternalToken(); tok != "" {
		req.Header.Set("X-Tektifin-Token", tok)
	}

	// A waiting scan runs a probe and metadata pass, so it is bounded like the
	// offline one; -async only waits for the queue acknowledgement.
	timeout := 45 * time.Minute
	if o.async {
		timeout = 15 * time.Second
	}
	transport := &http.Transport{
		// A closed port must fail in seconds, not stall behind the OS SYN
		// retry budget, because the fallback below only runs on error.
		DialContext: (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
	}
	// When the daemon uses native TLS, loopback self-calls need InsecureSkipVerify
	// because public certs are issued for the domain name, not 127.0.0.1/::1.
	// Never skip verification for non-loopback listen addresses or -url overrides.
	if cfg.TLSEnabled() && o.serverURL == "" && isLoopbackHTTPSURL(base) {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // loopback literal only
	}
	client := &http.Client{
		Timeout:   timeout,
		Transport: transport,
	}
	resp, err := client.Do(req)
	if err != nil {
		if o.serverURL != "" {
			// An explicit -url is a contract: never silently scan a local copy.
			log.Fatalf("live scan at %s: %v", base, err)
		}
		return false
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		msg := strings.TrimSpace(string(raw))
		var sr scanResponse
		if json.Unmarshal(raw, &sr) == nil && strings.TrimSpace(sr.Error) != "" {
			msg = strings.TrimSpace(sr.Error)
		}
		if msg == "" && readErr != nil {
			msg = readErr.Error()
		}
		if o.jsonOut {
			// stdout stays clean on failure so a caller can pipe it unguarded.
			emitScanJSON(os.Stderr, scanReport{OK: false, Mode: "live", Error: msg})
		} else {
			fmt.Fprintf(os.Stderr, "live scan failed (%d %s): %s\n",
				resp.StatusCode, http.StatusText(resp.StatusCode), msg)
		}
		os.Exit(1)
	}

	var sr scanResponse
	if err := json.Unmarshal(raw, &sr); err != nil {
		log.Fatalf("decode daemon response (%d): %v", resp.StatusCode, err)
	}
	if o.jsonOut {
		rep := scanReport{OK: true, Mode: "live", Result: sr.Result, Scan: sr.Scan}
		if sr.Result == nil && sr.Scan == nil {
			started := sr.Started
			rep.Started = &started
			rep.Paths = sr.Paths
		}
		emitScanJSON(os.Stdout, rep)
		return true
	}
	switch {
	case sr.Result != nil:
		fmt.Printf("Scan complete (live): files=%d probed=%d metadata=%d added=%d updated=%d removed=%d (%dms)\n",
			sr.Result.ScannedFiles, sr.Result.ProbedFiles, sr.Result.MetadataFetched,
			len(sr.Result.AddedIDs), len(sr.Result.UpdatedIDs), len(sr.Result.RemovedIDs), sr.Result.ElapsedMs)
	case sr.Scan != nil:
		fmt.Printf("Scan complete (live): files=%d probed=%d metadata=%d removed=%d\n",
			sr.Scan.ScannedFiles, sr.Scan.ProbedFiles, sr.Scan.MetadataFetched, sr.Scan.RemovedItems)
	default:
		fmt.Printf("Scan queued (live): started=%v\n", sr.Started)
	}
	return true
}

// scanOffline scans the SQLite database in this process, both for -offline and
// for the fallback when no daemon answered.
func scanOffline(cfgPath string, o scanOptions) {
	cfg, st, _ := openCore(cfgPath)
	defer st.Close()
	dav := openStorage(cfg)
	fetcher := metadata.NewFetcher(cfg.ImagesDir(), cfg.GetTMDBKey)
	scanner := metadata.NewScanner(st, dav, fetcher)
	// Absolute paths collapse onto the same media root the daemon resolves.
	scanner.SetMediaRoot(cfg.GetMediaDir())

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()

	if len(o.paths) > 0 {
		res, err := scanner.ScanPaths(ctx, o.paths, o.forceMeta, o.forceReprobe)
		if err != nil {
			log.Fatalf("scan failed: %v", err)
		}
		if o.jsonOut {
			emitScanJSON(os.Stdout, scanReport{OK: true, Mode: "offline", Result: res})
			return
		}
		fmt.Printf("Scan complete: files=%d probed=%d metadata=%d added=%d updated=%d removed=%d (%dms)\n",
			res.ScannedFiles, res.ProbedFiles, res.MetadataFetched,
			len(res.AddedIDs), len(res.UpdatedIDs), len(res.RemovedIDs), res.ElapsedMs)
		return
	}

	if err := scanner.ScanSyncOpts(ctx, o.forceMeta, o.forceReprobe); err != nil {
		log.Fatalf("scan failed: %v", err)
	}
	st2 := scanner.Status()
	if o.jsonOut {
		emitScanJSON(os.Stdout, scanReport{OK: true, Mode: "offline", Scan: &st2})
		return
	}
	fmt.Printf("Scan complete: files=%d probed=%d metadata=%d removed=%d\n",
		st2.ScannedFiles, st2.ProbedFiles, st2.MetadataFetched, st2.RemovedItems)
}

func runScan(args []string) {
	fs := flag.NewFlagSet("scan", flag.ExitOnError)
	cfgPath := fs.String("config", "/etc/tektifin/config.yml", "path to config.yml")
	var pathFlags stringSliceFlag
	fs.Var(&pathFlags, "path", "file or folder to rescan, media-root-relative or absolute (repeatable)")
	forceMeta := fs.Bool("force-meta", false, "force metadata/artwork refresh")
	forceReprobe := fs.Bool("reprobe", false, "re-probe media headers & MKV chapters")
	async := fs.Bool("async", false, "queue the scan on a running daemon and return immediately")
	offline := fs.Bool("offline", false, "scan the SQLite database directly instead of asking a running daemon")
	jsonOut := fs.Bool("json", false, "print a machine-readable JSON report on stdout")
	serverURL := fs.String("url", "", "daemon base URL override, e.g. http://127.0.0.1:8096")
	_ = fs.Parse(args)

	opts := scanOptions{
		forceMeta:    *forceMeta,
		forceReprobe: *forceReprobe,
		async:        *async,
		offline:      *offline,
		jsonOut:      *jsonOut,
		serverURL:    *serverURL,
	}
	// Both spellings scan the same paths: -path a -path b and bare positionals.
	opts.paths = append(opts.paths, pathFlags...)
	for _, arg := range fs.Args() {
		if strings.HasPrefix(arg, "-") {
			log.Fatalf("scan: flag %q must appear before positional path arguments", arg)
		}
		opts.paths = append(opts.paths, arg)
	}

	// The config is read first so a live daemon can answer for a database this
	// process never opens: no second writer, no migration against a live WAL.
	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Fatalf("load config: %v", err)
	}
	if tryDaemonScan(cfg, opts) {
		return
	}
	scanOffline(*cfgPath, opts)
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
	case "totp-reset":
		if fs.NArg() < 1 {
			log.Fatal("missing username")
		}
		u, err := st.GetUserByUsername(fs.Arg(0))
		if err != nil {
			log.Fatal(err)
		}
		if err := st.DisableUserTOTP(u.ID); err != nil {
			log.Fatal(err)
		}
		fmt.Printf("Disabled TOTP 2FA for %s\n", u.Username)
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
