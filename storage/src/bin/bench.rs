//! Baseline benchmark for v0.1's exit criterion: "a benchmark records
//! baseline numbers." No criterion crate — plain `Instant`, kept
//! dependency-free like the rest of this crate. These numbers are a
//! starting point to compare future versions against, not a performance
//! claim about anything else (see `docs/decisions.md`'s over-claiming rule).

use std::env;
use std::fs;
use std::time::Instant;
use storage::btree::BTree;
use storage::buffer::BufferPool;
use storage::disk::DiskManager;
use storage::page::VALUE_SIZE;

fn val(n: u64) -> [u8; VALUE_SIZE] {
    let mut v = [0u8; VALUE_SIZE];
    v[0..8].copy_from_slice(&n.to_le_bytes());
    v
}

fn main() {
    let n: u64 = env::args()
        .nth(1)
        .and_then(|s| s.parse().ok())
        .unwrap_or(100_000);

    let mut path = env::temp_dir();
    path.push(format!("storage-bench-{}.db", std::process::id()));
    let _ = fs::remove_file(&path);

    let dm = DiskManager::open(&path).unwrap();
    let pool = BufferPool::new(dm, 256); // small-ish pool: forces real eviction under load
    let mut tree = BTree::create(pool).unwrap();

    // Sequential insert.
    let start = Instant::now();
    for i in 0..n {
        tree.insert(i, val(i)).unwrap();
    }
    let insert_elapsed = start.elapsed();

    tree.flush().unwrap();

    // Random-order point reads (xorshift64, same deterministic generator the
    // test suite uses, so this is reproducible across runs).
    let mut seed: u64 = 0x5EED_1234;
    let mut next = move || {
        seed ^= seed << 13;
        seed ^= seed >> 7;
        seed ^= seed << 17;
        seed
    };
    let read_count = n.min(200_000);
    let start = Instant::now();
    let mut found = 0u64;
    for _ in 0..read_count {
        let key = next() % n;
        if tree.get(key).unwrap().is_some() {
            found += 1;
        }
    }
    let read_elapsed = start.elapsed();
    assert_eq!(found, read_count, "every inserted key must be found");

    // Full range scan.
    let start = Instant::now();
    let all = tree.range(0, n - 1).unwrap();
    let scan_elapsed = start.elapsed();
    assert_eq!(all.len() as u64, n);

    println!("storage v0.1 baseline — n = {n}");
    println!(
        "  sequential insert : {:>10.2?}  ({:.0} ops/sec)",
        insert_elapsed,
        n as f64 / insert_elapsed.as_secs_f64()
    );
    println!(
        "  random point get  : {:>10.2?}  ({:.0} ops/sec, {read_count} reads)",
        read_elapsed,
        read_count as f64 / read_elapsed.as_secs_f64()
    );
    println!(
        "  full range scan   : {:>10.2?}  ({:.0} rows/sec)",
        scan_elapsed,
        n as f64 / scan_elapsed.as_secs_f64()
    );

    let _ = fs::remove_file(&path);
}
