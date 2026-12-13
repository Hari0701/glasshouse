# Architecture

## Components

```
 TypeScript dashboard  <--HTTP/WebSocket-->  Go server  <--gRPC/Unix socket-->  Rust storage engine
                                                |
                                          gRPC (optional)
                                                |
                                         Python intelligence service
```

### Rust: storage engine
Pages on disk, buffer cache, B+ tree (LSM may be evaluated later), write-ahead log, crash recovery, snapshots and versions.

Why Rust: no garbage-collector pauses, precise control of memory, and compile-time safety for code where a bug loses data.

### Go: server and SQL layer
Network handling, connection management, SQL parser and planner, the explain trace, replication and scheduling later.

Why Go: simple concurrency with goroutines, a strong network library, easy to read and to ship as one binary.

### Python: intelligence service
Learned row-count estimation, anomaly detection and query advice. It is optional. If it is down, the Go planner falls back to static statistics.

Why Python: the data and ML tooling lives there, and it is the fastest place to experiment.

### TypeScript: dashboard
Query plans and traces, time travel and diff views, and live metrics for cache, log and compaction.
Also the query-writing surface: a raw SQL editor, plus a natural-language box that asks an LLM to translate
a question into SQL before running it — the generated SQL is always shown and run through the same planner
and explain-trace as hand-written SQL, never executed as a hidden second path. This needs the SQL layer
(v0.3) to exist first; the LLM translation step is additive on top of it, not a replacement for it.

Why TypeScript: the best fit for interactive visual explanation.

### Go ↔ Rust: two paths, not one

The diagram above shows gRPC — the real client-server path, needed when the storage server is
remote or serves multiple client processes. For local/embedded use, there is also an in-process
path: `server/ffistore` calls directly into the storage engine via cgo (`storage/src/ffi.rs`), same
process, same address space, no gRPC, no serialization. Added after the published v0.5 benchmark
found the gRPC round trip was the dominant cost in every workload — SQLite's speed advantage was
mostly "it's embedded," not "its engine is faster." Both paths implement the same `sql.Store`
interface, so the SQL engine itself doesn't know or care which one it's talking to. See
`server/ffistore/README.md` and `benchmarks/db-benchmark.md`'s in-process comparison.

## Contracts between components

- All cross-language interfaces are defined once in `proto/` (protobuf), and each language generates its code from there. This prevents drift.
- **Storage API (Rust, used by Go):** `Get`, `Put`, `Delete`, `Scan`, `Snapshot`, `Version`, `Stats`.
- **Estimator API (Python, used by Go):** `EstimateRows(table, predicate)` and `Feedback(table, predicate, actual_rows)`.
- **Dashboard API (Go):** HTTP for queries, WebSocket for live events.

## Repository layout (planned)

```
glasshouse/
  proto/          shared protobuf contracts
  storage/        Rust crate
  server/         Go module
  intelligence/   Python package
  dashboard/      Next.js app
  benchmarks/     reproducible scripts and results
  docs/
  docker-compose.yml
  Makefile        make demo, make test
```

## Testing strategy

- Storage: unit tests, then crash tests that kill the process mid-write and verify recovery.
- Engine: randomized tests that run the same operations on GlasshouseDB and on SQLite and compare results.
- Contracts: generated clients tested against each server.
- One command (`make demo`) starts the whole system locally.

## Design rules

- Process boundaries, not in-process foreign calls, between languages.
- Every optional component must degrade gracefully.
- Every claim in the README must link to a benchmark or test.
