# Security Policy

## Supported Versions

Security fixes are released on the latest `1.10.x` version on `main`.

| Version | Supported |
|---|---|
| `1.10.x` | Yes |
| `< 1.10` | No (upgrade to latest `1.10.x`) |

## Reporting a Vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Instead, report suspected vulnerabilities privately using **GitHub Security Advisories** ("Security" tab -> "Report a vulnerability") on this repository. Include:

- Affected version (`tekt version`) and deployment mode (`media_dir` vs. WebDAV, reverse proxy setup)
- Steps to reproduce or a minimal proof of concept
- Potential impact (e.g., auth bypass, ACL leak, SSRF, path traversal, DoS)

You can expect an initial acknowledgment within 72 hours and a coordinated fix before public disclosure.

## Built-In Security Model & Operator Checklist

Tektifin is designed for private LAN, Tailscale/WireGuard, direct public WWW, or TLS-terminated reverse-proxy deployments:

- **Secrets isolation:** Keep credentials in `secrets.yml` (`0600`) and `stream.secret` (`0600`), separate from `config.yml`.
- **Reverse proxy headers:** `trusted_proxies` defaults to loopback (`127.0.0.1/32`, `::1/128`) so direct callers cannot spoof `X-Real-IP` / `X-Forwarded-For` to bypass the per-IP login rate limiter or claim LAN redirect status.
- **Internal webhook:** Block `/internal/rescan` externally at your reverse proxy (see `deploy/nginx-tektifin.conf`, `deploy/nginx-public.example.conf`, `deploy/Caddyfile.example`, or `deploy/cloudflared-config.example.yml`), or configure `internal_token` in `secrets.yml` for authenticated automation callers (`X-Tektifin-Token`).
- **CORS:** Defaults to `*` for native mobile/TV clients; restrict via `cors_allowed_origins` in `config.yml` when exposing only to specific web origins.
- **Account isolation:** Library permissions (`enabled_libraries`) and parental caps (`max_parental_rating`) are enforced across browse, detail, stream, subtitle, trickplay, playlist, and recommendation routes.
- **Transport security:** Tektifin speaks plain HTTP on `127.0.0.1:8096` by default; terminate TLS at Nginx/Caddy/`cloudflared`, or use native `tls_cert_file` / `tls_key_file` for direct public WWW exposure.

### Public Internet & Cloudflare Tunnel (`cloudflared`) Hardening Checklist

Choose **one** public TLS path: native Tektifin TLS, Caddy automatic HTTPS, hardened Nginx HTTPS, or Cloudflare Tunnel. Keep `listen_addr: 127.0.0.1:8096` when a proxy or tunnel connects to Tektifin over loopback. The ready-to-copy templates are [`deploy/cloudflared-config.example.yml`](deploy/cloudflared-config.example.yml), [`deploy/Caddyfile.example`](deploy/Caddyfile.example), and [`deploy/nginx-public.example.conf`](deploy/nginx-public.example.conf).

- [ ] **Hide public users:** Set `hide_public_users: true` and use an HTTPS `public_url` such as `https://media.example.com`.
- [ ] **Restrict administration:** Set `admin_allowed_cidrs` to the actual LAN/Tailscale CIDRs allowed to reach `/admin` and `/admin/api/*`, and/or block `/admin` and `/admin/*` at `cloudflared`, Nginx, or Caddy. Empty `admin_allowed_cidrs` leaves `/admin` available to authenticated admins from any IP; do not leave it empty on an unprotected public server.
- [ ] **Trust proxy headers only from proxies:** Keep `trusted_proxies` limited to the actual proxy (normally `["127.0.0.1/32", "::1/128"]` for loopback) and never overlap it with client IP ranges. Tektifin honors `CF-Connecting-IP`, `X-Real-IP`, right-to-left untrusted `X-Forwarded-For`, and `X-Forwarded-Proto` from trusted proxies; non-Cloudflare proxies (Nginx, Caddy) **must** overwrite/strip `CF-Connecting-IP` and `CF-Visitor` so Internet callers cannot spoof client IPs (already done in the supplied Nginx/Caddy templates).
- [ ] **Retain native security headers:** Verify `X-Content-Type-Options`, `X-Frame-Options`, `Referrer-Policy: no-referrer`, `Permissions-Policy`, and `Content-Security-Policy` are emitted. HTTPS (or trusted-proxy `X-Forwarded-Proto: https`) automatically emits HSTS controlled by `hsts_max_age_seconds: 31536000`; set it to `0` only to disable. Authenticated APIs must retain `Cache-Control: no-store`.
- [ ] **Rate-limit account endpoints:** Keep rate limiting across login (`/Users/AuthenticateByName`), QuickConnect (`/QuickConnect/Initiate`), and password-reset endpoints (`/Users/ForgotPassword` and `/Users/ForgotPassword/Pin`). The public Nginx template adds `limit_req` zones; set `disable_quick_connect: true` on public servers when TV sign-in codes are not used.
- [ ] **Restrict browser origins deliberately:** `cors_allowed_origins: []` keeps `*` for native Jellyfin mobile/TV clients. Set explicit origins when browser-only access is intended; the same allowlist enforces the `/socket` WebSocket `Origin` check against CSWSH.
- [ ] **Bound connection and header floods:** Keep `max_concurrent_connections: 512` (or tune it for the host; `-1` disables the cap) and retain a bounded Go `MaxHeaderBytes` plus header/read timeouts for slowloris and flood protection.
- [ ] **Select the TLS termination point:** Use native `tls_cert_file` / `tls_key_file` (environment overrides `TEKTIFIN_TLS_CERT_FILE` / `TEKTIFIN_TLS_KEY_FILE`) for direct public WWW, or terminate TLS at Caddy, Nginx, or `cloudflared`. Do not point an HTTP proxy at a native-TLS listener without configuring an HTTPS upstream.
- [ ] **Preserve streaming without exposing media edges:** Behind `cloudflared`, local `media_dir` or a private LAN WebDAV server can use `default_stream_mode: proxy` for HTTP 206 Range streaming. If using `redirect` with `stream_base_url`, that media edge must itself be publicly reachable over HTTPS. Bypass Cloudflare cache for media/download routes and enable WebSockets for `/socket` as described in the tunnel template.
