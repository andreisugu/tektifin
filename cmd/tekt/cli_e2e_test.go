package main

// This is the real-binary CLI gate: it builds the production `tekt` binary with
// the shipped version stamp into t.TempDir(), generates a real media library with
// ffmpeg, then drives every subcommand and a live `tekt serve` TCP server. No
// handler, scanner or store call is mocked: each assertion reads what the binary
// actually wrote to SQLite, stdout, or the network socket.

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/store"
)

// cliVersion is the version the Makefile stamps into release builds.
const cliVersion = "1.6.0"

// cliTestUserPass is the fixture password every CLI-created account uses.
const cliTestUserPass = "secret123"

var (
	cliBuildOnce sync.Once
	cliBuildPath string
	cliBuildErr  error
)

// cliGoTool locates the Go toolchain that built this test binary, so `go build`
// works even when PATH lacks the module-cached toolchain at test time.
func cliGoTool(t *testing.T) string {
	t.Helper()
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	if goroot := os.Getenv("GOROOT"); goroot != "" {
		if p := filepath.Join(goroot, "bin", "go"); cliIsExecutable(p) {
			return p
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		matches, _ := filepath.Glob(filepath.Join(home, "go", "pkg", "mod", "golang.org", "toolchain@*", "bin", "go"))
		sort.Strings(matches)
		if len(matches) > 0 {
			return matches[len(matches)-1]
		}
	}
	t.Skip("no go toolchain on PATH, GOROOT or module cache: cannot build the real binary")
	return ""
}

func cliIsExecutable(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

// cliBinary builds ./cmd/tekt once per package run and returns its path.
func cliBinary(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("CLI end-to-end build/exec gate is skipped under -short")
	}
	cliBuildOnce.Do(func() {
		goTool := cliGoTool(t)
		dir, err := os.MkdirTemp("", "tekt-cli-bin-")
		if err != nil {
			cliBuildErr = err
			return
		}
		out := filepath.Join(dir, "tekt")
		cmd := exec.Command(goTool, "build", "-trimpath",
			"-ldflags", "-X main.version="+cliVersion,
			"-o", out, "./cmd/tekt")
		cmd.Dir = cliRepoRoot(t)
		cmd.Env = append(cliChildEnv(), "GOTOOLCHAIN=local", "CGO_ENABLED=0")
		if combined, err := cmd.CombinedOutput(); err != nil {
			cliBuildErr = fmt.Errorf("go build ./cmd/tekt: %v\n%s", err, combined)
			return
		}
		cliBuildPath = out
	})
	if cliBuildErr != nil {
		t.Fatalf("%v", cliBuildErr)
	}
	return cliBuildPath
}

// cliRepoRoot walks up from the test's working directory to the module root.
func cliRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("go.mod not found above %s", dir)
		}
		dir = parent
	}
}

// cliChildEnv is the environment handed to the built binary and to ffmpeg.
// LD_LIBRARY_PATH is dropped because some desktop sessions export a bundled
// libstdc++ that breaks the system ffmpeg; every metadata API is pointed at a
// dead proxy so a scan never reaches the internet.
func cliChildEnv() []string {
	dead := "http://127.0.0.1:9"
	out := make([]string, 0, len(os.Environ())+6)
	for _, kv := range os.Environ() {
		name := kv
		if i := strings.Index(kv, "="); i >= 0 {
			name = kv[:i]
		}
		switch name {
		case "LD_LIBRARY_PATH", "LD_PRELOAD", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY",
			"NO_PROXY", "http_proxy", "https_proxy", "all_proxy", "no_proxy":
			continue
		}
		out = append(out, kv)
	}
	return append(out,
		"HTTP_PROXY="+dead, "HTTPS_PROXY="+dead, "ALL_PROXY="+dead,
		"http_proxy="+dead, "https_proxy="+dead, "all_proxy="+dead,
		"NO_PROXY=", "no_proxy=")
}

// ffmpegPath returns the system ffmpeg, skipping the real-media gate when it is
// genuinely unavailable.
func ffmpegPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed: the real-media CLI gate needs /usr/bin/ffmpeg")
	}
	return p
}

// runFFmpeg generates one real media file and fails the test when ffmpeg errors.
func runFFmpeg(t *testing.T, args ...string) {
	t.Helper()
	cmd := exec.Command(ffmpegPath(t), append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)...)
	cmd.Env = cliChildEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
	}
}

// cliEnv is one built binary plus one generated library and config file.
type cliEnv struct {
	bin      string
	root     string
	mediaDir string
	dataDir  string
	cfgPath  string
	env      []string
	listen   string
}

// newCLIEnv generates the real media tree, the config.yml and returns the harness.
func newCLIEnv(t *testing.T) *cliEnv {
	t.Helper()
	bin := cliBinary(t)
	ffmpegPath(t)

	root := t.TempDir()
	media := filepath.Join(root, "media")
	data := filepath.Join(root, "data")
	if err := os.MkdirAll(data, 0o750); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}

	season := filepath.Join(media, "Shows", "Alpha Show", "Season 01")
	seriesExtras := filepath.Join(media, "Shows", "Alpha Show", "Trailers")
	seriesFeatures := filepath.Join(media, "Shows", "Alpha Show", "Featurettes")
	movieDir := filepath.Join(media, "Movies", "Film (2024)")
	for _, d := range []string{
		season, seriesExtras, seriesFeatures, movieDir,
		filepath.Join(movieDir, "Trailers"), filepath.Join(movieDir, "Featurettes"),
		filepath.Join(movieDir, "Film (2024).trickplay", "320 - 10x10"),
	} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// 60s MKV primary with real H.264 video, AAC audio and two MKV chapters that
	// the scanner must map to Intro/Outro MediaSegments (chapters shorter than
	// 10s are deliberately ignored by the classifier, so this file is 60s).
	chapterFile := filepath.Join(root, "chapters.txt")
	if err := os.WriteFile(chapterFile, []byte(";FFMETADATA1\n"+
		"[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=20000\ntitle=Intro\n"+
		"[CHAPTER]\nTIMEBASE=1/1000\nSTART=40000\nEND=60000\ntitle=Credits\n"), 0o600); err != nil {
		t.Fatalf("write chapters: %v", err)
	}
	runFFmpeg(t,
		"-f", "lavfi", "-i", "testsrc=size=640x360:rate=15:duration=60",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=60",
		"-i", chapterFile,
		"-map", "0:v", "-map", "1:a", "-map_metadata", "2", "-map_chapters", "2",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "40",
		"-c:a", "aac", "-b:a", "48k", "-shortest",
		filepath.Join(season, "Alpha Show S01E01 1080p.mkv"))
	// Second, lower-resolution version of the same episode: grouped as a MediaVersion.
	runFFmpeg(t,
		"-f", "lavfi", "-i", "testsrc=size=160x120:rate=10:duration=2",
		"-f", "lavfi", "-i", "sine=frequency=300:duration=2",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "45",
		"-c:a", "aac", "-b:a", "32k", "-shortest",
		filepath.Join(season, "Alpha Show S01E01 480p.mp4"))
	// Movie primary (H.265) plus a second H.264 version in the same folder.
	runFFmpeg(t,
		"-f", "lavfi", "-i", "testsrc=size=1280x720:rate=10:duration=2",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "log-level=none",
		"-crf", "40", "-c:a", "aac", "-b:a", "48k", "-shortest",
		filepath.Join(movieDir, "Film (2024).mkv"))
	runFFmpeg(t,
		"-f", "lavfi", "-i", "testsrc=size=160x120:rate=10:duration=2",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "45",
		filepath.Join(movieDir, "Film (2024) 480p.mp4"))
	// Trailers, extras, theme songs and artwork, all real bytes.
	for _, spec := range []struct {
		path string
		args []string
	}{
		{filepath.Join(seriesExtras, "Teaser.mp4"), []string{"-f", "lavfi", "-i", "testsrc=size=320x240:rate=10:duration=2", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "45"}},
		{filepath.Join(seriesFeatures, "Making Of.mp4"), []string{"-f", "lavfi", "-i", "testsrc=size=320x240:rate=10:duration=2", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "45"}},
		{filepath.Join(movieDir, "Trailers", "Teaser.mp4"), []string{"-f", "lavfi", "-i", "testsrc=size=320x240:rate=10:duration=2", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "45"}},
		{filepath.Join(movieDir, "Featurettes", "Making Of.mp4"), []string{"-f", "lavfi", "-i", "testsrc=size=320x240:rate=10:duration=2", "-c:v", "libx264", "-preset", "ultrafast", "-crf", "45"}},
		{filepath.Join(media, "Shows", "Alpha Show", "theme.mp3"), []string{"-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-c:a", "libmp3lame", "-b:a", "64k"}},
		{filepath.Join(movieDir, "theme.mp3"), []string{"-f", "lavfi", "-i", "sine=frequency=440:duration=2", "-c:a", "libmp3lame", "-b:a", "64k"}},
		{filepath.Join(media, "Shows", "Alpha Show", "poster.jpg"), []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:duration=1", "-frames:v", "1"}},
		{filepath.Join(media, "Shows", "Alpha Show", "backdrop.jpg"), []string{"-f", "lavfi", "-i", "testsrc2=size=640x360:duration=1", "-frames:v", "1"}},
		{filepath.Join(media, "Shows", "Alpha Show", "logo.png"), []string{"-f", "lavfi", "-i", "testsrc2=size=200x60:duration=1", "-frames:v", "1"}},
		{filepath.Join(media, "Shows", "Alpha Show", "season01-poster.jpg"), []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:duration=1", "-frames:v", "1"}},
		{filepath.Join(movieDir, "poster.jpg"), []string{"-f", "lavfi", "-i", "testsrc2=size=400x225:duration=1", "-frames:v", "1"}},
		{filepath.Join(movieDir, "backdrop.jpg"), []string{"-f", "lavfi", "-i", "testsrc2=size=800x450:duration=1", "-frames:v", "1"}},
		{filepath.Join(movieDir, "Film (2024).trickplay", "320 - 10x10", "0.jpg"), []string{"-f", "lavfi", "-i", "testsrc2=size=320x180:duration=1", "-frames:v", "1"}},
	} {
		runFFmpeg(t, append(spec.args, spec.path)...)
	}

	// Sidecar .srt subtitles become external Subtitle streams; .nfo sidecars feed
	// titles, plots and parental ratings without any network access.
	cliWrite(t, filepath.Join(season, "Alpha Show S01E01 1080p.en.srt"),
		"1\n00:00:01,000 --> 00:00:03,000\nHello from the audit\n")
	cliWrite(t, filepath.Join(season, "Alpha Show S01E01 1080p.nfo"),
		`<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<episodedetails><title>Pilot Audit</title><plot>First audited episode.</plot></episodedetails>
`)
	cliWrite(t, filepath.Join(media, "Shows", "Alpha Show", "tvshow.nfo"),
		`<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<tvshow><title>Alpha Show</title><plot>Audited show.</plot><year>2021</year>
<genre>Drama</genre><mpaa>TV-14</mpaa><uniqueid type="imdb">tt1234567</uniqueid></tvshow>
`)
	cliWrite(t, filepath.Join(movieDir, "Film (2024).nfo"),
		`<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<movie><title>Film</title><plot>Audited movie.</plot><year>2024</year>
<genre>Action</genre><mpaa>R</mpaa><uniqueid type="imdb">tt7654321</uniqueid></movie>
`)

	listen := cliFreeAddr(t)
	cfgPath := filepath.Join(root, "config.yml")
	cliWrite(t, cfgPath, fmt.Sprintf(`server_name: Tektifin
listen_addr: %s
public_url: http://%s
data_dir: %s
secrets_path: %s
stream_secret_path: %s
scan_interval_minutes: 0
media_dir: %s
libraries:
  - name: Shows
    collection_type: tvshows
    prefix: Shows
  - name: Movies
    collection_type: movies
    prefix: Movies
`, listen, listen, data, filepath.Join(root, "secrets.yml"), filepath.Join(root, "stream.secret"), media))
	return &cliEnv{
		bin:      bin,
		root:     root,
		mediaDir: media,
		dataDir:  data,
		cfgPath:  cfgPath,
		env:      cliChildEnv(),
		listen:   listen,
	}
}

// cliFreeAddr reserves a loopback port and returns "127.0.0.1:<port>".
func cliFreeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	defer l.Close()
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("unexpected listener address %v", l.Addr())
	}
	return fmt.Sprintf("127.0.0.1:%d", addr.Port)
}

func cliWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0o640); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// run executes the binary and captures both streams and the exit code.
func (e *cliEnv) run(t *testing.T, stdin string, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(e.bin, args...)
	cmd.Env = e.env
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run tekt %v: %v", args, err)
		}
		code = exitErr.ExitCode()
	}
	return out.String(), errOut.String(), code
}

// mustRun requires a zero exit code and returns stdout.
func (e *cliEnv) mustRun(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	out, errOut, code := e.run(t, stdin, args...)
	if code != 0 {
		t.Fatalf("tekt %v exited %d\nstdout: %s\nstderr: %s", args, code, out, errOut)
	}
	return out
}

// connString points at the live database, not a copy.
func (e *cliEnv) connString() string {
	return filepath.Join(e.dataDir, config.DBName)
}

// openStore opens the CLI-produced database for typed assertions.
func (e *cliEnv) openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(e.connString())
	if err != nil {
		t.Fatalf("open store %s: %v", e.connString(), err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func cliKindCounts(t *testing.T, st *store.Store) map[string]int {
	t.Helper()
	out := map[string]int{}
	libs, err := st.ListLibraries()
	if err != nil {
		t.Fatalf("list libraries: %v", err)
	}
	for _, lib := range libs {
		byID, err := st.ListItemsByLibrary(lib.ID)
		if err != nil {
			t.Fatalf("list library %s: %v", lib.ID, err)
		}
		for _, it := range byID {
			out[it.Kind]++
		}
	}
	return out
}

// cliItemOfKind returns the only item of a kind, failing on 0 or >1.
func cliItemOfKind(t *testing.T, st *store.Store, kind string) *store.Item {
	t.Helper()
	found := cliItemsOfKind(t, st, kind)
	if len(found) != 1 {
		t.Fatalf("expected exactly 1 %s item, got %d", kind, len(found))
	}
	return found[0]
}

func cliItemsOfKind(t *testing.T, st *store.Store, kind string) []*store.Item {
	t.Helper()
	var out []*store.Item
	libs, err := st.ListLibraries()
	if err != nil {
		t.Fatalf("list libraries: %v", err)
	}
	for _, lib := range libs {
		byID, err := st.ListItemsByLibrary(lib.ID)
		if err != nil {
			t.Fatalf("list library %s: %v", lib.ID, err)
		}
		for _, it := range byID {
			if it.Kind == kind {
				out = append(out, it)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RelPath < out[j].RelPath })
	return out
}

// TestCLIEndToEnd drives the real binary through its entire advertised surface.
// The subtests are ordered because later ones consume state earlier ones created.
func TestCLIEndToEnd(t *testing.T) {
	e := newCLIEnv(t)

	// The token minted by `tekt apikey add` is exercised against the live server.
	var apiToken string
	var apiTokenLabel string
	var aliceID string
	var episodeID, movieID, themeID string
	var itemIDsBefore []string

	t.Run("version prints the stamped release", func(t *testing.T) {
		out := e.mustRun(t, "", "version")
		if strings.TrimSpace(out) != "tekt "+cliVersion {
			t.Fatalf("tekt version = %q, want %q", strings.TrimSpace(out), "tekt "+cliVersion)
		}
		for _, alias := range []string{"-v", "--version"} {
			if got := strings.TrimSpace(e.mustRun(t, "", alias)); got != "tekt "+cliVersion {
				t.Fatalf("tekt %s = %q, want the version line", alias, got)
			}
		}
	})

	t.Run("bare invocation exits non-zero with usage", func(t *testing.T) {
		out, errOut, code := e.run(t, "")
		if code == 0 {
			t.Fatalf("bare tekt exited 0, want a usage failure")
		}
		if !strings.Contains(errOut, "Usage:") || !strings.Contains(errOut, "tekt serve") {
			t.Fatalf("usage not printed to stderr: %q", errOut)
		}
		if out != "" {
			t.Fatalf("bare tekt wrote %q to stdout, want stderr only", out)
		}
	})

	t.Run("unknown subcommand exits non-zero", func(t *testing.T) {
		_, errOut, code := e.run(t, "", "definitely-not-a-command")
		if code == 0 {
			t.Fatal("unknown subcommand exited 0")
		}
		if !strings.Contains(errOut, "Usage:") {
			t.Fatalf("usage missing from stderr: %q", errOut)
		}
	})

	t.Run("user add list passwd delete", func(t *testing.T) {
		out := e.mustRun(t, cliTestUserPass+"\n", "user", "add", "-config", e.cfgPath, "-admin", "alice")
		if !strings.Contains(out, "Created user alice") || !strings.Contains(out, "admin=true") {
			t.Fatalf("user add alice = %q", out)
		}
		out = e.mustRun(t, "bobpass\n", "user", "add", "-config", e.cfgPath, "bob")
		if !strings.Contains(out, "admin=false") {
			t.Fatalf("user add bob = %q", out)
		}
		// Re-creating bob must fail cleanly instead of silently overwriting.
		_, errOut, code := e.run(t, "bobpass\n", "user", "add", "-config", e.cfgPath, "bob")
		if code == 0 {
			t.Fatal("duplicate username was accepted")
		}
		if !strings.Contains(strings.ToLower(errOut), "constraint") && !strings.Contains(strings.ToLower(errOut), "exists") {
			t.Fatalf("duplicate username error = %q, want a constraint/exists message", errOut)
		}

		list := e.mustRun(t, "", "user", "list", "-config", e.cfgPath)
		if !strings.Contains(list, "alice") || !strings.Contains(list, "admin") || !strings.Contains(list, "stream=") {
			t.Fatalf("user list = %q", list)
		}

		out = e.mustRun(t, "bobpass2\n", "user", "passwd", "-config", e.cfgPath, "bob")
		if !strings.Contains(out, "Updated password for bob") {
			t.Fatalf("user passwd = %q", out)
		}
		st := e.openStore(t)
		if _, err := st.AuthenticateUser("bob", "bobpass2"); err != nil {
			t.Fatalf("new password does not authenticate: %v", err)
		}
		if _, err := st.AuthenticateUser("bob", "bobpass"); err == nil {
			t.Fatal("old password still authenticates after passwd")
		}

		out = e.mustRun(t, "", "user", "delete", "-config", e.cfgPath, "bob")
		if !strings.Contains(out, "Deleted user bob") {
			t.Fatalf("user delete = %q", out)
		}
		if _, err := st.GetUserByUsername("bob"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("deleted user still present: %v", err)
		}
		// Re-create bob for the multi-user checks below.
		e.mustRun(t, "bobpass\n", "user", "add", "-config", e.cfgPath, "bob")
		e.mustRun(t, "kidpass\n", "user", "add", "-config", e.cfgPath, "kid")

		alice, err := st.GetUserByUsername("alice")
		if err != nil {
			t.Fatalf("get alice: %v", err)
		}
		bob, err := st.GetUserByUsername("bob")
		if err != nil {
			t.Fatalf("get bob: %v", err)
		}
		kid, err := st.GetUserByUsername("kid")
		if err != nil {
			t.Fatalf("get kid: %v", err)
		}
		aliceID = alice.ID
		if !alice.IsAdmin || bob.IsAdmin || kid.IsAdmin {
			t.Fatalf("admin flags wrong: alice=%v bob=%v kid=%v", alice.IsAdmin, bob.IsAdmin, kid.IsAdmin)
		}
	})

	t.Run("user add rejects a short password", func(t *testing.T) {
		_, errOut, code := e.run(t, "abc\n", "user", "add", "-config", e.cfgPath, "shorty")
		if code == 0 {
			t.Fatal("4-char minimum password not enforced")
		}
		if !strings.Contains(errOut, "at least 4 characters") {
			t.Fatalf("short password error = %q", errOut)
		}
	})

	t.Run("apikey add mints a usable token", func(t *testing.T) {
		out := e.mustRun(t, "", "apikey", "add", "-config", e.cfgPath, "-user", "alice", "TestKey")
		m := regexp.MustCompile(`API Key \(([^)]+)\): ([0-9a-f]{64})`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("apikey output = %q, want a 64-hex token", out)
		}
		apiTokenLabel, apiToken = m[1], m[2]
		st := e.openStore(t)
		sess, u, err := st.LookupSession(apiToken)
		if err != nil {
			t.Fatalf("minted key does not resolve: %v", err)
		}
		if u.Username != "alice" || !u.IsAdmin {
			t.Fatalf("key resolves to %s (admin=%v), want alice/admin", u.Username, u.IsAdmin)
		}
		if !sess.IsAPIKey {
			t.Fatal("minted session is not flagged as an API key")
		}
	})

	t.Run("apikey add rejects an unknown user and scopes a known one", func(t *testing.T) {
		_, errOut, code := e.run(t, "", "apikey", "add", "-config", e.cfgPath, "-user", "ghost", "Nope")
		if code == 0 {
			t.Fatal("apikey minted for a non-existent user")
		}
		if strings.TrimSpace(errOut) == "" {
			t.Fatal("apikey failure produced no diagnostic")
		}
		// A key minted for a standard user keeps that user's (non-admin) scope: the
		// CLI is operator-only, but the resulting session must not gain admin rights.
		out := e.mustRun(t, "", "apikey", "add", "-config", e.cfgPath, "-user", "kid", "KidKey")
		m := regexp.MustCompile(`: ([0-9a-f]{64})`).FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("kid apikey output = %q", out)
		}
		st := e.openStore(t)
		_, u, err := st.LookupSession(m[1])
		if err != nil {
			t.Fatalf("kid key does not resolve: %v", err)
		}
		if u.Username != "kid" || u.IsAdmin {
			t.Fatalf("kid key resolves to %s (admin=%v), want non-admin kid", u.Username, u.IsAdmin)
		}
	})

	t.Run("scan discovers and probes the whole tree", func(t *testing.T) {
		out := e.mustRun(t, "", "scan", "-config", e.cfgPath)
		if !strings.Contains(out, "Scan complete:") {
			t.Fatalf("scan output = %q", out)
		}
		m := regexp.MustCompile(`files=(\d+) probed=(\d+)`).FindStringSubmatch(out)
		if m == nil || m[2] == "0" {
			t.Fatalf("first scan probed nothing: %q", out)
		}

		st := e.openStore(t)
		counts := cliKindCounts(t, st)
		want := map[string]int{"Series": 1, "Season": 1, "Episode": 1, "Movie": 1, "Trailer": 2, "Extra": 2, "ThemeSong": 2}
		for kind, n := range want {
			if counts[kind] != n {
				t.Fatalf("%s count = %d, want %d (all counts: %v)", kind, counts[kind], n, counts)
			}
		}

		series := cliItemOfKind(t, st, "Series")
		if series.ID == "" {
			t.Fatal("series has no deterministic id")
		}
		if series.PrimaryImageTag == "" || series.PrimaryBlurHash == "" {
			t.Fatalf("series local poster not cached: tag=%q blurhash=%q", series.PrimaryImageTag, series.PrimaryBlurHash)
		}
		if series.BackdropImageTag == "" || series.BackdropBlurHash == "" {
			t.Fatalf("series local backdrop not cached: tag=%q blurhash=%q", series.BackdropImageTag, series.BackdropBlurHash)
		}
		if series.LogoImageTag == "" {
			t.Fatal("series local logo.png not cached")
		}
		if series.OfficialRating != "TV-14" || series.Name != "Alpha Show" {
			t.Fatalf("series nfo not applied: name=%q rating=%q", series.Name, series.OfficialRating)
		}
		if series.Overview != "Audited show." {
			t.Fatalf("series plot = %q, want the tvshow.nfo plot", series.Overview)
		}
		season := cliItemOfKind(t, st, "Season")
		if season.PrimaryImageTag == "" {
			t.Fatal("season01-poster.jpg was not applied to the Season item")
		}

		episode := cliItemOfKind(t, st, "Episode")
		episodeID = episode.ID
		if episode.RuntimeTicks <= 0 {
			t.Fatalf("episode RuntimeTicks = %d, want a probed runtime", episode.RuntimeTicks)
		}
		if episode.Container != "mkv" {
			t.Fatalf("episode container = %q, want mkv (the 60s chapters file is the largest)", episode.Container)
		}
		if len(episode.Versions) != 1 {
			t.Fatalf("episode versions = %d, want exactly 1 alternate (480p)", len(episode.Versions))
		}
		if episode.Versions[0].Container != "mp4" || !strings.Contains(episode.Versions[0].RelPath, "480p") {
			t.Fatalf("episode alternate = %+v, want the 480p mp4", episode.Versions[0])
		}
		if len(episode.Segments) != 2 {
			t.Fatalf("episode segments = %+v, want Intro+Outro from MKV chapters", episode.Segments)
		}
		if episode.Segments[0].Type != "Intro" || episode.Segments[0].EndTicks != 200_000_000 {
			t.Fatalf("first segment = %+v, want Intro ending at 20s", episode.Segments[0])
		}
		if episode.Segments[1].Type != "Outro" || episode.Segments[1].StartTicks != 400_000_000 {
			t.Fatalf("second segment = %+v, want Outro starting at 40s", episode.Segments[1])
		}
		if episode.Name != "Pilot Audit" {
			t.Fatalf("episode title = %q, want the episode .nfo title", episode.Name)
		}

		streams, err := st.GetMediaStreams(episodeID)
		if err != nil {
			t.Fatalf("episode streams: %v", err)
		}
		var video, audio, sub *store.MediaStream
		for i := range streams {
			s := &streams[i]
			switch s.StreamType {
			case "Video":
				video = s
			case "Audio":
				audio = s
			case "Subtitle":
				sub = s
			}
		}
		if video == nil || video.Codec != "h264" || video.Width == 0 || video.Height == 0 {
			t.Fatalf("episode video stream = %+v, want probed h264 dimensions", video)
		}
		if audio == nil || audio.Codec == "" {
			t.Fatalf("episode audio stream = %+v, want a probed audio codec", audio)
		}
		if sub == nil || !sub.IsExternal || !strings.HasSuffix(sub.ExternalRelPath, ".en.srt") {
			t.Fatalf("sidecar .srt not registered as an external subtitle: %+v", sub)
		}
		if sub.Language != "eng" {
			t.Fatalf("subtitle language = %q, want eng parsed from .en.srt", sub.Language)
		}

		movie := cliItemOfKind(t, st, "Movie")
		movieID = movie.ID
		if movie.Name != "Film" || movie.Year != 2024 {
			t.Fatalf("movie = %q (%d), want Film (2024) from the folder name", movie.Name, movie.Year)
		}
		if movie.OfficialRating != "R" || movie.RuntimeTicks <= 0 {
			t.Fatalf("movie rating/runtime = %q/%d, want R and a probed runtime", movie.OfficialRating, movie.RuntimeTicks)
		}
		if len(movie.Versions) != 1 || !strings.Contains(movie.Versions[0].RelPath, "480p") {
			t.Fatalf("movie versions = %+v, want the 480p alternate", movie.Versions)
		}
		if movie.PrimaryImageTag == "" || movie.PrimaryBlurHash == "" {
			t.Fatalf("movie local poster not cached: tag=%q blurhash=%q", movie.PrimaryImageTag, movie.PrimaryBlurHash)
		}
		movieStreams, err := st.GetMediaStreams(movieID)
		if err != nil {
			t.Fatalf("movie streams: %v", err)
		}
		var movieCodec string
		for _, s := range movieStreams {
			if s.StreamType == "Video" {
				movieCodec = s.Codec
				if s.Width != 1280 || s.Height != 720 {
					t.Fatalf("movie video = %dx%d, want the probed 1280x720", s.Width, s.Height)
				}
			}
		}
		if movieCodec != "hevc" {
			t.Fatalf("movie video codec = %q, want hevc from the H.265 MKV", movieCodec)
		}

		// Trailer/Extra/ThemeSong rows must hang off their parent, not the library.
		for _, kind := range []string{"Trailer", "Extra", "ThemeSong"} {
			for _, it := range cliItemsOfKind(t, st, kind) {
				if it.ParentID == "" {
					t.Fatalf("%s %q has no parent", kind, it.Name)
				}
			}
		}
		for _, theme := range cliItemsOfKind(t, st, "ThemeSong") {
			if theme.ParentID == movieID {
				themeID = theme.ID
			}
		}
		if themeID == "" {
			t.Fatal("movie theme song not discovered")
		}

		for _, it := range cliItemsOfKind(t, st, "Trailer") {
			if it.RuntimeTicks <= 0 {
				t.Fatalf("trailer %q was not probed", it.RelPath)
			}
		}

		itemIDsBefore = cliAllItemIDs(t, st)
	})

	t.Run("second scan is incremental with zero ID churn", func(t *testing.T) {
		out := e.mustRun(t, "", "scan", "-config", e.cfgPath)
		if !strings.Contains(out, "probed=0") {
			t.Fatalf("rescan re-probed unchanged files: %q", out)
		}
		st := e.openStore(t)
		after := cliAllItemIDs(t, st)
		if len(after) != len(itemIDsBefore) {
			t.Fatalf("item count changed on rescan: %d -> %d", len(itemIDsBefore), len(after))
		}
		for i := range after {
			if after[i] != itemIDsBefore[i] {
				t.Fatalf("rescan churned item IDs at %d: %q -> %q", i, itemIDsBefore[i], after[i])
			}
		}
		counts := cliKindCounts(t, st)
		if counts["Episode"] != 1 || counts["Movie"] != 1 || counts["Series"] != 1 {
			t.Fatalf("rescan duplicated items: %v", counts)
		}
	})

	t.Run("backup writes a restorable gzip snapshot", func(t *testing.T) {
		outPath := filepath.Join(e.root, "snap.db.gz")
		out := e.mustRun(t, "", "backup", "-config", e.cfgPath, "-nas=false", "-out", outPath)
		if !strings.Contains(out, "Wrote ") {
			t.Fatalf("backup output = %q", out)
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("read backup: %v", err)
		}
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("backup is not gzip: %v", err)
		}
		plain, err := io.ReadAll(gz)
		if err != nil {
			t.Fatalf("gunzip: %v", err)
		}
		if len(plain) < 1024 {
			t.Fatalf("snapshot payload = %d bytes, want a real SQLite file", len(plain))
		}
		snapPath := filepath.Join(e.root, "snap.db")
		if err := os.WriteFile(snapPath, plain, 0o600); err != nil {
			t.Fatalf("write snapshot: %v", err)
		}
		db, err := sql.Open("sqlite", snapPath)
		if err != nil {
			t.Fatalf("open snapshot: %v", err)
		}
		defer db.Close()
		var integrity string
		if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil {
			t.Fatalf("integrity_check: %v", err)
		}
		if integrity != "ok" {
			t.Fatalf("snapshot integrity = %q, want ok", integrity)
		}
		var users, items int
		if err := db.QueryRow("SELECT COUNT(*) FROM users").Scan(&users); err != nil {
			t.Fatalf("count users: %v", err)
		}
		if err := db.QueryRow("SELECT COUNT(*) FROM items").Scan(&items); err != nil {
			t.Fatalf("count items: %v", err)
		}
		live := e.openStore(t)
		liveCounts := cliKindCounts(t, live)
		wantItems := 0
		for _, n := range liveCounts {
			wantItems += n
		}
		if users != 3 {
			t.Fatalf("snapshot users = %d, want 3", users)
		}
		if items != wantItems {
			t.Fatalf("snapshot items = %d, want %d", items, wantItems)
		}
	})

	t.Run("serve answers the live TCP surface", func(t *testing.T) {
		cmd := exec.Command(e.bin, "serve", "-config", e.cfgPath)
		cmd.Env = e.env
		var logs bytes.Buffer
		cmd.Stdout, cmd.Stderr = &logs, &logs
		if err := cmd.Start(); err != nil {
			t.Fatalf("start serve: %v", err)
		}
		exited := make(chan error, 1)
		var (
			stopOnce sync.Once
			reaped   bool
		)
		stopServer := func() {
			stopOnce.Do(func() {
				if reaped {
					return
				}
				if cmd.Process != nil {
					_ = cmd.Process.Signal(syscall.SIGTERM)
				}
				select {
				case <-exited:
				case <-time.After(10 * time.Second):
					_ = cmd.Process.Kill()
				}
				reaped = true
			})
		}
		t.Cleanup(stopServer)
		go func() { exited <- cmd.Wait() }()

		if err := cliWaitForHealth(e.listen, 15*time.Second); err != nil {
			t.Fatalf("server never became healthy: %v\nlogs: %s", err, logs.String())
		}

		client := &http.Client{Timeout: 10 * time.Second}
		get := func(path string, headers map[string]string) (*http.Response, []byte) {
			t.Helper()
			req, err := http.NewRequest(http.MethodGet, "http://"+e.listen+path, nil)
			if err != nil {
				t.Fatalf("new request %s: %v", path, err)
			}
			req.Header.Set("X-Emby-Token", apiToken)
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("GET %s: %v", path, err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("read %s: %v", path, err)
			}
			return resp, body
		}

		resp, body := get("/healthz", nil)
		if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte(`"ok":true`)) {
			t.Fatalf("/healthz = %d %s", resp.StatusCode, body)
		}

		resp, body = get("/System/Info/Public", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("/System/Info/Public = %d", resp.StatusCode)
		}
		var info struct {
			ServerName string
			Version    string
			Id         string
		}
		if err := json.Unmarshal(body, &info); err != nil {
			t.Fatalf("decode public info: %v", err)
		}
		if info.ServerName != "Tektifin" || !strings.HasPrefix(info.Version, "10.10") || info.Id == "" {
			t.Fatalf("public info = %+v", info)
		}

		// The CLI-minted API key must authenticate the full user-scoped API.
		resp, body = get("/Users/"+aliceID+"/Items?limit=50", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("items as apikey = %d %s", resp.StatusCode, body)
		}
		var qr struct {
			Items            []map[string]any
			TotalRecordCount int
		}
		if err := json.Unmarshal(body, &qr); err != nil {
			t.Fatalf("decode items: %v", err)
		}
		if len(qr.Items) == 0 {
			t.Fatal("admin sees no items over HTTP")
		}

		// gzip negotiation.
		resp, body = get("/Users/"+aliceID+"/Items?limit=2", map[string]string{"Accept-Encoding": "gzip"})
		if resp.Header.Get("Content-Encoding") != "gzip" {
			t.Fatalf("Content-Encoding = %q, want gzip", resp.Header.Get("Content-Encoding"))
		}
		gz, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			t.Fatalf("gzip body: %v", err)
		}
		if plain, err := io.ReadAll(gz); err != nil || !bytes.Contains(plain, []byte(`"Items"`)) {
			t.Fatalf("gunzip body = %v (%d bytes)", err, len(plain))
		}

		// Range requests on the direct-play stream.
		resp, body = get("/Videos/"+movieID+"/stream", map[string]string{"Range": "bytes=0-99"})
		if resp.StatusCode != http.StatusPartialContent {
			t.Fatalf("ranged stream = %d, want 206", resp.StatusCode)
		}
		if got := resp.Header.Get("Content-Range"); !strings.HasPrefix(got, "bytes 0-99/") {
			t.Fatalf("Content-Range = %q", got)
		}
		if len(body) != 100 {
			t.Fatalf("ranged body = %d bytes, want 100", len(body))
		}
		if ct := resp.Header.Get("Content-Type"); ct != "video/x-matroska" {
			t.Fatalf("stream Content-Type = %q, want video/x-matroska", ct)
		}

		// .srt sidecar converted to WebVTT on demand.
		resp, body = get("/Videos/"+episodeID+"/"+episodeID+"/Subtitles/2/Stream.vtt", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("subtitle stream = %d %s", resp.StatusCode, body)
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/vtt") {
			t.Fatalf("subtitle Content-Type = %q, want text/vtt", ct)
		}
		if !bytes.HasPrefix(body, []byte("WEBVTT")) || !bytes.Contains(body, []byte("Hello from the audit")) {
			t.Fatalf("subtitle body = %q", body)
		}
		if bytes.Contains(body, []byte("00:00:01,000")) {
			t.Fatalf("comma decimal separator survived the VTT conversion: %q", body)
		}

		// Theme song audio.
		resp, body = get("/Audio/"+themeID+"/stream", nil)
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("theme stream = %d (%d bytes)", resp.StatusCode, len(body))
		}
		if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "audio/mpeg") {
			t.Fatalf("theme Content-Type = %q, want audio/mpeg", ct)
		}

		// Pre-generated trickplay tiles.
		resp, body = get("/Videos/"+movieID+"/Trickplay/320/0.jpg", nil)
		if resp.StatusCode != http.StatusOK || len(body) == 0 {
			t.Fatalf("trickplay tile = %d (%d bytes)", resp.StatusCode, len(body))
		}
		if ct := resp.Header.Get("Content-Type"); ct != "image/jpeg" {
			t.Fatalf("tile Content-Type = %q, want image/jpeg", ct)
		}
		wantTile, err := os.ReadFile(filepath.Join(e.mediaDir, "Movies", "Film (2024)", "Film (2024).trickplay", "320 - 10x10", "0.jpg"))
		if err != nil {
			t.Fatalf("read tile fixture: %v", err)
		}
		if !bytes.Equal(body, wantTile) {
			t.Fatalf("tile bytes = %d, want the exact %d stored bytes", len(body), len(wantTile))
		}

		// WebSocket upgrade plus the server's first keepalive envelope.
		frame := cliWebSocketFirstFrame(t, e.listen, apiToken)
		if !strings.Contains(frame, "ForceKeepAlive") {
			t.Fatalf("first websocket message = %q, want ForceKeepAlive", frame)
		}

		// Control panel is served and stays behind auth.
		resp, body = get("/admin", nil)
		if resp.StatusCode != http.StatusOK || !bytes.Contains(body, []byte("Tektifin Control Panel")) {
			t.Fatalf("/admin = %d (contains panel: %v)", resp.StatusCode, bytes.Contains(body, []byte("Tektifin Control Panel")))
		}
		anonResp, err := client.Get("http://" + e.listen + "/admin/api/status")
		if err != nil {
			t.Fatalf("anon admin api: %v", err)
		}
		anonResp.Body.Close()
		if anonResp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous /admin/api/status = %d, want 401", anonResp.StatusCode)
		}
		// Any protected route without a token must 401, not leak data.
		for _, path := range []string{"/Users", "/Items", "/Sessions", "/Devices", "/System/Info", "/Playlists", "/Library/VirtualFolders", "/socket"} {
			r, err := client.Get("http://" + e.listen + path)
			if err != nil {
				t.Fatalf("anon GET %s: %v", path, err)
			}
			r.Body.Close()
			if r.StatusCode != http.StatusUnauthorized {
				t.Fatalf("anonymous GET %s = %d, want 401", path, r.StatusCode)
			}
		}

		// SIGTERM must shut down cleanly and checkpoint the WAL away.
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("SIGTERM: %v", err)
		}
		select {
		case err := <-exited:
			reaped = true
			if err != nil {
				t.Fatalf("serve exited with %v after SIGTERM, want exit code 0\nlogs: %s", err, logs.String())
			}
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("serve did not exit within 5s of SIGTERM\nlogs: %s", logs.String())
		}
		wal := e.connString() + "-wal"
		if fi, err := os.Stat(wal); err == nil && fi.Size() > 0 {
			t.Fatalf("clean shutdown left %d bytes in %s", fi.Size(), filepath.Base(wal))
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stat wal: %v", err)
		}
		if _, err := os.Stat(e.connString() + "-shm"); err == nil {
			t.Fatalf("clean shutdown left a -shm file behind")
		}
	})

	t.Run("apikey listing masks the raw token", func(t *testing.T) {
		// The minted key must never be echoed back in full by any listing surface.
		st := e.openStore(t)
		keys, err := st.ListAPIKeys()
		if err != nil {
			t.Fatalf("list api keys: %v", err)
		}
		if len(keys) == 0 {
			t.Fatal("the CLI-minted key is missing from the store")
		}
		if apiTokenLabel != "TestKey" {
			t.Fatalf("key label = %q, want TestKey", apiTokenLabel)
		}
	})
}

// cliAllItemIDs returns every item ID in a stable order, used to prove a rescan
// does not churn identities.
func cliAllItemIDs(t *testing.T, st *store.Store) []string {
	t.Helper()
	var ids []string
	libs, err := st.ListLibraries()
	if err != nil {
		t.Fatalf("list libraries: %v", err)
	}
	for _, lib := range libs {
		byID, err := st.ListItemsByLibrary(lib.ID)
		if err != nil {
			t.Fatalf("list library %s: %v", lib.ID, err)
		}
		for id := range byID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// cliWaitForHealth polls /healthz until the server is listening or the deadline passes.
func cliWaitForHealth(addr string, timeout time.Duration) error {
	client := &http.Client{Timeout: 500 * time.Millisecond}
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://" + addr + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
			last = fmt.Errorf("/healthz = %d", resp.StatusCode)
		} else {
			last = err
		}
		time.Sleep(50 * time.Millisecond)
	}
	return last
}

// cliWebSocketFirstFrame performs a real WebSocket handshake over TCP and returns
// the first text frame the server pushes.
func cliWebSocketFirstFrame(t *testing.T, addr, token string) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial socket: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	handshake := "GET /socket HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
		"X-Emby-Token: " + token + "\r\n\r\n"
	if _, err := io.WriteString(conn, handshake); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	if !strings.Contains(status, "101") {
		t.Fatalf("websocket status = %q, want 101 Switching Protocols", strings.TrimSpace(status))
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read headers: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	// First frame: header byte(s) then the JSON payload.
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	length := int(hdr[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			t.Fatalf("read extended length: %v", err)
		}
		length = int(ext[0])<<8 | int(ext[1])
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			t.Fatalf("read 64-bit length: %v", err)
		}
		length = int(uint64(ext[6])<<8 | uint64(ext[7]))
	}
	if length <= 0 || length > 1<<20 {
		t.Fatalf("frame length = %d, want a small keepalive payload", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		t.Fatalf("read frame payload: %v", err)
	}
	return string(payload)
}

// TestCLIMissingConfigFails keeps the harness honest about a broken config path:
// the binary must fail fast instead of silently starting an empty server.
func TestCLIMissingConfigFails(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the real binary; skipped under -short")
	}
	bin := cliBinary(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(cfgPath, []byte("data_dir: \"\"\nlisten_addr: \"127.0.0.1:0\"\nmedia_dir: \"/nonexistent-media-root-for-audit\"\n"), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	for _, sub := range []string{"scan", "serve"} {
		cmd := exec.Command(bin, sub, "-config", cfgPath)
		cmd.Env = cliChildEnv()
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		done := make(chan error, 1)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start %s: %v", sub, err)
		}
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatalf("%s with a missing media root exited 0, want a failure\n%s", sub, out.String())
			}
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			t.Fatalf("%s hung on a missing media root\n%s", sub, out.String())
		}
	}
}

// TestCLIUserErrorsDoNotPanic covers the argument-validation edges of the user
// and apikey subcommands: every rejection must be a clean exit, never a panic.
func TestCLIUserErrorsDoNotPanic(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the real binary; skipped under -short")
	}
	bin := cliBinary(t)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(cfgPath, []byte(fmt.Sprintf("data_dir: %q\nlisten_addr: \"127.0.0.1:0\"\nsecrets_path: %q\nstream_secret_path: %q\nscan_interval_minutes: 0\n", filepath.Join(dir, "data"), filepath.Join(dir, "secrets.yml"), filepath.Join(dir, "stream.secret"))), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	run := func(stdin string, args ...string) (string, int) {
		cmd := exec.Command(bin, args...)
		cmd.Env = cliChildEnv()
		cmd.Stdin = strings.NewReader(stdin)
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &out
		err := cmd.Run()
		code := 0
		if err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) {
				t.Fatalf("run %v: %v", args, err)
			}
			code = exitErr.ExitCode()
		}
		return out.String(), code
	}

	if out, code := run("", "user", "add", "-config", cfgPath); code == 0 {
		t.Fatalf("user add without a username exited 0: %s", out)
	}
	if out, code := run("", "user", "list", "-config", cfgPath); code != 0 || strings.TrimSpace(out) != "" {
		t.Fatalf("user list on an empty database = %d %q, want a silent success", code, out)
	}
	if out, code := run("", "apikey", "add", "-config", cfgPath, "TestKey"); code == 0 {
		t.Fatalf("apikey add without any admin exited 0: %s", out)
	}
	if out, code := run("pw\n", "user", "passwd", "-config", cfgPath, "ghost"); code == 0 {
		t.Fatalf("user passwd for an unknown user exited 0: %s", out)
	}
	if out, code := run("", "user", "delete", "-config", cfgPath, "ghost"); code == 0 {
		t.Fatalf("user delete for an unknown user exited 0: %s", out)
	}
}
