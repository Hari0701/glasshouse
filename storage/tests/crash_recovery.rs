//! v0.2's real exit criterion: "a test kills the process at random points and
//! no committed write is lost." This spawns the actual `crash_worker` binary
//! as a separate OS process and sends it a real SIGKILL at a random moment —
//! not a simulated crash by truncating a file by hand (that's what the unit
//! tests in `walops.rs`/`db.rs` do; this is the end-to-end version).
//!
//! Unix-only (uses the `kill` command to send SIGKILL by pid). A Windows
//! equivalent is real future work, not silently assumed to already work —
//! noted in `docs/decisions.md`'s desktop-app section.

use std::io::{BufRead, BufReader};
use std::process::{Command, Stdio};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;
use std::time::Duration;
use storage::db::Database;
use storage::page::VALUE_SIZE;

fn val(n: u64) -> [u8; VALUE_SIZE] {
    let mut v = [0u8; VALUE_SIZE];
    v[0..8].copy_from_slice(&n.to_le_bytes());
    v
}

/// Tiny deterministic PRNG (xorshift64), seeded per-trial so failures are
/// reproducible by trial number without needing an external `rand` crate.
fn xorshift(seed: &mut u64) -> u64 {
    *seed ^= *seed << 13;
    *seed ^= *seed >> 7;
    *seed ^= *seed << 17;
    *seed
}

#[test]
fn killing_the_process_at_random_points_never_loses_a_committed_write() {
    let worker = env!("CARGO_BIN_EXE_crash_worker");
    let trials = 25;
    let count = 2000u64;
    let mut seed = 0xC0FF_EE11_u64;

    for trial in 0..trials {
        let mut wal_path = std::env::temp_dir();
        wal_path.push(format!("crash-recovery-trial-{trial}-{}.wal", std::process::id()));
        let mut pages_path = wal_path.clone();
        pages_path.set_extension("pages");
        let _ = std::fs::remove_file(&wal_path);
        let _ = std::fs::remove_file(&pages_path);

        let mut child = Command::new(worker)
            .arg(&wal_path)
            .arg(count.to_string())
            .stdout(Stdio::piped())
            .spawn()
            .expect("failed to spawn crash_worker");

        let last_seen = Arc::new(AtomicU64::new(0));
        let last_seen_reader = Arc::clone(&last_seen);
        let saw_any = Arc::new(std::sync::atomic::AtomicBool::new(false));
        let saw_any_reader = Arc::clone(&saw_any);
        let stdout = child.stdout.take().unwrap();
        let reader_handle = std::thread::spawn(move || {
            let reader = BufReader::new(stdout);
            for line in reader.lines().map_while(Result::ok) {
                if let Some(num) = line.strip_prefix("ok ").and_then(|s| s.parse::<u64>().ok()) {
                    last_seen_reader.store(num, Ordering::SeqCst);
                    saw_any_reader.store(true, Ordering::SeqCst);
                }
            }
        });

        // Random delay before killing, spanning from "before the first fsync
        // even completes" to "well into the run" (each insert's fsync costs
        // a few ms on typical disks, so a few hundred ms reaches hundreds of
        // commits). Sometimes the worker will have finished entirely before
        // we get to it, which is a fine trial too — it just exercises the
        // "clean exit" path instead.
        let delay_micros = xorshift(&mut seed) % 300_000; // 0..300ms
        std::thread::sleep(Duration::from_micros(delay_micros));

        let already_exited = matches!(child.try_wait(), Ok(Some(_)));
        if !already_exited {
            let pid = child.id();
            let _ = Command::new("kill").args(["-9", &pid.to_string()]).status();
        }
        let _ = child.wait();
        let _ = reader_handle.join();

        let last_committed = last_seen.load(Ordering::SeqCst);
        let saw_any_write = saw_any.load(Ordering::SeqCst);
        eprintln!(
            "trial {trial}: killed after {delay_micros}us, already_exited={already_exited}, \
             last committed key seen = {}",
            if saw_any_write { last_committed.to_string() } else { "none".to_string() }
        );

        // Recover and check every key the worker told us it had committed.
        let (mut db, info) = Database::open(&wal_path, 64).expect("recovery must not fail/panic");
        if saw_any_write {
            for key in 0..=last_committed {
                assert_eq!(
                    db.get(key).unwrap(),
                    Some(val(key)),
                    "trial {trial}: key {key} was acknowledged (printed) by the worker \
                     before it was killed, but is missing after recovery — a committed \
                     write was lost. (killed after seeing up to key {last_committed}, \
                     stopped_early={})",
                    info.stopped_early
                );
            }
        }

        let _ = std::fs::remove_file(&wal_path);
        let _ = std::fs::remove_file(&pages_path);
    }
}
