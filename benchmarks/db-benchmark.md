# glasshouse vs SQLite vs PostgreSQL — v0.5/v0.6 performance work

Run on 2026-12-13. **glasshouse (gRPC)**: the real Rust storage server + real gRPC + the real Go SQL engine, talking over a network socket — the original v0.5 architecture. **glasshouse (in-process)**: the SAME Go SQL engine, but calling directly into the same Rust storage engine via cgo (`server/ffistore`) — no gRPC, no TCP, no serialization, no second process; added specifically because the original benchmark found the gRPC round trip was the dominant cost in every workload. SQLite: `modernc.org/sqlite` (pure Go, no cgo), a real on-disk file. PostgreSQL: a real local `postgres` 14 instance over a Unix socket. Reproduce with `go run ./server/cmd/benchmark` — see `benchmarks/README.md` for exact setup.

## Results

![benchmark chart](db-benchmark-chart.svg)

| Workload | glasshouse (gRPC) | glasshouse (in-process) | SQLite | PostgreSQL | Fastest |
|---|---|---|---|---|---|
| autocommit insert | 341 ops/sec | 428 ops/sec | 4500 ops/sec | 12822 ops/sec | PostgreSQL |
| batched transaction insert | 6143 ops/sec | 91090 ops/sec | 520958 ops/sec | 25555 ops/sec | SQLite |
| point lookup by primary key | 11650 ops/sec | 215851 ops/sec | 102216 ops/sec | 11533 ops/sec | glasshouse (in-process) |
| filtered full scan | 1145016 ops/sec | 2743672 ops/sec | 18129605 ops/sec | 6490691 ops/sec | SQLite |

## What each workload actually did

- **autocommit insert**: 500 individually-committed inserts
- **batched transaction insert**: 5000 inserts, one BEGIN/COMMIT
- **point lookup by primary key**: 500 random lookups into the 5000-row batch table
- **filtered full scan**: WHERE category = 'cat_0' over 5000 rows (no index on category)

## How much the in-process fix actually helped

| Workload | gRPC | in-process | speedup |
|---|---|---|---|
| autocommit insert | 341 ops/sec | 428 ops/sec | 1.3x |
| batched transaction insert | 6143 ops/sec | 91090 ops/sec | 14.8x |
| point lookup by primary key | 11650 ops/sec | 215851 ops/sec | 18.5x |
| filtered full scan | 1145016 ops/sec | 2743672 ops/sec | 2.4x |

## Limitations, stated honestly

- **The in-process mode isn't the deployed architecture.** It requires cgo and linking directly against the Rust library in the same process — real for local/embedded use, but the real client-server deployment (a remote storage server, multiple client processes) still needs gRPC. Both paths are kept; this isn't a replacement, it's an additional mode for when the network hop isn't actually needed.
- **Every autocommit insert still does two storage calls, not one** (a `Get` to check for a duplicate primary key, then the `Insert`) — a real correctness feature (the SQLite-comparison test in v0.3 caught a bug here), unaffected by the gRPC-vs-in-process choice since both calls now cost much less, but the two-calls-per-insert shape is unchanged.
- **No query planner cost-based optimization, still no secondary indexes.** The filtered-scan workload has no index to use on any of these systems for this specific query shape in glasshouse's case, so its full-scan cost is architectural, not something the in-process fix touches.
- **Single run, one machine.** These are single-run wall-clock numbers on the machine that built this report, not averaged over many runs or multiple machines — real variance exists that a single run doesn't capture. Treat the relative shape of the results as more meaningful than the exact ops/sec figures.
