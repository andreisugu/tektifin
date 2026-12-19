package metadata

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/andreisugu/tektifin/internal/storage"
	"github.com/andreisugu/tektifin/internal/store"
)

type cancelScanBackend struct {
	*storage.LocalFS
	started chan struct{}
	once    sync.Once
}

func (b *cancelScanBackend) ListDir(ctx context.Context, relDir string) ([]storage.Entry, error) {
	b.once.Do(func() { close(b.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestScannerCancelAsync(t *testing.T) {
	st, _ := newParityStore(t, store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"})
	local, err := storage.NewLocalFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backend := &cancelScanBackend{LocalFS: local, started: make(chan struct{})}
	sc := NewScanner(st, backend, newParityFetcher(t, offlineHandler()))
	defer sc.Cancel()
	if !sc.TriggerAsync(false) {
		t.Fatal("TriggerAsync did not start")
	}
	select {
	case <-backend.started:
	case <-time.After(2 * time.Second):
		t.Fatal("scan did not reach the blocking backend")
	}
	if !sc.Cancel() {
		t.Fatal("Cancel reported no active scan")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		status := sc.Status()
		if !status.Running {
			if !strings.Contains(status.LastError, "context canceled") {
				t.Fatalf("LastError = %q, want context canceled", status.LastError)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("scan did not finish after cancellation")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if sc.Cancel() {
		t.Fatal("cancel handle remained registered after the scan finished")
	}
}

func TestScannerCancelImmediatelyAfterTrigger(t *testing.T) {
	st, _ := newParityStore(t, store.Library{Name: "Movies", CollectionType: "movies", Prefix: "Movies"})
	local, err := storage.NewLocalFS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	backend := &cancelScanBackend{LocalFS: local, started: make(chan struct{})}
	sc := NewScanner(st, backend, newParityFetcher(t, offlineHandler()))
	defer sc.Cancel()
	if !sc.TriggerAsync(false) {
		t.Fatal("TriggerAsync did not start")
	}
	// The handle must already be registered when TriggerAsync returns; no
	// scheduler-dependent wait is allowed before the first Cancel.
	if !sc.Cancel() {
		t.Fatal("Cancel missed the newly accepted scan")
	}
	deadline := time.Now().Add(2 * time.Second)
	for sc.Status().Running {
		if time.Now().After(deadline) {
			t.Fatal("scan did not finish after immediate cancellation")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(sc.Status().LastError, "context canceled") {
		t.Fatalf("LastError = %q, want context canceled", sc.Status().LastError)
	}
}
