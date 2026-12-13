# Security Policy

## Supported Versions

Security fixes are released on the latest `1.x` version on `main`.

| Version | Supported |
|---|---|
| `1.6.x` | Yes |
| `< 1.6` | No (upgrade to latest `1.6.x`) |

## Reporting a Vulnerability

Please **do not** open a public GitHub issue for security vulnerabilities.

Instead, report suspected vulnerabilities privately using **GitHub Security Advisories** ("Security" tab -> "Report a vulnerability") on this repository. Include:

- Affected version (`tekt version`) and deployment mode (`media_dir` vs. WebDAV, reverse proxy setup)
- Steps to reproduce or a minimal proof of concept
- Potential impact (e.g., auth bypass, ACL leak, SSRF, path traversal, DoS)

You can expect an initial acknowledgment within 72 hours and a coordinated fix before public disclosure.

## Built-In Security Model & Operator Checklist

Tektifin is designed for private LAN, Tailscale/WireGuard, or TLS-terminated reverse-proxy deployments:

- **Secrets isolation:** Keep credentials in `secrets.yml` (`0600`) and `stream.secret` (`0600`), separate from `config.yml`.
- **Reverse proxy headers:** `trusted_proxies` defaults to loopback (`127.0.0.1/32`, `::1/128`) so direct callers cannot spoof `X-Real-IP` / `X-Forwarded-For` to bypass the per-IP login rate limiter or claim LAN redirect status.
- **Internal webhook:** Block `/internal/rescan` externally at your reverse proxy (see `deploy/nginx-tektifin.conf`), or configure `internal_token` in `secrets.yml` for authenticated automation callers (`X-Tektifin-Token`).
- **CORS:** Defaults to `*` for native mobile/TV clients; restrict via `cors_allowed_origins` in `config.yml` when exposing only to specific web origins.
- **Account isolation:** Library permissions (`enabled_libraries`) and parental caps (`max_parental_rating`) are enforced across browse, detail, stream, subtitle, trickplay, playlist, and recommendation routes.
- **Transport security:** Tektifin speaks plain HTTP on `127.0.0.1:8096` by default; terminate TLS at Nginx/Caddy or run over an encrypted mesh VPN (Tailscale/WireGuard).
