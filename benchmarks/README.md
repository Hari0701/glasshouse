# benchmarks

- `estimator_comparison.py` / `estimator-comparison.md`: v0.4's exit criterion (learned vs static
  row-count estimates).
- `db-benchmark.md` / `db-benchmark-chart.svg`: v0.5's exit criterion (glasshouse vs SQLite vs
  PostgreSQL on four defined workloads). Produced by `server/cmd/benchmark`.

## Running the database benchmark

You need `cargo` (to build the real storage server) and a reachable PostgreSQL. The published
numbers were produced against a throwaway, isolated PostgreSQL 14 instance — not any existing
system database — set up like this:

```bash
PGBIN=/opt/homebrew/opt/postgresql@14/bin   # wherever your postgresql install actually is
PGDATA=/tmp/glasshouse_bench_pgdata
"$PGBIN/initdb" -D "$PGDATA" -U bench --auth=trust
"$PGBIN/pg_ctl" -D "$PGDATA" -o "-p 5544 -k /tmp" -l /tmp/glasshouse_bench_pg.log start
```

Then, from `server/`:

```bash
go run ./cmd/benchmark -pg-dsn "postgres://bench@127.0.0.1:5544/postgres?sslmode=disable"
```

This writes `benchmarks/db-benchmark.md` and `benchmarks/db-benchmark-chart.svg`.

Stop the throwaway Postgres instance when done:

```bash
"$PGBIN/pg_ctl" -D "$PGDATA" stop
rm -rf "$PGDATA"
```

## What the four workloads are

1. **Autocommit insert** — many individually-committed inserts (every write durably confirmed on
   its own, no batching).
2. **Batched transaction insert** — one `BEGIN`, many inserts, one `COMMIT`.
3. **Point lookup by primary key** — random lookups into the table workload 2 populated.
4. **Filtered full scan** — `WHERE category = ...` on a non-indexed column, over a freshly-loaded
   table.

SQLite uses a real on-disk file (not `:memory:`, which never calls `fsync` and would make the
comparison durability-free and meaningless against two systems that genuinely fsync every commit).
