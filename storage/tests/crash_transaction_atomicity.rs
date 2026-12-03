//! v0.5's real exit criterion for "basic ACID transactions": a test kills
//! the process at random points, mid-transaction included, and every
//! transaction is either entirely present or entirely absent after
//! recovery — never partial. Same spirit as
//! `tests/crash_recovery.rs` (real SIGKILL on a real spawned process, not a
//! simulated crash), extended to prove atomicity across a *group* of writes,
//! not just durability of a single one.

use std::io::{BufRead, BufReader};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicI64, Ordering};
use std::sync::Arc;
use std::time::Duration;
use storage::db::Database;
use storage::page::VALUE_SIZE;

fn val(n: u64) -> [u8; VALUE_SIZE] {
    let mut v = [0u8; VALUE_SIZE];
    v[0..8].copy_from_slice(&n.to_le_bytes());
    v
}

fn xorshift(seed: &mut u64) -> u64 {
    *seed ^= *seed << 13;
    *seed ^= *seed >> 7;
    *seed ^= *seed << 17;
    *seed
}

#[test]
fn killing_mid_transaction_never_leaves_a_partial_commit() {
    let worker = env!("CARGO_BIN_EXE_crash_txn_worker");
    let trials = 25;
    let group_size = 7u64;
    let num_groups = 500u64;
    let mut seed = 0xFEED_BEEF_u64;

    let mut trials_with_an_in_flight_group = 0;

    for trial in 0..trials {
        let mut wal_path = std::env::temp_dir();
        wal_path.push(format!("crash-txn-trial-{trial}-{}.wal", std::process::id()));
        let mut pages_path = wal_path.clone();
        pages_path.set_extension("pages");
        let _ = std::fs::remove_file(&wal_path);
        let _ = std::fs::remove_file(&pages_path);

        let mut child = Command::new(worker)
            .arg(&wal_path)
            .arg(group_size.to_string())
            .arg(num_groups.to_string())
            .stdout(Stdio::piped())
            .spawn()
            .expect("failed to spawn crash_txn_worker");

        // -1 means "no group fully committed yet".
        let last_committed = Arc::new(AtomicI64::new(-1));
        let last_committed_reader = Arc::clone(&last_committed);
        let stdout = child.stdout.take().unwrap();
        let reader_handle = std::thread::spawn(move || {
            let reader = BufReader::new(stdout);
            for line in reader.lines().map_while(Result::ok) {
                if let Some(num) = line.strip_prefix("committed ").and_then(|s| s.parse::<i64>().ok()) {
                    last_committed_reader.store(num, Ordering::SeqCst);
                }
            }
        });

        // Wide enough to sometimes land mid-group (each group's commit is
        // one fsync, a few ms on typical disks; 500 groups of 7 gives
        // plenty of commit boundaries to land between, or inside).
        let delay_micros = xorshift(&mut seed) % 300_000;
        std::thread::sleep(Duration::from_micros(delay_micros));

        let already_exited = matches!(child.try_wait(), Ok(Some(_)));
        if !already_exited {
            let pid = child.id();
            let _ = Command::new("kill").args(["-9", &pid.to_string()]).status();
        }
        let _ = child.wait();
        let _ = reader_handle.join();

        let last_committed = last_committed.load(Ordering::SeqCst);
        eprintln!("trial {trial}: killed after {delay_micros}us, already_exited={already_exited}, last committed group = {last_committed}");

        let (mut db, info) = Database::open(&wal_path, 64).expect("recovery must not fail/panic");

        // Every group the worker told us it fully committed must be
        // entirely present.
        if last_committed >= 0 {
            for g in 0..=last_committed as u64 {
                for i in 0..group_size {
                    let key = g * group_size + i;
                    assert_eq!(
                        db.get(key).unwrap(),
                        Some(val(key)),
                        "trial {trial}: group {g} was printed as committed, but key {key} is \
                         missing after recovery — a committed transaction was lost \
                         (stopped_early={})",
                        info.stopped_early
                    );
                }
            }
        }

        // The critical atomicity check: the NEXT group (the one that may
        // have been in flight when the kill happened, since its "committed"
        // line hadn't been printed/seen yet) must be either entirely
        // present (we just didn't see its print in time — a real race
        // between the kill signal and the last stdout read, not a bug) or
        // entirely absent. A partial subset of its keys existing would mean
        // the "one write_all + one fsync per transaction" batching failed
        // to be atomic — exactly the bug this test exists to catch.
        let next_group = (last_committed + 1) as u64;
        if next_group < num_groups {
            trials_with_an_in_flight_group += 1;
            let present: Vec<bool> = (0..group_size)
                .map(|i| db.get(next_group * group_size + i).unwrap().is_some())
                .collect();
            let all_present = present.iter().all(|&p| p);
            let none_present = present.iter().all(|&p| !p);
            assert!(
                all_present || none_present,
                "trial {trial}: group {next_group} (not yet confirmed committed when killed) is \
                 PARTIALLY present: {present:?} — a transaction was torn in half, violating \
                 atomicity"
            );
        }

        let _ = std::fs::remove_file(&wal_path);
        let _ = std::fs::remove_file(&pages_path);
    }

    eprintln!(
        "{trials_with_an_in_flight_group} of {trials} trials actually exercised an in-flight \
         (not-yet-confirmed-committed) group at kill time"
    );
    assert!(
        trials_with_an_in_flight_group > 0,
        "the kill delay never landed before the worker finished all groups in any trial — \
         widen the delay or the workload, this test isn't exercising the crash path it claims to"
    );
}
