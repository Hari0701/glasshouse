# Glasshouse (working name)

A transparent data platform: it stores data, answers queries, and **shows its work**.

Every result comes with a trace of why it came back. Every change is versioned, so you can ask what the data looked like at any earlier moment. A learned component estimates query costs, and a live dashboard shows what the engine is doing.

## Status (honest, as of v0.6)

This is a real, working, small relational engine — not a prototype sketch. What's actually built,
each claim linked to the test that backs it:

- **A real storage engine** (`storage/`): on-disk pages, an LRU buffer cache, a B+ tree with
  splits. [`storage/src/bin/bench.rs`](storage/src/bin/bench.rs): ~873K inserts/sec, ~631K random
  gets/sec on the author's machine.
- **Crash-safe writes, verified for real**: a write-ahead log, and a test that spawns the engine as
  a real OS process and sends it a real `SIGKILL` at a random point, 25 trials, 0–139 genuine
  committed writes per trial — zero writes lost, ever.
  [`storage/tests/crash_recovery.rs`](storage/tests/crash_recovery.rs).
- **Real ACID transactions**: `BEGIN`/`COMMIT`/`ROLLBACK`, proven atomic the same way — a real
  SIGKILL at a random point, mid-transaction, across 25 trials; every transaction recovered either
  entirely present or entirely absent, never partial.
  [`storage/tests/crash_transaction_atomicity.rs`](storage/tests/crash_transaction_atomicity.rs).
- **A real gRPC server and client** (Rust server, Go client), tested end-to-end over a real TCP
  socket, not a mock. [`server/client_test.go`](server/client_test.go).
- **A small SQL layer** (`server/sql/`): databases, tables, triggers, `INSERT`/`SELECT ... WHERE`,
  time-travel (`SELECT ... AS OF VERSION n`), and an explain trace on every query result saying
  exactly how it was executed.
- **Checked against real SQLite**, not just against itself: 500 randomized operations, same
  sequence, both engines, every `SELECT` diffed row-for-row.
  [`server/sql_sqlite_compare_test.go`](server/sql_sqlite_compare_test.go) — this is the test that
  caught a real primary-key bug before anyone outside this repo ever saw it.
- **A learned row-count estimator** (`intelligence/`), published honestly against a static
  baseline — it loses on cold-start queries and wins overall, both reported, not cherry-picked.
  [`benchmarks/estimator-comparison.md`](benchmarks/estimator-comparison.md).
- **Published benchmarks against SQLite and PostgreSQL** on four defined workloads — glasshouse
  loses every one of them right now, and the report says exactly why.
  [`benchmarks/db-benchmark.md`](benchmarks/db-benchmark.md).
- **A dashboard** (`dashboard/`): a real SQL editor and explain-trace viewer, talking to the real
  engine over a small HTTP API (`server/httpapi/`) — no mocked data in that path.
- **A single Docker image** (`docker/`): both processes (storage + API server), one `docker run`
  away — see "Running it" below.

What isn't built yet, so nobody has to guess: no `UPDATE`/`DELETE`, no joins, no secondary indexes,
no replication, no concurrent transactions (only one at a time). These are the next roadmap
versions ([docs/roadmap.md](docs/roadmap.md)), not silently-assumed-solved gaps.

## Running it

```bash
docker build -f docker/Dockerfile -t glasshouse .
docker run -p 8080:8080 -v glasshouse-data:/var/lib/glasshouse glasshouse
```

See [docker/README.md](docker/README.md) for your first query, why the port is 8080 (not
PostgreSQL's 5432), and the full stack via `docker compose up`.

## The claim

Most databases are black boxes. Glasshouse is built so you can see inside:

1. **Explain everything.** Each query returns rows plus a trace of the pages, indexes and plan steps that produced them.
2. **Time travel.** All changes are versioned. Query or diff any earlier state.
3. **Learned planner.** A Python service learns row-count estimates from real queries, and the system reports honestly when it beats a static guess.
4. **Live visibility.** A dashboard shows the cache, write-ahead log and compaction as they happen.

## Why several languages

Each layer has different needs, so each uses the language that fits it. See [docs/architecture.md](docs/architecture.md).

| Layer | Language |
|---|---|
| Storage engine | Rust |
| Server, SQL and cluster layer | Go |
| Estimation and advice | Python |
| Dashboard and explain view | TypeScript (Next.js) |

## What this is not

- Not a replacement for PostgreSQL, MySQL or ClickHouse.
- Not production-ready. The goal is a clear, correct, well-explained engine that is better at one thing: being understandable and inspectable.

## Docs

- [docs/architecture.md](docs/architecture.md): components, boundaries and contracts
- [docs/roadmap.md](docs/roadmap.md): versions, tasks and exit criteria
- [docs/decisions.md](docs/decisions.md): open decisions, risks and alternatives

## Principles

- Correctness before speed. A database that loses data loses all trust.
- Measure honestly, and publish results where we lose too.
- Keep each component small and documented, so people can contribute without knowing every language.
- Build a thin vertical slice first, then widen it.
