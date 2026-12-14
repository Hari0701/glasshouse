#!/bin/sh
# Starts the one process this image needs: the Go API server, talking to
# the Rust storage engine in-process via cgo/FFI (no gRPC, no second
# process to start or wait on — see docker/Dockerfile and
# server/ffistore/README.md).
set -e

DATA_DIR="${GLASSHOUSE_DATA_DIR:-/var/lib/glasshouse}"
mkdir -p "$DATA_DIR"

WAL_PATH="$DATA_DIR/data.wal"
CATALOG_PATH="$DATA_DIR/catalog.json"
HTTP_PORT="${GLASSHOUSE_HTTP_PORT:-8080}"

echo "glasshouse: starting on 0.0.0.0:$HTTP_PORT (in-process storage, data in $DATA_DIR)"
exec /usr/local/bin/apiserver -store ffi -wal "$WAL_PATH" -catalog "$CATALOG_PATH" -http "0.0.0.0:$HTTP_PORT"
