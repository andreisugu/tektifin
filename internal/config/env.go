package config

import (
	"log"
	"os"
	"strconv"
	"strings"
)

// ApplyEnvOverrides applies TEKTIFIN_* environment variable overrides onto cfg.
// It runs after Load so a deployment can mix config.yml and environment
// variables freely: an unset (or empty) variable leaves the YAML-loaded value
// untouched, while a set variable wins. Malformed ints and bools are logged and
// ignored rather than breaking boot, matching Load's tolerance for optional
// settings. String values are trimmed of surrounding whitespace.
func ApplyEnvOverrides(cfg *Config) {
	if cfg == nil {
		return
	}

	setString := func(env string, dst *string) {
		if v := os.Getenv(env); v != "" {
			*dst = strings.TrimSpace(v)
		}
	}
	setString("TEKTIFIN_SERVER_NAME", &cfg.ServerName)
	setString("TEKTIFIN_LISTEN_ADDR", &cfg.ListenAddr)
	setString("TEKTIFIN_PUBLIC_URL", &cfg.PublicURL)
	setString("TEKTIFIN_DATA_DIR", &cfg.DataDir)
	setString("TEKTIFIN_MEDIA_DIR", &cfg.MediaDir)
	setString("TEKTIFIN_FALLBACK_FONT_DIR", &cfg.FallbackFontDir)
	setString("TEKTIFIN_DEFAULT_STREAM_MODE", &cfg.DefaultStream)
	setString("TEKTIFIN_STREAM_BASE_URL", &cfg.StreamBaseURL)
	setString("TEKTIFIN_LAN_STREAM_BASE_URL", &cfg.LANStreamBaseURL)
	setString("TEKTIFIN_DISCORD_WEBHOOK", &cfg.Secrets.DiscordWebhook)
	setString("TEKTIFIN_INTERNAL_TOKEN", &cfg.Secrets.InternalToken)
	setString("TEKTIFIN_WEBDAV_URL", &cfg.Secrets.WebDAVURL)
	setString("TEKTIFIN_WEBDAV_USER", &cfg.Secrets.WebDAVUser)
	setString("TEKTIFIN_WEBDAV_PASS", &cfg.Secrets.WebDAVPass)
	setString("TEKTIFIN_TMDB_API_KEY", &cfg.Secrets.TMDBAPIKey)
	setString("TEKTIFIN_STREAM_SECRET", &cfg.Secrets.StreamSecret)
	setString("TEKTIFIN_TLS_CERT_FILE", &cfg.TLSCertFile)
	setString("TEKTIFIN_TLS_KEY_FILE", &cfg.TLSKeyFile)
	setString("TEKTIFIN_FORWARD_AUTH_HEADER", &cfg.ForwardAuthHeader)
	setString("TEKTIFIN_APPRISE_URL", &cfg.AppriseURL)
	setString("TEKTIFIN_APPRISE_TAGS", &cfg.AppriseTags)

	setBool := func(env string, dst *bool) {
		v := strings.TrimSpace(os.Getenv(env))
		if v == "" {
			return
		}
		if b, ok := parseEnvBool(v); ok {
			*dst = b
		} else {
			log.Printf("config: ignoring malformed bool %s=%q (want 1/0, true/false, yes/no, on/off)", env, v)
		}
	}
	setBool("TEKTIFIN_HIDE_PUBLIC_USERS", &cfg.HidePublicUsers)
	setBool("TEKTIFIN_DISABLE_QUICK_CONNECT", &cfg.DisableQuickConnect)
	setBool("TEKTIFIN_METRICS_ENABLED", &cfg.MetricsEnabled)

	setInt := func(env string, dst *int) {
		v := strings.TrimSpace(os.Getenv(env))
		if v == "" {
			return
		}
		if n, err := strconv.Atoi(v); err == nil {
			*dst = n
		} else {
			log.Printf("config: ignoring malformed int %s=%q", env, v)
		}
	}
	setInt("TEKTIFIN_SCAN_INTERVAL_MINUTES", &cfg.ScanIntervalMin)
	setInt("TEKTIFIN_STREAM_TTL_SECONDS", &cfg.StreamTTLSeconds)
	setInt("TEKTIFIN_MAX_CONCURRENT_CONNECTIONS", &cfg.MaxConcurrentConnections)

	// HSTSMaxAgeSeconds is *int: nil means "unset, use the built-in default",
	// so only a valid env value replaces the pointer.
	if v := strings.TrimSpace(os.Getenv("TEKTIFIN_HSTS_MAX_AGE_SECONDS")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			cfg.HSTSMaxAgeSeconds = &n
		} else {
			log.Printf("config: ignoring malformed int TEKTIFIN_HSTS_MAX_AGE_SECONDS=%q", v)
		}
	}

	setList := func(env string, dst *[]string) {
		if v := os.Getenv(env); v != "" {
			*dst = parseEnvList(v)
		}
	}
	setList("TEKTIFIN_TRUSTED_PROXIES", &cfg.TrustedProxies)
	setList("TEKTIFIN_LAN_CIDRS", &cfg.LANCIDRs)
	setList("TEKTIFIN_CORS_ALLOWED_ORIGINS", &cfg.CORSAllowedOrigins)
	setList("TEKTIFIN_ADMIN_ALLOWED_CIDRS", &cfg.AdminAllowedCIDRs)

	// Normalize trailing slashes exactly like Load does, so an env-supplied
	// URL cannot reintroduce one the file-based path already stripped.
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	cfg.StreamBaseURL = strings.TrimRight(cfg.StreamBaseURL, "/")
	cfg.LANStreamBaseURL = strings.TrimRight(cfg.LANStreamBaseURL, "/")
	cfg.Secrets.WebDAVURL = strings.TrimRight(cfg.Secrets.WebDAVURL, "/")
}

// parseEnvBool accepts the common truthy/falsy spellings for environment
// booleans. The second return value reports whether v was a recognized spelling.
func parseEnvBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

// parseEnvList splits a comma-separated env value into trimmed items, dropping
// empty entries so " a, ,b " yields ["a", "b"].
func parseEnvList(v string) []string {
	parts := strings.Split(v, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
