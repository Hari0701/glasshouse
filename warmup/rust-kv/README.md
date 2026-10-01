# rust-kv — v0.0 warm-up

Not the real storage engine. A small, from-scratch key-value store backed by a
write-ahead log, built to learn — end to end, in one sitting — the ideas the real
`storage/` crate (starting at v0.1) will need for real: durable writes (fsync
before acknowledging), a WAL record format that defends itself against a crash
mid-write, and recovery that replays the log to rebuild state.

## Run it

```bash
cargo run -- my.wal
> put name hariharan
ok
> get name
hariharan
> quit
```

Run it again with the same path and it replays the WAL — `get name` still works.

## Try the crash-recovery behavior

Kill the process (Ctrl+C) right after a `put`, or just inspect: the tests in
`src/lib.rs` simulate a crash by truncating a record mid-write and confirm
recovery drops only the torn trailing record, not the good ones before it, and
that a bit-flip in an already-written record is caught by its checksum rather
than silently read back wrong.

```bash
cargo test
```

A real bug was caught this way during development: recovery stopped replay at
a torn record but never truncated it off the file, so a write made right after
recovery landed *after* the leftover garbage and became unreachable on the
*next* reopen. The fix: recovery truncates the WAL back to the last valid
record boundary. The test that catches this reopens the store a third time
after writing past the recovered point — worth keeping in mind for the real
engine: a crash test is only as good as how many times it reopens.

## What this does NOT do (on purpose — that's the point of a warm-up)

No B+ tree, no page cache, no concurrent access, no compaction, no real crash
test harness (the real one in v0.2 kills the actual process at random points,
not just truncates a file by hand). Exit criterion for this warm-up is just:
you understand, end to end, why every line of `lib.rs` is there.
