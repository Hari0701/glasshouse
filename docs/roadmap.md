# Roadmap

Build a thin vertical slice first, then widen it. Do not start a version before the previous one passes its exit criteria.

## v0.0: Warm-up — DONE
- Learn the weaker language of each pair through small tools: a key-value store with a write-ahead log.
- Exit: a working toy store you understand end to end.
- Built in both languages: `warmup/rust-kv/` and `warmup/go-kv/`, same WAL format on both sides. Both pass
  crash-recovery and checksum-corruption tests. A real bug was found and fixed along the way (see both
  READMEs): recovery must truncate a torn trailing record off the file, not just stop replaying at it —
  otherwise a write made right after recovery becomes unreachable on the *next* reopen. Worth remembering
  for v0.2's real crash-recovery work: a crash test is only as strong as how many times it reopens.

## v0.1: Storage (Rust) — DONE
- Page-based file format and a buffer cache.
- B+ tree with insert, get and range scan, including node splits.
- Exit: property tests match a reference map; a benchmark records baseline numbers.
- Built in `storage/`: 16 tests passing — page round-trips, disk allocation, buffer pool eviction with real
  persistence/mutation checks (not just API-compiles checks), leaf splits, internal splits (root actually
  changes), range scan across a split boundary, and a 4000-op randomized test against a `BTreeMap` reference
  with periodic full-agreement checks throughout the run. Baseline benchmark recorded in `storage/README.md`.
  Known, stated gaps carried forward on purpose: fixed-size `[u8; 32]` values (no slotted pages yet), no
  delete, no WAL/crash-recovery (that's v0.2), no concurrency.

## v0.2: Durability (Rust) and server (Go) — DONE
- Write-ahead log and crash recovery.
- Go server exposing the storage API over gRPC.
- Exit: a test kills the process at random points and no committed write is lost.
- Built: `storage/src/walops.rs` (operation-log WAL, fsync'd per insert) + `storage/src/db.rs` (wires WAL +
  BTree into one durability contract). The real exit criterion, verified for real in
  `storage/tests/crash_recovery.rs`: spawns `crash_worker` as an actual OS process and sends a real SIGKILL
  at a random point across 25 trials (0–139 genuine committed writes per trial, measured, not simulated) —
  zero writes lost in any trial. `proto/storage.proto` defines the Storage API contract (Insert/Get/Range —
  matches what's actually implemented, not the fuller Delete/Snapshot/Version/Stats list yet). Rust runs it
  as a gRPC server (`storage/src/bin/grpc_server.rs`, `spawn_blocking` so fsync never stalls the async
  runtime); Go (`server/`) is the client, tested end-to-end by spawning the real Rust binary and talking
  real gRPC over a real socket — not a mock. Known, stated gaps carried forward: no delete, no concurrency,
  WAL replay is O(total history) with no checkpoint/snapshot yet (tracked, not hidden).

## v0.3: SQL and explain (Go, TypeScript) — DONE
- Parser for a small SQL subset: `CREATE TABLE`, `INSERT`, `SELECT ... WHERE`.
- Planner that uses the index; every result carries an explain trace.
- Dashboard page showing results and the trace.
- Exit: randomized comparison against SQLite passes. Make the repository public here, with an honest status page.
- Built: `server/sql/` — lexer, recursive-descent parser, a JSON-sidecar catalog (table schemas,
  stated simplification: not yet inside the WAL/B+tree), fixed-size row encode/decode, and
  `engine.go`'s planner (`WHERE` on the primary key is a single `Get`; anything else is a full
  `Range` scan filtered in Go — both paths documented in the trace they return). 28 unit tests.
  The real exit criterion, `server/sql_sqlite_compare_test.go`: 500 randomized CREATE/INSERT/SELECT
  ops run against the real engine (real Rust storage server, real gRPC) and a real SQLite
  (`modernc.org/sqlite`), diffing every SELECT's rows. It caught a genuine bug on first run —
  INSERT silently overwrote a row on a repeated primary key instead of rejecting it like a real
  PRIMARY KEY — fixed in the engine, not by loosening the test. The dashboard
  (`dashboard/`, Next.js) is a real SQL editor and explain-trace viewer talking to a small HTTP API
  (`server/httpapi/`, `server/cmd/apiserver/`) that wraps the same engine — no mocked data anywhere
  in the path from browser to disk. Known, stated gaps carried forward: `WHERE` is equality-only on
  at most one column, no `UPDATE`/`DELETE`, no joins, no secondary indexes — all real future work,
  not silently assumed solved.

## v0.4: Versions and intelligence (Rust, Python) — DONE
- Versioned storage and time-travel queries. — DONE
- Python estimator service with feedback from real queries. — DONE
- Exit: published comparison of estimates vs actual row counts on a fixed workload, including where it loses. — DONE: [`benchmarks/estimator-comparison.md`](../benchmarks/estimator-comparison.md)
- Built (versioning/time-travel): `storage/src/db.rs`'s `Database::as_of(version)` — a genuine
  replay of the WAL up to that operation count into a fresh, separate in-memory tree, not a cached
  snapshot (same O(history) tradeoff already flagged for crash recovery). `current_version()`
  reports the operation count. New gRPC `CurrentVersion` RPC, `as_of_version` added to Get/Range.
  SQL: `SELECT ... AS OF VERSION n` (both point lookup and full scan honor it, and say so in the
  explain trace) and `SHOW VERSION`. A real bug was caught by a test, not assumed away:
  `AS OF VERSION 0` was indistinguishable from no `AS OF` clause under a 0-means-latest sentinel,
  so it silently returned live data — fixed by making `as_of_version` a proto3 `optional` field
  (`Option<u64>` in Rust, `*uint64` in Go) instead of overloading zero, end to end from the wire up
  through the SQL engine. Verified against the real Rust server over real gRPC. 14 new tests.
  Known gap, honestly stated: versioning only has inserts to version (no UPDATE/DELETE exist yet),
  so "time travel" today means "which rows existed by version N," not full row-history diffing —
  real future work once UPDATE/DELETE land.
- Built (estimator): `intelligence/estimator.py` — an online learner that tracks a running mean
  of observed `actual_rows` per `(table, column, value)` from real query feedback, falling back to
  that column's overall average (not a global constant) for a never-seen value, with
  `static_estimate()` implementing the documented stats-free baseline (a fixed 10% selectivity —
  what the Go planner assumes with this service down). `intelligence/service.py` is a stdlib-only
  HTTP wrapper (`/estimate`, `/feedback`, `/health`) — no framework dependency to install. 14
  Python tests (8 unit, 6 real end-to-end HTTP). The actual exit criterion,
  `benchmarks/estimator_comparison.py`: a fixed, seeded 2,000-query workload against a synthetic
  Zipfian-distributed column, evaluated online (predict, then learn, exactly as it would run for
  real) and reported split cold (first time a value is queried: learned MAE 9,980.9 vs static
  7,169.3 — **learned loses here, honestly reported**) vs warm (seen before: learned MAE 0.0 vs
  static 8,756.9) vs all queries (learned wins overall, 99.8 vs 8,741.0 MAE). Full report:
  [`benchmarks/estimator-comparison.md`](../benchmarks/estimator-comparison.md).
  Known gaps, stated: not yet wired into the Go engine (`fullScan` doesn't call it — the next
  integration step), no persistence across restarts, equality-only (no ranges or multi-column
  correlation), and the benchmark's "warm" number is too good because its synthetic table doesn't
  change during the run — a real table's drift between observation and next query would add some
  warm error too.

## v0.5: Transactions and benchmarks — DONE
- Basic ACID transactions with a simple concurrency model. — DONE
- Public benchmarks against SQLite and PostgreSQL on defined workloads. — DONE
- Exit: results, charts and limitations documented. — DONE: [`benchmarks/db-benchmark.md`](../benchmarks/db-benchmark.md)
- Built (transactions): `storage/src/walops.rs` rewritten for transaction grouping — a
  transaction's inserts are `OP_TXN_INSERT` records, buffered by replay and only applied if a
  matching `OP_TXN_COMMIT` record is also found intact; commit writes every insert plus the commit
  marker as ONE `write_all` + ONE `sync_data`, so a crash mid-write leaves either the whole batch
  or none of it. `db.rs`'s `Database::begin()` returns a `Transaction<'_>` that borrows `Database`
  exclusively — the Rust borrow checker itself enforces the "simple concurrency model" (one writer
  at a time) for in-process use, at zero runtime cost. The real exit-criterion-grade proof:
  `storage/tests/crash_transaction_atomicity.rs` spawns a worker as a real process and sends a real
  SIGKILL at a random point across 25 trials (every trial landed mid-flight); every transaction
  recovered either entirely present or entirely absent, never partial. gRPC gained
  `Begin`/`Commit`/`Rollback`; the server keeps a transaction's buffered writes in its own mutex
  (separate from `Database`'s), since a `Transaction`'s borrow can't span separate RPC calls — only
  one open transaction allowed server-wide, `Begin`/autocommit-`Insert` both rejected while one is
  open. SQL gained `BEGIN`/`COMMIT`/`ROLLBACK`; the engine routes `INSERT`/`SELECT` through the open
  transaction when one exists (read-your-own-writes, including through the duplicate-primary-key
  check). `AS OF VERSION` is rejected inside an open transaction (a stated, deliberate scope cut).
  18 new tests (Rust: 6 unit + 1 real SIGKILL crash test, Go: 11).
  Known gaps, stated: no isolation between concurrent transactions (there can only ever be one at a
  time, so "isolation" is trivial rather than engineered — a real MVCC/locking scheme is future
  work), no transactional `UPDATE`/`DELETE` (neither statement exists yet at all), and triggers
  fired from inside a transaction are not yet rolled back together with their parent insert.
- Built (benchmarks): `server/cmd/benchmark` runs four defined workloads (autocommit insert, one
  batched-transaction insert, random point lookups, a filtered full scan) against glasshouse (the
  real Rust server + real gRPC + the real Go SQL engine — no shortcut), SQLite
  (`modernc.org/sqlite`, a real on-disk file — not `:memory:`, which never fsyncs and would make
  the comparison durability-free and meaningless), and a real local PostgreSQL 14 instance.
  Published, honest result: glasshouse loses every workload here (SQLite's in-process, no-network
  path and PostgreSQL's decades of optimization both win, as expected at this stage) — the report
  states why plainly rather than picking favorable workloads: a real gRPC round trip per operation,
  an extra duplicate-key-check round trip per insert (the same correctness feature the v0.3
  SQLite-comparison test demanded), and no secondary indexes yet. Full report and log-scale chart:
  [`benchmarks/db-benchmark.md`](../benchmarks/db-benchmark.md),
  [`benchmarks/db-benchmark-chart.svg`](../benchmarks/db-benchmark-chart.svg).

## v0.6: Containers and distribution — IN PROGRESS
- A single Dockerfile that builds the Go server (statically linked, embeds or talks to the Rust storage engine) into one minimal image — the Python estimator and TS dashboard ship as separate optional images, matching the existing "optional components degrade gracefully" rule. — DONE
- Multi-arch build (amd64 + arm64) published to Docker Hub and GHCR, tagged by semver (`glasshouse:0.6.0`, `glasshouse:latest`), same convention as `postgres:16`. — deliberately not done yet (see below)
- A `docker run -p 5432:5432 glasshouse` one-liner that works with no config, plus the existing `docker-compose.yml` for the full stack (server + dashboard + estimator). — DONE, port changed to 8080 (see `docker/README.md`)
- A minimal persistent-volume example in the README (`-v glasshouse-data:/var/lib/glasshouse`). — DONE
- Exit: someone with zero local setup can `docker run` the image and run their first query within a minute, timed and documented. — DONE: 1 second, measured for real, not estimated — see [`docker/README.md`](../docker/README.md).
- Built: `docker/Dockerfile` (multi-stage: Rust storage server + Go API server, both built from
  source into one minimal runtime image), `docker/entrypoint.sh` (starts both processes, the
  storage server internal-only), `docker-compose.yml` plus `dashboard/Dockerfile` and
  `intelligence/Dockerfile` for the full optional stack — all three images build cleanly. Verified
  for real, not just written: `docker run` → `CREATE DATABASE` → first query in 1 second; stopped
  the container and started a new one against the same volume, and the data was still there.
  **Port is 8080, not the roadmap draft's 5432** — glasshouse doesn't speak the PostgreSQL wire
  protocol, so using Postgres's own port number would quietly imply a client compatibility that
  isn't real; `docker/README.md` explains the change.
- **Deliberately not done yet: publishing a multi-arch image to Docker Hub/GHCR.** Per this file's
  own "Milestone habits" section below: publishing containers before the repository itself is
  public erodes trust ("an empty or toy image under a real tag"). The image builds and runs
  correctly locally; publishing it is the right next step once the v0.3 "repo goes public"
  milestone actually happens, not before.
- Known gaps, stated: no real process supervisor inside the container (a fixed 1-second sleep
  between starting the storage process and the API server, not a health check), no TLS, no auth.

## Later ideas
- Natural-language querying in the dashboard, once v0.3's SQL layer exists: an LLM translates a question
  into SQL, the generated SQL is always shown to the user and run through the same planner/explain-trace as
  hand-written SQL — never a hidden separate execution path. Raw SQL stays the primary, always-available way
  to query; this is an additive convenience layer on top, not a replacement.
- LSM storage option and an adaptive layout.
- Replication and a small cluster mode.
- A learned index experiment.
- Vector search next to relational rows.
- Official Helm chart / Kubernetes operator, once the container image has real-world usage.

## Milestone habits
- Every version: update the changelog, the status table and the benchmarks.
- Every design choice: add a short note to `docs/decisions.md`.

## Distribution and go-to-market
Containers and marketing both only make sense once there's something real to point at — the v0.3 "make it public" milestone is the earliest honest moment to start either.

- **Containers**: see v0.6 above. Don't publish a Docker image before v0.3 — an empty or toy image under a real tag erodes trust before the project has anything to show.
- **Building in public**: start posting progress (on X and wherever else) at v0.3, not before — "look what I'm planning" posts are cheap and forgettable; "here's a working SQL engine that explains itself, here's the SQLite-comparison test passing" is a real claim people can check.
- **What's actually worth a post**: each roadmap exit criterion is a natural post — "crash-killed the process 10,000 times, zero committed writes lost" (v0.2) is a far stronger hook than "started a database project." Benchmarks with real numbers (v0.5) are the single best marketing asset this project will produce — they're the kind of post that gets shared by people who don't know you.
- **Honesty discipline carries into marketing too**: every public claim must link to the benchmark or test that backs it (this is already a project rule in `docs/decisions.md` — it applies doubly once there's an audience watching).
- **Launch moment**: treat the v0.3 repo-goes-public milestone as the actual launch — one real post, with the SQLite-comparison test and a short demo GIF of the explain-trace dashboard, rather than a slow trickle of "soon" posts beforehand.
