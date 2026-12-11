# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM node:22-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci --no-audit --no-fund 2>/dev/null || npm install --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.24-alpine AS go-builder
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY web/embed.go ./web/embed.go
COPY --from=web-builder /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH:-amd64} \
    go build -trimpath -ldflags="-s -w" -o /out/loom-sorter ./cmd/loom-sorter

FROM alpine:3.21
ARG VERSION=1.1.0
RUN apk add --no-cache ca-certificates tzdata wget su-exec
WORKDIR /app
COPY --from=go-builder /out/loom-sorter /usr/local/bin/loom-sorter
COPY scripts/entrypoint.sh /usr/local/bin/loom-sorter-entrypoint.sh
RUN chmod +x /usr/local/bin/loom-sorter-entrypoint.sh
ENV SORTER_LISTEN=":5657" \
    SORTER_DATA_DIR="/data" \
    SORTER_MEDIA_ROOT="/media" \
    SORTER_WORK_DIR="/work" \
    SORTER_VERSION=${VERSION} \
    SORTER_P115_HOURLY_LIMIT="200" \
    SORTER_P115_DAILY_LIMIT="1200" \
    PUID=1000 \
    PGID=1000 \
    GOMEMLIMIT=256MiB \
    GOGC=50
VOLUME ["/data", "/media"]
EXPOSE 5657
HEALTHCHECK --interval=30s --timeout=5s --retries=3 CMD PORT="${SORTER_LISTEN##*:}"; wget -qO- "http://127.0.0.1:${PORT:-5657}/api/v1/health" >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/loom-sorter-entrypoint.sh"]
