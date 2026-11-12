# dashboard

The v0.3 "query-writing surface" from `docs/architecture.md`: a raw SQL editor and explain-trace
viewer, talking to the real engine over the Dashboard API (`server/httpapi`), not a mock.

Natural-language querying (an LLM translating a question into SQL) is a v0.4+ addition on top of
this editor, per `docs/architecture.md` — raw SQL stays the primary, always-available path.

## Running it

You need the real storage server and the Go API server running first:

```bash
# from the repo root
cargo build --bin grpc_server --manifest-path storage/Cargo.toml
./storage/target/debug/grpc_server /tmp/glasshouse.wal 127.0.0.1:50051

# in another terminal
cd server
go build -o /tmp/apiserver ./cmd/apiserver
/tmp/apiserver -storage 127.0.0.1:50051 -catalog /tmp/glasshouse-catalog.json -http 127.0.0.1:8080
```

Then, in a third terminal:

```bash
cd dashboard
npm install
npm run dev
```

`NEXT_PUBLIC_API_URL` (default `http://127.0.0.1:8080`) points the dashboard at the API server;
set it in `.env.local` if you changed `-http` above.

## What it does

- A SQL textarea (`CREATE TABLE`, `INSERT`, `SELECT ... WHERE` — the v0.3 parser's subset) with
  a run button and a few one-click examples.
- Every `SELECT` result shows its explain trace underneath: whether it was a point lookup by
  primary key or a full table scan, how many rows were examined vs. returned. Nothing the engine
  does is hidden — that's the whole point of the trace existing.
- A local history of what you've run, click to reload a past statement.

## What it is not (yet)

- No time-travel/diff views, no live cache/WAL/compaction metrics, no natural-language query box —
  all later roadmap items (v0.4+), noted here so the gap is explicit rather than silently assumed.
