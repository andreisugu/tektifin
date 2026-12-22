package config

import (
	"os"
	"reflect"
	"testing"
)

// envOverrideKeys lists every variable ApplyEnvOverrides reads, so each test
// can start from a hermetically clean environment.
var envOverrideKeys = []string{
	"TEKTIFIN_SERVER_NAME",
	"TEKTIFIN_LISTEN_ADDR",
	"TEKTIFIN_PUBLIC_URL",
	"TEKTIFIN_DATA_DIR",
	"TEKTIFIN_MEDIA_DIR",
	"TEKTIFIN_FALLBACK_FONT_DIR",
	"TEKTIFIN_DEFAULT_STREAM_MODE",
	"TEKTIFIN_STREAM_BASE_URL",
	"TEKTIFIN_LAN_STREAM_BASE_URL",
	"TEKTIFIN_DISCORD_WEBHOOK",
	"TEKTIFIN_INTERNAL_TOKEN",
	"TEKTIFIN_WEBDAV_URL",
	"TEKTIFIN_WEBDAV_USER",
	"TEKTIFIN_WEBDAV_PASS",
	"TEKTIFIN_TMDB_API_KEY",
	"TEKTIFIN_STREAM_SECRET",
	"TEKTIFIN_TLS_CERT_FILE",
	"TEKTIFIN_TLS_KEY_FILE",
	"TEKTIFIN_HIDE_PUBLIC_USERS",
	"TEKTIFIN_DISABLE_QUICK_CONNECT",
	"TEKTIFIN_SCAN_INTERVAL_MINUTES",
	"TEKTIFIN_STREAM_TTL_SECONDS",
	"TEKTIFIN_MAX_CONCURRENT_CONNECTIONS",
	"TEKTIFIN_HSTS_MAX_AGE_SECONDS",
	"TEKTIFIN_TRUSTED_PROXIES",
	"TEKTIFIN_LAN_CIDRS",
	"TEKTIFIN_CORS_ALLOWED_ORIGINS",
	"TEKTIFIN_ADMIN_ALLOWED_CIDRS",
}

// clearEnvOverrides unsets every TEKTIFIN_* override for the duration of a test
// and restores the original environment afterwards.
func clearEnvOverrides(t *testing.T) {
	t.Helper()
	for _, k := range envOverrideKeys {
		k := k
		if v, ok := os.LookupEnv(k); ok {
			t.Cleanup(func() { _ = os.Setenv(k, v) })
		} else {
			t.Cleanup(func() { _ = os.Unsetenv(k) })
		}
		_ = os.Unsetenv(k)
	}
}

func TestApplyEnvOverridesStrings(t *testing.T) {
	clearEnvOverrides(t)
	cfg := DefaultConfig()
	cfg.Secrets.WebDAVURL = "http://192.0.2.10:8080/Media"
	cfg.Secrets.WebDAVUser = "yaml-user"
	cfg.Secrets.WebDAVPass = "yaml-pass"

	cases := []struct {
		env  string
		val  string
		get  func() string
		want string
	}{
		{"TEKTIFIN_SERVER_NAME", "EnvFin", func() string { return cfg.ServerName }, "EnvFin"},
		{"TEKTIFIN_LISTEN_ADDR", "0.0.0.0:9000", func() string { return cfg.ListenAddr }, "0.0.0.0:9000"},
		{"TEKTIFIN_PUBLIC_URL", "https://fin.example.test", func() string { return cfg.PublicURL }, "https://fin.example.test"},
		{"TEKTIFIN_DATA_DIR", "/srv/fin", func() string { return cfg.DataDir }, "/srv/fin"},
		{"TEKTIFIN_MEDIA_DIR", "/srv/media", func() string { return cfg.MediaDir }, "/srv/media"},
		{"TEKTIFIN_FALLBACK_FONT_DIR", "/srv/fonts", func() string { return cfg.FallbackFontDir }, "/srv/fonts"},
		{"TEKTIFIN_DEFAULT_STREAM_MODE", "proxy", func() string { return cfg.DefaultStream }, "proxy"},
		{"TEKTIFIN_STREAM_BASE_URL", "http://192.0.2.20:8080", func() string { return cfg.StreamBaseURL }, "http://192.0.2.20:8080"},
		{"TEKTIFIN_LAN_STREAM_BASE_URL", "http://10.0.0.5:8080", func() string { return cfg.LANStreamBaseURL }, "http://10.0.0.5:8080"},
		{"TEKTIFIN_DISCORD_WEBHOOK", "https://discord.example.test/hook", func() string { return cfg.Secrets.DiscordWebhook }, "https://discord.example.test/hook"},
		{"TEKTIFIN_INTERNAL_TOKEN", "tok123", func() string { return cfg.Secrets.InternalToken }, "tok123"},
		{"TEKTIFIN_WEBDAV_URL", "http://192.0.2.30:8080/Media", func() string { return cfg.Secrets.WebDAVURL }, "http://192.0.2.30:8080/Media"},
		{"TEKTIFIN_WEBDAV_USER", "env-user", func() string { return cfg.Secrets.WebDAVUser }, "env-user"},
		{"TEKTIFIN_WEBDAV_PASS", "env-pass", func() string { return cfg.Secrets.WebDAVPass }, "env-pass"},
		{"TEKTIFIN_TMDB_API_KEY", "tmdb-key", func() string { return cfg.Secrets.TMDBAPIKey }, "tmdb-key"},
		{"TEKTIFIN_STREAM_SECRET", "stream-secret", func() string { return cfg.Secrets.StreamSecret }, "stream-secret"},
		{"TEKTIFIN_TLS_CERT_FILE", "/etc/fin/cert.pem", func() string { return cfg.TLSCertFile }, "/etc/fin/cert.pem"},
		{"TEKTIFIN_TLS_KEY_FILE", "/etc/fin/key.pem", func() string { return cfg.TLSKeyFile }, "/etc/fin/key.pem"},
	}
	for _, tc := range cases {
		t.Setenv(tc.env, tc.val)
	}
	ApplyEnvOverrides(cfg)
	for _, tc := range cases {
		if got := tc.get(); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.env, got, tc.want)
		}
	}
}

func TestApplyEnvOverridesUnsetPreservesYAML(t *testing.T) {
	clearEnvOverrides(t)
	cfg := DefaultConfig()
	cfg.ServerName = "YamlFin"
	cfg.ListenAddr = "127.0.0.1:1234"
	cfg.PublicURL = "https://yaml.example.test"
	cfg.DataDir = "/yaml/data"
	cfg.MediaDir = "/yaml/media"
	cfg.FallbackFontDir = "/yaml/fonts"
	cfg.DefaultStream = "redirect"
	cfg.StreamBaseURL = "http://192.0.2.40:8080"
	cfg.LANStreamBaseURL = "http://10.0.0.6:8080"
	cfg.HidePublicUsers = true
	cfg.DisableQuickConnect = true
	cfg.ScanIntervalMin = 77
	cfg.StreamTTLSeconds = 1234
	cfg.MaxConcurrentConnections = 64
	cfg.HSTSMaxAgeSeconds = intPtr(1234)
	cfg.TrustedProxies = []string{"192.0.2.1/32"}
	cfg.LANCIDRs = []string{"10.0.0.0/8"}
	cfg.CORSAllowedOrigins = []string{"https://app.example.test"}
	cfg.AdminAllowedCIDRs = []string{"192.0.2.0/24"}
	cfg.Secrets.WebDAVURL = "http://192.0.2.50:8080/Media"
	cfg.Secrets.WebDAVUser = "yaml-user"
	cfg.Secrets.WebDAVPass = "yaml-pass"
	cfg.Secrets.TMDBAPIKey = "yaml-tmdb"
	cfg.Secrets.StreamSecret = "yaml-stream-secret"
	cfg.Secrets.DiscordWebhook = "https://discord.example.test/yaml"
	cfg.Secrets.InternalToken = "yaml-token"
	cfg.TLSCertFile = "/yaml/cert.pem"
	cfg.TLSKeyFile = "/yaml/key.pem"

	// Empty string must behave like unset: the YAML value survives.
	for _, k := range envOverrideKeys {
		t.Setenv(k, "")
	}
	ApplyEnvOverrides(cfg)

	if cfg.ServerName != "YamlFin" || cfg.ListenAddr != "127.0.0.1:1234" ||
		cfg.PublicURL != "https://yaml.example.test" || cfg.DataDir != "/yaml/data" ||
		cfg.MediaDir != "/yaml/media" || cfg.FallbackFontDir != "/yaml/fonts" ||
		cfg.DefaultStream != "redirect" || cfg.StreamBaseURL != "http://192.0.2.40:8080" ||
		cfg.LANStreamBaseURL != "http://10.0.0.6:8080" {
		t.Errorf("string fields not preserved: %+v", cfg)
	}
	if !cfg.HidePublicUsers || !cfg.DisableQuickConnect {
		t.Error("bool fields not preserved")
	}
	if cfg.ScanIntervalMin != 77 || cfg.StreamTTLSeconds != 1234 || cfg.MaxConcurrentConnections != 64 {
		t.Errorf("int fields not preserved: scan=%d ttl=%d max=%d",
			cfg.ScanIntervalMin, cfg.StreamTTLSeconds, cfg.MaxConcurrentConnections)
	}
	if cfg.HSTSMaxAgeSeconds == nil || *cfg.HSTSMaxAgeSeconds != 1234 {
		t.Errorf("HSTSMaxAgeSeconds not preserved: %v", cfg.HSTSMaxAgeSeconds)
	}
	if !reflect.DeepEqual(cfg.TrustedProxies, []string{"192.0.2.1/32"}) ||
		!reflect.DeepEqual(cfg.LANCIDRs, []string{"10.0.0.0/8"}) ||
		!reflect.DeepEqual(cfg.CORSAllowedOrigins, []string{"https://app.example.test"}) ||
		!reflect.DeepEqual(cfg.AdminAllowedCIDRs, []string{"192.0.2.0/24"}) {
		t.Errorf("list fields not preserved: %+v", cfg)
	}
	if cfg.Secrets.WebDAVURL != "http://192.0.2.50:8080/Media" ||
		cfg.Secrets.WebDAVUser != "yaml-user" || cfg.Secrets.WebDAVPass != "yaml-pass" ||
		cfg.Secrets.TMDBAPIKey != "yaml-tmdb" || cfg.Secrets.StreamSecret != "yaml-stream-secret" ||
		cfg.Secrets.DiscordWebhook != "https://discord.example.test/yaml" ||
		cfg.Secrets.InternalToken != "yaml-token" {
		t.Errorf("secret fields not preserved: %+v", cfg.Secrets)
	}
	if cfg.TLSCertFile != "/yaml/cert.pem" || cfg.TLSKeyFile != "/yaml/key.pem" {
		t.Errorf("TLS fields not preserved: %q %q", cfg.TLSCertFile, cfg.TLSKeyFile)
	}
}

func TestApplyEnvOverridesBools(t *testing.T) {
	clearEnvOverrides(t)
	truthy := []string{"1", "true", "TRUE", "yes", "Yes", "on", "ON", " true "}
	falsy := []string{"0", "false", "FALSE", "no", "No", "off", "OFF", " off "}
	for _, v := range truthy {
		t.Setenv("TEKTIFIN_HIDE_PUBLIC_USERS", v)
		t.Setenv("TEKTIFIN_DISABLE_QUICK_CONNECT", v)
		cfg := DefaultConfig()
		ApplyEnvOverrides(cfg)
		if !cfg.HidePublicUsers || !cfg.DisableQuickConnect {
			t.Errorf("value %q: expected both bools true, got hide=%v qc=%v", v, cfg.HidePublicUsers, cfg.DisableQuickConnect)
		}
	}
	for _, v := range falsy {
		t.Setenv("TEKTIFIN_HIDE_PUBLIC_USERS", v)
		t.Setenv("TEKTIFIN_DISABLE_QUICK_CONNECT", v)
		cfg := DefaultConfig()
		cfg.HidePublicUsers = true
		cfg.DisableQuickConnect = true
		ApplyEnvOverrides(cfg)
		if cfg.HidePublicUsers || cfg.DisableQuickConnect {
			t.Errorf("value %q: expected both bools false, got hide=%v qc=%v", v, cfg.HidePublicUsers, cfg.DisableQuickConnect)
		}
	}
}

func TestApplyEnvOverridesMalformedBoolIgnored(t *testing.T) {
	clearEnvOverrides(t)
	t.Setenv("TEKTIFIN_HIDE_PUBLIC_USERS", "maybe")
	t.Setenv("TEKTIFIN_DISABLE_QUICK_CONNECT", "2")
	cfg := DefaultConfig()
	cfg.HidePublicUsers = true // pre-existing YAML value must survive
	ApplyEnvOverrides(cfg)
	if !cfg.HidePublicUsers {
		t.Error("malformed bool overwrote existing true value")
	}
	if cfg.DisableQuickConnect {
		t.Error("malformed bool overwrote existing false value")
	}
}

func TestApplyEnvOverridesInts(t *testing.T) {
	clearEnvOverrides(t)
	t.Setenv("TEKTIFIN_SCAN_INTERVAL_MINUTES", "45")
	t.Setenv("TEKTIFIN_STREAM_TTL_SECONDS", "3600")
	t.Setenv("TEKTIFIN_MAX_CONCURRENT_CONNECTIONS", "128")
	t.Setenv("TEKTIFIN_HSTS_MAX_AGE_SECONDS", "86400")
	cfg := DefaultConfig()
	ApplyEnvOverrides(cfg)
	if cfg.ScanIntervalMin != 45 {
		t.Errorf("ScanIntervalMin = %d, want 45", cfg.ScanIntervalMin)
	}
	if cfg.StreamTTLSeconds != 3600 {
		t.Errorf("StreamTTLSeconds = %d, want 3600", cfg.StreamTTLSeconds)
	}
	if cfg.MaxConcurrentConnections != 128 {
		t.Errorf("MaxConcurrentConnections = %d, want 128", cfg.MaxConcurrentConnections)
	}
	if cfg.HSTSMaxAgeSeconds == nil || *cfg.HSTSMaxAgeSeconds != 86400 {
		t.Errorf("HSTSMaxAgeSeconds = %v, want 86400", cfg.HSTSMaxAgeSeconds)
	}
}

func TestApplyEnvOverridesIntZeroAndNegative(t *testing.T) {
	clearEnvOverrides(t)
	t.Setenv("TEKTIFIN_HSTS_MAX_AGE_SECONDS", "0")        // 0 disables HSTS
	t.Setenv("TEKTIFIN_MAX_CONCURRENT_CONNECTIONS", "-1") // <0 disables the cap
	cfg := DefaultConfig()
	ApplyEnvOverrides(cfg)
	if cfg.HSTSMaxAgeSeconds == nil || *cfg.HSTSMaxAgeSeconds != 0 {
		t.Errorf("HSTSMaxAgeSeconds = %v, want pointer to 0", cfg.HSTSMaxAgeSeconds)
	}
	if cfg.MaxConcurrentConnections != -1 {
		t.Errorf("MaxConcurrentConnections = %d, want -1", cfg.MaxConcurrentConnections)
	}
}

func TestApplyEnvOverridesMalformedIntIgnored(t *testing.T) {
	clearEnvOverrides(t)
	t.Setenv("TEKTIFIN_SCAN_INTERVAL_MINUTES", "abc")
	t.Setenv("TEKTIFIN_STREAM_TTL_SECONDS", "12.5")
	t.Setenv("TEKTIFIN_MAX_CONCURRENT_CONNECTIONS", "")
	t.Setenv("TEKTIFIN_HSTS_MAX_AGE_SECONDS", "1e3")
	cfg := DefaultConfig()
	cfg.ScanIntervalMin = 30
	cfg.StreamTTLSeconds = 21600
	cfg.MaxConcurrentConnections = 256
	ApplyEnvOverrides(cfg)
	if cfg.ScanIntervalMin != 30 {
		t.Errorf("ScanIntervalMin = %d, want preserved 30", cfg.ScanIntervalMin)
	}
	if cfg.StreamTTLSeconds != 21600 {
		t.Errorf("StreamTTLSeconds = %d, want preserved 21600", cfg.StreamTTLSeconds)
	}
	if cfg.MaxConcurrentConnections != 256 {
		t.Errorf("MaxConcurrentConnections = %d, want preserved 256", cfg.MaxConcurrentConnections)
	}
	if cfg.HSTSMaxAgeSeconds != nil {
		t.Errorf("HSTSMaxAgeSeconds = %v, want nil preserved", *cfg.HSTSMaxAgeSeconds)
	}
}

func TestApplyEnvOverridesLists(t *testing.T) {
	clearEnvOverrides(t)
	t.Setenv("TEKTIFIN_TRUSTED_PROXIES", " 192.0.2.1/32 , 10.0.0.0/8 ,,192.0.2.2 ")
	t.Setenv("TEKTIFIN_LAN_CIDRS", "10.0.0.0/8,172.16.0.0/12")
	t.Setenv("TEKTIFIN_CORS_ALLOWED_ORIGINS", "https://a.example.test, https://b.example.test")
	t.Setenv("TEKTIFIN_ADMIN_ALLOWED_CIDRS", "192.0.2.0/24,, 203.0.113.0/24 ")
	cfg := DefaultConfig()
	ApplyEnvOverrides(cfg)

	if want := []string{"192.0.2.1/32", "10.0.0.0/8", "192.0.2.2"}; !reflect.DeepEqual(cfg.TrustedProxies, want) {
		t.Errorf("TrustedProxies = %v, want %v", cfg.TrustedProxies, want)
	}
	if want := []string{"10.0.0.0/8", "172.16.0.0/12"}; !reflect.DeepEqual(cfg.LANCIDRs, want) {
		t.Errorf("LANCIDRs = %v, want %v", cfg.LANCIDRs, want)
	}
	if want := []string{"https://a.example.test", "https://b.example.test"}; !reflect.DeepEqual(cfg.CORSAllowedOrigins, want) {
		t.Errorf("CORSAllowedOrigins = %v, want %v", cfg.CORSAllowedOrigins, want)
	}
	if want := []string{"192.0.2.0/24", "203.0.113.0/24"}; !reflect.DeepEqual(cfg.AdminAllowedCIDRs, want) {
		t.Errorf("AdminAllowedCIDRs = %v, want %v", cfg.AdminAllowedCIDRs, want)
	}
}

func TestApplyEnvOverridesListReplacesYAML(t *testing.T) {
	clearEnvOverrides(t)
	t.Setenv("TEKTIFIN_LAN_CIDRS", "203.0.113.0/24")
	cfg := DefaultConfig()
	cfg.LANCIDRs = []string{"10.0.0.0/8", "172.16.0.0/12"}
	ApplyEnvOverrides(cfg)
	if want := []string{"203.0.113.0/24"}; !reflect.DeepEqual(cfg.LANCIDRs, want) {
		t.Errorf("LANCIDRs = %v, want env value %v to replace YAML", cfg.LANCIDRs, want)
	}
}

func TestApplyEnvOverridesTrimsWhitespace(t *testing.T) {
	clearEnvOverrides(t)
	t.Setenv("TEKTIFIN_SERVER_NAME", "  Spaced Fin  ")
	t.Setenv("TEKTIFIN_STREAM_SECRET", "  secret\n")
	cfg := DefaultConfig()
	ApplyEnvOverrides(cfg)
	if cfg.ServerName != "Spaced Fin" {
		t.Errorf("ServerName = %q, want trimmed", cfg.ServerName)
	}
	if cfg.Secrets.StreamSecret != "secret" {
		t.Errorf("StreamSecret = %q, want trimmed", cfg.Secrets.StreamSecret)
	}
}

func TestApplyEnvOverridesNormalizesTrailingSlashes(t *testing.T) {
	clearEnvOverrides(t)
	t.Setenv("TEKTIFIN_PUBLIC_URL", "https://fin.example.test/")
	t.Setenv("TEKTIFIN_STREAM_BASE_URL", "http://192.0.2.60:8080///")
	t.Setenv("TEKTIFIN_LAN_STREAM_BASE_URL", "http://10.0.0.7:8080/")
	t.Setenv("TEKTIFIN_WEBDAV_URL", "http://192.0.2.61:8080/Media/")
	cfg := DefaultConfig()
	ApplyEnvOverrides(cfg)
	if cfg.PublicURL != "https://fin.example.test" {
		t.Errorf("PublicURL = %q, want trailing slash stripped", cfg.PublicURL)
	}
	if cfg.StreamBaseURL != "http://192.0.2.60:8080" {
		t.Errorf("StreamBaseURL = %q, want trailing slashes stripped", cfg.StreamBaseURL)
	}
	if cfg.LANStreamBaseURL != "http://10.0.0.7:8080" {
		t.Errorf("LANStreamBaseURL = %q, want trailing slash stripped", cfg.LANStreamBaseURL)
	}
	if cfg.Secrets.WebDAVURL != "http://192.0.2.61:8080/Media" {
		t.Errorf("WebDAVURL = %q, want trailing slash stripped", cfg.Secrets.WebDAVURL)
	}
}

func TestApplyEnvOverridesNilConfig(t *testing.T) {
	clearEnvOverrides(t)
	t.Setenv("TEKTIFIN_SERVER_NAME", "X")
	ApplyEnvOverrides(nil) // must not panic
}

func intPtr(n int) *int { return &n }
