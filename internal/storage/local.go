package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// LocalFS serves a media library straight off the local filesystem with the same
// sandboxing and Range semantics as the WebDAV Client (no WebDAV edge needed).
type LocalFS struct {
	root string // absolute, symlink-resolved media root
}

var _ Backend = (*LocalFS)(nil)

// NewLocalFS constructs a local backend rooted at rootDir, which must already exist.
func NewLocalFS(rootDir string) (*LocalFS, error) {
	rootDir = strings.TrimSpace(rootDir)
	if rootDir == "" {
		return nil, fmt.Errorf("local media root is empty")
	}
	abs, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, fmt.Errorf("resolve local media root: %w", err)
	}
	if resolved, resErr := filepath.EvalSymlinks(abs); resErr == nil {
		abs = resolved
	}
	st, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("stat local media root %q: %w", abs, err)
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("local media root %q is not a directory", abs)
	}
	return &LocalFS{root: abs}, nil
}

// Root returns the absolute, symlink-resolved media root this backend is confined to.
func (l *LocalFS) Root() string {
	return l.root
}

// resolvePath maps a relative library path onto the filesystem, rejecting anything that
// escapes the media root either lexically ("../") or through a symlink.
func (l *LocalFS) resolvePath(rel string, allowMissingLeaf bool) (string, error) {
	clean, err := sanitizeRelPath(rel)
	if err != nil {
		return "", err
	}
	target := filepath.Join(l.root, filepath.FromSlash(clean))
	if !insideRoot(l.root, target) {
		return "", fmt.Errorf("unsafe relative path %q", rel)
	}
	// Resolve symlinks on the nearest existing ancestor (or the leaf itself) so a link
	// planted inside the tree can never be used to read or write outside it.
	probe := target
	for {
		_, statErr := os.Lstat(probe)
		if statErr == nil {
			break
		}
		if !errors.Is(statErr, fs.ErrNotExist) {
			return "", statErr
		}
		if !allowMissingLeaf {
			return "", statErr
		}
		parent := filepath.Dir(probe)
		if parent == probe || len(parent) < len(l.root) {
			return "", fmt.Errorf("unsafe relative path %q", rel)
		}
		probe = parent
	}
	resolved, err := filepath.EvalSymlinks(probe)
	if err != nil {
		return "", err
	}
	if !insideRoot(l.root, resolved) {
		return "", fmt.Errorf("unsafe relative path %q", rel)
	}
	return target, nil
}

func insideRoot(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// ListDir lists immediate children of relDir, skipping hidden dotfiles (matching WebDAV).
// A missing directory returns (nil, nil), mirroring the WebDAV 404 behaviour.
func (l *LocalFS) ListDir(ctx context.Context, relDir string) ([]Entry, error) {
	relDir = strings.Trim(strings.TrimSpace(relDir), "/")
	dir := l.root
	if relDir != "" {
		p, err := l.resolvePath(relDir, true)
		if err != nil {
			return nil, err
		}
		st, statErr := os.Stat(p)
		if statErr != nil {
			if errors.Is(statErr, fs.ErrNotExist) {
				return nil, nil
			}
			return nil, statErr
		}
		if !st.IsDir() {
			return nil, nil
		}
		dir = p
	}

	ents, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	out := make([]Entry, 0, len(ents))
	for _, de := range ents {
		name := de.Name()
		if strings.HasPrefix(name, ".") {
			continue // Ignore hidden dotfiles
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		isDir := info.IsDir()
		var size int64
		if !isDir {
			size = info.Size()
		}
		out = append(out, Entry{
			Name:    name,
			RelPath: path.Join(relDir, name),
			IsDir:   isDir,
			Size:    size,
			ModTime: info.ModTime(),
		})
	}
	return out, nil
}

// ReadRange reads bytes [start, end] (inclusive) of relPath, or the trailing -start bytes
// when start is negative. Reads are capped at 2 MiB exactly like Client.ReadRange.
func (l *LocalFS) ReadRange(ctx context.Context, relPath string, start, end int64) ([]byte, int64, error) {
	p, err := l.resolvePath(relPath, false)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	total := st.Size()

	const maxRead = 16 * 1024 * 1024
	var offset, length int64
	switch {
	case start < 0:
		length = -start
		if length > total {
			length = total
		}
		offset = total - length
	case end >= start:
		offset = start
		if offset > total {
			offset = total
		}
		length = end - start + 1
		if offset+length > total {
			length = total - offset
		}
	default:
		return []byte{}, total, nil
	}
	if length > maxRead {
		length = maxRead
	}
	if length <= 0 {
		return []byte{}, total, nil
	}
	buf := make([]byte, length)
	n, readErr := f.ReadAt(buf, offset)
	if readErr != nil && !errors.Is(readErr, io.EOF) {
		return nil, 0, readErr
	}
	return buf[:n], total, nil
}

// ReadSmallFile reads relPath fully, capped at maxBytes (default 4 MiB) for .nfo/sidecar reads.
func (l *LocalFS) ReadSmallFile(ctx context.Context, relPath string, maxBytes int64) ([]byte, error) {
	if maxBytes <= 0 {
		maxBytes = 4 * 1024 * 1024
	}
	p, err := l.resolvePath(relPath, false)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

// ProxyStream serves relPath with http.ServeContent, which gives zero-copy sendfile bodies plus
// automatic Range, If-Range, If-Modified-Since and HEAD handling.
func (l *LocalFS) ProxyStream(w http.ResponseWriter, r *http.Request, relPath string, overrideContentType string) error {
	p, err := l.resolvePath(relPath, false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.Error(w, "not found", http.StatusNotFound)
		} else {
			http.Error(w, "invalid path", http.StatusBadRequest)
		}
		return err
	}
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			http.Error(w, "not found", http.StatusNotFound)
		} else {
			http.Error(w, "read error", http.StatusInternalServerError)
		}
		return err
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		http.Error(w, "read error", http.StatusInternalServerError)
		return err
	}
	if st.IsDir() {
		http.Error(w, "not found", http.StatusNotFound)
		return fmt.Errorf("proxy stream: %q is a directory", relPath)
	}
	if overrideContentType != "" {
		w.Header().Set("Content-Type", overrideContentType)
	} else if ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(p))); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	http.ServeContent(w, r, st.Name(), st.ModTime(), f)
	return nil
}

// PutFile writes data to relPath (relative to the media root) via a same-directory temp file + rename.
func (l *LocalFS) PutFile(ctx context.Context, relPath string, data []byte, contentType string) error {
	return l.writeFile(relPath, data)
}

// PutRootPath writes data relative to the media root; LocalFS never escapes its root, so this
// is intentionally identical to PutFile (the WebDAV server-root concept does not exist locally).
func (l *LocalFS) PutRootPath(ctx context.Context, rootRelPath string, data []byte, contentType string) error {
	return l.writeFile(rootRelPath, data)
}

func (l *LocalFS) writeFile(relPath string, data []byte) error {
	p, err := l.resolvePath(relPath, true)
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tekt-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0640); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// CanSignStream is always false: local files are streamed directly, no HMAC URL needed.
func (l *LocalFS) CanSignStream() bool {
	return false
}

// SignStreamURL always fails on local storage.
func (l *LocalFS) SignStreamURL(relPath string, now time.Time) (string, error) {
	return "", fmt.Errorf("stream signing not supported on local filesystem")
}

// SignStreamURLWithBase always fails on local storage.
func (l *LocalFS) SignStreamURLWithBase(baseURL, relPath string, now time.Time) (string, error) {
	return "", fmt.Errorf("stream signing not supported on local filesystem")
}
