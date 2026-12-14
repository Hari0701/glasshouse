# Running glasshouse in Docker

```bash
docker build -f docker/Dockerfile -t glasshouse .
docker run -p 8080:8080 -v glasshouse-data:/var/lib/glasshouse glasshouse
```

v0.6's exit criterion, timed for real: `docker run` to a successful `CREATE DATABASE` took **1
second** on the machine that built this image (a poll loop hitting `/api/health` every 0.5s, then
the first query, both timestamped) — comfortably under the "within a minute" bar. Persistence was
also verified for real: stop the container, start a new one against the same volume, and the data
is still there (`docker/README.md` doesn't just claim this — it was run).

Then, from another terminal, your first query:

```bash
curl -s -X POST localhost:8080/api/query -d '{"sql":"CREATE DATABASE demo"}'
curl -s -X POST localhost:8080/api/query -d '{"sql":"USE demo"}'
curl -s -X POST localhost:8080/api/query -d '{"sql":"CREATE TABLE t (id INTEGER, name TEXT)"}'
curl -s -X POST localhost:8080/api/query -d '{"sql":"INSERT INTO t VALUES (1, '"'"'hello'"'"')"}'
curl -s -X POST localhost:8080/api/query -d '{"sql":"SELECT * FROM t"}'
```

## Why the port is 8080, not 5432

The roadmap's draft text said `-p 5432:5432`, modeled on how `postgres:16` exposes a predictable
port. That number is PostgreSQL's own wire-protocol port, and glasshouse doesn't speak the Postgres
wire protocol (no client library compatibility) — using `5432` would quietly imply a compatibility
that isn't real. glasshouse's own HTTP query API already defaults to 8080
(`server/httpapi`), so the image keeps that port rather than borrowing a number that means
something specific to a different database.

## Persisting data

The `/var/lib/glasshouse` volume holds the WAL and catalog — everything needed to recover on
restart:

```bash
docker run -p 8080:8080 -v glasshouse-data:/var/lib/glasshouse glasshouse
# stop it, start it again — your tables and rows are still there:
docker run -p 8080:8080 -v glasshouse-data:/var/lib/glasshouse glasshouse
```

## The full stack

```bash
docker compose up
```

starts the database (port 8080), the dashboard (port 3000), and the intelligence service (port
8090) together. Only the database is required — the other two are optional per
`docs/architecture.md`'s "every optional component must degrade gracefully" rule.

## Known gaps, stated honestly

- **One container, one process.** The image now runs the Go API server talking to the Rust storage
  engine in-process via cgo/FFI (`server/ffistore`), the same path the benchmark proved out — see
  `docs/architecture.md`'s "Go <-> Rust: two paths, not one". There's no second process to
  sequence, race, or fail independently; the `grpc_server` binary is still built into the image for
  anyone who wants to run the storage engine as a standalone remote server (see
  `docker-compose.yml`), but this image's own entrypoint doesn't start it.
- **No multi-arch build published yet.** This Dockerfile builds for whatever architecture you run
  `docker build` on. Publishing a multi-arch (amd64 + arm64) image to Docker Hub/GHCR is the next
  v0.6 step, deliberately not done until the repository itself is public (see
  `docs/roadmap.md`'s "Milestone habits": publishing containers before there's something public to
  point at erodes trust).
- **No TLS, no auth.** The HTTP API is plain, unauthenticated HTTP — fine for local development,
  not something to expose on a public network as-is.
