package jellyfin

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/metadata"
	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

// This file is the resource-frugality audit gate for the HTTP layer: a real
// httptest server over a file-backed store and a real LocalFS tree, hammered by
// concurrent gzip/Range/WebSocket traffic, plus explicit probes for every
// in-memory map that a request can grow. It asserts leaks and unbounded growth
// rather than response bodies, and it records every finding it cannot fix here
// with numbers so the follow-up pass can turn the log line into a strict cap.
//
// Worker goroutines never call t.Fatalf: they record into counters and a shared
// first-error string, and the test goroutine turns those into failures.

const (
	stressHTTPWorkers   = 12
	stressHTTPIters     = 70 // 12 * 70 = 840 mixed requests
	stressSocketWaves   = 3
	stressSocketsPerWav = 20 // 60 socket lifecycles
	stressRateLimFloods = 2000
)

// ---------- fixture ----------

type stressEnv struct {
	h          *Handler
	st         *store.Store
	srv        *httptest.Server
	adminID    string
	adminTok   string
	viewerID   string
	viewerTok  string
	movieID    string
	episodeID  string
	seriesID   string
	root       string
	mediaBytes []byte
}

func stressBlob(size int, seed byte) []byte {
	out := make([]byte, size)
	for i := range out {
		out[i] = seed + byte(i%251)
	}
	return out
}

// newStressEnv builds a scanned-shaped library by hand (no probe, no network),
// a LocalFS tree with real media bytes, one cached poster, and a live server.
func newStressEnv(t *testing.T) *stressEnv {
	t.Helper()
	root := t.TempDir()
	imagesDir := t.TempDir()
	env := &stressEnv{root: root, mediaBytes: stressBlob(256*1024, 0x11)}
	movieBytes := stressBlob(192*1024, 0x3C)
	files := map[string][]byte{
		"Shows/Stress Show/Season 01/Stress Show S01E01.mkv": env.mediaBytes,
		"Shows/Stress Show/poster.jpg":                       tinyJPEG(t, 8, 8, 0x30),
		"Movies/Stress Film/Stress Film.mkv":                 movieBytes,
	}
	for rel, data := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, data, 0o640); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	local, err := storage.NewLocalFS(root)
	if err != nil {
		t.Fatalf("NewLocalFS: %v", err)
	}
	st, err := store.Open(filepath.Join(t.TempDir(), "stress.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	env.st = st

	fetcher := metadata.NewFetcher(imagesDir, nil)
	showsLib := store.DeterministicID("library:StressShows")
	stressLib := store.DeterministicID("library:StressMovies")
	if err := st.SyncLibraries([]store.Library{
		{ID: showsLib, Name: "StressShows", CollectionType: "tvshows", Prefix: "StressShows"},
		{ID: stressLib, Name: "StressMovies", CollectionType: "movies", Prefix: "StressMovies"},
	}); err != nil {
		t.Fatalf("sync libraries: %v", err)
	}

	admin, err := st.CreateUser("stress-admin", "stress-pass-1", true, "auto")
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	viewer, err := st.CreateUser("stress-viewer", "stress-pass-2", false, "auto")
	if err != nil {
		t.Fatalf("create viewer: %v", err)
	}
	env.adminID, env.viewerID = admin.ID, viewer.ID
	if env.adminTok, err = stressSession(st, admin.ID, admin.Username); err != nil {
		t.Fatal(err)
	}
	if env.viewerTok, err = stressSession(st, viewer.ID, viewer.Username); err != nil {
		t.Fatal(err)
	}

	ratings := []string{"G", "PG", "PG-13", "R", "TV-14", "TV-MA"}
	genres := [][]string{{"Action", "Thriller"}, {"Drama"}, {"Comedy"}, {"Science Fiction"}}
	studios := [][]string{{"Studio North"}, {"Studio South"}, {"Studio West"}}
	people := func(i int) []store.Person {
		return []store.Person{
			{Name: fmt.Sprintf("Cast %02d", i%12), Role: "Lead", Type: "Actor"},
			{Name: fmt.Sprintf("Director %02d", i%5), Role: "Director", Type: "Director"},
		}
	}
	episodeRel := "Shows/Stress Show/Season 01/Stress Show S01E01.mkv"
	movieRel := "Movies/Stress Film/Stress Film.mkv"

	for i := 0; i < 6; i++ {
		serID := store.DeterministicID(fmt.Sprintf("series:StressShows/Show %02d", i))
		ser := &store.Item{
			ID: serID, LibraryID: showsLib, ParentID: showsLib, Kind: "Series",
			Name: fmt.Sprintf("Show %02d", i), Year: 2000 + i,
			OfficialRating: ratings[i%len(ratings)],
			Genres:         genres[i%len(genres)], Studios: studios[i%len(studios)], People: people(i),
		}
		if i == 0 {
			env.seriesID = serID
		}
		if err := st.UpsertItem(ser); err != nil {
			t.Fatalf("upsert series: %v", err)
		}
		for seasonNum := 1; seasonNum <= 2; seasonNum++ {
			seaID := store.DeterministicID(fmt.Sprintf("season:StressShows/Show %02d:S%d", i, seasonNum))
			if err := st.UpsertItem(&store.Item{
				ID: seaID, LibraryID: showsLib, ParentID: serID, SeriesID: serID, Kind: "Season",
				Name: fmt.Sprintf("Season %d", seasonNum), SeasonNum: seasonNum,
				Genres: genres[i%len(genres)], Studios: studios[i%len(studios)], People: people(i),
			}); err != nil {
				t.Fatalf("upsert season: %v", err)
			}
			for epNum := 1; epNum <= 5; epNum++ {
				epID := store.DeterministicID(fmt.Sprintf("episode:StressShows/Show %02d/S%02dE%02d", i, seasonNum, epNum))
				ep := &store.Item{
					ID: epID, LibraryID: showsLib, ParentID: seaID, SeriesID: serID, SeasonID: seaID, Kind: "Episode",
					Name:           fmt.Sprintf("Show %02d S%dE%02d", i, seasonNum, epNum),
					RelPath:        episodeRel,
					Container:      "mkv",
					SeasonNum:      seasonNum,
					EpisodeNum:     epNum,
					RuntimeTicks:   2400 * 10_000_000,
					SizeBytes:      int64(len(env.mediaBytes)),
					OfficialRating: ratings[i%len(ratings)],
					Genres:         genres[i%len(genres)], Studios: studios[i%len(studios)], People: people(i),
				}
				if i == 0 && seasonNum == 1 && epNum == 1 {
					env.episodeID = epID
				}
				if err := st.UpsertItem(ep); err != nil {
					t.Fatalf("upsert episode: %v", err)
				}
				if err := st.ReplaceMediaStreams(epID, []store.MediaStream{
					{StreamIndex: 0, StreamType: "Video", Codec: "h264", Width: 1920, Height: 1080, BitDepth: 8},
					{StreamIndex: 1, StreamType: "Audio", Codec: "aac", Language: "eng", Channels: 2, IsDefault: true},
				}); err != nil {
					t.Fatalf("episode streams: %v", err)
				}
				if epNum <= 2 {
					if _, err := st.UpdateProgress(admin.ID, epID, ep.RuntimeTicks, true); err != nil {
						t.Fatalf("played episode: %v", err)
					}
				}
			}
		}
	}

	for i := 0; i < 30; i++ {
		mvID := store.DeterministicID(fmt.Sprintf("movie:StressMovies/Film %02d", i))
		mv := &store.Item{
			ID: mvID, LibraryID: stressLib, ParentID: stressLib, Kind: "Movie",
			Name:           fmt.Sprintf("Film %02d", i),
			RelPath:        movieRel,
			Container:      "mkv",
			SizeBytes:      int64(len(movieBytes)),
			Year:           1980 + i,
			RuntimeTicks:   6000 * 10_000_000,
			OfficialRating: ratings[i%len(ratings)],
			Genres:         genres[i%len(genres)], Studios: studios[i%len(studios)], People: people(i),
		}
		if i == 0 {
			env.movieID = mvID
			mv.PrimaryImageTag = "stress-tag"
		}
		if err := st.UpsertItem(mv); err != nil {
			t.Fatalf("upsert movie: %v", err)
		}
		if err := st.ReplaceMediaStreams(mvID, []store.MediaStream{
			{StreamIndex: 0, StreamType: "Video", Codec: "hevc", Width: 3840, Height: 2160, BitDepth: 10},
			{StreamIndex: 1, StreamType: "Audio", Codec: "eac3", Language: "eng", Channels: 6, IsDefault: true},
		}); err != nil {
			t.Fatalf("movie streams: %v", err)
		}
		if i%3 == 0 {
			if _, err := st.SetPlayed(admin.ID, mvID, true); err != nil {
				t.Fatalf("played movie: %v", err)
			}
		} else if i%5 == 0 {
			if _, err := st.UpdateProgress(admin.ID, mvID, mv.RuntimeTicks/2, false); err != nil {
				t.Fatalf("resume movie: %v", err)
			}
		}
	}

	// The poster lives in the fetcher's image cache, exactly where the handler
	// looks before it would ever fall back to a network download.
	posterDir := filepath.Join(imagesDir, env.movieID)
	if err := os.MkdirAll(posterDir, 0o750); err != nil {
		t.Fatalf("mkdir image dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(posterDir, "Primary.jpg"), tinyJPEG(t, 16, 16, 0x60), 0o640); err != nil {
		t.Fatalf("write poster: %v", err)
	}

	serverID, _ := st.GetOrCreateServerID()
	env.h = NewHandler(config.DefaultConfig(), st, local, fetcher, nil, serverID)
	if !ipInNets("127.0.0.1", env.h.trustedProxies) {
		t.Fatalf("loopback must be a trusted proxy for the forwarded-header flood: %v", env.h.trustedProxies)
	}
	env.srv = httptest.NewServer(env.h)
	t.Cleanup(func() {
		env.h.Close()
		env.srv.Close()
	})
	return env
}

func stressSession(st *store.Store, userID, name string) (string, error) {
	sess, err := st.CreateSession(userID, "Stress", "StressDevice-"+name, "dev-"+name, "1.0", false, "")
	if err != nil {
		return "", fmt.Errorf("create session for %s: %w", name, err)
	}
	return sess.Token, nil
}

// ---------- request helper ----------

// stressDo performs one request end to end: build, send, drain and close. It
// returns the status, headers and body length so a worker can assert on all
// three without leaking a response body.
func stressDo(client *http.Client, method, url, token string, body []byte, hdr map[string]string) (int, http.Header, int64, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		return 0, nil, 0, err
	}
	if token != "" {
		req.Header.Set("Authorization",
			`MediaBrowser Client="Stress", Device="Test", DeviceId="dev-stress", Version="1.0", Token="`+token+`"`)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, 0, err
	}
	n, copyErr := io.Copy(io.Discard, resp.Body)
	closeErr := resp.Body.Close()
	if copyErr != nil {
		return resp.StatusCode, resp.Header, n, copyErr
	}
	return resp.StatusCode, resp.Header, n, closeErr
}

// ---------- websocket client ----------

// stressWS is a minimal RFC 6455 client whose failures are returned rather than
// raised: the stress test drives it from worker goroutines.
type stressWS struct {
	conn net.Conn
	br   *bufio.Reader
}

func stressWSDial(srv *httptest.Server, token string) (*stressWS, error) {
	addr := strings.TrimPrefix(srv.URL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	key := base64.StdEncoding.EncodeToString([]byte("stress-audit-key"))
	req := "GET /socket HTTP/1.1\r\nHost: " + addr +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13" +
		"\r\nSec-WebSocket-Key: " + key + "\r\nX-Emby-Token: " + token + "\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	statusLine, err := br.ReadString('\n')
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !strings.Contains(statusLine, "101") {
		_ = conn.Close()
		return nil, fmt.Errorf("websocket handshake status %q", strings.TrimSpace(statusLine))
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			_ = conn.Close()
			return nil, err
		}
		if strings.TrimRight(line, "\r\n") == "" {
			break
		}
	}
	_ = conn.SetReadDeadline(time.Time{})
	return &stressWS{conn: conn, br: br}, nil
}

func (c *stressWS) writeFrame(opcode byte, payload []byte) error {
	mask := [4]byte{0x11, 0x22, 0x33, 0x44}
	frame := []byte{0x80 | opcode}
	switch n := len(payload); {
	case n < 126:
		frame = append(frame, 0x80|byte(n))
	case n <= 0xFFFF:
		frame = append(frame, 0x80|126, byte(n>>8), byte(n))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		frame = append(frame, 0x80|127)
		frame = append(frame, ext[:]...)
	}
	frame = append(frame, mask[:]...)
	masked := make([]byte, len(payload))
	for i, b := range payload {
		masked[i] = b ^ mask[i&3]
	}
	frame = append(frame, masked...)
	_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_, err := c.conn.Write(frame)
	return err
}

func (c *stressWS) writeText(msg string) error { return c.writeFrame(wsOpText, []byte(msg)) }

func (c *stressWS) readFrame(timeout time.Duration) (byte, []byte, error) {
	if err := c.conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return 0, nil, err
	}
	var head [2]byte
	if _, err := io.ReadFull(c.br, head[:]); err != nil {
		return 0, nil, err
	}
	opcode := head[0] & 0x0F
	length := int64(head[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(c.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = int64(binary.BigEndian.Uint64(ext[:]))
	}
	if length > 1<<20 {
		return 0, nil, fmt.Errorf("implausible %d-byte frame", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(c.br, payload); err != nil {
		return 0, nil, err
	}
	return opcode, payload, nil
}

// readMessages consumes frames for window, answering pings, counting
// UserDataChanged pushes, and sending its own KeepAlive every keepAliveEvery.
func (c *stressWS) readMessages(window, keepAliveEvery time.Duration) (pushes int, errs int) {
	deadline := time.Now().Add(window)
	nextKeepAlive := time.Now().Add(keepAliveEvery)
	for time.Now().Before(deadline) {
		if time.Now().After(nextKeepAlive) {
			if err := c.writeText(`{"MessageType":"KeepAlive"}`); err != nil {
				return pushes, errs + 1
			}
			nextKeepAlive = time.Now().Add(keepAliveEvery)
		}
		remaining := time.Until(deadline)
		if remaining > 100*time.Millisecond {
			remaining = 100 * time.Millisecond
		}
		op, payload, err := c.readFrame(remaining)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				continue
			}
			return pushes, errs + 1
		}
		switch op {
		case wsOpPing:
			if err := c.writeFrame(wsOpPong, payload); err != nil {
				return pushes, errs + 1
			}
		case wsOpText:
			var msg struct {
				MessageType string `json:"MessageType"`
			}
			if err := json.Unmarshal(payload, &msg); err == nil && msg.MessageType == "UserDataChanged" {
				pushes++
			}
		case wsOpClose:
			return pushes, errs
		}
	}
	return pushes, errs
}

func (c *stressWS) closeCleanly() {
	// 0x03E8 = 1000 = normal closure.
	_ = c.writeFrame(wsOpClose, []byte{0x03, 0xE8})
	_ = c.conn.Close()
}

// ---------- 1. concurrent HTTP + gzip + Range + WebSocket churn ----------

// TestHandlerConcurrentStressAndZeroLeaks drives 840 mixed HTTP requests, 60
// WebSocket lifecycles and a 2,000-IP auth flood through one live server, then
// requires zero leaked goroutines, an empty socket hub and a lean heap.
func TestHandlerConcurrentStressAndZeroLeaks(t *testing.T) {
	env := newStressEnv(t)

	client := &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			MaxIdleConns:        64,
			MaxIdleConnsPerHost: 64,
			MaxConnsPerHost:     64,
			DisableCompression:  true, // the test asks for gzip explicitly
			IdleConnTimeout:     30 * time.Second,
		},
	}
	defer client.CloseIdleConnections()
	base := env.srv.URL

	runtime.GC()
	baseGoroutines := runtime.NumGoroutine()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	baseHeap := ms.HeapAlloc
	t.Logf("baseline: %d goroutines, heap %s", baseGoroutines, stressMiB(baseHeap))

	var (
		wg           sync.WaitGroup
		requests     int64
		gzipHits     int64
		notModified  int64
		rangeHits    int64
		pushes       int64
		sockets      int64
		wsErrors     int64
		badStatuses  int64
		requestErrs  int64
		authFlood429 int64
		httpDone     int32
		firstErrMu   sync.Mutex
		firstErr     string
	)
	noteErr := func(format string, args ...any) {
		firstErrMu.Lock()
		defer firstErrMu.Unlock()
		if firstErr == "" {
			firstErr = fmt.Sprintf(format, args...)
		}
	}

	json200 := func(path string) {
		code, hdr, n, err := stressDo(client, http.MethodGet, base+path, env.adminTok, nil,
			map[string]string{"Accept-Encoding": "gzip"})
		if err != nil {
			atomic.AddInt64(&requestErrs, 1)
			noteErr("GET %s: %v", path, err)
			return
		}
		if code != http.StatusOK {
			atomic.AddInt64(&badStatuses, 1)
			noteErr("GET %s = %d", path, code)
			return
		}
		if n == 0 {
			atomic.AddInt64(&badStatuses, 1)
			noteErr("GET %s returned an empty body", path)
			return
		}
		if hdr.Get("Content-Encoding") == "gzip" {
			atomic.AddInt64(&gzipHits, 1)
		}
		atomic.AddInt64(&requests, 1)
	}

	httpWorker := func(id int) {
		defer wg.Done()
		var etag string
		for i := 0; i < stressHTTPIters; i++ {
			switch (id*7 + i) % 9 {
			case 0:
				json200(fmt.Sprintf("/Users/%s/Items?IncludeItemTypes=Movie,Series,Episode&Recursive=true&Limit=40&SortBy=SortName", env.adminID))
			case 1:
				json200("/Users/" + env.adminID + "/Items/Latest?Limit=16")
			case 2:
				json200("/Genres")
			case 3:
				json200("/Persons?Limit=50")
			case 4:
				json200("/Sessions")
			case 5:
				hdr := map[string]string{}
				if etag != "" {
					hdr["If-None-Match"] = etag
				}
				code, rh, _, err := stressDo(client, http.MethodGet, base+"/Items/"+env.movieID+"/Images/Primary", "", nil, hdr)
				if err != nil {
					atomic.AddInt64(&requestErrs, 1)
					noteErr("image: %v", err)
					continue
				}
				switch code {
				case http.StatusNotModified:
					atomic.AddInt64(&notModified, 1)
				case http.StatusOK:
					if tag := rh.Get("ETag"); tag != "" {
						etag = tag
					}
				default:
					atomic.AddInt64(&badStatuses, 1)
					noteErr("image = %d", code)
				}
				atomic.AddInt64(&requests, 1)
			case 6:
				code, _, n, err := stressDo(client, http.MethodGet, base+"/Videos/"+env.movieID+"/stream", env.adminTok, nil,
					map[string]string{"Range": "bytes=0-1023"})
				if err != nil {
					atomic.AddInt64(&requestErrs, 1)
					noteErr("stream: %v", err)
					continue
				}
				if code != http.StatusPartialContent || n != 1024 {
					atomic.AddInt64(&badStatuses, 1)
					noteErr("stream = %d with %d bytes", code, n)
					continue
				}
				atomic.AddInt64(&rangeHits, 1)
				atomic.AddInt64(&requests, 1)
			case 7:
				body := fmt.Sprintf(`{"ItemId":%q,"PositionTicks":%d,"IsPaused":false}`,
					env.episodeID, (i%20)*10_000_000)
				code, _, _, err := stressDo(client, http.MethodPost, base+"/Sessions/Playing/Progress", env.adminTok,
					[]byte(body), map[string]string{"Content-Type": "application/json"})
				if err != nil {
					atomic.AddInt64(&requestErrs, 1)
					noteErr("progress: %v", err)
					continue
				}
				if code != http.StatusNoContent {
					atomic.AddInt64(&badStatuses, 1)
					noteErr("progress = %d", code)
					continue
				}
				atomic.AddInt64(&requests, 1)
			case 8:
				// Toggling played state pushes UserDataChanged to this user's sockets.
				method := http.MethodPost
				if i%2 == 1 {
					method = http.MethodDelete
				}
				code, _, _, err := stressDo(client, method, base+"/Users/"+env.adminID+"/PlayedItems/"+env.episodeID,
					env.adminTok, nil, nil)
				if err != nil {
					atomic.AddInt64(&requestErrs, 1)
					noteErr("played: %v", err)
					continue
				}
				if code != http.StatusOK {
					atomic.AddInt64(&badStatuses, 1)
					noteErr("played = %d", code)
					continue
				}
				atomic.AddInt64(&requests, 1)
			}
		}
	}

	socketWave := func(wave int) {
		var waveWG sync.WaitGroup
		for s := 0; s < stressSocketsPerWav; s++ {
			waveWG.Add(1)
			go func(s int) {
				defer waveWG.Done()
				c, err := stressWSDial(env.srv, env.adminTok)
				if err != nil {
					atomic.AddInt64(&wsErrors, 1)
					noteErr("ws dial wave %d socket %d: %v", wave, s, err)
					return
				}
				atomic.AddInt64(&sockets, 1)
				// ForceKeepAlive then KeepAlive greet every socket; count any
				// UserDataChanged frame that races ahead of the second greet.
				greeted := 0
				for greeted < 2 {
					op, payload, err := c.readFrame(3 * time.Second)
					if err != nil {
						atomic.AddInt64(&wsErrors, 1)
						noteErr("ws greet wave %d socket %d: %v", wave, s, err)
						c.closeCleanly()
						return
					}
					if op != wsOpText {
						continue
					}
					var msg struct {
						MessageType string `json:"MessageType"`
					}
					if err := json.Unmarshal(payload, &msg); err == nil {
						switch msg.MessageType {
						case "ForceKeepAlive", "KeepAlive":
							greeted++
						case "UserDataChanged":
							atomic.AddInt64(&pushes, 1)
						}
					}
				}
				p, errs := c.readMessages(200*time.Millisecond, 40*time.Millisecond)
				atomic.AddInt64(&pushes, int64(p))
				atomic.AddInt64(&wsErrors, int64(errs))
				// Under heavy -race CPU contention, the first PlayedItems write can
				// land slightly after 200ms. Keep the final wave listening until at
				// least one live push arrives or the HTTP load finishes.
				if wave == stressSocketWaves-1 {
					waitUntil := time.Now().Add(5 * time.Second)
					for atomic.LoadInt64(&pushes) == 0 && atomic.LoadInt32(&httpDone) == 0 && time.Now().Before(waitUntil) {
						ep, eerrs := c.readMessages(150*time.Millisecond, 40*time.Millisecond)
						atomic.AddInt64(&pushes, int64(ep))
						atomic.AddInt64(&wsErrors, int64(eerrs))
					}
				}
				c.closeCleanly()
			}(s)
		}
		waveWG.Wait()
	}

	flood := func(worker int) {
		defer wg.Done()
		per := stressRateLimFloods / 8
		for n := 0; n < per; n++ {
			idx := worker*per + n
			// RFC 5737 documentation range: never a real address.
			ip := fmt.Sprintf("198.51.%d.%d", 100+idx/250, idx%250+1)
			code, _, _, err := stressDo(client, http.MethodPost, base+"/Users/AuthenticateByName", "",
				[]byte(`{"Username":"stress-ghost","Pw":"wrong"}`),
				map[string]string{"Content-Type": "application/json", "X-Real-IP": ip})
			if err != nil {
				atomic.AddInt64(&requestErrs, 1)
				noteErr("auth flood: %v", err)
				return
			}
			switch code {
			case http.StatusUnauthorized:
			case http.StatusTooManyRequests:
				atomic.AddInt64(&authFlood429, 1)
			default:
				atomic.AddInt64(&badStatuses, 1)
				noteErr("auth flood = %d", code)
			}
		}
	}

	var httpWG sync.WaitGroup
	for i := 0; i < stressHTTPWorkers; i++ {
		httpWG.Add(1)
		wg.Add(1)
		go func(id int) {
			defer httpWG.Done()
			httpWorker(id)
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		httpWG.Wait()
		atomic.StoreInt32(&httpDone, 1)
	}()
	// Run socket waves sequentially across the concurrent HTTP load so connections
	// overlap the PlayedItems broadcasts instead of all expiring in the first 200ms.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for w := 0; w < stressSocketWaves; w++ {
			socketWave(w)
		}
	}()
	for f := 0; f < 8; f++ {
		wg.Add(1)
		go flood(f)
	}
	wg.Wait()

	t.Logf("http: %d requests (%d gzip, %d 304, %d range), ws: %d sockets with %d pushes, flood: %d rate-limited",
		requests, gzipHits, notModified, rangeHits, sockets, pushes, authFlood429)
	if firstErr != "" {
		t.Errorf("stress errors: %s", firstErr)
	}
	if requestErrs != 0 {
		t.Errorf("%d request errors", requestErrs)
	}
	if badStatuses != 0 {
		t.Errorf("%d unexpected non-2xx responses", badStatuses)
	}
	if requests < 800 {
		t.Errorf("only %d HTTP requests completed, want >= 800", requests)
	}
	if gzipHits == 0 {
		t.Error("no gzip-compressed JSON responses observed")
	}
	if notModified == 0 {
		t.Error("no 304 responses for If-None-Match artwork requests")
	}
	if rangeHits == 0 {
		t.Error("no 206 Range responses for /Videos/{id}/stream")
	}
	if sockets != stressSocketWaves*stressSocketsPerWav {
		t.Errorf("%d socket lifecycles, want %d", sockets, stressSocketWaves*stressSocketsPerWav)
	}
	if wsErrors != 0 {
		t.Errorf("%d websocket errors", wsErrors)
	}
	if pushes == 0 {
		t.Error("no live UserDataChanged pushes reached the sockets")
	}
	if got := env.h.auth.size(); got > authRateLimitMaxKeys {
		t.Errorf("auth rate limiter holds %d keys, want <= %d", got, authRateLimitMaxKeys)
	} else {
		t.Logf("auth rate limiter: %d keys after %d distinct IPs (cap %d)", got, stressRateLimFloods, authRateLimitMaxKeys)
	}

	// Shutdown: the hub must empty, every goroutine must retire, and the heap must
	// come back down after the mixed load.
	env.srv.Close()
	env.h.Close()
	_ = env.st.Close()
	deadline := time.Now().Add(2 * time.Second)
	for env.h.WSHub().ClientCount() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(150 * time.Millisecond)
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&ms)
	afterGoroutines := runtime.NumGoroutine()
	afterHeap := ms.HeapAlloc
	t.Logf("after shutdown: %d goroutines (baseline %d), heap %s (baseline %s), %d sockets",
		afterGoroutines, baseGoroutines, stressMiB(afterHeap), stressMiB(baseHeap), env.h.WSHub().ClientCount())

	if got := env.h.WSHub().ClientCount(); got != 0 {
		t.Errorf("WSHub.ClientCount() = %d after shutdown, want 0", got)
	}
	if afterGoroutines > baseGoroutines+3 {
		t.Errorf("goroutines = %d after shutdown, want <= %d (leaked %d)",
			afterGoroutines, baseGoroutines+3, afterGoroutines-baseGoroutines)
	}
	if afterHeap > 32<<20 {
		t.Errorf("HeapAlloc = %s after shutdown, want < 32 MiB", stressMiB(afterHeap))
	}
}

func stressMiB(n uint64) string {
	return fmt.Sprintf("%.2f MiB", float64(n)/(1<<20))
}

// ---------- 2. bounded-memory audit ----------

// stressQCSize reports the QuickConnect map size under its own lock.
func stressQCSize(q *QuickConnectStore) int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.entries)
}

// stressActiveSize reports the ActiveSessionTracker map size under its own lock.
func stressActiveSize(a *ActiveSessionTracker) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.sessions)
}

// stressActiveAge rewrites every tracked stream's timestamp, simulating sessions
// that stopped reporting long ago.
func stressActiveAge(a *ActiveSessionTracker, age time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ts := time.Now().UTC().Add(-age).Unix()
	for _, s := range a.sessions {
		s.UpdatedAt = ts
	}
}

// TestUnboundedMapAudit probes every in-memory map a request can grow:
// QuickConnectStore (capped at 64), ActiveSessionTracker (no cap, evicts only
// inside List) and the auth rate limiter (capped at 1,024 keys). Findings are
// logged with numbers and the assertions stay green so the fixes can land in a
// separate pass.
func TestUnboundedMapAudit(t *testing.T) {
	env := newStressEnv(t)
	client := &http.Client{Timeout: 30 * time.Second}
	defer client.CloseIdleConnections()
	base := env.srv.URL

	// --- QuickConnectStore: unauthenticated POST /QuickConnect/Initiate flood.
	// Use distinct X-Real-IP per request so the per-IP rate limiter does not
	// kick in; this test targets the 64-entry store cap, not rate limiting.
	runtime.GC()
	beforeQC := stressHeapAlloc()
	for i := 0; i < 500; i++ {
		ip := fmt.Sprintf("198.51.100.%d", i%250+1)
		code, _, _, err := stressDo(client, http.MethodPost, base+"/QuickConnect/Initiate", "", nil,
			map[string]string{
				"X-Emby-Authorization": `MediaBrowser Client="Stress", Device="Spam", DeviceId="flood"`,
				"X-Real-IP":            ip,
			})
		if err != nil {
			t.Fatalf("quickconnect initiate %d: %v", i, err)
		}
		if code != http.StatusOK {
			t.Fatalf("quickconnect initiate %d = %d", i, code)
		}
	}
	qcSize := stressQCSize(env.h.qc)
	afterQC := stressHeapAlloc()
	t.Logf("QuickConnectStore: %d entries after 500 unauthenticated initiates, heap delta %s, cap 64",
		qcSize, stressKiB(int64(afterQC)-int64(beforeQC)))
	if qcSize > 64 {
		t.Errorf("QuickConnectStore grew to %d entries, want <= 64", qcSize)
	}

	// --- ActiveSessionTracker: a client picks its own session key, so 500 distinct
	// keys must not grow the map past its cap.
	tracker := env.h.active
	for i := 0; i < 500; i++ {
		tracker.Update(ActiveStream{
			SessionKey: fmt.Sprintf("stress-session-%04d", i),
			UserID:     env.adminID,
			Username:   "stress-admin",
			ItemID:     env.episodeID,
			ItemName:   "Show 00 S1E01",
		})
	}
	grown := stressActiveSize(tracker)
	t.Logf("ActiveSessionTracker: %d entries after 500 Update calls, cap %d", grown, maxActiveSessions)
	if grown > maxActiveSessions {
		t.Fatalf("tracker grew to %d entries after 500 updates, want <= %d", grown, maxActiveSessions)
	}
	if grown == 0 {
		t.Fatal("tracker dropped every entry, want the newest capped set")
	}

	// Update prunes stale streams itself, so a session key flood cannot pin memory
	// until an admin happens to open /Sessions.
	stressActiveAge(tracker, 10*time.Minute)
	tracker.Update(ActiveStream{
		SessionKey: "stress-after-aging",
		UserID:     env.adminID,
		Username:   "stress-admin",
		ItemID:     env.episodeID,
		ItemName:   "Show 00 S1E01",
	})
	if live := stressActiveSize(tracker); live != 1 {
		t.Fatalf("tracker holds %d entries after an Update that should prune every stale one, want 1", live)
	}
	// A non-admin /Sessions must not be the thing that reclaims them either.
	code, _, _, err := stressDo(client, http.MethodGet, base+"/Sessions", env.viewerTok, nil, nil)
	if err != nil || code != http.StatusOK {
		t.Fatalf("viewer /Sessions = %d err=%v", code, err)
	}
	afterViewer := stressActiveSize(tracker)
	stressActiveAge(tracker, 10*time.Minute)
	code, _, _, err = stressDo(client, http.MethodGet, base+"/Sessions", env.adminTok, nil, nil)
	if err != nil || code != http.StatusOK {
		t.Fatalf("admin /Sessions = %d err=%v", code, err)
	}
	afterAdmin := stressActiveSize(tracker)
	t.Logf("ActiveSessionTracker stale eviction: %d entries after a viewer /Sessions, %d after an admin /Sessions",
		afterViewer, afterAdmin)
	if afterAdmin != 0 {
		t.Errorf("admin /Sessions left %d stale entries, want 0", afterAdmin)
	}
	if afterViewer > 1 {
		t.Errorf("viewer /Sessions left %d entries, want only the one live stream", afterViewer)
	}

	// --- The same growth is reachable over HTTP: one session per stream key, and
	// the sessions table itself is never pruned by age.
	for i := 0; i < 120; i++ {
		if _, err := stressSession(env.st, env.adminID, fmt.Sprintf("stress-admin-%d", i)); err != nil {
			t.Fatalf("create session %d: %v", i, err)
		}
	}
	sessions, err := env.st.ListDevices(env.adminID, true)
	if err != nil {
		t.Fatalf("list devices: %v", err)
	}
	for i, sess := range sessions {
		body := fmt.Sprintf(`{"ItemId":%q,"PositionTicks":%d}`, env.episodeID, i*10_000_000)
		code, _, _, err := stressDo(client, http.MethodPost, base+"/Sessions/Playing/Progress",
			sess.Token, []byte(body), map[string]string{"Content-Type": "application/json"})
		if err != nil || code != http.StatusNoContent {
			t.Fatalf("progress %d = %d err=%v", i, code, err)
		}
	}
	viaHTTP := stressActiveSize(tracker)
	t.Logf("ActiveSessionTracker: %d entries after %d distinct sessions reported progress over HTTP",
		viaHTTP, len(sessions))
	if viaHTTP < len(sessions) {
		t.Errorf("expected >= %d tracked streams, got %d", len(sessions), viaHTTP)
	}
	t.Logf("sessions table: %d freshly created rows for one user, all inside the 90 day retention window",
		len(sessions))
	if len(sessions) < 121 {
		t.Errorf("sessions list = %d rows, want >= 121", len(sessions))
	}

	// --- Auth rate limiter: 2,000 distinct forwarded IPs against a 1,024 cap.
	for i := 0; i < stressRateLimFloods; i++ {
		ip := fmt.Sprintf("203.0.%d.%d", 113+i/250, i%250+1)
		code, _, _, err := stressDo(client, http.MethodPost, base+"/Users/AuthenticateByName", "",
			[]byte(`{"Username":"stress-ghost","Pw":"wrong"}`),
			map[string]string{"Content-Type": "application/json", "X-Real-IP": ip})
		if err != nil {
			t.Fatalf("auth flood %d: %v", i, err)
		}
		if code != http.StatusUnauthorized && code != http.StatusTooManyRequests {
			t.Fatalf("auth flood %d = %d", i, code)
		}
	}
	keys := env.h.auth.size()
	t.Logf("auth rate limiter: %d keys after 2,000 distinct IPs, cap %d", keys, authRateLimitMaxKeys)
	if keys > authRateLimitMaxKeys {
		t.Errorf("rate limiter holds %d keys, want <= %d", keys, authRateLimitMaxKeys)
	}

	env.srv.Close()
	env.h.Close()
	_ = env.st.Close()
}

// stressKiB renders a signed byte delta for the audit log.
func stressKiB(n int64) string {
	return fmt.Sprintf("%d KiB", n/1024)
}

// stressHeapAlloc reads HeapAlloc without collecting.
func stressHeapAlloc() uint64 {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	return ms.HeapAlloc
}

// ---------- 3. per-request hot-spot probe ----------

// TestPerRequestCostProbe measures the handler cost of the endpoints a client
// hits most, in-process so the numbers are the handler's own work rather than
// TCP scheduling. It exists to put milliseconds and bytes on the paths flagged
// as potential N+1 or heavy-allocation hot spots (item detail listing the
// .trickplay directory, /Users/me running GetCounts, recommendations).
func TestPerRequestCostProbe(t *testing.T) {
	env := newStressEnv(t)
	const iterations = 100

	// Give the movie a trickplay directory so the detail path pays a real listing.
	trickDir := filepath.Join(env.root, "Movies", "Stress Film", "Stress Film.trickplay", "320 - 10x10")
	if err := os.MkdirAll(trickDir, 0o750); err != nil {
		t.Fatalf("mkdir trickplay: %v", err)
	}
	for i := 0; i < 12; i++ {
		if err := os.WriteFile(filepath.Join(trickDir, fmt.Sprintf("%d.jpg", i)), []byte("tile"), 0o640); err != nil {
			t.Fatalf("write tile: %v", err)
		}
	}

	type probe struct {
		name string
		req  func() *http.Request
		code int
	}
	cases := []probe{
		{"GET /Users/{id}/Items (gzip)", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/Users/"+env.adminID+
				"/Items?IncludeItemTypes=Movie,Series,Episode&Recursive=true&Limit=40", nil)
			r.Header.Set("X-Emby-Token", env.adminTok)
			r.Header.Set("Accept-Encoding", "gzip")
			return r
		}, http.StatusOK},
		{"GET /Items/{id} (detail+streams)", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/Items/"+env.movieID, nil)
			r.Header.Set("X-Emby-Token", env.adminTok)
			return r
		}, http.StatusOK},
		{"GET /Users/me (userDto)", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/Users/me", nil)
			r.Header.Set("X-Emby-Token", env.adminTok)
			return r
		}, http.StatusOK},
		{"GET /Movies/Recommendations", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/Movies/Recommendations", nil)
			r.Header.Set("X-Emby-Token", env.adminTok)
			return r
		}, http.StatusOK},
		{"GET /Sessions", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/Sessions", nil)
			r.Header.Set("X-Emby-Token", env.adminTok)
			return r
		}, http.StatusOK},
		{"GET /Genres", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/Genres", nil)
			r.Header.Set("X-Emby-Token", env.adminTok)
			return r
		}, http.StatusOK},
		{"GET /Items/{id}/Images/Primary", func() *http.Request {
			r := httptest.NewRequest(http.MethodGet, "/Items/"+env.movieID+"/Images/Primary", nil)
			return r
		}, http.StatusOK},
	}

	t.Logf("%-34s %9s %9s %12s %10s %10s", "endpoint", "avg ms", "p95 ms", "peak heap", "allocs", "bytes")
	for _, c := range cases {
		// Warm up so the measurement excludes first-touch page faults and the
		// one-time lazy image/ETag work.
		warm := httptest.NewRecorder()
		env.h.ServeHTTP(warm, c.req())
		if warm.Code != c.code {
			t.Fatalf("%s warmup = %d, want %d (%s)", c.name, warm.Code, c.code, warm.Body.String())
		}

		runtime.GC()
		before := stressHeapAlloc()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		allocsBefore := ms.Mallocs
		bytesBefore := ms.TotalAlloc

		durations := make([]time.Duration, 0, iterations)
		for i := 0; i < iterations; i++ {
			rec := httptest.NewRecorder()
			start := time.Now()
			env.h.ServeHTTP(rec, c.req())
			durations = append(durations, time.Since(start))
			if rec.Code != c.code {
				t.Fatalf("%s = %d, want %d", c.name, rec.Code, c.code)
			}
		}
		peak := stressHeapAlloc()
		runtime.ReadMemStats(&ms)

		var total time.Duration
		for _, d := range durations {
			total += d
		}
		sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
		p95 := durations[len(durations)*95/100]
		t.Logf("%-34s %9.3f %9.3f %12s %10d %10d",
			c.name,
			float64(total.Microseconds())/1000/float64(iterations),
			float64(p95.Microseconds())/1000,
			stressKiB(int64(peak)-int64(before)),
			(ms.Mallocs-allocsBefore)/uint64(iterations),
			(ms.TotalAlloc-bytesBefore)/uint64(iterations))

		if avg := total / time.Duration(iterations); avg > 150*time.Millisecond {
			t.Errorf("%s averages %s per request, over the 150ms hot-spot ceiling", c.name, avg)
		}
	}
	env.srv.Close()
	env.h.Close()
	_ = env.st.Close()
}

// TestBlurHashDecodePeak quantifies the scanner's per-image peak RAM: computing a
// 4x3 BlurHash decodes the artwork at full resolution before downsampling to a
// 32x32 grid. This runs once per item at scan time (Primary + Backdrop), which is
// a startup RAM spike on a low-RAM host, not a per-request cost.
func TestBlurHashDecodePeak(t *testing.T) {
	const w, h = 3840, 2160
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8(x ^ y), A: 0xFF})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	img = nil
	runtime.GC()

	root := t.TempDir()
	fetcher := metadata.NewFetcher(root, nil)
	itemID := "stressblurhash"
	if err := os.MkdirAll(filepath.Join(root, itemID), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, itemID, "Primary.jpg"), buf.Bytes(), 0o640); err != nil {
		t.Fatalf("write jpeg: %v", err)
	}

	runtime.GC()
	before := stressHeapAlloc()
	start := time.Now()
	hash := fetcher.ComputeBlurHashFromDisk(itemID, "Primary")
	took := time.Since(start)
	peak := stressHeapAlloc()
	runtime.GC()
	retained := stressHeapAlloc()
	t.Logf("BlurHash for a %dx%d jpeg (%d KiB on disk): %q in %.1f ms, peak heap %s, retained %s",
		w, h, len(buf.Bytes())/1024, hash, float64(took.Microseconds())/1000,
		stressKiB(int64(peak)-int64(before)), stressKiB(int64(retained)-int64(before)))
	if hash == "" {
		t.Fatal("BlurHash computed from a valid jpeg is empty")
	}
	if took > 5*time.Second {
		t.Errorf("BlurHash took %s for one 4K image, which would dominate a library scan", took)
	}
}
