package jellyfin

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// P2-5 diagnostics are deliberately slice-local. The integrator calls
// routeP2Diagnostics from the authenticated portion of the main router.
const (
	p25MaxServerLogEntries  = 64
	p25MaxLogReadBytes      = 2 * 1024 * 1024
	p25MaxClientLogBytes    = 512 * 1024
	p25MaxClientLogFiles    = 16
	p25ActivityCapacity     = 256
	p25DefaultActivityLimit = 100
	p25DefaultBitrateSize   = 102400
	p25MaxBitrateSize       = 100000000
	p25BitrateBufferSize    = 32 * 1024
	p25EmptyUserID          = "00000000000000000000000000000000"
)

// LogFile matches Jellyfin.Model.System.LogFile.
type LogFile struct {
	DateCreated  string `json:"DateCreated"`
	DateModified string `json:"DateModified"`
	Size         int64  `json:"Size"`
	Name         string `json:"Name"`
}

// ActivityLogEntry matches Jellyfin's activity log DTO. Nullable fields are
// omitted, as they are by Jellyfin's JsonIgnoreCondition.WhenWritingNull.
type ActivityLogEntry struct {
	Date                string  `json:"Date"`
	Id                  int64   `json:"Id"`
	ItemId              *string `json:"ItemId,omitempty"`
	Name                string  `json:"Name"`
	Overview            *string `json:"Overview,omitempty"`
	Severity            string  `json:"Severity"`
	ShortOverview       *string `json:"ShortOverview,omitempty"`
	Type                string  `json:"Type"`
	UserId              string  `json:"UserId"`
	UserPrimaryImageTag *string `json:"UserPrimaryImageTag,omitempty"`
}

// ActivityLogEntryQueryResult matches the paged activity log response.
type ActivityLogEntryQueryResult struct {
	Items            []ActivityLogEntry `json:"Items"`
	TotalRecordCount int                `json:"TotalRecordCount"`
	StartIndex       int                `json:"StartIndex"`
}

// ClientLogDocumentResponseDto matches the client-log upload response.
type ClientLogDocumentResponseDto struct {
	FileName string `json:"FileName"`
}

var errP25UnsafeLogPath = errors.New("unsafe log path")

// p25LogFileInfo retains timestamps for the official newest-first ordering
// without parsing the formatted wire values again.
type p25LogFileInfo struct {
	file     LogFile
	created  time.Time
	modified time.Time
}

func (h *Handler) p25LogsDir() string {
	if h == nil || h.cfg == nil || h.cfg.DataDir == "" {
		return ""
	}
	return filepath.Join(h.cfg.DataDir, "logs")
}

func p25CheckLogsDir(dir string) error {
	if dir == "" {
		return os.ErrNotExist
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errP25UnsafeLogPath
	}
	return nil
}

func p25EnsureLogsDir(dir string) error {
	if dir == "" {
		return errP25UnsafeLogPath
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	return p25CheckLogsDir(dir)
}

func p25FormatLogTime(value time.Time) string {
	return value.UTC().Format("2006-01-02T15:04:05.0000000Z")
}

func p25RequireAdmin(w http.ResponseWriter, r *http.Request) bool {
	u := currentUser(r)
	if u == nil || !u.IsAdmin {
		writeAuthorizationDenied(w)
		return false
	}
	return true
}

func p25RequireAuthenticated(w http.ResponseWriter, r *http.Request) bool {
	if currentUser(r) == nil {
		writeAuthChallenge(w)
		return false
	}
	return true
}

// handleP2ServerLogs serves GET /System/Logs. Only direct regular .log and
// .txt children are considered; the result is capped after official sorting.
func (h *Handler) handleP2ServerLogs(w http.ResponseWriter, r *http.Request) {
	if !p25RequireAdmin(w, r) {
		return
	}
	dir := h.p25LogsDir()
	if dir == "" {
		writeJSON(w, http.StatusOK, []LogFile{})
		return
	}
	if err := p25CheckLogsDir(dir); err != nil {
		if os.IsNotExist(err) || errors.Is(err, errP25UnsafeLogPath) {
			writeJSON(w, http.StatusOK, []LogFile{})
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			writeJSON(w, http.StatusOK, []LogFile{})
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}

	files := make([]p25LogFileInfo, 0)
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".log" && ext != ".txt" {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		modified := info.ModTime().UTC()
		files = append(files, p25LogFileInfo{
			file: LogFile{
				DateCreated:  p25FormatLogTime(modified),
				DateModified: p25FormatLogTime(modified),
				Size:         info.Size(),
				Name:         entry.Name(),
			},
			created:  modified,
			modified: modified,
		})
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].modified.Equal(files[j].modified) {
			return files[i].modified.After(files[j].modified)
		}
		if !files[i].created.Equal(files[j].created) {
			return files[i].created.After(files[j].created)
		}
		return files[i].file.Name < files[j].file.Name
	})
	if len(files) > p25MaxServerLogEntries {
		files = files[:p25MaxServerLogEntries]
	}
	out := make([]LogFile, len(files))
	for i := range files {
		out[i] = files[i].file
	}
	writeJSON(w, http.StatusOK, out)
}

// p25ValidLogName accepts one direct child name only. In particular, checking
// for '..' anywhere is intentional: it is cheaper than trying to normalize
// ambiguous names and rejects every traversal spelling before touching disk.
func p25ValidLogName(name string) bool {
	if name == "" || strings.TrimSpace(name) == "" || name == "." {
		return false
	}
	if strings.ContainsRune(name, '/') || strings.ContainsRune(name, '\\') || strings.ContainsRune(name, '\x00') {
		return false
	}
	if strings.Contains(name, "..") || filepath.IsAbs(name) || filepath.Base(name) != name {
		return false
	}
	return true
}

func p25PathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return true
}

// p25OpenLogExact resolves symlinks before opening and verifies that the
// resolved target remains below the logs directory. This permits a safe
// internal symlink while rejecting one that escapes the directory.
func p25OpenLogExact(dir, name string) (*os.File, os.FileInfo, error) {
	if err := p25CheckLogsDir(dir); err != nil {
		return nil, nil, err
	}
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, nil, err
	}
	resolved, err := filepath.EvalSymlinks(filepath.Join(dir, name))
	if err != nil {
		return nil, nil, err
	}
	if !p25PathWithin(resolvedDir, resolved) {
		return nil, nil, errP25UnsafeLogPath
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, os.ErrNotExist
	}
	file, err := os.Open(resolved)
	if err != nil {
		return nil, nil, err
	}
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() {
		_ = file.Close()
		if err != nil {
			return nil, nil, err
		}
		return nil, nil, os.ErrNotExist
	}
	return file, openedInfo, nil
}

// p25OpenLog also provides Jellyfin's case-insensitive direct-child lookup.
func (h *Handler) p25OpenLog(name string) (*os.File, os.FileInfo, error) {
	dir := h.p25LogsDir()
	file, info, err := p25OpenLogExact(dir, name)
	if err == nil || !os.IsNotExist(err) {
		return file, info, err
	}
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		return nil, nil, err
	}
	for _, entry := range entries {
		if entry.Name() == name || !strings.EqualFold(entry.Name(), name) {
			continue
		}
		file, info, err = p25OpenLogExact(dir, entry.Name())
		if err == nil {
			return file, info, nil
		}
	}
	return nil, nil, os.ErrNotExist
}

// handleP2LogFile serves GET /System/Logs/Log with a hard 2 MiB read cap.
func (h *Handler) handleP2LogFile(w http.ResponseWriter, r *http.Request) {
	if !p25RequireAdmin(w, r) {
		return
	}
	name := queryAny(r.URL.Query(), "name", "Name")
	if strings.TrimSpace(name) == "" {
		writeWireValidationProblem(w, "name", "The name field is required.")
		return
	}
	if !p25ValidLogName(name) {
		writeWireException(w, wireExceptionArgument)
		return
	}
	file, info, err := h.p25OpenLog(name)
	if err != nil {
		writeJSON(w, http.StatusNotFound, "Log file not found.")
		return
	}
	defer func() { _ = file.Close() }()

	length := info.Size()
	if length < 0 {
		length = 0
	}
	if length > p25MaxLogReadBytes {
		length = p25MaxLogReadBytes
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.CopyN(w, file, length)
}

// p25ActivityRecord is compact: dates and IDs use integers, and all retained
// text is bounded so a caller cannot grow the ring with an unbounded string.
type p25ActivityRecord struct {
	owner    *Handler
	date     int64
	id       int64
	name     string
	typ      string
	overview string
	userID   string
	severity string
}

type p25ActivityRing struct {
	entries [p25ActivityCapacity]p25ActivityRecord
	oldest  int
	count   int
	nextID  int64
}

var p25ActivityState = struct {
	sync.Mutex
	ring *p25ActivityRing
}{}

// The per-field limits total 128 bytes per entry. Together with the fixed
// 256-slot ring this keeps retained activity data bounded without a goroutine
// or a background cleanup task.
func p25ActivityText(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.ValidString(value[:limit]) {
		limit--
	}
	return strings.Clone(value[:limit])
}

// RecordActivity adds one event to the bounded in-memory ring. The ring is
// lazy-initialized under a mutex and has no background goroutines.
func (h *Handler) RecordActivity(name, typ, overview, userID, severity string) {
	if severity == "" {
		severity = "Information"
	}
	name = p25ActivityText(name, 32)
	typ = p25ActivityText(typ, 24)
	overview = p25ActivityText(overview, 24)
	userID = p25ActivityText(userID, 32)
	severity = p25ActivityText(severity, 16)
	now := time.Now()
	if h != nil {
		now = h.nowTime()
	}

	p25ActivityState.Lock()
	defer p25ActivityState.Unlock()
	if p25ActivityState.ring == nil {
		p25ActivityState.ring = &p25ActivityRing{}
	}
	ring := p25ActivityState.ring
	ring.nextID++
	index := 0
	if ring.count < p25ActivityCapacity {
		index = (ring.oldest + ring.count) % p25ActivityCapacity
		ring.count++
	} else {
		index = ring.oldest
		ring.oldest = (ring.oldest + 1) % p25ActivityCapacity
	}
	ring.entries[index] = p25ActivityRecord{
		owner:    h,
		date:     now.UTC().UnixNano(),
		id:       ring.nextID,
		name:     name,
		typ:      typ,
		overview: overview,
		userID:   userID,
		severity: severity,
	}
}

func p25ActivityHasUser(userID string) bool {
	value := strings.TrimSpace(userID)
	if value == "" {
		return false
	}
	normalized := strings.ToLower(strings.ReplaceAll(value, "-", ""))
	return normalized != p25EmptyUserID
}

func p25ActivityDTO(record p25ActivityRecord) ActivityLogEntry {
	userID := record.userID
	if userID == "" {
		userID = p25EmptyUserID
	}
	entry := ActivityLogEntry{
		Date:     p25FormatLogTime(time.Unix(0, record.date)),
		Id:       record.id,
		Name:     record.name,
		Severity: record.severity,
		Type:     record.typ,
		UserId:   userID,
	}
	if record.overview != "" {
		overview := record.overview
		entry.Overview = &overview
	}
	return entry
}

func p25NonNegativeQuery(q map[string][]string, key string, defaultValue int) (int, bool) {
	raw := queryAny(q, key)
	if raw == "" {
		return defaultValue, true
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

func p25MinDateQuery(q map[string][]string) (*time.Time, bool) {
	raw := queryAny(q, "minDate", "MinDate")
	if raw == "" {
		return nil, true
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02"} {
		if value, err := time.Parse(layout, raw); err == nil {
			return &value, true
		}
	}
	return nil, false
}

func p25HasUserQuery(q map[string][]string) (*bool, bool) {
	raw := queryAny(q, "hasUserId", "HasUserId")
	if raw == "" {
		return nil, true
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return nil, false
	}
	return &value, true
}

func (h *Handler) p25ActivityResult(startIndex, limit int, minDate *time.Time, hasUserID *bool) ActivityLogEntryQueryResult {
	p25ActivityState.Lock()
	defer p25ActivityState.Unlock()
	if p25ActivityState.ring == nil {
		p25ActivityState.ring = &p25ActivityRing{}
	}
	ring := p25ActivityState.ring
	result := ActivityLogEntryQueryResult{
		Items:      make([]ActivityLogEntry, 0),
		StartIndex: startIndex,
	}
	for i := ring.count - 1; i >= 0; i-- {
		record := ring.entries[(ring.oldest+i)%p25ActivityCapacity]
		if record.owner != h {
			continue
		}
		if minDate != nil && record.date < minDate.UnixNano() {
			continue
		}
		if hasUserID != nil && p25ActivityHasUser(record.userID) != *hasUserID {
			continue
		}
		result.TotalRecordCount++
		if result.TotalRecordCount <= startIndex || len(result.Items) >= limit {
			continue
		}
		result.Items = append(result.Items, p25ActivityDTO(record))
	}
	return result
}

// handleP2ActivityLog serves GET /System/ActivityLog/Entries.
func (h *Handler) handleP2ActivityLog(w http.ResponseWriter, r *http.Request) {
	if !p25RequireAdmin(w, r) {
		return
	}
	q := r.URL.Query()
	startIndex, ok := p25NonNegativeQuery(q, "startIndex", 0)
	if !ok {
		writeWireValidationProblem(w, "startIndex", "The startIndex field must be a non-negative integer.")
		return
	}
	limit, ok := p25NonNegativeQuery(q, "limit", p25DefaultActivityLimit)
	if !ok {
		writeWireValidationProblem(w, "limit", "The limit field must be a non-negative integer.")
		return
	}
	minDate, ok := p25MinDateQuery(q)
	if !ok {
		writeWireValidationProblem(w, "minDate", "The minDate field must be an ISO date.")
		return
	}
	hasUserID, ok := p25HasUserQuery(q)
	if !ok {
		writeWireValidationProblem(w, "hasUserId", "The hasUserId field must be a boolean.")
		return
	}
	writeJSON(w, http.StatusOK, h.p25ActivityResult(startIndex, limit, minDate, hasUserID))
}

var p25ClientLogMu sync.Mutex

func p25NewClientLogName() (string, error) {
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("client_%d_%s.log", time.Now().UTC().UnixNano(), hex.EncodeToString(random[:])), nil
}

func p25CreateClientLog(dir string) (*os.File, string, string, error) {
	for attempt := 0; attempt < 4; attempt++ {
		name, err := p25NewClientLogName()
		if err != nil {
			return nil, "", "", err
		}
		path := filepath.Join(dir, name)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			return nil, "", "", err
		}
		return file, name, path, nil
	}
	return nil, "", "", errors.New("could not allocate a unique client log name")
}

type p25ClientLogInfo struct {
	name    string
	modTime time.Time
}

// p25PruneClientLogs keeps only the newest 16 regular client log files. The
// caller holds p25ClientLogMu, so concurrent uploads cannot bypass the cap.
func p25PruneClientLogs(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	files := make([]p25ClientLogInfo, 0)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "client_") || !strings.HasSuffix(entry.Name(), ".log") || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, p25ClientLogInfo{name: entry.Name(), modTime: info.ModTime()})
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].modTime.Equal(files[j].modTime) {
			return files[i].modTime.Before(files[j].modTime)
		}
		return files[i].name < files[j].name
	})
	for len(files) > p25MaxClientLogFiles {
		oldest := files[0]
		if err := os.Remove(filepath.Join(dir, oldest.name)); err != nil && !os.IsNotExist(err) {
			return err
		}
		files = files[1:]
	}
	return nil
}

// handleP2ClientLog serves POST /ClientLog/Document. The body is streamed to
// disk through http.MaxBytesReader; an oversized body never leaves a file.
func (h *Handler) handleP2ClientLog(w http.ResponseWriter, r *http.Request) {
	if !p25RequireAuthenticated(w, r) {
		return
	}
	if r.ContentLength > p25MaxClientLogBytes {
		writeWireStatus(w, http.StatusRequestEntityTooLarge)
		return
	}
	dir := h.p25LogsDir()
	if err := p25EnsureLogsDir(dir); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}

	p25ClientLogMu.Lock()
	defer p25ClientLogMu.Unlock()
	if err := p25CheckLogsDir(dir); err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	source := r.Body
	if source == nil {
		source = http.NoBody
	}
	body := http.MaxBytesReader(w, source, p25MaxClientLogBytes)
	file, name, path, err := p25CreateClientLog(dir)
	if err != nil {
		writeWireException(w, wireExceptionInternal)
		return
	}
	_, copyErr := io.Copy(file, body)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.Remove(path)
		var maxErr *http.MaxBytesError
		if errors.As(copyErr, &maxErr) {
			writeWireStatus(w, http.StatusRequestEntityTooLarge)
		} else {
			writeWireException(w, wireExceptionInternal)
		}
		return
	}
	if closeErr != nil {
		_ = os.Remove(path)
		writeWireException(w, wireExceptionInternal)
		return
	}
	if err := p25PruneClientLogs(dir); err != nil {
		_ = os.Remove(path)
		writeWireException(w, wireExceptionInternal)
		return
	}
	if u := currentUser(r); u != nil {
		h.RecordActivity("ClientLog", "ClientLogDocument", "Client log uploaded", u.ID, "Information")
	}
	writeJSON(w, http.StatusOK, ClientLogDocumentResponseDto{FileName: name})
}

// p25BitrateBuffer is a zero-valued static buffer reused for every response.
// The body loop below performs no buffer allocation or random-number work.
var p25BitrateBuffer [p25BitrateBufferSize]byte

// handleP2BitrateTest serves GET /Playback/BitrateTest with exact, deterministic
// response sizing and Jellyfin's validated 1..100000000 byte range.
func (h *Handler) handleP2BitrateTest(w http.ResponseWriter, r *http.Request) {
	if !p25RequireAuthenticated(w, r) {
		return
	}
	size := p25DefaultBitrateSize
	if raw := queryAny(r.URL.Query(), "size", "Size"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 || value > p25MaxBitrateSize {
			// Official Jellyfin returns a JSON validation ProblemDetails for an
			// invalid size parameter, matching ASP.NET model validation.
			writeWireValidationProblem(w, "size", "The requested size must be greater than or equal to 1 and less than or equal to 100000000")
			return
		}
		size = value
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(size))
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	for remaining := size; remaining > 0; {
		chunk := remaining
		if chunk > len(p25BitrateBuffer) {
			chunk = len(p25BitrateBuffer)
		}
		written, err := w.Write(p25BitrateBuffer[:chunk])
		remaining -= written
		if err != nil || written != chunk {
			return
		}
	}
}

// routeP2Diagnostics is the integrator hook for the five P2-5 routes. It
// returns false for unrelated paths and methods so the main router can continue.
func (h *Handler) routeP2Diagnostics(w http.ResponseWriter, r *http.Request, segs, lowSegs []string, lowerTrim string) bool {
	lowerTrim = strings.ToLower(strings.TrimRight(lowerTrim, "/"))
	if lowerTrim == "" {
		lowerTrim = "/"
	}
	if r.Method == http.MethodGet {
		switch lowerTrim {
		case "/system/logs":
			h.handleP2ServerLogs(w, r)
			return true
		case "/system/logs/log":
			h.handleP2LogFile(w, r)
			return true
		case "/system/activitylog/entries":
			h.handleP2ActivityLog(w, r)
			return true
		case "/playback/bitratetest":
			h.handleP2BitrateTest(w, r)
			return true
		}
	}
	if r.Method == http.MethodPost && lowerTrim == "/clientlog/document" {
		h.handleP2ClientLog(w, r)
		return true
	}
	return false
}
