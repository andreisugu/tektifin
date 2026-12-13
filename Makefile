BINARY := tekt
VERSION := 1.7.0
GOENV := GOTOOLCHAIN=local CGO_ENABLED=0

.PHONY: all build test vet fmt tidy check-privacy clean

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

clean:
	rm -f $(BINARY)
