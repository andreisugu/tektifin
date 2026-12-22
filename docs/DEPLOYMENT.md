# Deployment Guide

Install methods, reverse-proxy and public-Internet hardening, SSO, observability, and notifications. For every configuration key see [CONFIGURATION.md](CONFIGURATION.md); for the operator security checklist see [SECURITY.md](../SECURITY.md).

## Build from source

Requires **Go 1.26+** (`go.mod` declares `go 1.26.0`; only three direct dependencies: `modernc.org/sqlite`, `golang.org/x/crypto`, `gopkg.in/yaml.v3`).

```bash
git clone https://github.com/andreisugu/tektifin.git
cd tektifin
make build                     # CGO_ENABLED=0, -trimpath -ldflags="-s -w -X main.version=$(VERSION)" → ./tekt
make vet test                  # or: CGO_ENABLED=0 go test -count=1 ./...
make check-privacy check-docs  # privacy-leak gate + generated-docs sync gate (both run in CI)
```

Cross-compile exactly like CI and the release workflow do:

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath \
  -ldflags="-s -w -X main.version=1.10.0" -o tekt ./cmd/tekt
```

Container image: `docker build -t tektifin .` — a multi-stage `golang:1.26-alpine` builder producing a `gcr.io/distroless/static-debian12:nonroot` image with OCI labels, a native `HEALTHCHECK` (`tekt healthcheck`), `ENTRYPOINT ["/usr/local/bin/tekt"]`, and `CMD ["serve", "-config", "/config/config.yml"]`. Release archives (`tekt_<tag>_<os>_<arch>.tar.gz` for linux/amd64, linux/arm64, darwin/amd64, darwin/arm64; `.zip` for windows/amd64, windows/arm64; plus `SHA256SUMS.txt`) and multi-arch `ghcr.io/andreisugu/tektifin` images (`linux/amd64`, `linux/arm64`) are published by [`.github/workflows/release.yml`](../.github/workflows/release.yml) on every version tag.

## Docker Compose (fastest path)

```bash
mkdir -p config data
cp deploy/config.example.yml config/config.yml
cp deploy/compose.example.yml compose.yml
cp deploy/.env.example .env        # set TEKTIFIN_MEDIA_DIR, TEKTIFIN_PORT, UID/GID
# edit config/config.yml: listen_addr 0.0.0.0:8096, data_dir /data, media_dir /media
docker compose up -d
docker compose logs -f tektifin
```

[`deploy/compose.example.yml`](../deploy/compose.example.yml) runs `ghcr.io/andreisugu/tektifin:latest` as non-root (`65532:65532` by default — set `UID`/`GID` in `.env` to match your host user so bind-mounted `./config` and `./data` stay writable), with `GOMEMLIMIT=48MiB`, `GOGC=25`, `mem_limit: 128m`, a native `tekt healthcheck` (30 s interval), `restart: unless-stopped`, and your media root mounted read-only at `/media`. Then open `http://localhost:8096` and finish the one-minute web onboarding (see [CONFIGURATION.md](CONFIGURATION.md#first-run-web-onboarding)).

## systemd (bare metal / VPS)

```bash
sudo useradd --system --home /var/lib/tektifin --shell /usr/sbin/nologin tektifin
sudo install -m 0755 tekt /usr/local/bin/tekt
sudo install -d -m 0750 -o tektifin -g tektifin /etc/tektifin /var/lib/tektifin
sudo install -m 0640 -o tektifin -g tektifin deploy/config.example.yml /etc/tektifin/config.yml
sudo install -m 0600 -o tektifin -g tektifin deploy/secrets.example.yml /etc/tektifin/secrets.yml
# edit both files (media_dir or WebDAV secrets, libraries, public_url), then:
sudo install -m 0644 deploy/tektifin.service /etc/systemd/system/tektifin.service
sudo systemctl daemon-reload
sudo systemctl enable --now tektifin
```

[`deploy/tektifin.service`](../deploy/tektifin.service) arrives pre-hardened for low-RAM hosts: `GOMEMLIMIT=48MiB`, `GOGC=25`, `MemoryHigh=96M`, `MemoryMax=128M`, `Restart=on-failure`, plus `NoNewPrivileges`, `PrivateTmp`, `ProtectSystem=strict`, `ProtectHome`, `ReadWritePaths=/var/lib/tektifin /etc/tektifin`, and kernel-tunable/module/control-group protections.

### Daily backups

```bash
sudo install -m 0644 deploy/tektifin-backup.service deploy/tektifin-backup.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now tektifin-backup.timer
```

The timer fires daily at 04:20 with up to 10 minutes of jitter (`RandomizedDelaySec=10m`, `Persistent=true`) and runs `tekt backup -config /etc/tektifin/config.yml -nas` under `MemoryMax=64M`, uploading a gzipped SQLite snapshot to `MediaServerData/Backups/tektifin.db.gz` on the WebDAV share. For local-only backups: `tekt backup -nas=false -out /var/lib/tektifin/tektifin.db.gz`. To restore: stop the service, replace `tektifin.db` (removing any `-wal`/`-shm` sidecars), and start it again.

## Reverse proxy & public-Internet hardening

Keep `listen_addr: 127.0.0.1:8096` and terminate TLS at exactly **one** layer — native Tektifin TLS, Caddy, Nginx, or Cloudflare Tunnel. Ready-to-copy templates:

| Template | Use case |
|---|---|
| [`deploy/nginx-tektifin.conf`](../deploy/nginx-tektifin.conf) | LAN/Tailscale Nginx: returns `403` on `/internal/rescan`, WebSocket upgrade for `/socket` (3600 s timeouts), unbuffered Range streaming locations |
| [`deploy/nginx-public.example.conf`](../deploy/nginx-public.example.conf) | Public HTTPS: port-80 → 301 redirect, TLS 1.2/1.3 + HTTP/2, `limit_req` zones (5 r/m) on `/Users/AuthenticateByName`, `/QuickConnect/Initiate`, and `/Users/ForgotPassword*`, `/internal/rescan` denied, optional `/admin` CIDR allowlist, `proxy_buffering off` + `proxy_max_temp_file_size 0` on media routes |
| [`deploy/Caddyfile.example`](../deploy/Caddyfile.example) | Automatic Let's Encrypt HTTPS, `flush_interval -1` for unbuffered streaming and `/socket`, `/internal/rescan` → `404`, optional `/admin` remote-IP block |
| [`deploy/cloudflared-config.example.yml`](../deploy/cloudflared-config.example.yml) | Cloudflare Tunnel ingress: `/internal/rescan` → `http_status:404`, optional `/admin*` → `404`, catch-all `404`, `originRequest` keep-alive tuning |

All templates strip or overwrite `CF-Connecting-IP` and `CF-Visitor` — non-Cloudflare proxies **must** do this so Internet callers cannot spoof client IPs past the rate limiter. For the tunnel, also apply the dashboard checklist in the template comments: bypass Cloudflare cache on `/Videos/*`, `/Audio/*`, and `/Items/*/Download`, and enable WebSockets on `/socket`.

Then work through the [SECURITY.md](../SECURITY.md) checklist: `hide_public_users: true`, an HTTPS `public_url`, `admin_allowed_cidrs` restricting `/admin`, `trusted_proxies` limited to the actual proxy, deliberate `cors_allowed_origins` (which also gates the `/socket` Origin check), retained login/QuickConnect/password-reset rate limits, security headers + HSTS (`hsts_max_age_seconds`), `max_concurrent_connections`, `disable_quick_connect: true` when TV sign-in codes are unused, and `default_stream_mode: proxy` behind a tunnel when no public HTTPS media edge exists (a `redirect`/`stream_base_url` edge must itself be publicly reachable over HTTPS).

### Native TLS (no proxy)

Set `tls_cert_file` + `tls_key_file` (or `TEKTIFIN_TLS_CERT_FILE` / `TEKTIFIN_TLS_KEY_FILE`) for TLS 1.2+ directly on the listener; the two must be set as a pair. Do not point a plain-HTTP proxy at a native-TLS listener.

## Forward-Auth SSO

Set `forward_auth_header` to the header your identity proxy injects — `Remote-User` (Authelia / NGINX `auth_request`), `X-Authentik-Username` (Authentik), Pocket ID, etc. — and keep that proxy inside `trusted_proxies`. Tektifin then serves `GET/POST /api/auth/forward`, honoring the header **only** when the direct peer is a trusted proxy, and signs the named user in. Forward-auth delegates MFA to your IdP (local TOTP is skipped on that path); for strict per-device local TOTP, also set `disable_quick_connect: true`.

## TOTP 2FA

Pure-Go RFC 6238 TOTP, per user, managed from the web UI account settings via `/api/totp/{status,setup,verify,disable}` with replay-protected login verification. Recovery for a locked-out user: `tekt user totp-reset <username>`.

## Prometheus `/metrics`

Set `metrics_enabled: true` (or `TEKTIFIN_METRICS_ENABLED=1`). `GET /metrics` emits Prometheus 0.0.4 text exposition with zero external dependencies and zero background goroutines:

`tektifin_up`, `tektifin_info{version}`, `tektifin_items_total{type}`, `tektifin_users_total`, `tektifin_active_sessions`, `tektifin_active_streams`, `tektifin_syncplay_groups`, `tektifin_http_requests_total`, `tektifin_auth_failures_total`, `tektifin_scan_last_timestamp_seconds`.

Access gate: when `internal_token` is set, a constant-time-compared `X-Tektifin-Token` header is required; otherwise the endpoint is restricted to `admin_allowed_cidrs`, falling back to loopback clients only.

## HMAC webhooks & Apprise

```yaml
# config.yml
webhooks:
  - url: https://hooks.example.com/tektifin
    secret: replace-with-a-long-random-secret
    events: ["library.added", "playback.start", "playback.stop", "auth.failed"]
apprise_url: http://127.0.0.1:8000/notify
apprise_tags: media
```

Every delivery carries `X-Tektifin-Event: <event>` and, when `secret` is set, `X-Tektifin-Signature-256: sha256=<hex HMAC-SHA256 of the raw request body>` so receivers can verify authenticity. Events are `library.added`, `playback.start`, `playback.stop`, and `auth.failed`; each target can subscribe to a subset. The Apprise bridge POSTs the same events to a self-hosted Apprise API with optional tags, and Discord new-media embeds use `discord_webhook` from `secrets.yml`. All notification paths are opt-in and time-bounded (8 s timeouts).

## Signed edge streaming (WebDAV + `302`)

With `media_dir` empty, Tektifin probes and streams over WebDAV. Set `stream_secret_path` (raw secret, ≥16 characters) plus `stream_base_url` to issue short-lived HMAC-SHA256-signed `302 Found` redirects (lifetime `stream_ttl_seconds`, default 6 h) so clients pull bytes directly from the edge instead of through Tektifin; `lan_stream_base_url` together with `lan_cidrs` hands home-LAN clients a direct URL automatically. [`scripts/stream-auth.lua`](../scripts/stream-auth.lua) is a `lighttpd` `mod_magnet` script that validates the same signatures at the edge. `default_stream_mode` selects the behavior: `auto` (redirect when an edge is configured, otherwise proxy), `redirect`, or `proxy` — the zero-buffer HTTP Range proxy fallback used for browser/CORS clients and tunnels.
