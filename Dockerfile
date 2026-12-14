# syntax=docker/dockerfile:1

FROM golang:1.26-alpine AS builder
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

ARG VERSION=1.7.1
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath \
    -ldflags="-s -w -X main.version=${VERSION}" \
    -o /out/tekt ./cmd/tekt

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=builder /out/tekt /usr/local/bin/tekt

EXPOSE 8096
ENTRYPOINT ["/usr/local/bin/tekt"]
CMD ["serve", "-config", "/config/config.yml"]
