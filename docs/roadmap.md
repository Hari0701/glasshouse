# Roadmap

Build a thin vertical slice first, then widen it. Do not start a version before the previous one passes its exit criteria.

## v0.0: Warm-up (about 2 weeks)
- Learn the weaker language of each pair through small tools: a key-value store with a write-ahead log.
- Exit: a working toy store you understand end to end.

## v0.1: Storage (Rust)
- Page-based file format and a buffer cache.
- B+ tree with insert, get and range scan, including node splits.
- Exit: property tests match a reference map; a benchmark records baseline numbers.

## v0.2: Durability (Rust) and server (Go)
- Write-ahead log and crash recovery.
- Go server exposing the storage API over gRPC.
- Exit: a test kills the process at random points and no committed write is lost.

## v0.3: SQL and explain (Go, TypeScript)
- Parser for a small SQL subset: `CREATE TABLE`, `INSERT`, `SELECT ... WHERE`.
- Planner that uses the index; every result carries an explain trace.
- Dashboard page showing results and the trace.
- Exit: randomized comparison against SQLite passes. Make the repository public here, with an honest status page.

## v0.4: Versions and intelligence (Rust, Python)
- Versioned storage and time-travel queries.
- Python estimator service with feedback from real queries.
- Exit: published comparison of estimates vs actual row counts on a fixed workload, including where it loses.

## v0.5: Transactions and benchmarks
- Basic ACID transactions with a simple concurrency model.
- Public benchmarks against SQLite and PostgreSQL on defined workloads.
- Exit: results, charts and limitations documented.

## Later ideas
- LSM storage option and an adaptive layout.
- Replication and a small cluster mode.
- A learned index experiment.
- Vector search next to relational rows.

## Milestone habits
- Every version: update the changelog, the status table and the benchmarks.
- Every design choice: add a short note to `docs/decisions.md`.
