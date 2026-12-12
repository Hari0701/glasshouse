#!/bin/sh
# Starts both of glasshouse's processes inside one container: the Rust
# storage server (internal only, never exposed outside the container) and
# the Go API server (the one thing a client actually talks to). A real
# two-binary system being made to look like "one database" from the
# outside, the same way `docker run postgres` hides Postgres's own internal
# background processes.
set -e

DATA_DIR="${GLASSHOUSE_DATA_DIR:-/var/lib/glasshouse}"
mkdir -p "$DATA_DIR"

WAL_PATH="$DATA_DIR/data.wal"
CATALOG_PATH="$DATA_DIR/catalog.json"
STORAGE_ADDR="127.0.0.1:50051"
HTTP_PORT="${GLASSHOUSE_HTTP_PORT:-8080}"

echo "glasshouse: starting storage engine (data in $DATA_DIR)"
/usr/local/bin/grpc_server "$WAL_PATH" "$STORAGE_ADDR" &
STORAGE_PID=$!
trap 'kill "$STORAGE_PID" 2>/dev/null' TERM INT

# A short, fixed wait rather than a real readiness poll: this is a stated
# simplification (no process supervisor, no health-checked startup
# ordering), not hidden — see docker/README.md's known-gaps section.
sleep 1

echo "glasshouse: starting API server on 0.0.0.0:$HTTP_PORT"
exec /usr/local/bin/apiserver -storage "$STORAGE_ADDR" -catalog "$CATALOG_PATH" -http "0.0.0.0:$HTTP_PORT"
