# server — Go side of the Storage API

Scope note, stated honestly: this is the Storage API **client**, not yet a SQL
server. Per `docs/architecture.md`, Go's eventual job is the SQL parser,
planner, and network-facing server for real clients — that's v0.3. Until
then, this package calls down into the real Rust gRPC storage server
(`storage/src/bin/grpc_server.rs`) and is tested by actually doing that: no
mocks, no in-process fakes.

## What's here

- `storagev1/` — generated gRPC/protobuf stubs from `../proto/storage.proto`
  (do not hand-edit; see that directory's own README to regenerate).
- `client.go` — a small typed wrapper: `Insert`, `Get`, `Range`.
- `client_test.go` — the real end-to-end test. It:
  1. Compiles the actual `grpc_server` Rust binary.
  2. Spawns it as a real child process, listening on a real TCP port.
  3. Connects this package's real gRPC client to it.
  4. Inserts thousands of keys, checks `Get` and ordered `Range` results, and
     confirms the server rejects a malformed request (wrong value length)
     over the wire — not just that this client is well-behaved.

## Run it

```bash
go test ./... -v
```

Needs the Rust toolchain on `PATH` (the test runs `cargo build` itself).
