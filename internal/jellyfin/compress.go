package jellyfin

import (
	"compress/gzip"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// gzipMinBytes is the smallest buffered body worth compressing: below it the
// 18-byte gzip header/trailer pair costs more than the bytes it saves.
const gzipMinBytes = 512

// gzipWriterPool recycles gzip writers so a response never allocates one.
var gzipWriterPool = sync.Pool{
	New: func() any {
		gz, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return gz
	},
}

// gzipSkippedPathFragments never carry compressible bodies: video range
// proxies, artwork, pre-generated trickplay tiles (already JPEG), audio theme
// streams (already compressed), subtitle sidecars, downloads and the WebSocket
// endpoint.
var gzipSkippedPathFragments = []string{"/videos/", "/images", "/download", "/file", "/socket", "/trickplay/", "/audio/"}

// compressibleRequest reports whether a request may receive a gzip body at all.
// HEAD and upgrade requests are never wrapped, and media/image/download paths are
// streamed or redirected verbatim.
func compressibleRequest(r *http.Request) bool {
	if r.Method == http.MethodHead || r.Header.Get("Upgrade") != "" {
		return false
	}
	if !acceptsGzip(r) {
		return false
	}
	lower := strings.ToLower(r.URL.Path)
	for _, skip := range gzipSkippedPathFragments {
		if strings.Contains(lower, skip) {
			return false
		}
	}
	return true
}

// acceptsGzip parses Accept-Encoding honoring explicit q=0 refusals.
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		fields := strings.Split(strings.TrimSpace(part), ";")
		token := strings.TrimSpace(fields[0])
		if !strings.EqualFold(token, "gzip") && token != "*" {
			continue
		}
		quality := 1.0
		for _, param := range fields[1:] {
			kv := strings.SplitN(strings.TrimSpace(param), "=", 2)
			if len(kv) != 2 || !strings.EqualFold(strings.TrimSpace(kv[0]), "q") {
				continue
			}
			if v, err := strconv.ParseFloat(strings.TrimSpace(kv[1]), 64); err == nil {
				quality = v
			}
		}
		if quality > 0 {
			return true
		}
	}
	return false
}

func compressibleStatus(code int) bool {
	return code >= 200 && code != http.StatusNoContent && code != http.StatusNotModified
}

func compressibleContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	return ct == "application/json" || strings.HasPrefix(ct, "text/")
}

// gzipResponseWriter withholds the response header until it knows both the
// status/Content-Type and whether the payload reaches gzipMinBytes.
type gzipResponseWriter struct {
	http.ResponseWriter
	status     int
	headerSent bool
	pending    bool
	buffered   []byte
	gz         *gzip.Writer
}

func newGzipResponseWriter(w http.ResponseWriter) *gzipResponseWriter {
	return &gzipResponseWriter{ResponseWriter: w, status: http.StatusOK}
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.headerSent || g.pending {
		return
	}
	g.status = code
	if !compressibleStatus(code) || !compressibleContentType(g.Header().Get("Content-Type")) {
		g.headerSent = true
		g.ResponseWriter.WriteHeader(code)
		return
	}
	g.Header().Set("Vary", "Accept-Encoding")
	g.pending = true
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.headerSent && !g.pending {
		g.WriteHeader(http.StatusOK)
	}
	if g.headerSent {
		return g.ResponseWriter.Write(p)
	}
	g.buffered = append(g.buffered, p...)
	if len(g.buffered) >= gzipMinBytes {
		if err := g.startGzip(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// startGzip switches the withheld response to a compressed body.
func (g *gzipResponseWriter) startGzip() error {
	gz, _ := gzipWriterPool.Get().(*gzip.Writer)
	if gz == nil {
		var err error
		if gz, err = gzip.NewWriterLevel(g.ResponseWriter, gzip.BestSpeed); err != nil {
			return err
		}
	} else {
		gz.Reset(g.ResponseWriter)
	}
	// Content-Length no longer describes the encoded body.
	g.Header().Del("Content-Length")
	g.Header().Set("Content-Encoding", "gzip")
	g.ResponseWriter.WriteHeader(g.status)
	g.headerSent = true
	g.pending = false
	g.gz = gz
	if len(g.buffered) > 0 {
		if _, err := gz.Write(g.buffered); err != nil {
			return err
		}
		g.buffered = nil
	}
	return nil
}

// Close finishes a compressed body, or flushes a short one uncompressed so tiny
// JSON answers skip the gzip framing entirely.
func (g *gzipResponseWriter) Close() error {
	if g.gz != nil {
		err := g.gz.Close()
		g.gz.Reset(io.Discard)
		gzipWriterPool.Put(g.gz)
		g.gz = nil
		return err
	}
	if !g.pending || g.headerSent {
		return nil
	}
	g.pending = false
	g.headerSent = true
	g.ResponseWriter.WriteHeader(g.status)
	if len(g.buffered) == 0 {
		return nil
	}
	_, err := g.ResponseWriter.Write(g.buffered)
	g.buffered = nil
	return err
}
