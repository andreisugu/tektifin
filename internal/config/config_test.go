package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadAndSaveSecrets(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yml")
	secPath := filepath.Join(dir, "secrets.yml")
	streamSecPath := filepath.Join(dir, "stream.secret")

	cfgYAML := "server_name: TestFin\n" +
		"listen_addr: 127.0.0.1:9999\n" +
		"data_dir: " + filepath.Join(dir, "data") + "\n" +
		"secrets_path: " + secPath + "\n" +
		"stream_secret_path: " + streamSecPath + "\n" +
		"stream_base_url: http://192.0.2.10:8080/\n"
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0640); err != nil {
		t.Fatal(err)
	}
	secYAML := "webdav_url: http://192.0.2.10:8080/Media/\nwebdav_user: demo\nwebdav_pass: dummy\n"
	if err := os.WriteFile(secPath, []byte(secYAML), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(streamSecPath, []byte("0123456789abcdef0123456789abcdef\n"), 0600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if cfg.ServerName != "TestFin" {
		t.Fatalf("got ServerName=%q", cfg.ServerName)
	}
	if cfg.StreamBaseURL != "http://192.0.2.10:8080" {
		t.Fatalf("trailing slash not trimmed: %q", cfg.StreamBaseURL)
	}
	if cfg.GetStreamSecret() != "0123456789abcdef0123456789abcdef" {
		t.Fatalf("stream secret not trimmed: %q", cfg.GetStreamSecret())
	}
	u, usr, _ := cfg.GetWebDAV()
	if u != "http://192.0.2.10:8080/Media" || usr != "demo" {
		t.Fatalf("unexpected webdav: %q %q", u, usr)
	}

	// Update optional TMDB key atomically with 0600 perms
	if err := cfg.SetTMDBKey("test-tmdb-key"); err != nil {
		t.Fatalf("SetTMDBKey failed: %v", err)
	}
	fi, err := os.Stat(secPath)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0600 {
		t.Fatalf("expected 0600 secrets perms, got %o", fi.Mode().Perm())
	}
	cfg2, err := Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.GetTMDBKey() != "test-tmdb-key" {
		t.Fatalf("TMDB key did not persist: %q", cfg2.GetTMDBKey())
	}
}

// TestDBPathNewInstall verifies a fresh data dir resolves to the current filename.
func TestDBPathNewInstall(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{DataDir: dir}
	if got, want := cfg.DBPath(), filepath.Join(dir, "tektifin.db"); got != want {
		t.Fatalf("DBPath() = %q, want %q", got, want)
	}
}

// TestDBPathLegacyFallback verifies an upgraded install keeps using its old database
// so no users, sessions or watch state are lost to the rename.
func TestDBPathLegacyFallback(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "finlite.db"), []byte("legacy"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{DataDir: dir}
	if got, want := cfg.DBPath(), filepath.Join(dir, "finlite.db"); got != want {
		t.Fatalf("DBPath() = %q, want legacy %q", got, want)
	}
}

// TestDBPathPrefersCurrent verifies the new database wins once it exists, even when a
// legacy file is still lying around.
func TestDBPathPrefersCurrent(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"tektifin.db", "finlite.db"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := &Config{DataDir: dir}
	if got, want := cfg.DBPath(), filepath.Join(dir, "tektifin.db"); got != want {
		t.Fatalf("DBPath() = %q, want current %q", got, want)
	}
}

// envTestConfig writes a minimal config.yml in a temp dir so Load never touches the
// real /etc files, then returns its path.
func envTestConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yml")
	body := "server_name: EnvTest\n" +
		"data_dir: " + filepath.Join(dir, "data") + "\n" +
		"secrets_path: " + filepath.Join(dir, "secrets.yml") + "\n" +
		"stream_secret_path: " + filepath.Join(dir, "stream.secret") + "\n"
	if err := os.WriteFile(cfgPath, []byte(body), 0640); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

// TestEnvTektifinOverrides verifies the primary TEKTIFIN_* names are applied.
func TestEnvTektifinOverrides(t *testing.T) {
	cfgPath := envTestConfig(t)
	t.Setenv("TEKTIFIN_WEBDAV_URL", "http://tektifin.local/dav/")
	t.Setenv("TEKTIFIN_WEBDAV_USER", "tekt-user")
	t.Setenv("TEKTIFIN_WEBDAV_PASS", "tekt-pass")
	t.Setenv("TEKTIFIN_TMDB_API_KEY", "tekt-tmdb")
	t.Setenv("TEKTIFIN_STREAM_SECRET", "  tekt-stream  ")
	t.Setenv("FINLITE_WEBDAV_URL", "")
	t.Setenv("FINLITE_WEBDAV_USER", "")
	t.Setenv("FINLITE_WEBDAV_PASS", "")
	t.Setenv("FINLITE_TMDB_API_KEY", "")
	t.Setenv("FINLITE_STREAM_SECRET", "")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	u, usr, pass := cfg.GetWebDAV()
	if u != "http://tektifin.local/dav" || usr != "tekt-user" || pass != "tekt-pass" {
		t.Fatalf("TEKTIFIN_* overrides not applied: %q %q %q", u, usr, pass)
	}
	if cfg.GetTMDBKey() != "tekt-tmdb" {
		t.Fatalf("TEKTIFIN_TMDB_API_KEY not applied: %q", cfg.GetTMDBKey())
	}
	if cfg.GetStreamSecret() != "tekt-stream" {
		t.Fatalf("TEKTIFIN_STREAM_SECRET not applied/trimmed: %q", cfg.GetStreamSecret())
	}
}

// TestEnvFinliteLegacyFallback verifies pre-rename FINLITE_* env vars still work.
func TestEnvFinliteLegacyFallback(t *testing.T) {
	cfgPath := envTestConfig(t)
	t.Setenv("TEKTIFIN_WEBDAV_URL", "")
	t.Setenv("TEKTIFIN_WEBDAV_USER", "")
	t.Setenv("TEKTIFIN_WEBDAV_PASS", "")
	t.Setenv("TEKTIFIN_TMDB_API_KEY", "")
	t.Setenv("TEKTIFIN_STREAM_SECRET", "")
	t.Setenv("FINLITE_WEBDAV_URL", "http://legacy.local/dav/")
	t.Setenv("FINLITE_WEBDAV_USER", "legacy-user")
	t.Setenv("FINLITE_WEBDAV_PASS", "legacy-pass")
	t.Setenv("FINLITE_TMDB_API_KEY", "legacy-tmdb")
	t.Setenv("FINLITE_STREAM_SECRET", " legacy-stream ")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	u, usr, pass := cfg.GetWebDAV()
	if u != "http://legacy.local/dav" || usr != "legacy-user" || pass != "legacy-pass" {
		t.Fatalf("FINLITE_* fallback not applied: %q %q %q", u, usr, pass)
	}
	if cfg.GetTMDBKey() != "legacy-tmdb" {
		t.Fatalf("FINLITE_TMDB_API_KEY fallback not applied: %q", cfg.GetTMDBKey())
	}
	if cfg.GetStreamSecret() != "legacy-stream" {
		t.Fatalf("FINLITE_STREAM_SECRET fallback not applied/trimmed: %q", cfg.GetStreamSecret())
	}
}

// TestEnvTektifinTakesPrecedence verifies TEKTIFIN_* wins when both names are set.
func TestEnvTektifinTakesPrecedence(t *testing.T) {
	cfgPath := envTestConfig(t)
	t.Setenv("TEKTIFIN_WEBDAV_URL", "http://tektifin.local/dav")
	t.Setenv("FINLITE_WEBDAV_URL", "http://legacy.local/dav")
	t.Setenv("TEKTIFIN_TMDB_API_KEY", "tekt-tmdb")
	t.Setenv("FINLITE_TMDB_API_KEY", "legacy-tmdb")
	t.Setenv("TEKTIFIN_STREAM_SECRET", "tekt-stream")
	t.Setenv("FINLITE_STREAM_SECRET", "legacy-stream")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	u, _, _ := cfg.GetWebDAV()
	if u != "http://tektifin.local/dav" {
		t.Fatalf("TEKTIFIN_WEBDAV_URL did not win: %q", u)
	}
	if cfg.GetTMDBKey() != "tekt-tmdb" {
		t.Fatalf("TEKTIFIN_TMDB_API_KEY did not win: %q", cfg.GetTMDBKey())
	}
	if cfg.GetStreamSecret() != "tekt-stream" {
		t.Fatalf("TEKTIFIN_STREAM_SECRET did not win: %q", cfg.GetStreamSecret())
	}
}

// TestDefaultConfigBranding locks in the renamed paths and server name.
func TestDefaultConfigBranding(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.ServerName != "Tektifin" {
		t.Fatalf("ServerName = %q, want Tektifin", cfg.ServerName)
	}
	if cfg.DataDir != "/var/lib/tektifin" {
		t.Fatalf("DataDir = %q, want /var/lib/tektifin", cfg.DataDir)
	}
	if cfg.SecretsPath != "/etc/tektifin/secrets.yml" {
		t.Fatalf("SecretsPath = %q", cfg.SecretsPath)
	}
	if cfg.StreamSecretPath != "/etc/tektifin/stream.secret" {
		t.Fatalf("StreamSecretPath = %q", cfg.StreamSecretPath)
	}
}

// TestNetworkPolicyDefaults verifies the fallbacks that keep an unconfigured
// install safe: only the loopback proxy is trusted, the existing home subnet still
// gets LAN redirects, and CORS stays wide open for native clients.
func TestNetworkPolicyDefaults(t *testing.T) {
	cfg := DefaultConfig()
	if got := cfg.GetTrustedProxies(); len(got) != 2 || got[0] != "127.0.0.1/32" || got[1] != "::1/128" {
		t.Fatalf("GetTrustedProxies() = %v, want loopback only", got)
	}
	if got := cfg.GetLANCIDRs(); len(got) != 1 || got[0] != "192.168.0.0/16" {
		t.Fatalf("GetLANCIDRs() = %v, want the RFC 1918 private range", got)
	}
	if got := cfg.GetCORSAllowedOrigins(); len(got) != 0 {
		t.Fatalf("GetCORSAllowedOrigins() = %v, want empty (wildcard)", got)
	}
	if got := cfg.GetMediaDir(); got != "" {
		t.Fatalf("GetMediaDir() = %q, want empty (WebDAV backend)", got)
	}

	// Blank entries never count as configuration.
	blank := &Config{
		TrustedProxies:     []string{"  ", ""},
		LANCIDRs:           []string{" "},
		CORSAllowedOrigins: []string{"", "  "},
		MediaDir:           "   ",
	}
	if got := blank.GetTrustedProxies(); len(got) != 2 || got[1] != "::1/128" {
		t.Fatalf("blank TrustedProxies = %v, want the default", got)
	}
	if got := blank.GetLANCIDRs(); len(got) != 1 || got[0] != "192.168.0.0/16" {
		t.Fatalf("blank LANCIDRs = %v, want the default", got)
	}
	if got := blank.GetCORSAllowedOrigins(); len(got) != 0 {
		t.Fatalf("blank CORS origins = %v, want empty", got)
	}
	if got := blank.GetMediaDir(); got != "" {
		t.Fatalf("blank MediaDir = %q, want empty", got)
	}
}

// TestMediaDirEnvOverride verifies TEKTIFIN_MEDIA_DIR selects the local backend
// without needing a config file edit.
func TestMediaDirEnvOverride(t *testing.T) {
	cfgPath := envTestConfig(t)
	media := filepath.Join(t.TempDir(), "media")
	t.Setenv("TEKTIFIN_MEDIA_DIR", "  "+media+"  ")

	cfg, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got := cfg.GetMediaDir(); got != media {
		t.Fatalf("GetMediaDir() = %q, want %q", got, media)
	}
}

// TestBatch2ConfigYAMLRoundTrip verifies the new settings survive a write/read
// cycle so the admin console can persist them.
func TestBatch2ConfigYAMLRoundTrip(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yml")
	cfg := DefaultConfig()
	cfg.configPath = cfgPath
	cfg.MediaDir = "/srv/media"
	cfg.TrustedProxies = []string{"127.0.0.1/32", "10.0.0.7"}
	cfg.LANCIDRs = []string{"10.20.0.0/16", "192.168.50.0/24"}
	cfg.CORSAllowedOrigins = []string{"https://fladder.example"}

	// SetDefaultStreamMode is the smallest path that writes config.yml back to disk.
	if err := cfg.SetDefaultStreamMode("proxy"); err != nil {
		t.Fatalf("persist config: %v", err)
	}
	reloaded, err := Load(cfgPath)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got := reloaded.GetMediaDir(); got != "/srv/media" {
		t.Fatalf("media_dir = %q", got)
	}
	if got := reloaded.GetTrustedProxies(); len(got) != 2 || got[1] != "10.0.0.7" {
		t.Fatalf("trusted_proxies = %v", got)
	}
	if got := reloaded.GetLANCIDRs(); len(got) != 2 || got[0] != "10.20.0.0/16" {
		t.Fatalf("lan_cidrs = %v", got)
	}
	if got := reloaded.GetCORSAllowedOrigins(); len(got) != 1 || got[0] != "https://fladder.example" {
		t.Fatalf("cors_allowed_origins = %v", got)
	}
}
