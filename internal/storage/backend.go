package storage

import (
	"context"
	"net/http"
	"time"
)

// Backend abstracts media storage (WebDAV or local filesystem) for scanning, probing, and direct-play streaming.
type Backend interface {
	ListDir(ctx context.Context, relDir string) ([]Entry, error)
	ReadRange(ctx context.Context, relPath string, start, end int64) ([]byte, int64, error)
	ReadSmallFile(ctx context.Context, relPath string, maxBytes int64) ([]byte, error)
	ProxyStream(w http.ResponseWriter, r *http.Request, relPath string, overrideContentType string) error
	PutFile(ctx context.Context, relPath string, data []byte, contentType string) error
	PutRootPath(ctx context.Context, rootRelPath string, data []byte, contentType string) error
	CanSignStream() bool
	SignStreamURL(relPath string, now time.Time) (string, error)
	SignStreamURLWithBase(baseURL, relPath string, now time.Time) (string, error)
}

var _ Backend = (*Client)(nil)
