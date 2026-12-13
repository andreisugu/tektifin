## Summary

<!-- Briefly describe what changed and why. -->

## Verification Checklist

- [ ] `make fmt && make vet && make test` pass
- [ ] `CGO_ENABLED=1 go test -race -short ./...` passes with zero races
- [ ] `make check-privacy` reports `privacy check OK`
- [ ] Frontend JS syntax checked (`node --check internal/web/static/*.js`), if touched
- [ ] No new Go dependencies added (or justified above)
- [ ] Stays within Tektifin's zero-transcode, zero-FFmpeg, low-RAM contract
