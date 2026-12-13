package main

// This is the targeted-scan CLI gate: it drives the real `tekt` binary over the
// real routes a Sonarr/Radarr webhook uses. Nothing is mocked - the offline tests
// read what the binary wrote to SQLite, and the live test proves the CLI never
// touches the database a running `tekt serve` owns, by asserting on the daemon's
// JSON answer and on the RFC 6455 LibraryChanged frame a connected client
// receives.

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// targetedScanReport mirrors the -json document on the fields these tests assert.
type targetedScanReport struct {
	OK     bool   `json:"ok"`
	Mode   string `json:"mode"`
	Result *struct {
		ScannedFiles int      `json:"scanned_files"`
		ProbedFiles  int      `json:"probed_files"`
		AddedIDs     []string `json:"added_ids"`
		UpdatedIDs   []string `json:"updated_ids"`
		RemovedIDs   []string `json:"removed_ids"`
	} `json:"result"`
	Scan *struct {
		ScannedFiles int `json:"scanned_files"`
		RemovedItems int `json:"removed_items"`
	} `json:"scan"`
	Started *bool    `json:"started"`
	Paths   []string `json:"paths"`
	Error   string   `json:"error"`
}

// targetedParseReport decodes one -json scan document and fails on extra noise,
// because a wrapper that prints anything else is not machine-readable.
func targetedParseReport(t *testing.T, stdout string) targetedScanReport {
	t.Helper()
	var rep targetedScanReport
	dec := json.NewDecoder(strings.NewReader(stdout))
	if err := dec.Decode(&rep); err != nil {
		t.Fatalf("decode scan json %q: %v", stdout, err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		t.Fatalf("scan wrote more than one JSON document: %q (second decode err=%v)", stdout, err)
	}
	return rep
}

// newTargetedEnv builds a tiny LocalFS library (two movies, one show) plus the
// config.yml pointing at it. listen decides whether the live-daemon route can be
// derived: "127.0.0.1:0" is an ephemeral port, so the CLI must fall back.
func newTargetedEnv(t *testing.T, listen string) *cliEnv {
	t.Helper()
	e := &cliEnv{
		bin:    cliBinary(t),
		root:   t.TempDir(),
		listen: listen,
		env:    cliChildEnv(),
	}
	e.mediaDir = filepath.Join(e.root, "media")
	e.dataDir = filepath.Join(e.root, "data")
	for _, dir := range []string{e.dataDir, e.mediaDir} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	e.cfgPath = filepath.Join(e.root, "config.yml")
	cliWrite(t, e.cfgPath, fmt.Sprintf(`server_name: Tektifin
listen_addr: %s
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
`, listen, e.dataDir, filepath.Join(e.root, "secrets.yml"), filepath.Join(e.root, "stream.secret"), e.mediaDir))
	return e
}

// targetedVideo writes one 1s H.264/AAC fixture the scanner can probe.
func targetedVideo(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("mkdir for %s: %v", path, err)
	}
	runFFmpeg(t,
		"-f", "lavfi", "-i", "testsrc=size=160x120:rate=10:duration=1",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1",
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "45",
		"-c:a", "aac", "-b:a", "32k", "-shortest",
		path)
}

// targetedMovie seeds one movie folder with a video and its local .nfo, so the
// scan never reaches a metadata API.
func targetedMovie(t *testing.T, mediaDir, name string) {
	t.Helper()
	targetedVideo(t, filepath.Join(mediaDir, "Movies", name, name+".mp4"))
	cliWrite(t, filepath.Join(mediaDir, "Movies", name, name+".nfo"), fmt.Sprintf(
		`<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<movie><title>%s</title><plot>Local fixture.</plot><year>2021</year></movie>
`, name))
}

// targetedShow seeds the show folder itself: one season, one local tvshow.nfo.
func targetedShow(t *testing.T, mediaDir string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(mediaDir, "Shows", "Show A", "Season 01"), 0o750); err != nil {
		t.Fatalf("mkdir show: %v", err)
	}
	cliWrite(t, filepath.Join(mediaDir, "Shows", "Show A", "tvshow.nfo"),
		`<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<tvshow><title>Show A</title><plot>Local fixture.</plot><year>2020</year></tvshow>
`)
}

// targetedEpisode seeds one episode of Show A with its local .nfo.
func targetedEpisode(t *testing.T, mediaDir, name string) {
	t.Helper()
	dir := filepath.Join(mediaDir, "Shows", "Show A", "Season 01")
	targetedVideo(t, filepath.Join(dir, name+".mp4"))
	cliWrite(t, filepath.Join(dir, name+".nfo"), fmt.Sprintf(
		`<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<episodedetails><title>%s</title><plot>Local fixture.</plot></episodedetails>
`, name))
}

// targetedFindItem returns the row with this ID read straight from SQLite, or nil.
// The store is opened only for the read, so a running daemon keeps the file.
func targetedFindItem(t *testing.T, e *cliEnv, id string) *store.Item {
	t.Helper()
	st, err := store.Open(e.connString())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	libs, err := st.ListLibraries()
	if err != nil {
		t.Fatalf("list libraries: %v", err)
	}
	for _, lib := range libs {
		byID, err := st.ListItemsByLibrary(lib.ID)
		if err != nil {
			t.Fatalf("list library %s: %v", lib.ID, err)
		}
		if it := byID[id]; it != nil {
			return it
		}
	}
	return nil
}

// targetedItemsOfKind reads one kind out of SQLite while a daemon may be running.
func targetedItemsOfKind(t *testing.T, e *cliEnv, kind string) []*store.Item {
	t.Helper()
	st, err := store.Open(e.connString())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	return cliItemsOfKind(t, st, kind)
}

// targetedServe starts a real `tekt serve` on the env's loopback port and waits
// until /healthz answers, returning the captured logs for failure messages.
func targetedServe(t *testing.T, e *cliEnv) *bytes.Buffer {
	t.Helper()
	cmd := exec.Command(e.bin, "serve", "-config", e.cfgPath)
	cmd.Env = e.env
	logs := &bytes.Buffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start serve: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Signal(syscall.SIGTERM)
		}
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = cmd.Process.Kill()
		}
	})
	if err := cliWaitForHealth(e.listen, 20*time.Second); err != nil {
		t.Fatalf("server never became healthy: %v\nlogs: %s", err, logs.String())
	}
	return logs
}

// targetedWSFrame is the LibraryChanged part of a Jellyfin WS envelope.
type targetedWSFrame struct {
	MessageType string `json:"MessageType"`
	Data        struct {
		ItemsAdded   []string `json:"ItemsAdded"`
		ItemsUpdated []string `json:"ItemsUpdated"`
		ItemsRemoved []string `json:"ItemsRemoved"`
	} `json:"Data"`
}

// targetedWS is a minimal RFC 6455 client: enough to read the server's unmasked
// text frames without adding a websocket dependency to the module.
type targetedWS struct {
	conn  net.Conn
	br    *bufio.Reader
	libCh chan targetedWSFrame
}

// targetedDialWS performs a real handshake against /socket?api_key= and starts
// forwarding every LibraryChanged frame onto libCh.
func targetedDialWS(t *testing.T, addr, token string) *targetedWS {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatalf("dial socket: %v", err)
	}
	handshake := "GET /socket?api_key=" + token + " HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Version: 13\r\n" +
		"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n"
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(conn, handshake); err != nil {
		conn.Close()
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil {
		conn.Close()
		t.Fatalf("read status line: %v", err)
	}
	if !strings.Contains(status, "101") {
		conn.Close()
		t.Fatalf("websocket status = %q, want 101 Switching Protocols", strings.TrimSpace(status))
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			conn.Close()
			t.Fatalf("read handshake headers: %v", err)
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	// The stream is long-lived: keepalives arrive every 60s, so the deadline the
	// handshake needed must be lifted before the read loop starts.
	_ = conn.SetDeadline(time.Time{})
	c := &targetedWS{conn: conn, br: br, libCh: make(chan targetedWSFrame, 8)}
	t.Cleanup(func() { conn.Close() })
	go c.readLoop()
	return c
}

func (c *targetedWS) readLoop() {
	defer close(c.libCh)
	for {
		opcode, payload, err := targetedWSReadFrame(c.br)
		if err != nil {
			return
		}
		if opcode != 0x1 {
			continue // ping/pong/close bodies carry nothing we assert on
		}
		var f targetedWSFrame
		if err := json.Unmarshal(payload, &f); err != nil {
			continue
		}
		if f.MessageType == "LibraryChanged" {
			c.libCh <- f
		}
	}
}

// waitLibraryChanged drains LibraryChanged frames until one satisfies match.
func (c *targetedWS) waitLibraryChanged(t *testing.T, timeout time.Duration, match func(targetedWSFrame) bool) targetedWSFrame {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case f, ok := <-c.libCh:
			if !ok {
				t.Fatal("websocket closed before the expected LibraryChanged arrived")
			}
			if match(f) {
				return f
			}
		case <-deadline:
			t.Fatalf("no matching LibraryChanged within %s", timeout)
		}
	}
}

// targetedWSReadFrame reads one RFC 6455 frame from the server stream.
func targetedWSReadFrame(br *bufio.Reader) (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0f
	length := int(hdr[1] & 0x7f)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = int(ext[0])<<8 | int(ext[1])
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = int(binary.BigEndian.Uint64(ext[:]))
	}
	if length < 0 || length > 1<<20 {
		return 0, nil, fmt.Errorf("frame length %d out of range", length)
	}
	// This server never masks its frames; a masked one is still consumed so the
	// stream stays aligned instead of desynchronising.
	var mask []byte
	if hdr[1]&0x80 != 0 {
		mask = make([]byte, 4)
		if _, err := io.ReadFull(br, mask); err != nil {
			return 0, nil, err
		}
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(br, payload); err != nil {
		return 0, nil, err
	}
	for i := range payload {
		if len(mask) == 4 {
			payload[i] ^= mask[i%4]
		}
	}
	return opcode, payload, nil
}

// targetedHasID reports whether ids contains want.
func targetedHasID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// TestCLITargetedScanOfflineAndJSON proves a targeted scan indexes exactly the
// path it was given: the other movie on disk stays invisible.
func TestCLITargetedScanOfflineAndJSON(t *testing.T) {
	e := newTargetedEnv(t, "127.0.0.1:0")
	targetedMovie(t, e.mediaDir, "Film A")
	targetedMovie(t, e.mediaDir, "Film B")
	targetedShow(t, e.mediaDir)
	targetedEpisode(t, e.mediaDir, "Show A - S01E01")

	t.Run("one movie folder scans only itself", func(t *testing.T) {
		out := e.mustRun(t, "", "scan", "-config", e.cfgPath, "-offline", "-json", "-path", "Movies/Film B")
		rep := targetedParseReport(t, out)
		if !rep.OK || rep.Mode != "offline" {
			t.Fatalf("report = ok:%v mode:%q, want ok:true mode:offline", rep.OK, rep.Mode)
		}
		if rep.Result == nil || len(rep.Result.AddedIDs) != 1 {
			t.Fatalf("added_ids = %+v, want exactly the one scanned movie", rep.Result)
		}
		if rep.Result.ProbedFiles == 0 {
			t.Fatalf("probed_files = 0, the new movie was not probed: %+v", rep.Result)
		}

		st := e.openStore(t)
		movies := cliItemsOfKind(t, st, "Movie")
		if len(movies) != 1 || movies[0].Name != "Film B" {
			var names []string
			for _, m := range movies {
				names = append(names, m.Name)
			}
			t.Fatalf("indexed movies = %v, want only Film B (Film A must stay unscanned)", names)
		}
		if movies[0].ID != rep.Result.AddedIDs[0] {
			t.Fatalf("added id %q is not the indexed movie %q", rep.Result.AddedIDs[0], movies[0].ID)
		}
		if counts := cliKindCounts(t, st); counts["Episode"] != 0 || counts["Series"] != 0 {
			t.Fatalf("targeted movie scan pulled in show rows: %v", counts)
		}
	})

	t.Run("absolute episode path with positional arg", func(t *testing.T) {
		abs := filepath.Join(e.mediaDir, "Shows", "Show A", "Season 01", "Show A - S01E01.mp4")
		out := e.mustRun(t, "", "scan", "-config", e.cfgPath, "-offline", "-json", abs)
		rep := targetedParseReport(t, out)
		if !rep.OK || rep.Mode != "offline" {
			t.Fatalf("report = ok:%v mode:%q, want ok:true mode:offline", rep.OK, rep.Mode)
		}
		if rep.Result == nil || len(rep.Result.AddedIDs) == 0 {
			t.Fatalf("added_ids empty for a new show: %+v", rep.Result)
		}

		st := e.openStore(t)
		series := cliItemOfKind(t, st, "Series")
		if series.Name != "Show A" {
			t.Fatalf("series = %q, want Show A", series.Name)
		}
		season := cliItemOfKind(t, st, "Season")
		if season.ParentID != series.ID {
			t.Fatalf("season parent = %q, want the series %q", season.ParentID, series.ID)
		}
		episode := cliItemOfKind(t, st, "Episode")
		if !strings.Contains(episode.RelPath, "S01E01") {
			t.Fatalf("episode rel_path = %q, want the S01E01 file", episode.RelPath)
		}
		if counts := cliKindCounts(t, st); counts["Movie"] != 1 || counts["Episode"] != 1 {
			t.Fatalf("counts after the episode scan = %v, want 1 Movie (Film B) and 1 Episode", counts)
		}
	})

	t.Run("no daemon on an ephemeral port falls back to offline", func(t *testing.T) {
		// No -offline here: listen_addr is 127.0.0.1:0, so the CLI must skip the
		// daemon route cleanly instead of dialling a port nobody listens on.
		out := e.mustRun(t, "", "scan", "-config", e.cfgPath, "-json", "-path", "Movies/Film B")
		rep := targetedParseReport(t, out)
		if !rep.OK || rep.Mode != "offline" {
			t.Fatalf("report = ok:%v mode:%q, want the offline fallback", rep.OK, rep.Mode)
		}
		if rep.Result == nil || len(rep.Result.AddedIDs) != 0 {
			t.Fatalf("rescanning an indexed movie added rows: %+v", rep.Result)
		}
	})
}

// TestCLITargetedScanViaLiveDaemon proves the CLI hands the scan to a running
// daemon and that the daemon's change callback only reports the targeted rows.
func TestCLITargetedScanViaLiveDaemon(t *testing.T) {
	e := newTargetedEnv(t, cliFreeAddr(t))
	targetedMovie(t, e.mediaDir, "Film A")
	targetedShow(t, e.mediaDir)
	targetedEpisode(t, e.mediaDir, "Show A - S01E01")

	// Populate the library before the daemon starts, so the live scans below are
	// genuinely incremental against an existing database.
	full := targetedParseReport(t, e.mustRun(t, "", "scan", "-config", e.cfgPath, "-offline", "-json"))
	if full.Scan == nil || full.Scan.ScannedFiles == 0 {
		t.Fatalf("initial full scan report = %+v, want a scan summary", full)
	}
	st := e.openStore(t)
	if counts := cliKindCounts(t, st); counts["Movie"] != 1 || counts["Episode"] != 1 {
		t.Fatalf("initial counts = %v, want one movie and one episode", counts)
	}
	_ = st.Close()

	// Users and keys are created before the daemon owns the WAL.
	e.mustRun(t, cliTestUserPass+"\n", "user", "add", "-config", e.cfgPath, "-admin", "alice")
	keyOut := e.mustRun(t, "", "apikey", "add", "-config", e.cfgPath, "-user", "alice", "TargetedKey")
	m := regexp.MustCompile(`API Key \(([^)]+)\): ([0-9a-f]{64})`).FindStringSubmatch(keyOut)
	if m == nil {
		t.Fatalf("apikey output = %q, want a 64-hex token", keyOut)
	}
	token := m[2]

	targetedServe(t, e)
	ws := targetedDialWS(t, e.listen, token)

	// Two new files land after startup: one inside the scan target, one that a
	// full scan would index but a targeted scan must never see.
	rel := "Shows/Show A/Season 01/Show A - S01E02.mp4"
	targetedEpisode(t, e.mediaDir, "Show A - S01E02")
	targetedMovie(t, e.mediaDir, "Film B")

	addOut := e.mustRun(t, "", "scan", "-config", e.cfgPath, "-json", "-path", rel)
	add := targetedParseReport(t, addOut)
	if !add.OK || add.Mode != "live" {
		t.Fatalf("report = ok:%v mode:%q, want ok:true mode:live (the daemon must answer)", add.OK, add.Mode)
	}
	if add.Result == nil || len(add.Result.AddedIDs) != 1 {
		t.Fatalf("added_ids = %+v, want exactly the new episode", add.Result)
	}
	epID := add.Result.AddedIDs[0]

	episode := targetedFindItem(t, e, epID)
	if episode == nil || episode.Kind != "Episode" || !strings.Contains(episode.RelPath, "S01E02") {
		t.Fatalf("added id %q resolves to %+v, want the S01E02 episode row", epID, episode)
	}
	if movies := targetedItemsOfKind(t, e, "Movie"); len(movies) != 1 || movies[0].Name != "Film A" {
		var names []string
		for _, mv := range movies {
			names = append(names, mv.Name)
		}
		t.Fatalf("indexed movies = %v, want only Film A: the targeted scan must not index Film B", names)
	}

	frame := ws.waitLibraryChanged(t, 20*time.Second, func(f targetedWSFrame) bool {
		return targetedHasID(f.Data.ItemsAdded, epID)
	})
	if !targetedHasID(frame.Data.ItemsAdded, epID) {
		t.Fatalf("LibraryChanged ItemsAdded = %v, want %q", frame.Data.ItemsAdded, epID)
	}

	// Deleting the file and rescanning the same path must prune only that row.
	if err := os.Remove(filepath.Join(e.mediaDir, filepath.FromSlash(rel))); err != nil {
		t.Fatalf("remove episode fixture: %v", err)
	}
	del := targetedParseReport(t, e.mustRun(t, "", "scan", "-config", e.cfgPath, "-json", "-path", rel))
	if !del.OK || del.Mode != "live" {
		t.Fatalf("delete report = ok:%v mode:%q, want ok:true mode:live", del.OK, del.Mode)
	}
	if del.Result == nil || len(del.Result.RemovedIDs) != 1 || del.Result.RemovedIDs[0] != epID {
		t.Fatalf("removed_ids = %+v, want exactly %q", del.Result, epID)
	}
	ws.waitLibraryChanged(t, 20*time.Second, func(f targetedWSFrame) bool {
		return targetedHasID(f.Data.ItemsRemoved, epID)
	})
	if gone := targetedFindItem(t, e, epID); gone != nil {
		t.Fatalf("deleted episode is still indexed: %+v", gone)
	}

	episodes := targetedItemsOfKind(t, e, "Episode")
	if len(episodes) != 1 || !strings.Contains(episodes[0].RelPath, "S01E01") {
		var rels []string
		for _, ep := range episodes {
			rels = append(rels, ep.RelPath)
		}
		t.Fatalf("episodes = %v, want the untouched S01E01 only", rels)
	}
	if movies := targetedItemsOfKind(t, e, "Movie"); len(movies) != 1 || movies[0].Name != "Film A" {
		t.Fatalf("the delete scan disturbed unrelated movies: %+v", movies)
	}
}

// TestCLITargetedScanErrors keeps every rejection a clean non-zero exit with a
// diagnostic on stderr: a traversal, an unmapped path and a pinned dead daemon.
func TestCLITargetedScanErrors(t *testing.T) {
	e := newTargetedEnv(t, "127.0.0.1:0")

	for _, tc := range []struct {
		name string
		want string
		args []string
	}{
		{"traversal", `".."`, []string{"scan", "-config", e.cfgPath, "-offline", "-path", "../secret"}},
		{"unmapped", "not inside any configured library", []string{"scan", "-config", e.cfgPath, "-offline", "-path", "Unknown/x.mp4"}},
		{"unreachable url", "live scan at", []string{"scan", "-config", e.cfgPath, "-url", "http://127.0.0.1:1", "-path", "Movies/Film A"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, errOut, code := e.run(t, "", tc.args...)
			if code == 0 {
				t.Fatalf("tekt %v exited 0, want a failure\nstdout: %s\nstderr: %s", tc.args, out, errOut)
			}
			if strings.TrimSpace(out) != "" {
				t.Fatalf("failed scan wrote %q to stdout, want stderr only", out)
			}
			if !strings.Contains(errOut, tc.want) {
				t.Fatalf("stderr = %q, want it to mention %q", errOut, tc.want)
			}
		})
	}
}
