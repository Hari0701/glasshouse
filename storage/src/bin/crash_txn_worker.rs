//! The worker for v0.5's real transaction-atomicity crash test
//! (`tests/crash_transaction_atomicity.rs`): repeatedly begins a transaction
//! of `group_size` inserts, commits it, and prints `committed <g>` only
//! after that commit's single fsync has actually returned. The parent test
//! SIGKILLs this process at a random point and checks that every group it
//! never saw printed is either entirely present or entirely absent after
//! recovery — never partial, which is the whole point of batching a
//! transaction's writes into one atomic WAL write (see
//! storage/src/walops.rs's module doc comment).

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
    let mut args = env::args().skip(1);
    let wal_path = args.next().expect("usage: crash_txn_worker <wal_path> <group_size> <num_groups>");
    let group_size: u64 = args.next().expect("missing group_size").parse().expect("group_size must be a number");
    let num_groups: u64 = args.next().expect("missing num_groups").parse().expect("num_groups must be a number");

    let (mut db, _) = Database::open(&wal_path, 64)?;
    let stdout = io::stdout();
    let mut out = stdout.lock();

    for g in 0..num_groups {
        let mut txn = db.begin();
        for i in 0..group_size {
            let key = g * group_size + i;
            txn.insert(key, val(key));
        }
        txn.commit()?; // one fsync for the whole group
        writeln!(out, "committed {g}")?;
        out.flush()?;
    }
    Ok(())
}
