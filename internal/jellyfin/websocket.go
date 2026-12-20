package jellyfin

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/andreisugu/tektifin/internal/store"
)

// This file implements the Jellyfin /socket endpoint on top of RFC 6455 using
// only the standard library: no gorilla/websocket, no CGO, ~4 KiB per socket.
// Jellyfin Web, Fladder, Findroid, Swiftfin and Kodi all reconnect forever when
// /socket answers 501, so a small correct server is worth more than no server.

const (
	// wsAcceptGUID is the RFC 6455 §4.2.2 magic value mixed into Sec-WebSocket-Accept.
	wsAcceptGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

	// wsMaxMessageBytes caps one frame and one reassembled message. Jellyfin's
	// real payloads are a few KiB at most, so 64 KiB is generous headroom while
	// still making OOM-by-frame impossible.
	wsMaxMessageBytes = 64 << 10

	// wsMaxClients caps concurrent sockets; beyond it /socket answers 503.
	wsMaxClients = 256

	// wsSendQueue is the per-client outbound depth. Broadcasts never block: a
	// backed-up phone drops frames instead of stalling HTTP handlers.
	wsSendQueue = 16

	wsWriteTimeout = 10 * time.Second
	wsReadTimeout  = 130 * time.Second
	wsPingInterval = 30 * time.Second

	// wsForceKeepAliveSeconds matches Jellyfin: clients ping every 60s.
	wsForceKeepAliveSeconds = 60
)

// RFC 6455 §5.2 opcodes.
const (
	wsOpContinuation byte = 0x0
	wsOpText         byte = 0x1
	wsOpBinary       byte = 0x2
	wsOpClose        byte = 0x8
	wsOpPing         byte = 0x9
	wsOpPong         byte = 0xA
)

// RFC 6455 §7.4.1 close codes.
const (
	wsCloseNormal         uint16 = 1000
	wsCloseProtocolError  uint16 = 1002
	wsCloseUnsupported    uint16 = 1003
	wsCloseMessageTooBig  uint16 = 1009
	wsCloseInternalServer uint16 = 1011
)

// wsFrameError is a framing violation that must close the socket with a specific
// RFC 6455 close code.
type wsFrameError struct {
	code uint16
	msg  string
}

func (e *wsFrameError) Error() string { return e.msg }

func wsProtocolError(code uint16, msg string) error {
	return &wsFrameError{code: code, msg: msg}
}

// wsEnvelope is the Jellyfin 10.10 WebSocket wire envelope for every message
// this server sends: {"MessageType": ..., "MessageId": ..., "Data": ...}.
type wsEnvelope struct {
	MessageType string `json:"MessageType"`
	MessageId   string `json:"MessageId"`
	Data        any    `json:"Data,omitempty"`
}

// wsLibraryChanged mirrors Jellyfin 10.10's LibraryChanged Data payload.
type wsLibraryChanged struct {
	ItemsAdded         []string `json:"ItemsAdded"`
	ItemsUpdated       []string `json:"ItemsUpdated"`
	ItemsRemoved       []string `json:"ItemsRemoved"`
	FoldersAddedTo     []string `json:"FoldersAddedTo"`
	FoldersRemovedFrom []string `json:"FoldersRemovedFrom"`
	CollectionFolders  []string `json:"CollectionFolders"`
}

// wsUserDataChanged mirrors Jellyfin 10.10's UserDataChanged Data payload.
type wsUserDataChanged struct {
	UserId       string            `json:"UserId"`
	UserDataList []UserItemDataDto `json:"UserDataList"`
}

// WSHub owns every live /socket connection. All broadcasts are non-blocking so a
// stalled mobile socket can never slow an HTTP API handler or another client.
type WSHub struct {
	// SessionsSnapshot, when set, renders the `Sessions` payload sent to a client
	// that subscribes with SessionsStart. NewHandler wires the real implementation.
	SessionsSnapshot func(userID string, isAdmin bool) any

	mu      sync.Mutex
	clients map[*wsClient]struct{}
	max     int
}

// NewWSHub creates an empty hub with the default connection cap.
func NewWSHub() *WSHub {
	return &WSHub{clients: make(map[*wsClient]struct{}), max: wsMaxClients}
}

// ClientCount reports live sockets; used by tests and future /admin telemetry.
func (h *WSHub) ClientCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients)
}

// full reports whether admitting another socket would exceed the cap.
func (h *WSHub) full(capacity int) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.clients) >= capacity
}

// admit registers c, or reports false when the cap is already reached.
func (h *WSHub) admit(c *wsClient) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) >= h.max {
		return false
	}
	h.clients[c] = struct{}{}
	return true
}

func (h *WSHub) remove(c *wsClient) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}

// snapshotClients copies the client set so broadcasts run without holding the lock.
func (h *WSHub) snapshotClients() []*wsClient {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]*wsClient, 0, len(h.clients))
	for c := range h.clients {
		out = append(out, c)
	}
	return out
}

// CloseAll closes every live socket, e.g. on shutdown.
func (h *WSHub) CloseAll() {
	for _, c := range h.snapshotClients() {
		c.closeWith(wsCloseNormal)
	}
}

// BroadcastUserDataChanged pushes played/favorite/progress state to the sockets
// that belong to userID only, so one user's watch history never leaks to another.
func (h *WSHub) BroadcastUserDataChanged(userID string, ud UserItemDataDto) {
	if h == nil || userID == "" {
		return
	}
	frame := wsEncodeMessage("UserDataChanged", wsUserDataChanged{
		UserId:       userID,
		UserDataList: []UserItemDataDto{ud},
	})
	if frame == nil {
		return
	}
	for _, c := range h.snapshotClients() {
		if c.userID == userID {
			c.enqueue(frame)
		}
	}
}

// BroadcastLibraryChanged tells every connected client that library contents moved.
func (h *WSHub) BroadcastLibraryChanged(addedIDs, updatedIDs, removedIDs []string) {
	if h == nil {
		return
	}
	frame := wsEncodeMessage("LibraryChanged", wsLibraryChanged{
		ItemsAdded:         nonNilIDs(addedIDs),
		ItemsUpdated:       nonNilIDs(updatedIDs),
		ItemsRemoved:       nonNilIDs(removedIDs),
		FoldersAddedTo:     []string{},
		FoldersRemovedFrom: []string{},
		CollectionFolders:  []string{},
	})
	if frame == nil {
		return
	}
	for _, c := range h.snapshotClients() {
		c.enqueue(frame)
	}
}

func nonNilIDs(ids []string) []string {
	if ids == nil {
		return []string{}
	}
	return ids
}

// --- Message & frame encoding ---

// wsEncodeMessage renders one Jellyfin text message into a complete server frame.
func wsEncodeMessage(messageType string, data any) []byte {
	payload, err := json.Marshal(wsEnvelope{
		MessageType: messageType,
		MessageId:   newWSMessageID(),
		Data:        data,
	})
	if err != nil {
		return nil
	}
	return wsEncodeFrame(wsOpText, payload)
}

// newWSMessageID returns the 32-hex MessageId Jellyfin clients expect.
func newWSMessageID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%032x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// wsEncodeFrame builds one unmasked (server to client) RFC 6455 frame.
func wsEncodeFrame(opcode byte, payload []byte) []byte {
	frame := make([]byte, 0, len(payload)+10)
	frame = append(frame, 0x80|opcode) // FIN set: this server never fragments output
	switch n := len(payload); {
	case n < 126:
		frame = append(frame, byte(n))
	case n <= 0xFFFF:
		frame = append(frame, 126, byte(n>>8), byte(n))
	default:
		var ext [8]byte
		binary.BigEndian.PutUint64(ext[:], uint64(n))
		frame = append(frame, 127)
		frame = append(frame, ext[:]...)
	}
	return append(frame, payload...)
}

// wsEncodeClose builds a close frame carrying code and an optional reason.
func wsEncodeClose(code uint16, reason string) []byte {
	payload := make([]byte, 2, 2+len(reason))
	binary.BigEndian.PutUint16(payload, code)
	payload = append(payload, reason...)
	return wsEncodeFrame(wsOpClose, payload)
}

// wsAcceptKey computes Sec-WebSocket-Accept: base64(sha1(key + GUID)).
func wsAcceptKey(key string) string {
	sum := sha1.Sum([]byte(key + wsAcceptGUID))
	return base64.StdEncoding.EncodeToString(sum[:])
}

// wsHeaderContains reports whether a comma-separated header lists token.
func wsHeaderContains(h http.Header, name, token string) bool {
	for _, v := range h.Values(name) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// --- Per-connection state ---

// wsClient is one hijacked /socket connection: a reader goroutine, a single
// writer goroutine, and a bounded outbound queue between them.
type wsClient struct {
	hub     *WSHub
	conn    net.Conn
	br      *bufio.Reader
	userID  string
	isAdmin bool

	send     chan []byte
	closeReq chan uint16
	done     chan struct{}
	once     sync.Once

	subscribed atomic.Bool
}

func newWSClient(hub *WSHub, conn net.Conn, br *bufio.Reader, u userIdentity) *wsClient {
	return &wsClient{
		hub:      hub,
		conn:     conn,
		br:       br,
		userID:   u.id,
		isAdmin:  u.isAdmin,
		send:     make(chan []byte, wsSendQueue),
		closeReq: make(chan uint16, 1),
		done:     make(chan struct{}),
	}
}

// userIdentity is the minimum a socket needs to know about its owner.
type userIdentity struct {
	id      string
	isAdmin bool
}

// shutdown releases the socket once so both goroutines can observe it.
func (c *wsClient) shutdown() {
	c.once.Do(func() {
		close(c.done)
		_ = c.conn.Close()
	})
}

// closeWith asks the writer to flush a close frame and then shut the socket down.
func (c *wsClient) closeWith(code uint16) {
	select {
	case c.closeReq <- code:
	case <-c.done:
	default:
		c.shutdown()
	}
}

// enqueue queues a pre-encoded frame without blocking; a full queue drops the
// frame rather than slowing any other client or the calling HTTP handler.
func (c *wsClient) enqueue(frame []byte) {
	if len(frame) == 0 {
		return
	}
	select {
	case c.send <- frame:
	case <-c.done:
	default:
	}
}

// writeRaw writes one frame under the write deadline.
func (c *wsClient) writeRaw(frame []byte) error {
	if err := c.conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout)); err != nil {
		return err
	}
	_, err := c.conn.Write(frame)
	return err
}

// run is the connection lifecycle: one writer goroutine, the reader on this one.
func (c *wsClient) run() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.writeLoop()
	}()
	c.readLoop()
	wg.Wait()
	c.hub.remove(c)
}

// writeLoop is the only goroutine that writes to the socket, which keeps frames
// from interleaving and lets every other path just enqueue bytes.
func (c *wsClient) writeLoop() {
	ticker := time.NewTicker(wsPingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case code := <-c.closeReq:
			_ = c.writeRaw(wsEncodeClose(code, ""))
			c.shutdown()
			return
		case frame := <-c.send:
			if err := c.writeRaw(frame); err != nil {
				c.shutdown()
				return
			}
		case <-ticker.C:
			if err := c.writeRaw(wsEncodeFrame(wsOpPing, nil)); err != nil {
				c.shutdown()
				return
			}
		}
	}
}

// readLoop consumes frames until the socket dies or the client closes it.
func (c *wsClient) readLoop() {
	var message []byte
	for {
		if err := c.conn.SetReadDeadline(time.Now().Add(wsReadTimeout)); err != nil {
			c.shutdown()
			return
		}
		fin, opcode, payload, err := c.readFrame()
		if err != nil {
			var fe *wsFrameError
			if errors.As(err, &fe) {
				c.closeWith(fe.code)
				<-c.done // let the writer flush the close frame first
				return
			}
			c.shutdown()
			return
		}
		switch opcode {
		case wsOpPing:
			c.enqueue(wsEncodeFrame(wsOpPong, payload))
		case wsOpPong:
			// Liveness is already proven by the read that succeeded.
		case wsOpClose:
			c.closeWith(wsCloseNormal)
			<-c.done
			return
		case wsOpText, wsOpBinary:
			if message != nil {
				c.closeWith(wsCloseProtocolError)
				<-c.done
				return
			}
			if len(payload) > wsMaxMessageBytes {
				c.closeWith(wsCloseMessageTooBig)
				<-c.done
				return
			}
			message = payload
			if fin {
				c.dispatch(message, opcode)
				message = nil
			}
		case wsOpContinuation:
			if message == nil {
				c.closeWith(wsCloseProtocolError)
				<-c.done
				return
			}
			if len(message)+len(payload) > wsMaxMessageBytes {
				c.closeWith(wsCloseMessageTooBig)
				<-c.done
				return
			}
			message = append(message, payload...)
			if fin {
				c.dispatch(message, wsOpText)
				message = nil
			}
		default:
			c.closeWith(wsCloseUnsupported)
			<-c.done
			return
		}
	}
}

// readFrame reads exactly one RFC 6455 frame, unmasking client payloads and
// rejecting anything that would exceed the 64 KiB cap before allocating it.
func (c *wsClient) readFrame() (fin bool, opcode byte, payload []byte, err error) {
	var head [2]byte
	if _, err = io.ReadFull(c.br, head[:]); err != nil {
		return false, 0, nil, err
	}
	fin = head[0]&0x80 != 0
	if head[0]&0x70 != 0 {
		return false, 0, nil, wsProtocolError(wsCloseProtocolError, "reserved bits set")
	}
	opcode = head[0] & 0x0F
	masked := head[1]&0x80 != 0
	length := int64(head[1] & 0x7F)
	switch length {
	case 126:
		var ext [2]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		length = int64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err = io.ReadFull(c.br, ext[:]); err != nil {
			return false, 0, nil, err
		}
		// Reject before allocating: a hostile 64-bit length must not reserve memory.
		u := binary.BigEndian.Uint64(ext[:])
		if u > wsMaxMessageBytes {
			return false, 0, nil, wsProtocolError(wsCloseMessageTooBig, "frame exceeds 64 KiB")
		}
		length = int64(u)
	}
	if length > wsMaxMessageBytes {
		return false, 0, nil, wsProtocolError(wsCloseMessageTooBig, "frame exceeds 64 KiB")
	}
	if !masked {
		return false, 0, nil, wsProtocolError(wsCloseProtocolError, "client frames must be masked")
	}
	if opcode >= wsOpClose && (!fin || length > 125) {
		return false, 0, nil, wsProtocolError(wsCloseProtocolError, "invalid control frame")
	}
	var mask [4]byte
	if _, err = io.ReadFull(c.br, mask[:]); err != nil {
		return false, 0, nil, err
	}
	payload = make([]byte, length)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return false, 0, nil, err
	}
	for i := range payload {
		payload[i] ^= mask[i&3]
	}
	return fin, opcode, payload, nil
}

// dispatch handles one complete client message and answers it if needed.
func (c *wsClient) dispatch(payload []byte, opcode byte) {
	if opcode != wsOpText {
		return // Jellyfin's protocol is JSON text only
	}
	var msg struct {
		MessageType string          `json:"MessageType"`
		Data        json.RawMessage `json:"Data"`
	}
	if err := json.Unmarshal(payload, &msg); err != nil {
		return // malformed frames are ignored, matching Jellyfin's leniency
	}
	switch msg.MessageType {
	case "KeepAlive":
		c.enqueue(wsEncodeMessage("KeepAlive", nil))
	case "SessionsStart":
		// Only the first subscribe pushes a snapshot: a client that re-sends
		// SessionsStart must not trigger repeated full session listings.
		if !c.subscribed.Swap(true) && c.hub != nil && c.hub.SessionsSnapshot != nil {
			c.enqueue(wsEncodeMessage("Sessions", c.hub.SessionsSnapshot(c.userID, c.isAdmin)))
		}
	case "SessionsStop":
		c.subscribed.Store(false)
	case "ActivityLogEntryStart", "ActivityLogEntryStop",
		"ScheduledTasksInfoStart", "ScheduledTasksInfoStop":
		// Accepted so admin clients do not fall back to polling loops.
	default:
		// Unknown message types are accepted silently, like Jellyfin.
	}
}

// --- HTTP entry point ---

// handleWebSocket upgrades GET /socket to RFC 6455 and hands the connection to
// the hub. Authentication already happened in serve(), so an unauthenticated
// caller never reaches this function.
func (h *Handler) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	// CSWSH (Cross-Site WebSocket Hijacking) protection: when an Origin header
	// is present and a CORS allowlist is configured, only allow the upgrade if
	// the origin is in the allowlist or matches the request's own origin.
	// Native mobile/TV clients (no Origin header) and wildcard CORS are unaffected.
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" && h != nil && !h.corsAllowAll {
		originLower := strings.ToLower(origin)
		_, inAllowlist := h.corsOrigins[originLower]
		// Also allow the request's own origin (scheme://host), honoring
		// X-Forwarded-Host when the direct peer is a trusted proxy.
		scheme := "http"
		if IsHTTPSRequest(r, h.trustedProxies) {
			scheme = "https"
		}
		host := r.Host
		if IPInNets(peerIP(r), h.trustedProxies) {
			if xfh := strings.TrimSpace(r.Header.Get("X-Forwarded-Host")); xfh != "" {
				if first := strings.TrimSpace(strings.Split(xfh, ",")[0]); first != "" {
					host = first
				}
			}
		}
		ownOrigin := scheme + "://" + host
		if !inAllowlist && originLower != strings.ToLower(ownOrigin) {
			writeWireStatus(w, http.StatusForbidden)
			return
		}
	}
	if r.Method != http.MethodGet ||
		!wsHeaderContains(r.Header, "Connection", "upgrade") ||
		!wsHeaderContains(r.Header, "Upgrade", "websocket") ||
		strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key")) == "" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	if v := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Version")); v != "" && v != "13" {
		writeWireException(w, wireExceptionArgument)
		return
	}
	u := currentUser(r)
	if u == nil {
		writeAuthChallenge(w)
		return
	}
	hub := h.ws
	if hub == nil {
		writeWireStatus(w, http.StatusServiceUnavailable)
		return
	}
	if hub.full(wsMaxClients) {
		writeWireStatus(w, http.StatusServiceUnavailable)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		writeWireException(w, wireExceptionInternal)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	accept := wsAcceptKey(strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key")))
	_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	if _, err := rw.WriteString("HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"); err != nil {
		_ = conn.Close()
		return
	}
	if err := rw.Flush(); err != nil {
		_ = conn.Close()
		return
	}

	c := newWSClient(hub, conn, rw.Reader, userIdentity{id: u.ID, isAdmin: u.IsAdmin})
	if !hub.admit(c) {
		_ = conn.Close()
		return
	}
	// Jellyfin greets every socket with its keepalive contract before any events.
	c.enqueue(wsEncodeMessage("ForceKeepAlive", wsForceKeepAliveSeconds))
	c.enqueue(wsEncodeMessage("KeepAlive", nil))
	go c.run()
}

// WSHub exposes the live socket hub for /admin telemetry and tests.
func (h *Handler) WSHub() *WSHub { return h.ws }

// Close terminates every live /socket connection, cancels detached background
// work and waits for it; safe to call more than once.
func (h *Handler) Close() {
	if h.ws != nil {
		h.ws.CloseAll()
	}
	h.bgMu.Lock()
	h.bgClosed = true
	h.bgMu.Unlock()
	if h.bgCancel != nil {
		h.bgCancel()
	}
	h.bgWG.Wait()
}

// wsSessionsSnapshot renders the SessionInfoDto list that a client receives when
// it subscribes with SessionsStart, mirroring Jellyfin's initial push.
func (h *Handler) wsSessionsSnapshot(userID string, isAdmin bool) any {
	if h.store == nil || userID == "" {
		return []SessionInfoDto{}
	}
	u, err := h.store.GetUserByID(userID)
	if err != nil || u == nil {
		return []SessionInfoDto{}
	}
	sessions, err := h.store.ListDevices(userID, isAdmin)
	if err != nil {
		return []SessionInfoDto{}
	}
	out := make([]SessionInfoDto, 0, len(sessions))
	// Each row belongs to the session's own user, not to the caller: an admin
	// subscribing to SessionsStart must see "who is watching what", and the
	// parental/ACL scoping of the row has to follow that owner.
	owners := make(map[string]*store.User, len(sessions)+1)
	owners[u.ID] = u
	for i := range sessions {
		s := &sessions[i]
		owner, ok := owners[s.UserID]
		if !ok {
			// Cache per user so N sessions do not cost N lookups.
			loaded, err := h.store.GetUserByID(s.UserID)
			if err != nil || loaded == nil {
				loaded = u
			}
			owner = loaded
			owners[s.UserID] = owner
		}
		dto := h.sessionDtoWithState(s, owner)
		if as, ok := h.active.Get(s.Token); ok {
			h.attachNowPlaying(&dto, as)
		}
		out = append(out, dto)
	}
	return out
}
