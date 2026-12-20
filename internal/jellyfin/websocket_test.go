package jellyfin

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// These tests speak RFC 6455 over real TCP against httptest.NewServer(f.h), so
// the hijacked connection, framing and hub bookkeeping are all exercised for
// real rather than through a ResponseRecorder.

const wsTestTimeout = 3 * time.Second

// wsTestConn is a minimal RFC 6455 client: handshake, masked frames in, unmasked
// frames out, and JSON text-message decoding for the Jellyfin envelope.
type wsTestConn struct {
	t      *testing.T
	conn   net.Conn
	br     *bufio.Reader
	header http.Header
}

// wsTestMessage mirrors the Jellyfin wire envelope the server sends.
type wsTestMessage struct {
	MessageType string          `json:"MessageType"`
	MessageId   string          `json:"MessageId"`
	Data        json.RawMessage `json:"Data"`
}

// readWSTestHandshake parses a raw HTTP status line plus headers off br.
func readWSTestHandshake(t *testing.T, br *bufio.Reader) (int, http.Header) {
	t.Helper()
	statusLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	fields := strings.Fields(strings.TrimSpace(statusLine))
	if len(fields) < 2 {
		t.Fatalf("malformed status line %q", statusLine)
	}
	code, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("malformed status line %q: %v", statusLine, err)
	}
	hdr := http.Header{}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header line: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			return code, hdr
		}
		if k, v, ok := strings.Cut(line, ":"); ok {
			hdr.Add(strings.TrimSpace(k), strings.TrimSpace(v))
		}
	}
}

// rawHTTPStatus issues a plain (non-hijacked) request over TCP and returns the status.
func rawHTTPStatus(t *testing.T, srv *httptest.Server, path string, hdr map[string]string) int {
	t.Helper()
	addr := strings.TrimPrefix(srv.URL, "http://")
	conn, err := net.DialTimeout("tcp", addr, wsTestTimeout)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(wsTestTimeout))
	req := "GET " + path + " HTTP/1.1\r\nHost: " + addr + "\r\nConnection: close\r\n"
	for k, v := range hdr {
		req += k + ": " + v + "\r\n"
	}
	req += "\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatalf("write request: %v", err)
	}
	code, _ := readWSTestHandshake(t, bufio.NewReader(conn))
	return code
}

// dialWSSocket performs a client handshake against /socket?api_key=<token> and
// verifies the server answered 101 with the RFC 6455 accept hash.
func dialWSSocket(t *testing.T, srv *httptest.Server, token string, extraHdr map[string]string) *wsTestConn {
	t.Helper()
	addr := strings.TrimPrefix(srv.URL, "http://")
	key := base64.StdEncoding.EncodeToString([]byte("tektifin-testkey"))
	conn, err := net.DialTimeout("tcp", addr, wsTestTimeout)
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(wsTestTimeout))
	path := "/socket"
	if token != "" {
		path += "?api_key=" + token
	}
	req := "GET " + path + " HTTP/1.1\r\nHost: " + addr +
		"\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Version: 13" +
		"\r\nSec-WebSocket-Key: " + key + "\r\n"
	for k, v := range extraHdr {
		req += k + ": " + v + "\r\n"
	}
	req += "\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}
	br := bufio.NewReader(conn)
	code, hdr := readWSTestHandshake(t, br)
	if code != http.StatusSwitchingProtocols {
		t.Fatalf("handshake status = %d, want 101", code)
	}
	if got, want := hdr.Get("Sec-WebSocket-Accept"), wsAcceptKey(key); got != want {
		t.Fatalf("Sec-WebSocket-Accept = %q, want %q", got, want)
	}
	_ = conn.SetDeadline(time.Time{})
	return &wsTestConn{t: t, conn: conn, br: br, header: hdr}
}

// writeClientFrame writes one masked client frame.
func (c *wsTestConn) writeClientFrame(opcode byte, payload []byte) {
	c.t.Helper()
	mask := [4]byte{0x0A, 0x0B, 0x0C, 0x0D}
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
	for i := range payload {
		frame = append(frame, payload[i]^mask[i&3])
	}
	c.writeRaw(frame)
}

// writeClientFrameHeader writes only a masked frame header, which is enough to
// probe the server's size guard before any payload exists.
func (c *wsTestConn) writeClientFrameHeader(opcode byte, length int) {
	c.t.Helper()
	frame := []byte{0x80 | opcode}
	if length < 126 {
		frame = append(frame, 0x80|byte(length))
	} else if length <= 0xFFFF {
		frame = append(frame, 0x80|126, byte(length>>8), byte(length))
	} else {
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(length))
		frame = append(frame, 0x80|127)
		frame = append(frame, ext[:]...)
	}
	frame = append(frame, 0x0A, 0x0B, 0x0C, 0x0D)
	c.writeRaw(frame)
}

func (c *wsTestConn) writeRaw(frame []byte) {
	c.t.Helper()
	_ = c.conn.SetWriteDeadline(time.Now().Add(wsTestTimeout))
	if _, err := c.conn.Write(frame); err != nil {
		c.t.Fatalf("write frame: %v", err)
	}
}

// tryReadServerFrame reads one unmasked server frame, or returns the read error
// (a timeout means "nothing arrived").
func (c *wsTestConn) tryReadServerFrame(timeout time.Duration) (byte, []byte, error) {
	if err := c.conn.SetReadDeadline(time.Now().Add(timeout)); err != nil {
		return 0, nil, err
	}
	var head [2]byte
	if _, err := io.ReadFull(c.br, head[:]); err != nil {
		return 0, nil, err
	}
	if head[1]&0x80 != 0 {
		return 0, nil, fmt.Errorf("server frames must not be masked")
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
		return 0, nil, fmt.Errorf("server announced an implausible %d-byte frame", length)
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(c.br, payload); err != nil {
		return 0, nil, err
	}
	return opcode, payload, nil
}

// readTextMessage returns the next JSON text message, answering pings on the way.
func (c *wsTestConn) readTextMessage(timeout time.Duration) (wsTestMessage, error) {
	deadline := time.Now().Add(timeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return wsTestMessage{}, fmt.Errorf("timed out waiting for a text message")
		}
		op, payload, err := c.tryReadServerFrame(remaining)
		if err != nil {
			return wsTestMessage{}, err
		}
		switch op {
		case wsOpPing:
			c.writeClientFrame(wsOpPong, payload)
		case wsOpPong:
			// Nothing to do: liveness only.
		case wsOpText:
			var m wsTestMessage
			if err := json.Unmarshal(payload, &m); err != nil {
				return wsTestMessage{}, fmt.Errorf("decode text frame %q: %w", payload, err)
			}
			return m, nil
		default:
			return wsTestMessage{}, fmt.Errorf("unexpected opcode 0x%02x", op)
		}
	}
}

func (c *wsTestConn) mustMessage(t *testing.T, want string) wsTestMessage {
	t.Helper()
	m, err := c.readTextMessage(wsTestTimeout)
	if err != nil {
		t.Fatalf("waiting for %s message: %v", want, err)
	}
	if m.MessageType != want {
		t.Fatalf("MessageType = %q, want %q", m.MessageType, want)
	}
	return m
}

// greet consumes the ForceKeepAlive + KeepAlive pair every socket receives first.
func (c *wsTestConn) greet(t *testing.T) {
	t.Helper()
	m := c.mustMessage(t, "ForceKeepAlive")
	var seconds int
	if err := json.Unmarshal(m.Data, &seconds); err != nil || seconds != 60 {
		t.Fatalf("ForceKeepAlive Data = %s, want 60", string(m.Data))
	}
	c.mustMessage(t, "KeepAlive")
}

// awaitPong reads frames until a pong with want payload arrives.
func (c *wsTestConn) awaitPong(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(wsTestTimeout)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			t.Fatalf("no pong within %s", wsTestTimeout)
		}
		op, payload, err := c.tryReadServerFrame(remaining)
		if err != nil {
			t.Fatalf("waiting for pong: %v", err)
		}
		if op == wsOpPong {
			if string(payload) != want {
				t.Fatalf("pong payload = %q, want %q", payload, want)
			}
			return
		}
	}
}

// awaitClientCount waits for the hub to report want sockets.
func awaitClientCount(t *testing.T, hub *WSHub, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if got := hub.ClientCount(); got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ClientCount = %d, want %d", hub.ClientCount(), want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func newWSTestServer(t *testing.T, f *batch1Fixture) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(f.h)
	t.Cleanup(func() {
		f.h.Close()
		srv.Close()
	})
	return srv
}

// --- Tests ---

// /socket without a token must answer 401, not 501 and not an upgrade.
func TestWebSocketUnauthenticated(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	code := rawHTTPStatus(t, srv, "/socket", map[string]string{
		"Upgrade":               "websocket",
		"Connection":            "Upgrade",
		"Sec-WebSocket-Key":     base64.StdEncoding.EncodeToString([]byte("tektifin-testkey")),
		"Sec-WebSocket-Version": "13",
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", code)
	}
}

// An authenticated but non-upgrade GET must answer 400 rather than hang.
func TestWebSocketRequiresUpgradeHeaders(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	if code := rawHTTPStatus(t, srv, "/socket?api_key="+f.adminTok, nil); code != http.StatusBadRequest {
		t.Fatalf("plain GET /socket status = %d, want 400", code)
	}
	// Upgrade without the RFC 6455 key is equally invalid.
	code := rawHTTPStatus(t, srv, "/socket?api_key="+f.adminTok, map[string]string{
		"Upgrade":    "websocket",
		"Connection": "Upgrade",
	})
	if code != http.StatusBadRequest {
		t.Fatalf("keyless upgrade status = %d, want 400", code)
	}
}

// Handshake must return 101 with a correct Sec-WebSocket-Accept hash.
func TestWebSocketHandshake(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	c := dialWSSocket(t, srv, f.adminTok, nil)
	if got := c.header.Get("Upgrade"); !strings.EqualFold(got, "websocket") {
		t.Fatalf("Upgrade = %q, want websocket", got)
	}
	if got := c.header.Get("Connection"); !strings.EqualFold(got, "Upgrade") {
		t.Fatalf("Connection = %q, want Upgrade", got)
	}
	awaitClientCount(t, f.h.WSHub(), 1)
}

// The gzip wrapper must never wrap /socket, or http.Hijacker would not be found.
func TestWebSocketHandshakeBypassesGzip(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	c := dialWSSocket(t, srv, f.adminTok, map[string]string{"Accept-Encoding": "gzip"})
	if got := c.header.Get("Content-Encoding"); got != "" {
		t.Fatalf("Content-Encoding = %q, want none on an upgrade", got)
	}
	c.greet(t)
}

// A fresh socket is greeted with ForceKeepAlive (60s) and a KeepAlive.
func TestWebSocketForceKeepAlive(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	c := dialWSSocket(t, srv, f.adminTok, nil)
	m := c.mustMessage(t, "ForceKeepAlive")
	var seconds int
	if err := json.Unmarshal(m.Data, &seconds); err != nil || seconds != 60 {
		t.Fatalf("ForceKeepAlive Data = %s, want 60", string(m.Data))
	}
	if len(m.MessageId) != 32 {
		t.Fatalf("MessageId = %q, want 32 hex characters", m.MessageId)
	}
	c.mustMessage(t, "KeepAlive")
}

// A client KeepAlive gets a KeepAlive reply.
func TestWebSocketKeepAliveEcho(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	c := dialWSSocket(t, srv, f.adminTok, nil)
	c.greet(t)
	c.writeClientFrame(wsOpText, []byte(`{"MessageType":"KeepAlive"}`))
	c.mustMessage(t, "KeepAlive")
}

// RFC 6455 control frames: a ping is answered with an unmasked pong of the same payload.
func TestWebSocketPingPong(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	c := dialWSSocket(t, srv, f.adminTok, nil)
	c.greet(t)
	c.writeClientFrame(wsOpPing, []byte("hi"))
	c.awaitPong(t, "hi")
}

// Sessions subscriptions are accepted without breaking the socket.
func TestWebSocketSessionsSubscribe(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	c := dialWSSocket(t, srv, f.adminTok, nil)
	c.greet(t)
	c.writeClientFrame(wsOpText, []byte(`{"MessageType":"SessionsStart","Data":"0,1500"}`))
	m := c.mustMessage(t, "Sessions")
	var sessions []SessionInfoDto
	if err := json.Unmarshal(m.Data, &sessions); err != nil {
		t.Fatalf("decode Sessions data %s: %v", string(m.Data), err)
	}
	if len(sessions) == 0 {
		t.Fatalf("expected at least the caller's own session, got %s", string(m.Data))
	}
	c.writeClientFrame(wsOpText, []byte(`{"MessageType":"SessionsStop"}`))
	c.writeClientFrame(wsOpText, []byte(`{"MessageType":"KeepAlive"}`))
	c.mustMessage(t, "KeepAlive")
}

// Played state must reach the owner's sockets only, never another user's.
func TestWebSocketUserDataChanged(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	a := dialWSSocket(t, srv, f.adminTok, nil)
	a.greet(t)
	b := dialWSSocket(t, srv, f.kidTok, nil)
	b.greet(t)
	awaitClientCount(t, f.h.WSHub(), 2)

	rec := f.do(http.MethodPost, "/Users/"+f.admin.ID+"/PlayedItems/"+f.movie1, f.adminTok, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("POST PlayedItems = %d: %s", rec.Code, rec.Body.String())
	}

	msg := a.mustMessage(t, "UserDataChanged")
	var data wsUserDataChanged
	if err := json.Unmarshal(msg.Data, &data); err != nil {
		t.Fatalf("decode UserDataChanged %s: %v", string(msg.Data), err)
	}
	if data.UserId != f.admin.ID {
		t.Fatalf("UserId = %q, want %q", data.UserId, f.admin.ID)
	}
	if len(data.UserDataList) != 1 {
		t.Fatalf("UserDataList = %+v, want exactly one entry", data.UserDataList)
	}
	ud := data.UserDataList[0]
	if !ud.Played || ud.ItemId != f.movie1 {
		t.Fatalf("UserDataList[0] = %+v, want Played true for %s", ud, f.movie1)
	}

	// User B must not learn about user A's watch state.
	if op, payload, err := b.tryReadServerFrame(250 * time.Millisecond); err == nil {
		t.Fatalf("user B received an unexpected frame (opcode 0x%02x): %s", op, payload)
	}
}

// A library change reaches every connected socket.
func TestWebSocketLibraryChanged(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	a := dialWSSocket(t, srv, f.adminTok, nil)
	a.greet(t)
	b := dialWSSocket(t, srv, f.kidTok, nil)
	b.greet(t)
	awaitClientCount(t, f.h.WSHub(), 2)

	f.h.WSHub().BroadcastLibraryChanged([]string{"add-1"}, []string{"upd-1"}, []string{"rm-1"})

	for name, c := range map[string]*wsTestConn{"admin": a, "kid": b} {
		msg := c.mustMessage(t, "LibraryChanged")
		var data wsLibraryChanged
		if err := json.Unmarshal(msg.Data, &data); err != nil {
			t.Fatalf("%s: decode LibraryChanged %s: %v", name, string(msg.Data), err)
		}
		if len(data.ItemsAdded) != 1 || data.ItemsAdded[0] != "add-1" {
			t.Fatalf("%s: ItemsAdded = %v", name, data.ItemsAdded)
		}
		if len(data.ItemsUpdated) != 1 || data.ItemsUpdated[0] != "upd-1" {
			t.Fatalf("%s: ItemsUpdated = %v", name, data.ItemsUpdated)
		}
		if len(data.ItemsRemoved) != 1 || data.ItemsRemoved[0] != "rm-1" {
			t.Fatalf("%s: ItemsRemoved = %v", name, data.ItemsRemoved)
		}
		if data.FoldersAddedTo == nil || data.FoldersRemovedFrom == nil || data.CollectionFolders == nil {
			t.Fatalf("%s: folder lists must be empty arrays, not null: %s", name, string(msg.Data))
		}
	}
}

// A client close frame is echoed and removes the client from the hub.
func TestWebSocketCleanClose(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	c := dialWSSocket(t, srv, f.adminTok, nil)
	c.greet(t)
	awaitClientCount(t, f.h.WSHub(), 1)

	c.writeClientFrame(wsOpClose, []byte{0x03, 0xE8}) // 1000
	op, payload, err := c.tryReadServerFrame(wsTestTimeout)
	if err != nil {
		t.Fatalf("reading close frame: %v", err)
	}
	if op != wsOpClose {
		t.Fatalf("opcode = 0x%02x, want close 0x08", op)
	}
	if len(payload) >= 2 {
		if code := binary.BigEndian.Uint16(payload); code != wsCloseNormal {
			t.Fatalf("close code = %d, want 1000", code)
		}
	}
	awaitClientCount(t, f.h.WSHub(), 0)
}

// An oversized frame is refused with close 1009 instead of being buffered.
func TestWebSocketOversizedFrame(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	c := dialWSSocket(t, srv, f.adminTok, nil)
	c.greet(t)
	c.writeClientFrameHeader(wsOpText, wsMaxMessageBytes+1024)

	op, payload, err := c.tryReadServerFrame(wsTestTimeout)
	if err != nil {
		t.Fatalf("reading close frame: %v", err)
	}
	if op != wsOpClose {
		t.Fatalf("opcode = 0x%02x, want close 0x08", op)
	}
	if len(payload) < 2 || binary.BigEndian.Uint16(payload) != wsCloseMessageTooBig {
		t.Fatalf("close payload = %v, want code 1009", payload)
	}
	awaitClientCount(t, f.h.WSHub(), 0)
}

// Fragmented text frames are reassembled into one message.
func TestWebSocketFragmentedMessage(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)
	srv := newWSTestServer(t, f)

	c := dialWSSocket(t, srv, f.adminTok, nil)
	c.greet(t)
	// One text message split across a first frame (FIN=0) and a continuation.
	c.writeRaw(testMaskedFrame(wsOpText, []byte(`{"MessageType":`), false))
	c.writeClientFrame(wsOpContinuation, []byte(`"KeepAlive"}`))
	c.mustMessage(t, "KeepAlive")
}

// testMaskedFrame builds a masked frame with an explicit FIN bit.
func testMaskedFrame(opcode byte, payload []byte, fin bool) []byte {
	b0 := opcode
	if fin {
		b0 |= 0x80
	}
	mask := [4]byte{0x0A, 0x0B, 0x0C, 0x0D}
	frame := []byte{b0, 0x80 | byte(len(payload))}
	frame = append(frame, mask[:]...)
	for i := range payload {
		frame = append(frame, payload[i]^mask[i&3])
	}
	return frame
}

// --- P1-15 parity ---

// GET /Shows/{seriesId}/NextUp must match GET /Shows/NextUp?seriesId=...
func TestShowsNextUpAlias(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)

	byPath := f.query(t, "/Shows/"+f.series+"/NextUp")
	byQuery := f.query(t, "/Shows/NextUp?seriesId="+f.series)

	if len(byPath.Items) != 1 {
		t.Fatalf("alias returned %d items, want 1: %+v", len(byPath.Items), byPath.Items)
	}
	if byPath.Items[0].Id != f.episode {
		t.Fatalf("alias item = %q, want %q", byPath.Items[0].Id, f.episode)
	}
	if len(byQuery.Items) != 1 || byQuery.Items[0].Id != f.episode {
		t.Fatalf("query form returned %+v, want %q", byQuery.Items, f.episode)
	}
	// An unknown series yields an empty result rather than an error.
	empty := f.query(t, "/Shows/"+store_unknownSeriesID+"/NextUp")
	if len(empty.Items) != 0 {
		t.Fatalf("unknown series returned %d items, want 0", len(empty.Items))
	}
}

// store_unknownSeriesID is a syntactically valid id that matches no item.
const store_unknownSeriesID = "0123456789abcdef0123456789abcdef"

// POST /System/Ping must behave exactly like GET /System/Ping.
func TestSystemPingPost(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rec := f.do(method, "/System/Ping", "", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s /System/Ping = %d, want 200", method, rec.Code)
		}
		if got := strings.TrimSpace(rec.Body.String()); got != `"Jellyfin Server"` {
			t.Fatalf("%s /System/Ping body = %q, want %q", method, got, `"Jellyfin Server"`)
		}
	}
}

// DisplayCollectionsView tracks whether any collection exists.
func TestDisplayCollectionsView(t *testing.T) {
	t.Parallel()
	f := newBatch1Fixture(t)

	read := func() bool {
		rec := f.do(http.MethodGet, "/Users/Me", f.adminTok, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /Users/Me = %d: %s", rec.Code, rec.Body.String())
		}
		var dto UserDto
		if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
			t.Fatalf("decode UserDto: %v", err)
		}
		return dto.Configuration.DisplayCollectionsView
	}

	if read() {
		t.Fatal("DisplayCollectionsView = true before any collection exists")
	}
	if _, err := f.st.CreateCollection("Favourites", "hand-picked", []string{f.movie1}); err != nil {
		t.Fatalf("create collection: %v", err)
	}
	if !read() {
		t.Fatal("DisplayCollectionsView = false after a collection exists")
	}
}
