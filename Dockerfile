# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

ARG TARGETOS=linux
ARG TARGETARCH=amd64
ARG VERSION=1.10.0
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/tekt ./cmd/tekt

FROM gcr.io/distroless/static-debian12:nonroot

ARG VERSION=1.10.0
LABEL org.opencontainers.image.title="Tektifin" \
      org.opencontainers.image.description="Ultra-Lightweight Zero-Transcode Jellyfin 10.10 Direct-Play Server" \
      org.opencontainers.image.source="https://github.com/andreisugu/tektifin" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.version="${VERSION}"

COPY --from=builder /out/tekt /usr/local/bin/tekt

EXPOSE 8096
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 \
    CMD ["/usr/local/bin/tekt", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/tekt"]
CMD ["serve", "-config", "/config/config.yml"]
