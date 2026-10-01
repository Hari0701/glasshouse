# go-kv — v0.0 warm-up (Go side)

The Go half of the v0.0 warm-up: the same toy key-value-store-with-a-WAL idea
as `warmup/rust-kv`, built independently to learn Go, not to share code with
the Rust version. The on-disk WAL format is deliberately identical (see the
package doc comment in `kvstore.go`), which is a nice side effect of using the
same well-known checksum, not a goal in itself.

## Run it

```bash
go run ./cmd/go-kv my.wal
> put name hariharan
ok
> get name
hariharan
> quit
```

Run it again with the same path and it replays the WAL — `get name` still works.

## Test it

```bash
go test ./... -v
```

Includes the same two tests that matter: recovery after a simulated crash
mid-write, and a checksum catching bit-flip corruption. The crash test also
reopens the store a *third* time after writing past the recovered point —
that extra reopen is what actually caught a real bug during development:
recovery wasn't truncating the torn trailing garbage, so a write made right
after recovery landed *after* the garbage and became unreachable on the next
open. Fixed by truncating the WAL back to the last valid record boundary as
part of recovery, in both the Go and Rust versions.
