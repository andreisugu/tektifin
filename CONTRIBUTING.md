# Contributing to Tektifin

Thank you for your interest in contributing to Tektifin.

## Core Design Constraints

Before opening an issue or pull request, please keep Tektifin's non-negotiable engineering boundaries in mind:

1. **Zero transcoding, zero FFmpeg, zero image resizing in RAM.** All playback is Direct Play / Direct Stream (client-side decoding or browser-side MSE/WASM).
2. **Pure Go (`CGO_ENABLED=0`) and minimal dependencies.** Keep `go.mod` tiny; prefer the Go standard library before adding any third-party module.
3. **Frugal memory & CPU budget.** Features must comfortably fit inside `MemoryMax=128M` (`GOMEMLIMIT=48MiB`), avoid N+1 SQLite queries, bound in-memory maps/caches, and leave ~0% idle CPU.
4. **Jellyfin 10.10 wire compatibility.** Route paths, casing quirks, and DTO shapes should match real Jellyfin 10.10 clients (`Fladder`, `Findroid`, `Streamyfin`, `Infuse`, `Swiftfin`, `Kodi`, `Seerr`).
5. **No private infrastructure leaks.** Example configs and tests must use RFC 5737 (`192.0.2.0/24`, `198.51.100.0/24`) or RFC 1918 generic placeholders.

## Local Development

Requires **Go 1.26+** (and `node` only if checking frontend JS syntax).

```bash
# Format, vet, test, and build static binary
make fmt vet test build

# Run the race detector (requires gcc / CGO for the test binary only)
CGO_ENABLED=1 go test -race -short ./...

# Check frontend JS syntax (if modifying internal/web/static/*.js)
for f in internal/web/static/*.js; do node --check "$f"; done

# Run the privacy leak check
make check-privacy
```

## Pull Request Guidelines

- Keep PRs focused on one clear change with regression tests covering the new behavior or bug fix.
- For SQLite query changes, prefer indexed lookups and batched hydration over per-item loops.
- For HTTP handlers, enforce authentication, `canAccessItem` (library + parental rating ACLs), and request body limits (`io.LimitReader`).
- Ensure CI checks (`gofmt`, `go vet`, `go test`, `go test -race -short`, `check-privacy`, `node --check`) pass cleanly before requesting review.
