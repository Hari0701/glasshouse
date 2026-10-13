//! A tiny worker process for the real crash test (`tests/crash_recovery.rs`).
//! Inserts keys 0..count sequentially, printing `ok <i>` and flushing stdout
//! immediately after each insert's WAL fsync completes. The parent test kills
//! this process (SIGKILL — no graceful shutdown, no chance to clean up) at a
//! random point and uses the last `ok <i>` line it saw as the durability
//! promise to check: that key must be recoverable after the kill, because its
//! print happening at all means the insert's fsync had already returned.
//!
//! A key being killed *before* its `ok` line is printed is expected to be
//! unpredictable (fine either way) — the test does not assert anything about
//! unprinted keys.

use std::env;
use std::io::{self, Write};
use storage::db::Database;
use storage::page::VALUE_SIZE;

fn val(n: u64) -> [u8; VALUE_SIZE] {
    let mut v = [0u8; VALUE_SIZE];
    v[0..8].copy_from_slice(&n.to_le_bytes());
    v
}

fn main() -> io::Result<()> {
    let wal_path = env::args().nth(1).expect("usage: crash_worker <wal_path> <count>");
    let count: u64 = env::args()
        .nth(2)
        .expect("usage: crash_worker <wal_path> <count>")
        .parse()
        .expect("count must be a number");

    let (mut db, _) = Database::open(&wal_path, 64)?;
    let stdout = io::stdout();
    let mut out = stdout.lock();

    for i in 0..count {
        db.insert(i, val(i))?; // returns only after the WAL fsync completes
        writeln!(out, "ok {i}")?;
        out.flush()?;
    }
    Ok(())
}
