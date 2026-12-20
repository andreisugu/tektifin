package config

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"
)

func newLibraryTestConfig(t *testing.T) (*Config, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.configPath = filepath.Join(dir, "config.yml")
	cfg.DataDir = filepath.Join(dir, "data")
	cfg.SecretsPath = filepath.Join(dir, "secrets.yml")
	cfg.StreamSecretPath = filepath.Join(dir, "stream.secret")
	cfg.MediaDir = "/srv/media"
	cfg.Libraries = nil
	return cfg, cfg.configPath
}

func TestLibraryCRUDPersistsAtomically(t *testing.T) {
	cfg, configPath := newLibraryTestConfig(t)

	if err := cfg.AddLibrary(LibraryConfig{Name: "Movies", CollectionType: "movies", Prefix: "Movies"}); err != nil {
		t.Fatalf("add movies: %v", err)
	}
	if err := cfg.AddLibrary(LibraryConfig{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows"}); err != nil {
		t.Fatalf("add shows: %v", err)
	}
	if err := cfg.AddLibrary(LibraryConfig{Name: "movies", CollectionType: "movies", Prefix: "Other"}); err == nil {
		t.Fatal("duplicate library name was accepted")
	}
	if err := cfg.RenameLibrary("Movies", "Films"); err != nil {
		t.Fatalf("rename movies: %v", err)
	}
	if err := cfg.SetLibraryPrefix("Films", "/srv/media/Films"); err != nil {
		t.Fatalf("set prefix: %v", err)
	}
	if err := cfg.RemoveLibrary("Shows"); err != nil {
		t.Fatalf("remove shows: %v", err)
	}
	if err := cfg.RemoveLibrary("missing"); err == nil {
		t.Fatal("removing a missing library succeeded")
	}

	reloaded, err := Load(configPath)
	if err != nil {
		t.Fatalf("reload config: %v", err)
	}
	libs := reloaded.GetLibraries()
	if len(libs) != 1 {
		t.Fatalf("persisted libraries = %+v, want one", libs)
	}
	if libs[0].Name != "Films" || libs[0].Prefix != "Films" || libs[0].CollectionType != "movies" {
		t.Fatalf("persisted library = %+v", libs[0])
	}
}

func TestLibraryValidationRejectsUnsafeInput(t *testing.T) {
	for _, name := range []string{"", "  ", "bad\x00name", "bad\nname"} {
		if err := ValidateLibraryName(name); err == nil {
			t.Errorf("ValidateLibraryName(%q) succeeded", name)
		}
	}
	for _, raw := range []string{"", "../escape", "safe/../../escape", `..\\escape`, "bad\x00path"} {
		if err := ValidateLibraryPath(raw); err == nil {
			t.Errorf("ValidateLibraryPath(%q) succeeded", raw)
		}
	}

	got, err := NormalizeLibraryPath(`/srv/media/Movies/2024`, `/srv/media`)
	if err != nil {
		t.Fatalf("normalize safe path: %v", err)
	}
	if got != "Movies/2024" {
		t.Fatalf("normalized path = %q, want Movies/2024", got)
	}
	if _, err := NormalizeLibraryPath(`/elsewhere/Movies`, `/srv/media`); err == nil {
		t.Fatal("absolute path outside media root was accepted")
	}
}

func TestLibraryConcurrentAddsAreSafe(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Libraries = nil
	const count = 16

	var wg sync.WaitGroup
	errs := make(chan error, count)
	for i := 0; i < count; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("Library-%02d", i)
			errs <- cfg.AddLibrary(LibraryConfig{Name: name, CollectionType: "movies", Prefix: name})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent add: %v", err)
		}
	}
	if got := len(cfg.GetLibraries()); got != count {
		t.Fatalf("library count = %d, want %d", got, count)
	}
}
