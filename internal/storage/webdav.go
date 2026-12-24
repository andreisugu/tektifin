package storage

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Entry represents a single file or directory returned by WebDAV PROPFIND.
type Entry struct {
	Name    string
	RelPath string // Relative to WebDAV media root (no leading/trailing slash)
	IsDir   bool
	Size    int64
	ModTime time.Time
}

// Client handles WebDAV directory listing, HTTP Range reads, HMAC URL signing, and Range proxying.
type Client struct {
	baseURL       string // e.g. http://192.0.2.10:8080/Media
	basePath      string // e.g. /Media
	user          string
	pass          string
	streamBaseURL string // e.g. http://192.0.2.10:8080
	streamSecret  string // raw trimmed ASCII matching /etc/lighttpd/stream.secret
	streamTTL     time.Duration
	httpClient    *http.Client
	streamClient  *http.Client
	bufPool       sync.Pool
}

// NewClient constructs a WebDAV + signed-stream client.
func NewClient(webdavURL, user, pass, streamBaseURL, streamSecret string, streamTTL time.Duration) (*Client, error) {
	webdavURL = strings.TrimRight(strings.TrimSpace(webdavURL), "/")
	u, err := url.Parse(webdavURL)
	if err != nil {
		return nil, fmt.Errorf("parse webdav url: %w", err)
	}
	if streamTTL <= 0 {
		streamTTL = 6 * time.Hour
	}
	transport := &http.Transport{
		MaxIdleConns:        16,
		MaxIdleConnsPerHost: 8,
		IdleConnTimeout:     60 * time.Second,
		DisableCompression:  true,
	}
	return &Client{
		baseURL:       webdavURL,
		basePath:      strings.TrimRight(u.Path, "/"),
		user:          user,
		pass:          pass,
		streamBaseURL: strings.TrimRight(strings.TrimSpace(streamBaseURL), "/"),
		streamSecret:  strings.TrimSpace(streamSecret),
		streamTTL:     streamTTL,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   30 * time.Second,
		},
		// No overall timeout for long video Range streams; context cancellation stops streaming cleanly.
		streamClient: &http.Client{
			Transport: transport,
		},
		bufPool: sync.Pool{
			New: func() any {
				b := make([]byte, 32*1024)
				return &b
			},
		},
	}, nil
}

// CanSignStream returns true when the /stream/ zero-hairpin endpoint is configured.
func (c *Client) CanSignStream() bool {
	return c.streamBaseURL != "" && len(c.streamSecret) >= 16
}

// SignStreamURL builds a time-limited, read-only HMAC-SHA256 signed URL matching stream-auth.lua.
// Format: <streamBaseURL>/stream/<hmac-sha256-hex>/<exp-hex>/<percent-encoded-rel-path>
func (c *Client) SignStreamURL(relPath string, now time.Time) (string, error) {
	return c.SignStreamURLWithBase(c.streamBaseURL, relPath, now)
}

// SignStreamURLWithBase signs relPath against an explicit base URL (e.g. Tailscale or home LAN 192.168.1.1:8080).
func (c *Client) SignStreamURLWithBase(baseURL, relPath string, now time.Time) (string, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" || len(c.streamSecret) < 16 {
		return "", fmt.Errorf("stream signing not configured")
	}
	clean, err := sanitizeRelPath(relPath)
	if err != nil {
		return "", err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	expHex := fmt.Sprintf("%x", now.Unix()+int64(c.streamTTL.Seconds()))

	// lighttpd decodes uri.path before the magnet script runs, so HMAC covers decoded rel path!
	mac := hmac.New(sha256.New, []byte(c.streamSecret))
	mac.Write([]byte(expHex + ":" + clean))
	sig := hex.EncodeToString(mac.Sum(nil))

	return baseURL + "/stream/" + sig + "/" + expHex + "/" + encodeRelPath(clean), nil
}

// PutFile uploads a small file (e.g. on-demand .srt subtitle) onto the WebDAV share via HTTP PUT.
func (c *Client) PutFile(ctx context.Context, relPath string, data []byte, contentType string) error {
	clean, err := sanitizeRelPath(relPath)
	if err != nil {
		return err
	}
	targetURL := c.baseURL + "/" + encodeRelPath(clean)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, targetURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("PUT %s: status %d", clean, resp.StatusCode)
	}
	return nil
}

// PutRootPath uploads bytes to a path relative to the WebDAV server root (e.g. "MediaServerData/Backups/tektifin.db.gz").
func (c *Client) PutRootPath(ctx context.Context, rootRelPath string, data []byte, contentType string) error {
	clean, err := sanitizeRelPath(rootRelPath)
	if err != nil {
		return err
	}
	u, err := url.Parse(c.baseURL)
	if err != nil {
		return err
	}
	targetURL := fmt.Sprintf("%s://%s/%s", u.Scheme, u.Host, encodeRelPath(clean))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, targetURL, bytes.NewReader(data))
	if err != nil {
		return err
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("PUT /%s: status %d", clean, resp.StatusCode)
	}
	return nil
}

// ListDir lists immediate children of relDir via WebDAV PROPFIND Depth: 1.
func (c *Client) ListDir(ctx context.Context, relDir string) ([]Entry, error) {
	relDir = strings.Trim(strings.TrimSpace(relDir), "/")
	targetURL := c.baseURL + "/"
	if relDir != "" {
		if _, err := sanitizeRelPath(relDir); err != nil {
			return nil, err
		}
		targetURL = c.baseURL + "/" + encodeRelPath(relDir) + "/"
	}

	const propBody = `<?xml version="1.0" encoding="utf-8"?><D:propfind xmlns:D="DAV:"><D:prop><D:resourcetype/><D:getcontentlength/><D:getlastmodified/></D:prop></D:propfind>`
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", targetURL, strings.NewReader(propBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Depth", "1")
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusMultiStatus && resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("PROPFIND %s: status %d", relDir, resp.StatusCode)
	}

	return parseMultiStatus(resp.Body, c.basePath, relDir)
}

// ReadRange fetches a byte range [start, end] (inclusive) of relPath over HTTP Range.
// Returns the bytes read and total file size (0 if server did not send Content-Range total).
func (c *Client) ReadRange(ctx context.Context, relPath string, start, end int64) ([]byte, int64, error) {
	clean, err := sanitizeRelPath(relPath)
	if err != nil {
		return nil, 0, err
	}
	targetURL := c.baseURL + "/" + encodeRelPath(clean)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, 0, err
	}
	if start >= 0 && end >= start {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", start, end))
	} else if start < 0 {
		// Suffix range: e.g. start=-65536 -> bytes=-65536
		req.Header.Set("Range", fmt.Sprintf("bytes=%d", start))
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("range read %s: status %d", clean, resp.StatusCode)
	}

	// Cap maximum read at 16 MiB so feature-length MP4 moov atoms (3–12 MiB)
	// probe cleanly while still bounding transient RAM.
	const maxRead = 16 * 1024 * 1024
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRead))
	if err != nil {
		return nil, 0, err
	}

	var totalSize int64
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		// Example: bytes 0-31/1358044836
		if idx := strings.LastIndex(cr, "/"); idx != -1 {
			if n, err := strconv.ParseInt(strings.TrimSpace(cr[idx+1:]), 10, 64); err == nil {
				totalSize = n
			}
		}
	} else if resp.StatusCode == http.StatusOK && resp.ContentLength > 0 {
		totalSize = resp.ContentLength
	}
	return data, totalSize, nil
}

// ReadSmallFile fetches a small text file (e.g. .nfo or sidecar subtitle) capped at maxBytes.
func (c *Client) ReadSmallFile(ctx context.Context, relPath string, maxBytes int64) ([]byte, error) {
	clean, err := sanitizeRelPath(relPath)
	if err != nil {
		return nil, err
	}
	if maxBytes <= 0 {
		maxBytes = 4 * 1024 * 1024
	}
	targetURL := c.baseURL + "/" + encodeRelPath(clean)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("read %s: status %d", clean, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxBytes))
}

// ProxyStream streams relPath directly from WebDAV to w with zero RAM buffering and full HTTP Range support.
func (c *Client) ProxyStream(w http.ResponseWriter, r *http.Request, relPath string, overrideContentType string) error {
	clean, err := sanitizeRelPath(relPath)
	if err != nil {
		http.Error(w, "invalid path", http.StatusBadRequest)
		return err
	}
	method := http.MethodGet
	if r.Method == http.MethodHead {
		method = http.MethodHead
	}
	targetURL := c.baseURL + "/" + encodeRelPath(clean)
	req, err := http.NewRequestWithContext(r.Context(), method, targetURL, nil)
	if err != nil {
		http.Error(w, "upstream error", http.StatusInternalServerError)
		return err
	}
	for _, h := range []string{"Range", "If-Range", "If-Modified-Since", "If-None-Match"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	if c.user != "" {
		req.SetBasicAuth(c.user, c.pass)
	}

	resp, err := c.streamClient.Do(req)
	if err != nil {
		http.Error(w, "upstream unavailable", http.StatusBadGateway)
		return err
	}
	defer resp.Body.Close()

	for _, h := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Last-Modified"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if overrideContentType != "" {
		w.Header().Set("Content-Type", overrideContentType)
	} else if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	if w.Header().Get("Accept-Ranges") == "" {
		w.Header().Set("Accept-Ranges", "bytes")
	}

	w.WriteHeader(resp.StatusCode)
	if method == http.MethodHead {
		return nil
	}

	bufPtr := c.bufPool.Get().(*[]byte)
	defer c.bufPool.Put(bufPtr)
	_, err = io.CopyBuffer(w, resp.Body, *bufPtr)
	return err
}

func sanitizeRelPath(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	rel = strings.TrimLeft(rel, "/")
	if rel == "" {
		return "", fmt.Errorf("empty relative path")
	}
	if strings.Contains(rel, "\\") || strings.ContainsRune(rel, 0) {
		return "", fmt.Errorf("unsafe relative path %q", rel)
	}
	// Traversal is rejected per segment, not by substring: legitimate media names
	// such as "Once Upon a Time... in Hollywood (2019).mkv" contain "..".
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." {
			return "", fmt.Errorf("unsafe relative path %q", rel)
		}
	}
	return rel, nil
}

func encodeRelPath(rel string) string {
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		parts[i] = url.PathEscape(p)
	}
	return strings.Join(parts, "/")
}

// Minimal namespace-agnostic WebDAV multistatus parser.
type davMultiStatus struct {
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href     string        `xml:"href"`
	PropStat []davPropStat `xml:"propstat"`
}

type davPropStat struct {
	Prop   davProp `xml:"prop"`
	Status string  `xml:"status"`
}

type davProp struct {
	ResourceType  davResourceType `xml:"resourcetype"`
	ContentLength string          `xml:"getcontentlength"`
	LastModified  string          `xml:"getlastmodified"`
}

type davResourceType struct {
	Collection *struct{} `xml:"collection"`
}

func parseMultiStatus(r io.Reader, basePath, relDir string) ([]Entry, error) {
	var ms davMultiStatus
	if err := xml.NewDecoder(r).Decode(&ms); err != nil {
		return nil, fmt.Errorf("decode multistatus: %w", err)
	}
	basePath = strings.TrimRight(basePath, "/")
	relDir = strings.Trim(relDir, "/")

	var out []Entry
	for _, resp := range ms.Responses {
		href := strings.TrimSpace(resp.Href)
		if href == "" {
			continue
		}
		// Strip scheme/host if server returned full URL in href
		if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") {
			if u, err := url.Parse(href); err == nil {
				href = u.EscapedPath()
			}
		}
		decoded, err := url.PathUnescape(href)
		if err != nil {
			decoded = href
		}
		decoded = strings.TrimRight(decoded, "/")
		if basePath != "" && strings.HasPrefix(decoded, basePath) {
			decoded = strings.TrimPrefix(decoded, basePath)
		}
		rel := strings.Trim(decoded, "/")
		// Skip the directory itself
		if rel == relDir || rel == "" {
			continue
		}

		var isDir bool
		var size int64
		var modTime time.Time
		for _, ps := range resp.PropStat {
			if ps.Status != "" && !strings.Contains(ps.Status, "200") {
				continue
			}
			if ps.Prop.ResourceType.Collection != nil {
				isDir = true
			}
			if ps.Prop.ContentLength != "" {
				if n, err := strconv.ParseInt(strings.TrimSpace(ps.Prop.ContentLength), 10, 64); err == nil {
					size = n
				}
			}
			if ps.Prop.LastModified != "" {
				if t, err := parseDAVTime(strings.TrimSpace(ps.Prop.LastModified)); err == nil {
					modTime = t
				}
			}
		}
		// Fallback: trailing slash in original href also signals directory
		if strings.HasSuffix(resp.Href, "/") {
			isDir = true
		}
		name := path.Base(rel)
		if strings.HasPrefix(name, ".") {
			continue // Ignore hidden dotfiles
		}
		out = append(out, Entry{
			Name:    name,
			RelPath: rel,
			IsDir:   isDir,
			Size:    size,
			ModTime: modTime,
		})
	}
	return out, nil
}

func parseDAVTime(s string) (time.Time, error) {
	if t, err := http.ParseTime(s); err == nil {
		return t, nil
	}
	for _, layout := range []string{time.RFC3339, time.RFC1123Z, time.RFC1123} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unrecognized time %q", s)
}
