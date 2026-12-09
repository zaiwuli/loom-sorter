# syntax=docker/dockerfile:1

FROM node:22-alpine AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci --no-audit --no-fund 2>/dev/null || npm install --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM golang:1.24-alpine AS go-builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
COPY web/embed.go ./web/embed.go
COPY --from=web-builder /src/web/dist ./web/dist
ARG VERSION=1.0.0
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/loom-sorter ./cmd/loom-sorter

FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata
WORKDIR /app
COPY --from=go-builder /out/loom-sorter /usr/local/bin/loom-sorter
VOLUME ["/data", "/media"]
EXPOSE 5657
ENV SORTER_LISTEN=":5657" \
    SORTER_DATA_DIR="/data" \
    SORTER_MEDIA_ROOT="/media" \
    SORTER_WORK_DIR="/work" \
    SORTER_P115_HOURLY_LIMIT="200" \
    SORTER_P115_DAILY_LIMIT="1200"
ENTRYPOINT ["/usr/local/bin/loom-sorter"]
