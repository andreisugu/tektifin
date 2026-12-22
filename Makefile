BINARY := tekt
VERSION := 1.10.0
GOENV := GOTOOLCHAIN=local CGO_ENABLED=0

.PHONY: all build test vet fmt tidy check-privacy check-docs test-differential clean

all: vet test build

build:
	$(GOENV) go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o $(BINARY) ./cmd/tekt

test:
	$(GOENV) go test -v ./...

vet:
	$(GOENV) go vet ./...

fmt:
	gofmt -s -w cmd internal

tidy:
	$(GOENV) go mod tidy

check-privacy:
	./scripts/check-privacy.sh

check-docs:
	python3 scripts/gen-jellyfin-docs.py --check

test-differential:
	@test "$${JELLYFIN_DIFF:-}" = "1" || { echo "Set JELLYFIN_DIFF=1 to run the rootful-Podman live differential harness"; exit 2; }
	@test -x "$(BINARY)" || $(MAKE) build
	python3 scripts/jellyfin-harness.py diff --binary "$(CURDIR)/$(BINARY)" --report "$${TEKTIFIN_DIFF_REPORT:-/tmp/tektifin-jellyfin-diff-report.json}"

clean:
	rm -f $(BINARY)
