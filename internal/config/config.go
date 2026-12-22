package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// LibraryConfig maps a virtual Jellyfin library to a WebDAV subfolder.
type LibraryConfig struct {
	Name           string `yaml:"name" json:"name"`
	CollectionType string `yaml:"collection_type" json:"collection_type"` // "tvshows" | "movies"
	Prefix         string `yaml:"prefix" json:"prefix"`                   // e.g. "Anime", "Shows", "Movies"
	IsAnime        bool   `yaml:"is_anime" json:"is_anime"`               // Prefer AniList metadata
}

// Config holds non-secret runtime settings loaded from /etc/tektifin/config.yml.
type Config struct {
	ServerName       string          `yaml:"server_name" json:"server_name"`
	ListenAddr       string          `yaml:"listen_addr" json:"listen_addr"`
	PublicURL        string          `yaml:"public_url" json:"public_url"`
	DataDir          string          `yaml:"data_dir" json:"data_dir"`
	SecretsPath      string          `yaml:"secrets_path" json:"secrets_path"`
	StreamSecretPath string          `yaml:"stream_secret_path" json:"stream_secret_path"`
	StreamBaseURL    string          `yaml:"stream_base_url" json:"stream_base_url"`         // e.g. http://192.0.2.10:8080
	LANStreamBaseURL string          `yaml:"lan_stream_base_url" json:"lan_stream_base_url"` // e.g. http://192.168.1.1:8080
	StreamTTLSeconds int             `yaml:"stream_ttl_seconds" json:"stream_ttl_seconds"`
	DefaultStream    string          `yaml:"default_stream_mode" json:"default_stream_mode"` // "auto" | "redirect" | "proxy"
	ScanIntervalMin  int             `yaml:"scan_interval_minutes" json:"scan_interval_minutes"`
	HidePublicUsers  bool            `yaml:"hide_public_users" json:"hide_public_users"`
	Libraries        []LibraryConfig `yaml:"libraries" json:"libraries"`

	// MediaDir switches media I/O from WebDAV to a local filesystem root; empty
	// keeps the WebDAV backend.
	MediaDir string `yaml:"media_dir,omitempty" json:"media_dir,omitempty"`
	// FallbackFontDir is the local directory of subtitle fallback font files
	// served by /FallbackFont/Fonts. Empty disables fallback fonts: the list
	// endpoint returns an empty array without touching the disk.
	FallbackFontDir string `yaml:"fallback_font_dir,omitempty" json:"fallback_font_dir,omitempty"`
	// TrustedProxies lists the reverse proxies whose X-Real-IP / X-Forwarded-For
	// headers may be believed. Empty means loopback only, the Nginx socket.
	TrustedProxies []string `yaml:"trusted_proxies,omitempty" json:"trusted_proxies,omitempty"`
	// LANCIDRs lists the subnets treated as "at home" for LAN stream redirects.
	LANCIDRs []string `yaml:"lan_cidrs,omitempty" json:"lan_cidrs,omitempty"`
	// CORSAllowedOrigins restricts browser origins when set; empty keeps "*" so
	// native mobile/TV clients and the web UI keep working unchanged.
	CORSAllowedOrigins []string `yaml:"cors_allowed_origins,omitempty" json:"cors_allowed_origins,omitempty"`

	// AdminAllowedCIDRs optionally restricts /admin and /admin/api/* to specific
	// CIDR/IP ranges. Empty preserves existing behavior (any IP with a valid
	// admin session).
	AdminAllowedCIDRs []string `yaml:"admin_allowed_cidrs,omitempty" json:"admin_allowed_cidrs,omitempty"`
	// DisableQuickConnect disables QuickConnect endpoints when true.
	DisableQuickConnect bool `yaml:"disable_quick_connect,omitempty" json:"disable_quick_connect,omitempty"`
	// TLSCertFile and TLSKeyFile enable native HTTPS when both are set.
	TLSCertFile string `yaml:"tls_cert_file,omitempty" json:"tls_cert_file,omitempty"`
	TLSKeyFile  string `yaml:"tls_key_file,omitempty" json:"tls_key_file,omitempty"`
	// HSTSMaxAgeSeconds controls the Strict-Transport-Security max-age. nil
	// defaults to 31536000 (1 year); 0 or negative disables HSTS.
	HSTSMaxAgeSeconds *int `yaml:"hsts_max_age_seconds,omitempty" json:"hsts_max_age_seconds,omitempty"`
	// MaxConcurrentConnections caps concurrent connections. 0 defaults to 512;
	// < 0 disables the cap; > 0 sets the cap.
	MaxConcurrentConnections int `yaml:"max_concurrent_connections,omitempty" json:"max_concurrent_connections,omitempty"`
	// ForwardAuthHeader enables trusted-proxy reverse-proxy authentication
	// (e.g. "Remote-User" or "X-Authentik-Username") when non-empty.
	ForwardAuthHeader string `yaml:"forward_auth_header,omitempty" json:"forward_auth_header,omitempty"`
	// MetricsEnabled exposes the Prometheus text exposition endpoint at GET /metrics
	// (gated to loopback, admin_allowed_cidrs, or X-Tektifin-Token).
	MetricsEnabled bool `yaml:"metrics_enabled,omitempty" json:"metrics_enabled,omitempty"`
	// Webhooks lists optional outbound HMAC-signed webhook targets.
	Webhooks []WebhookConfig `yaml:"webhooks,omitempty" json:"webhooks,omitempty"`
	// AppriseURL and AppriseTags enable forwarding notifications to a self-hosted
	// Apprise API bridge.
	AppriseURL  string `yaml:"apprise_url,omitempty" json:"apprise_url,omitempty"`
	AppriseTags string `yaml:"apprise_tags,omitempty" json:"apprise_tags,omitempty"`

	// Runtime-loaded secrets (never serialized into config.yml).
	Secrets Secrets `yaml:"-" json:"-"`

	mu         sync.RWMutex `yaml:"-"`
	configPath string       `yaml:"-"`
}

// WebhookConfig configures one outbound event webhook destination.
type WebhookConfig struct {
	URL    string   `yaml:"url" json:"url"`
	Secret string   `yaml:"secret,omitempty" json:"-"`
	Events []string `yaml:"events,omitempty" json:"events,omitempty"`
}

// Secrets holds 0600-protected credentials loaded from secrets.yml and stream.secret.
type Secrets struct {
	WebDAVURL      string `yaml:"webdav_url"`
	WebDAVUser     string `yaml:"webdav_user"`
	WebDAVPass     string `yaml:"webdav_pass"`
	TMDBAPIKey     string `yaml:"tmdb_api_key,omitempty"`
	DiscordWebhook string `yaml:"discord_webhook,omitempty"`
	InternalToken  string `yaml:"internal_token,omitempty"`
	StreamSecret   string `yaml:"-"`
}

// Database filenames inside DataDir. LegacyDBName is the pre-rename name kept so
// an upgraded install picks up its existing SQLite database (see DBPath).
const (
	DBName       = "tektifin.db"
	LegacyDBName = "finlite.db"
)

// DefaultConfig returns sensible low-memory defaults for Tektifin on low-RAM Linux hosts.
func DefaultConfig() *Config {
	return &Config{
		ServerName:       "Tektifin",
		ListenAddr:       "127.0.0.1:8096",
		PublicURL:        "http://127.0.0.1:8096",
		DataDir:          "/var/lib/tektifin",
		SecretsPath:      "/etc/tektifin/secrets.yml",
		StreamSecretPath: "/etc/tektifin/stream.secret",
		StreamBaseURL:    "",
		LANStreamBaseURL: "",
		StreamTTLSeconds: 21600, // 6 hours
		DefaultStream:    "auto",
		ScanIntervalMin:  30,
		HidePublicUsers:  false,
		Libraries: []LibraryConfig{
			{Name: "Anime", CollectionType: "tvshows", Prefix: "Anime", IsAnime: true},
			{Name: "Shows", CollectionType: "tvshows", Prefix: "Shows", IsAnime: false},
			{Name: "Movies", CollectionType: "movies", Prefix: "Movies", IsAnime: false},
		},
	}
}

// Load reads config.yml plus optional 0600 secrets.yml and stream.secret.
func Load(path string) (*Config, error) {
	cfg := DefaultConfig()
	cfg.configPath = path

	if path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read config %s: %w", path, err)
			}
		} else {
			if err := yaml.Unmarshal(raw, cfg); err != nil {
				return nil, fmt.Errorf("parse config %s: %w", path, err)
			}
		}
	}

	if cfg.ServerName == "" {
		cfg.ServerName = "Tektifin"
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:8096"
	}
	if cfg.DataDir == "" {
		cfg.DataDir = "/var/lib/tektifin"
	}
	if cfg.StreamTTLSeconds <= 0 {
		cfg.StreamTTLSeconds = 21600
	}
	if cfg.DefaultStream == "" {
		cfg.DefaultStream = "auto"
	}
	cfg.StreamBaseURL = strings.TrimRight(cfg.StreamBaseURL, "/")
	cfg.LANStreamBaseURL = strings.TrimRight(cfg.LANStreamBaseURL, "/")
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")

	// Load secrets.yml if present
	if cfg.SecretsPath != "" {
		raw, err := os.ReadFile(cfg.SecretsPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("read secrets %s: %w", cfg.SecretsPath, err)
			}
		} else {
			if err := yaml.Unmarshal(raw, &cfg.Secrets); err != nil {
				return nil, fmt.Errorf("parse secrets %s: %w", cfg.SecretsPath, err)
			}
		}
	}

	// Load HMAC stream secret if present (raw trimmed ASCII, matching the stream-auth.lua magnet script)
	if cfg.StreamSecretPath != "" {
		raw, err := os.ReadFile(cfg.StreamSecretPath)
		if err == nil {
			cfg.Secrets.StreamSecret = strings.TrimSpace(string(raw))
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read stream secret %s: %w", cfg.StreamSecretPath, err)
		}
	}

	// Environment overrides (useful for tests or container runs). The TEKTIFIN_*
	// names are primary; the legacy FINLITE_* names still work so existing units
	// and container env files keep running unchanged after the rename.
	if v := envOrLegacy("TEKTIFIN_WEBDAV_URL", "FINLITE_WEBDAV_URL"); v != "" {
		cfg.Secrets.WebDAVURL = v
	}
	if v := envOrLegacy("TEKTIFIN_WEBDAV_USER", "FINLITE_WEBDAV_USER"); v != "" {
		cfg.Secrets.WebDAVUser = v
	}
	if v := envOrLegacy("TEKTIFIN_WEBDAV_PASS", "FINLITE_WEBDAV_PASS"); v != "" {
		cfg.Secrets.WebDAVPass = v
	}
	if v := envOrLegacy("TEKTIFIN_TMDB_API_KEY", "FINLITE_TMDB_API_KEY"); v != "" {
		cfg.Secrets.TMDBAPIKey = v
	}
	if v := envOrLegacy("TEKTIFIN_STREAM_SECRET", "FINLITE_STREAM_SECRET"); v != "" {
		cfg.Secrets.StreamSecret = strings.TrimSpace(v)
	}
	ApplyEnvOverrides(cfg)
	cfg.Secrets.WebDAVURL = strings.TrimRight(cfg.Secrets.WebDAVURL, "/")

	// TLS cert and key must come in pairs: never silently fall back to plain HTTP
	// when only one is configured.
	if (cfg.TLSCertFile == "") != (cfg.TLSKeyFile == "") {
		return nil, fmt.Errorf("tls_cert_file and tls_key_file must both be set (or both empty)")
	}

	return cfg, nil
}

// DBPath returns the SQLite database path inside DataDir, preferring the current
// filename but transparently falling back to a pre-rename database so an in-place
// upgrade keeps every user, session and watch-state row.
func (c *Config) DBPath() string {
	current := filepath.Join(c.DataDir, DBName)
	if _, err := os.Stat(current); err != nil {
		legacy := filepath.Join(c.DataDir, LegacyDBName)
		if _, lerr := os.Stat(legacy); lerr == nil {
			return legacy
		}
	}
	return current
}

// envOrLegacy returns the value of the primary env var, or the legacy var when the
// primary is unset/empty. Lets TEKTIFIN_* win while FINLITE_* keeps working.
func envOrLegacy(primary, legacy string) string {
	if v := os.Getenv(primary); v != "" {
		return v
	}
	return os.Getenv(legacy)
}

// ImagesDir returns the disk artwork cache directory inside DataDir.
func (c *Config) ImagesDir() string {
	return filepath.Join(c.DataDir, "images")
}

// GetTMDBKey safely returns the configured optional TMDB API key.
func (c *Config) GetTMDBKey() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strings.TrimSpace(c.Secrets.TMDBAPIKey)
}

// SetTMDBKey updates the optional TMDB API key in memory and persists it to secrets.yml (0600).
// The file is written first: a failed write leaves the in-memory key untouched, so memory
// never claims a key that is not on disk.
func (c *Config) SetTMDBKey(key string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	key = strings.TrimSpace(key)
	if c.SecretsPath == "" {
		c.Secrets.TMDBAPIKey = key
		return nil
	}
	prev := c.Secrets.TMDBAPIKey
	c.Secrets.TMDBAPIKey = key
	if err := writeYAMLAtomic(c.SecretsPath, &c.Secrets, 0600); err != nil {
		c.Secrets.TMDBAPIKey = prev
		return err
	}
	return nil
}

// GetDefaultStreamMode returns "auto", "redirect", or "proxy".
func (c *Config) GetDefaultStreamMode() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.DefaultStream
}

// SetDefaultStreamMode updates default_stream_mode in memory and persists config.yml.
func (c *Config) SetDefaultStreamMode(mode string) error {
	switch mode {
	case "auto", "redirect", "proxy":
	default:
		return fmt.Errorf("invalid stream mode %q", mode)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.configPath == "" {
		c.DefaultStream = mode
		return nil
	}
	// Write first, then keep the new mode: a failed write must not leave memory
	// reporting a stream mode that config.yml does not carry.
	prev := c.DefaultStream
	c.DefaultStream = mode
	if err := writeYAMLAtomic(c.configPath, c, 0640); err != nil {
		c.DefaultStream = prev
		return err
	}
	return nil
}

// GetStreamSecret returns the trimmed HMAC secret string used by the /stream/ endpoint.
func (c *Config) GetStreamSecret() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Secrets.StreamSecret
}

// GetWebDAV returns WebDAV URL, user, pass.
func (c *Config) GetWebDAV() (url, user, pass string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Secrets.WebDAVURL, c.Secrets.WebDAVUser, c.Secrets.WebDAVPass
}

// GetDiscordWebhook returns the optional Discord webhook URL for new-media notifications.
func (c *Config) GetDiscordWebhook() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strings.TrimSpace(c.Secrets.DiscordWebhook)
}

// SetDiscordWebhook updates the optional Discord webhook URL in memory and persists it to secrets.yml (0600).
// The file is written first, so a failed write leaves the in-memory value untouched.
func (c *Config) SetDiscordWebhook(hook string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	hook = strings.TrimSpace(hook)
	if c.SecretsPath == "" {
		c.Secrets.DiscordWebhook = hook
		return nil
	}
	prev := c.Secrets.DiscordWebhook
	c.Secrets.DiscordWebhook = hook
	if err := writeYAMLAtomic(c.SecretsPath, &c.Secrets, 0600); err != nil {
		c.Secrets.DiscordWebhook = prev
		return err
	}
	return nil
}

// DefaultTrustedProxies is the proxy set assumed when trusted_proxies is unset:
// the local Nginx socket only, so a direct internet or LAN caller cannot spoof
// X-Forwarded-For and dodge the auth rate limiter or the LAN stream redirect.
var DefaultTrustedProxies = []string{"127.0.0.1/32", "::1/128"}

// DefaultLANCIDRs is the RFC 1918 private range assumed when lan_cidrs is unset,
// so any typical home LAN (10/8, 172.16/12, 192.168/16) gets the LAN redirect.
var DefaultLANCIDRs = []string{"192.168.0.0/16"}

// GetTrustedProxies returns the configured proxy CIDRs, falling back to loopback.
func (c *Config) GetTrustedProxies() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return nonEmptyCIDRs(c.TrustedProxies, DefaultTrustedProxies)
}

// GetLANCIDRs returns the configured home subnets, falling back to the default LAN.
func (c *Config) GetLANCIDRs() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return nonEmptyCIDRs(c.LANCIDRs, DefaultLANCIDRs)
}

// GetCORSAllowedOrigins returns the configured origin allowlist, empty when the
// wildcard "*" behaviour should be kept.
func (c *Config) GetCORSAllowedOrigins() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.CORSAllowedOrigins))
	for _, o := range c.CORSAllowedOrigins {
		if o = strings.TrimSpace(o); o != "" {
			out = append(out, o)
		}
	}
	return out
}

// GetMediaDir returns the trimmed local media root, empty when WebDAV is used.
func (c *Config) GetMediaDir() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strings.TrimSpace(c.MediaDir)
}

// GetFallbackFontDir returns the trimmed fallback font directory, empty when
// fallback fonts are not configured.
func (c *Config) GetFallbackFontDir() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strings.TrimSpace(c.FallbackFontDir)
}

// GetAdminAllowedCIDRs returns the configured admin IP allowlist, empty when
// any IP with a valid admin session may access /admin.
func (c *Config) GetAdminAllowedCIDRs() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.AdminAllowedCIDRs))
	for _, v := range c.AdminAllowedCIDRs {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// IsQuickConnectDisabled reports whether QuickConnect endpoints are disabled.
func (c *Config) IsQuickConnectDisabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.DisableQuickConnect
}

// GetTLSFiles returns the TLS certificate and key file paths.
func (c *Config) GetTLSFiles() (certFile, keyFile string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strings.TrimSpace(c.TLSCertFile), strings.TrimSpace(c.TLSKeyFile)
}

// TLSEnabled reports whether native HTTPS is configured.
func (c *Config) TLSEnabled() bool {
	cert, key := c.GetTLSFiles()
	return cert != "" && key != ""
}

// GetHSTSMaxAgeSeconds returns the HSTS max-age in seconds. nil defaults to
// 31536000 (1 year); 0 or negative disables HSTS.
func (c *Config) GetHSTSMaxAgeSeconds() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.HSTSMaxAgeSeconds == nil {
		return 31536000
	}
	return *c.HSTSMaxAgeSeconds
}

// GetMaxConcurrentConnections returns the connection cap: 0 defaults to 512,
// < 0 disables the cap, > 0 sets the cap.
func (c *Config) GetMaxConcurrentConnections() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.MaxConcurrentConnections == 0 {
		return 512
	}
	return c.MaxConcurrentConnections
}

// nonEmptyCIDRs copies a configured CIDR list, substituting the default when the
// caller left it empty or blank.
func nonEmptyCIDRs(configured, fallback []string) []string {
	out := make([]string, 0, len(configured))
	for _, v := range configured {
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	if len(out) > 0 {
		return out
	}
	return append([]string(nil), fallback...)
}

// GetLANStreamBaseURL returns the configured home LAN stream base URL (e.g. http://192.168.1.1:8080).
func (c *Config) GetLANStreamBaseURL() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strings.TrimRight(strings.TrimSpace(c.LANStreamBaseURL), "/")
}

// GetInternalToken returns the optional shared token for /internal/rescan.
func (c *Config) GetInternalToken() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.Secrets.InternalToken
}

// GetServerName safely returns the configured server display name.
func (c *Config) GetServerName() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.ServerName
}

// SetServerName safely updates the in-memory server display name.
func (c *Config) SetServerName(name string) {
	c.mu.Lock()
	c.ServerName = strings.TrimSpace(name)
	c.mu.Unlock()
}

// GetForwardAuthHeader returns the optional trusted-proxy header name used for
// reverse-proxy SSO (empty disables forward-auth).
func (c *Config) GetForwardAuthHeader() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strings.TrimSpace(c.ForwardAuthHeader)
}

// GetMetricsEnabled reports whether the Prometheus /metrics endpoint is enabled.
func (c *Config) GetMetricsEnabled() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.MetricsEnabled
}

// GetWebhooks returns a shallow copy of configured outbound webhook targets.
func (c *Config) GetWebhooks() []WebhookConfig {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.Webhooks) == 0 {
		return nil
	}
	out := make([]WebhookConfig, len(c.Webhooks))
	copy(out, c.Webhooks)
	return out
}

// GetApprise returns the configured Apprise API URL and optional tag list.
func (c *Config) GetApprise() (url, tags string) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return strings.TrimSpace(c.AppriseURL), strings.TrimSpace(c.AppriseTags)
}

// RandomHex generates n random bytes encoded as 2n lowercase hex chars.
func RandomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand failed: " + err.Error())
	}
	return hex.EncodeToString(b)
}

func writeYAMLAtomic(path string, v any, perm os.FileMode) error {
	data, err := yaml.Marshal(v)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	tmp := path + ".tmp." + RandomHex(4)
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Chmod(tmp, perm); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
