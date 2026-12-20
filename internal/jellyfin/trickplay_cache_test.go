package jellyfin

// Item detail advertises the .trickplay tile sets beside a file, which costs one
// storage listing. On WebDAV that is a PROPFIND per detail click, the most
// expensive part of browsing, so the listing is memoized. These tests pin the
// memo: one listing per item per TTL, negative answers cached too, and an
// invalidation that forces a re-read.

import (
	"context"
	"sync"
	"testing"

	"github.com/andreisugu/tektifin/internal/config"
	"github.com/andreisugu/tektifin/internal/storage"
)

// countingBackend wraps a real backend and counts the directory listings a
// request path performs.
type countingBackend struct {
	storage.Backend

	mu    sync.Mutex
	calls map[string]int
}

func newCountingBackend(inner storage.Backend) *countingBackend {
	return &countingBackend{Backend: inner, calls: make(map[string]int)}
}

func (c *countingBackend) ListDir(ctx context.Context, relDir string) ([]storage.Entry, error) {
	c.mu.Lock()
	c.calls[relDir]++
	c.mu.Unlock()
	return c.Backend.ListDir(ctx, relDir)
}

func (c *countingBackend) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	var n int
	for _, v := range c.calls {
		n += v
	}
	return n
}

func TestTrickplayListingIsCachedAcrossDetailRequests(t *testing.T) {
	t.Parallel()
	f := newAuditFixture(t)
	counter := newCountingBackend(f.h.dav)
	f.h.dav = counter

	// Big Film ships two tile-set folders, so the first detail load must find them.
	for i := 0; i < 4; i++ {
		var dto BaseItemDto
		f.getJSON(t, "/Users/"+f.admin.ID+"/Items/"+f.bigMovie.ID, f.tok, &dto)
		if len(dto.Trickplay) == 0 {
			t.Fatalf("detail request %d advertised no trickplay sets: %+v", i, dto.Trickplay)
		}
	}
	if got := counter.total(); got != 1 {
		t.Fatalf("4 detail requests performed %d storage listings, want 1 (cached after the first)", got)
	}

	// A negative answer is cached as well, so a library without tile sets never
	// pays a listing per click.
	before := counter.total()
	for i := 0; i < 4; i++ {
		var dto BaseItemDto
		f.getJSON(t, "/Users/"+f.admin.ID+"/Items/"+f.familyMovie.ID, f.tok, &dto)
		if len(dto.Trickplay) != 0 {
			t.Fatalf("Family Film advertised trickplay sets: %+v", dto.Trickplay)
		}
	}
	if got := counter.total() - before; got != 1 {
		t.Fatalf("4 detail requests for an item without trickplay performed %d listings, want 1", got)
	}

	// Invalidating the entry (what a metadata refresh does) forces one re-read.
	f.h.trickplayCacheInvalidate(f.bigMovie.ID)
	var dto BaseItemDto
	f.getJSON(t, "/Users/"+f.admin.ID+"/Items/"+f.bigMovie.ID, f.tok, &dto)
	if got := counter.total(); got != 3 {
		t.Fatalf("after an invalidation the cache performed %d listings total, want 3", got)
	}
}

func TestTrickplayCacheStaysBounded(t *testing.T) {
	t.Parallel()
	h := NewHandler(config.DefaultConfig(), nil, nil, nil, nil, "cache-test")
	for i := 0; i < trickplayCacheMax*3; i++ {
		h.trickplayCacheSet(randomItemID(i), nil)
	}
	h.trickMu.Lock()
	size := len(h.trickCache)
	h.trickMu.Unlock()
	if size > trickplayCacheMax {
		t.Fatalf("cache holds %d entries, want <= %d", size, trickplayCacheMax)
	}
	if size == 0 {
		t.Fatal("cache evicted everything, want the newest entries")
	}
}

// randomItemID builds a distinct 32-hex id without pulling a UUID package in.
func randomItemID(n int) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 32)
	for i := 0; i < 32; i++ {
		out[i] = '0'
	}
	for i := 31; i >= 0 && n > 0; i-- {
		out[i] = digits[n%16]
		n /= 16
	}
	return string(out)
}
