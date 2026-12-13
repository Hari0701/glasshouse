# ffistore — the in-process storage client

An alternative to `server.Client` (the gRPC one): this implements `sql.Store` by calling directly
into `storage/src/ffi.rs` via cgo — same process, same address space, no gRPC, no TCP, no
serialization, no second process.

## Why this exists

The published v0.5 benchmark (`benchmarks/db-benchmark.md`) found the gRPC round trip was the
dominant cost in every workload — glasshouse's SQL engine was talking to the Rust storage server
over a real network socket even for purely local use. SQLite wins mostly because it's embedded
(zero network hops), not because its underlying storage is fundamentally faster. This package gives
glasshouse the same option.

Re-benchmarked after adding it: 1.3x–18.5x faster depending on workload, and it actually **wins**
the point-lookup workload outright against both SQLite and PostgreSQL. See
`benchmarks/db-benchmark.md`'s "How much the in-process fix actually helped" section.

## Building

Requires the Rust storage engine's `cdylib` built first:

```bash
cd storage && cargo build --release --lib
```

Then any Go code that imports `glasshouse/server/ffistore` needs `CGO_ENABLED=1` (the default on
most setups) to build — `go build`/`go test` just work once the above `cargo build` has run.

## Usage

```go
store, err := ffistore.Open("/path/to/data.wal", 64) // bufferPoolCapacity
engine := sql.NewEngine(catalog, store)
```

`*ffistore.Store` satisfies `sql.Store` exactly like `*server.Client` does — the SQL engine doesn't
know or care which one it's talking to.

## What this is not

- Not the deployed client-server architecture. A remote storage server with multiple client
  processes still needs gRPC (`server.Client`) — this is for local/embedded use only, where the
  process boundary gRPC exists to cross isn't actually needed.
- Not a replacement for `server.Client` — both are kept, used for different deployment shapes.
