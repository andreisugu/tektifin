package config

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
)

var (
	ErrLibraryNotFound    = errors.New("library not found")
	ErrLibraryExists      = errors.New("library already exists")
	ErrInvalidLibraryName = errors.New("invalid library name")
	ErrInvalidLibraryPath = errors.New("invalid library path")
)

// ValidateLibraryName rejects names that cannot be represented safely in config
// or used as a default storage prefix.
func ValidateLibraryName(raw string) error {
	name := strings.TrimSpace(raw)
	if name == "" {
		return fmt.Errorf("%w: name is empty", ErrInvalidLibraryName)
	}
	for _, r := range name {
		if r == 0 || unicode.IsControl(r) {
			return fmt.Errorf("%w: control characters are not allowed", ErrInvalidLibraryName)
		}
	}
	if name == "." || name == ".." {
		return fmt.Errorf("%w: reserved name", ErrInvalidLibraryName)
	}
	return nil
}

// ValidateLibraryPath performs lexical validation only. It never stats or
// browses the filesystem. Both relative paths and absolute paths below the
// configured media root are accepted; parent traversal and control bytes are not.
func ValidateLibraryPath(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("%w: path is empty", ErrInvalidLibraryPath)
	}
	for _, r := range raw {
		if r == 0 || unicode.IsControl(r) {
			return fmt.Errorf("%w: control characters are not allowed", ErrInvalidLibraryPath)
		}
	}
	normalized := strings.ReplaceAll(raw, "\\", "/")
	for _, segment := range strings.Split(normalized, "/") {
		if segment == ".." {
			return fmt.Errorf("%w: parent traversal is not allowed", ErrInvalidLibraryPath)
		}
	}
	return nil
}

// NormalizeLibraryPath converts an API path to the storage-root-relative prefix
// used by LibraryConfig. When mediaDir is supplied, an absolute path must be
// inside that root. The optional argument keeps this helper useful to callers
// that only need lexical normalization.
func NormalizeLibraryPath(raw string, mediaDir ...string) (string, error) {
	if err := ValidateLibraryPath(raw); err != nil {
		return "", err
	}
	p := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	root := ""
	if len(mediaDir) > 0 {
		root = strings.ReplaceAll(strings.TrimSpace(mediaDir[0]), "\\", "/")
	}

	if strings.HasPrefix(p, "/") && root != "" {
		pClean := path.Clean(p)
		rootClean := path.Clean(root)
		if strings.HasPrefix(rootClean, "/") {
			rootPrefix := strings.TrimSuffix(rootClean, "/")
			switch {
			case pClean == "/" || (rootPrefix != "" && pClean == rootPrefix):
				return "", fmt.Errorf("%w: media root is not a library", ErrInvalidLibraryPath)
			case rootPrefix == "":
				p = strings.TrimPrefix(pClean, "/")
			case strings.HasPrefix(pClean, rootPrefix+"/"):
				p = strings.TrimPrefix(pClean, rootPrefix+"/")
			default:
				return "", fmt.Errorf("%w: path is outside media root", ErrInvalidLibraryPath)
			}
		} else {
			// A relative configured root has no absolute-path relationship to
			// compare against. Keep the lexical relative form rather than
			// guessing at a host filesystem location.
			p = strings.TrimPrefix(pClean, "/")
		}
	}

	p = strings.Trim(path.Clean(p), "/")
	if p == "" || p == "." || p == ".." || strings.HasPrefix(p, "../") {
		return "", fmt.Errorf("%w: path resolves outside a library", ErrInvalidLibraryPath)
	}
	return p, nil
}

// GetLibraries returns a snapshot that callers may mutate without racing the
// config's library mutations.
func (c *Config) GetLibraries() []LibraryConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return cloneLibraryConfigs(c.Libraries)
}

// FindLibrary returns a library by its case-insensitive display name.
func (c *Config) FindLibrary(name string) (LibraryConfig, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	idx := libraryIndex(c.Libraries, name)
	if idx < 0 {
		return LibraryConfig{}, false
	}
	return c.Libraries[idx], true
}

// AddLibrary adds one library and persists the complete config atomically.
func (c *Config) AddLibrary(lib LibraryConfig) error {
	if err := ValidateLibraryName(lib.Name); err != nil {
		return err
	}
	lib.Name = strings.TrimSpace(lib.Name)
	if lib.Prefix != "" {
		normalized, err := NormalizeLibraryPath(lib.Prefix, c.GetMediaDir())
		if err != nil {
			return err
		}
		lib.Prefix = normalized
	}
	return c.updateLibraries(func(current []LibraryConfig) ([]LibraryConfig, error) {
		if libraryIndex(current, lib.Name) >= 0 {
			return nil, fmt.Errorf("%w: %s", ErrLibraryExists, lib.Name)
		}
		if libraryPrefixIndex(current, lib.Prefix) >= 0 {
			return nil, fmt.Errorf("%w: prefix %s", ErrLibraryExists, lib.Prefix)
		}
		next := cloneLibraryConfigs(current)
		next = append(next, lib)
		return next, nil
	})
}

// RemoveLibrary removes a library by display name.
func (c *Config) RemoveLibrary(name string) error {
	return c.updateLibraries(func(current []LibraryConfig) ([]LibraryConfig, error) {
		idx := libraryIndex(current, name)
		if idx < 0 {
			return nil, fmt.Errorf("%w: %s", ErrLibraryNotFound, strings.TrimSpace(name))
		}
		next := cloneLibraryConfigs(current)
		next = append(next[:idx], next[idx+1:]...)
		return next, nil
	})
}

// RenameLibrary changes only the display name. The prefix deliberately stays
// fixed so a virtual-folder rename does not move media or change its store ID.
func (c *Config) RenameLibrary(name, newName string) error {
	if err := ValidateLibraryName(newName); err != nil {
		return err
	}
	newName = strings.TrimSpace(newName)
	return c.updateLibraries(func(current []LibraryConfig) ([]LibraryConfig, error) {
		idx := libraryIndex(current, name)
		if idx < 0 {
			return nil, fmt.Errorf("%w: %s", ErrLibraryNotFound, strings.TrimSpace(name))
		}
		if other := libraryIndex(current, newName); other >= 0 && other != idx {
			return nil, fmt.Errorf("%w: %s", ErrLibraryExists, newName)
		}
		next := cloneLibraryConfigs(current)
		next[idx].Name = newName
		return next, nil
	})
}

// SetLibraryPrefix updates the storage prefix for a library. An empty prefix
// clears the location, which is the representation used by RemoveMediaPath.
func (c *Config) SetLibraryPrefix(name, prefix string) error {
	var normalized string
	if strings.TrimSpace(prefix) != "" {
		var err error
		normalized, err = NormalizeLibraryPath(prefix, c.GetMediaDir())
		if err != nil {
			return err
		}
	}
	return c.updateLibraries(func(current []LibraryConfig) ([]LibraryConfig, error) {
		idx := libraryIndex(current, name)
		if idx < 0 {
			return nil, fmt.Errorf("%w: %s", ErrLibraryNotFound, strings.TrimSpace(name))
		}
		if other := libraryPrefixIndex(current, normalized); other >= 0 && other != idx {
			return nil, fmt.Errorf("%w: prefix %s", ErrLibraryExists, normalized)
		}
		next := cloneLibraryConfigs(current)
		next[idx].Prefix = normalized
		return next, nil
	})
}

// ClearLibraryPrefix clears a library's storage location.
func (c *Config) ClearLibraryPrefix(name string) error {
	return c.SetLibraryPrefix(name, "")
}

// ReplaceLibraries replaces the library snapshot and persists it atomically.
// It is primarily useful for restoring a prior snapshot after a store sync
// failure; normal callers should use the typed CRUD methods above.
func (c *Config) ReplaceLibraries(libraries []LibraryConfig) error {
	return c.updateLibraries(func(current []LibraryConfig) ([]LibraryConfig, error) {
		return cloneLibraryConfigs(libraries), nil
	})
}

func (c *Config) updateLibraries(mutate func([]LibraryConfig) ([]LibraryConfig, error)) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	before := cloneLibraryConfigs(c.Libraries)
	next, err := mutate(cloneLibraryConfigs(before))
	if err != nil {
		return err
	}
	c.Libraries = cloneLibraryConfigs(next)
	if c.configPath == "" {
		return nil
	}
	if err := writeYAMLAtomic(c.configPath, c, 0640); err != nil {
		c.Libraries = before
		return err
	}
	return nil
}

func cloneLibraryConfigs(libraries []LibraryConfig) []LibraryConfig {
	if libraries == nil {
		return nil
	}
	out := make([]LibraryConfig, len(libraries))
	copy(out, libraries)
	return out
}

func libraryIndex(libraries []LibraryConfig, name string) int {
	name = strings.TrimSpace(name)
	for i, lib := range libraries {
		if strings.EqualFold(strings.TrimSpace(lib.Name), name) {
			return i
		}
	}
	return -1
}

func libraryPrefixIndex(libraries []LibraryConfig, prefix string) int {
	prefix = strings.Trim(strings.TrimSpace(prefix), "/")
	for i, lib := range libraries {
		if strings.Trim(strings.TrimSpace(lib.Prefix), "/") == prefix {
			return i
		}
	}
	return -1
}
