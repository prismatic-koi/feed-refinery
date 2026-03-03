# syntax=docker/dockerfile:1

# ---------------------------------------------------------------------------
# Stage 1 — Build
# ---------------------------------------------------------------------------
FROM golang:1.25-alpine AS builder

# Install build essentials (no CGO needed — pure-Go SQLite).
RUN apk add --no-cache ca-certificates tzdata

WORKDIR /src

# Cache dependency downloads separately from source compilation.
COPY go.mod go.sum ./
RUN CGO_ENABLED=0 go mod download

# Copy source and build a statically-linked binary.
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /feed-refinery \
    ./cmd/feed-refinery

# ---------------------------------------------------------------------------
# Stage 2 — Runtime
# ---------------------------------------------------------------------------
FROM scratch

# Bring CA certificates and timezone data from the builder stage.
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo

# Copy the binary.
COPY --from=builder /feed-refinery /feed-refinery

# Default data directory; mount a volume here to persist the database.
VOLUME ["/data"]

# Default HTTP port.
EXPOSE 8080

ENTRYPOINT ["/feed-refinery"]
CMD ["-config", "/config.yaml"]
