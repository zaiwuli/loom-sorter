#!/bin/sh
set -eu

DATA_DIR="${SORTER_DATA_DIR:-/data}"
PUID="${PUID:-1000}"
PGID="${PGID:-1000}"

if [ "$(id -u)" = "0" ] && [ "$PUID" != "0" ]; then
  mkdir -p "$DATA_DIR/sorter" /work
  # Parent (shared with Loom) only needs traverse + top-level ownership, not a
  # recursive walk. Sorter state dirs get recursive chown so journal/WAL and
  # subdirectories created by earlier root runs become writable by PUID.
  chown "${PUID}:${PGID}" "$DATA_DIR" /work 2>/dev/null || echo "warn: chown $DATA_DIR failed" >&2
  for d in "$DATA_DIR/sorter" "$DATA_DIR/loom-sorter-data"; do
    [ -d "$d" ] && chown -R "${PUID}:${PGID}" "$d" 2>/dev/null || true
  done
  # Legacy layouts keep sorter.db at the base dir (see config resolution).
  for f in "$DATA_DIR"/sorter.db "$DATA_DIR"/sorter.db-wal "$DATA_DIR"/sorter.db-shm "$DATA_DIR"/*.key; do
    [ -e "$f" ] && chown "${PUID}:${PGID}" "$f" 2>/dev/null || true
  done
  exec su-exec "${PUID}:${PGID}" /usr/local/bin/loom-sorter "$@"
fi

exec /usr/local/bin/loom-sorter "$@"
