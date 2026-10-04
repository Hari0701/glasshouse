# storage — the real engine (v0.1)

This is the real thing, not a warm-up (that's `warmup/rust-kv`). v0.1 scope,
per `docs/roadmap.md`: a page-based file format, a buffer cache, and a B+ tree
supporting insert, get, range scan, and the node splits needed for insert.

**Not yet in scope** (tracked in the roadmap, not forgotten): delete, the WAL
and crash recovery (v0.2), concurrency/transactions (v0.5), variable-length
values (see the honest note at the top of `src/page.rs` — v0.1 uses fixed-size
`[u8; 32]` values on purpose, to focus on the page/cache/tree mechanics first).

## Layout

- `src/page.rs` — on-disk page format (leaf + internal), encode/decode.
- `src/disk.rs` — the only module allowed to touch the file directly: page
  allocation and raw read/write.
- `src/buffer.rs` — fixed-capacity buffer pool with LRU eviction over
  `disk.rs`. Everything above this talks in `PageId`s, never byte offsets.
- `src/btree.rs` — the B+ tree itself, on top of `buffer.rs`.
- `src/bin/bench.rs` — the baseline benchmark v0.1's exit criterion asks for.

## Test it

```bash
cargo test
```

16 tests: page encode/decode round-trips, disk allocation, buffer pool
eviction (including the two that actually matter — that an evicted dirty page
is persisted, and that a mutation through `get_mut` survives eviction, not
just that the API compiles), and the B+ tree itself: inserts across a leaf
split, across an internal split (two levels of splitting, so the root
actually changes), a range scan spanning a split boundary, and a 4000-operation
randomized test against a real `std::collections::BTreeMap` reference —
checked for full agreement periodically throughout the run, not only at the
end, since a bug that gets masked by a later overwrite would hide behind a
final-state-only check.

## Benchmark it

```bash
cargo run --release --bin bench -- 100000
```

Baseline recorded at commit time, n = 50,000, on the author's machine (numbers
will vary by machine — the point is having *a* number to compare future
versions against, not an absolute claim):

```
sequential insert : 57.26ms   (873,179 ops/sec)
random point get  : 79.23ms   (631,047 ops/sec)
full range scan   : 1.53ms    (32,725,190 rows/sec)
```
