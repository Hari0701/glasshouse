# glasshouse vs SQLite vs PostgreSQL — v0.5 exit criterion

Run on 2026-12-13. glasshouse: the real Rust storage server + real gRPC + the real Go SQL engine — the identical path every other test in this repo uses, not a shortcut. SQLite: `modernc.org/sqlite` (pure Go, no cgo). PostgreSQL: a real local `postgres` 14 instance over a Unix socket (not a container, not a mock). Reproduce with `go run ./server/cmd/benchmark` — see `benchmarks/README.md` for exact setup.

## Results

![benchmark chart](db-benchmark-chart.svg)

| Workload | glasshouse | SQLite | PostgreSQL | Fastest |
|---|---|---|---|---|
| autocommit insert | 326 ops/sec | 3252 ops/sec | 15432 ops/sec | PostgreSQL |
| batched transaction insert | 6105 ops/sec | 521533 ops/sec | 25457 ops/sec | SQLite |
| point lookup by primary key | 11328 ops/sec | 118853 ops/sec | 13273 ops/sec | SQLite |
| filtered full scan | 1089780 ops/sec | 19154006 ops/sec | 10838158 ops/sec | SQLite |

## What each workload actually did

- **autocommit insert**: 500 individually-committed inserts
- **batched transaction insert**: 5000 inserts, one BEGIN/COMMIT
- **point lookup by primary key**: 500 random lookups into the 5000-row batch table
- **filtered full scan**: WHERE category = 'cat_0' over 5000 rows (no index on category)

## Limitations, stated honestly

- **glasshouse pays a real network round trip SQLite doesn't.** SQLite runs in-process; glasshouse's Go SQL engine talks to the Rust storage server over real gRPC (a Unix-socket-class round trip per operation, same as the real deployed architecture) — this is an honest architectural cost, not a bug, but it means a raw ops/sec comparison against an embedded database isn't apples-to-apples on connection overhead, even though both are real, measured numbers.
- **Every autocommit insert does an extra round trip.** glasshouse's SQL engine checks for a duplicate primary key with a `Get` before every `Insert` (see `server/sql/engine.go`'s `insertRow`) — a real correctness feature (the SQLite-comparison test in v0.3 caught a bug here), but it means every insert is two network calls, not one, on top of the fsync itself.
- **No query planner cost-based optimization.** The filtered-scan workload has no index to use on any of the three systems for this specific query shape in glasshouse's case (no secondary indexes exist yet at all), so its full-scan cost is architectural, not a missed optimization opportunity glasshouse could have taken here.
- **Single run, one machine.** These are single-run wall-clock numbers on the machine that built this report, not averaged over many runs or multiple machines — real variance exists that a single run doesn't capture. Treat the relative shape of the results (where glasshouse is close, and where it is far behind) as more meaningful than the exact ops/sec figures.
