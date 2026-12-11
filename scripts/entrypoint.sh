#!/bin/sh
set -eu

DATA_DIR="${SORTER_DATA_DIR:-/data}"
PUID="${PUID:-1000}"
PGID="${PGID:-1000}"

if [ "$(id -u)" = "0" ] && [ "$PUID" != "0" ]; then
  mkdir -p "$DATA_DIR" "$DATA_DIR/sorter"
  chown "${PUID}:${PGID}" "$DATA_DIR" "$DATA_DIR/sorter" 2>/dev/null || echo "warn: chown $DATA_DIR failed" >&2
  for f in "$DATA_DIR"/sorter/*; do
    [ -e "$f" ] && chown "${PUID}:${PGID}" "$f" 2>/dev/null || true
  done
  exec su-exec "${PUID}:${PGID}" /usr/local/bin/loom-sorter "$@"
fi

exec /usr/local/bin/loom-sorter "$@"
