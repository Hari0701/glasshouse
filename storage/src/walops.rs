//! An operation-log write-ahead log for the real engine, extended in v0.5
//! with transaction grouping.
//!
//! Design choice, stated honestly: this is a *logical* WAL (it logs the
//! operation — "insert this key/value" — not raw page bytes), not a physical
//! redo log over pages. That means recovery works by replaying every logged
//! operation into a fresh B+ tree from scratch, rather than patching specific
//! pages. Simpler to get right, at a real cost: recovery time is O(total
//! operations ever made), not O(operations since the last checkpoint). A
//! periodic checkpoint/snapshot that lets recovery skip already-applied
//! operations is real future work (tracked in `docs/roadmap.md`), not
//! forgotten.
//!
//! Record format (fixed length for every record kind, so the reader doesn't
//! need to branch on op before it knows how many bytes to read):
//!   [1 byte op][8 bytes seq LE][8 bytes txn_id LE][8 bytes key LE][VALUE_SIZE bytes value][4 bytes crc32 LE]
//! `txn_id` is 0 for an autocommit insert (applied immediately on replay).
//! `key`/`value` are zero-filled and unused on an `OP_TXN_COMMIT` record.
//!
//! Transaction atomicity, the real point of this file's v0.5 changes: a
//! transaction's inserts are written as `OP_TXN_INSERT` records, which
//! replay buffers per txn_id WITHOUT applying them, until (and unless) a
//! matching `OP_TXN_COMMIT` record is found. If replay ends — whether by a
//! torn/corrupt trailing record, or a clean EOF — before a transaction's
//! commit record ever appears, that transaction's buffered inserts are
//! simply discarded, and the file is truncated back to before its first
//! record, exactly as if it never happened (`rollback`, or a crash with the
//! transaction still open, produce the identical on-disk outcome: nothing).
//! Committing is a single `write_all` + one `sync_data` for the whole batch
//! (every insert record plus the commit record), so recovery after a crash
//! mid-write sees either the complete, valid batch or none of it — the
//! same "torn tail stops replay" mechanism that already protects single
//! autocommit records, extended to a whole batch.
//!
//! A record's `seq` is its *applied-operation* version number (what
//! `Database::current_version`/`AS OF VERSION` count), assigned only when
//! the operation is actually confirmed: immediately for an autocommit
//! insert, or at commit time (not buffer time) for a transaction's inserts
//! — so a rolled-back or crash-abandoned transaction consumes zero version
//! numbers, as if it never happened.

use crate::page::VALUE_SIZE;
use std::collections::HashMap;
use std::fs::{File, OpenOptions};
use std::io::{self, Read, Write};
use std::path::Path;

const OP_INSERT: u8 = 0;
const OP_TXN_INSERT: u8 = 1;
const OP_TXN_COMMIT: u8 = 2;
const RECORD_LEN: usize = 1 + 8 + 8 + 8 + VALUE_SIZE + 4;

fn crc32(bytes: &[u8]) -> u32 {
    fn table() -> [u32; 256] {
        let mut table = [0u32; 256];
        for i in 0..256u32 {
            let mut c = i;
            for _ in 0..8 {
                c = if c & 1 != 0 {
                    0xEDB8_8320 ^ (c >> 1)
                } else {
                    c >> 1
                };
            }
            table[i as usize] = c;
        }
        table
    }
    let table = table();
    let mut crc = 0xFFFF_FFFFu32;
    for &b in bytes {
        let idx = ((crc ^ b as u32) & 0xFF) as usize;
        crc = table[idx] ^ (crc >> 8);
    }
    crc ^ 0xFFFF_FFFF
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct WalRecord {
    pub seq: u64,
    pub key: u64,
    pub value: [u8; VALUE_SIZE],
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum DecodedOp {
    Insert { seq: u64, key: u64, value: [u8; VALUE_SIZE] },
    TxnInsert { seq: u64, txn_id: u64, key: u64, value: [u8; VALUE_SIZE] },
    TxnCommit { txn_id: u64 },
}

fn encode_into(buf: &mut [u8], op: u8, seq: u64, txn_id: u64, key: u64, value: &[u8; VALUE_SIZE]) {
    let mut off = 0;
    buf[off] = op;
    off += 1;
    buf[off..off + 8].copy_from_slice(&seq.to_le_bytes());
    off += 8;
    buf[off..off + 8].copy_from_slice(&txn_id.to_le_bytes());
    off += 8;
    buf[off..off + 8].copy_from_slice(&key.to_le_bytes());
    off += 8;
    buf[off..off + VALUE_SIZE].copy_from_slice(value);
    off += VALUE_SIZE;
    let checksum = crc32(&buf[..off]);
    buf[off..off + 4].copy_from_slice(&checksum.to_le_bytes());
}

fn encode(op: u8, seq: u64, txn_id: u64, key: u64, value: &[u8; VALUE_SIZE]) -> [u8; RECORD_LEN] {
    let mut buf = [0u8; RECORD_LEN];
    encode_into(&mut buf, op, seq, txn_id, key, value);
    buf
}

/// Read exactly `n` bytes, or fewer if the file ends first (a crash can
/// truncate a record mid-write).
fn read_up_to<R: Read>(r: &mut R, n: usize) -> io::Result<Vec<u8>> {
    let mut buf = vec![0u8; n];
    let mut read = 0;
    while read < n {
        match r.read(&mut buf[read..])? {
            0 => break,
            k => read += k,
        }
    }
    buf.truncate(read);
    Ok(buf)
}

/// Try to decode exactly one record. `Ok(None)` means end-of-file or a
/// torn/invalid record — either way, replay should stop here.
fn try_decode_one<R: Read>(r: &mut R) -> io::Result<Option<DecodedOp>> {
    let whole = read_up_to(r, RECORD_LEN)?;
    if whole.len() != RECORD_LEN {
        return Ok(None);
    }
    let op = whole[0];
    if op != OP_INSERT && op != OP_TXN_INSERT && op != OP_TXN_COMMIT {
        return Ok(None);
    }
    let body = &whole[..RECORD_LEN - 4];
    let stored_crc = u32::from_le_bytes(whole[RECORD_LEN - 4..].try_into().unwrap());
    if crc32(body) != stored_crc {
        return Ok(None);
    }
    let seq = u64::from_le_bytes(whole[1..9].try_into().unwrap());
    let txn_id = u64::from_le_bytes(whole[9..17].try_into().unwrap());
    let key = u64::from_le_bytes(whole[17..25].try_into().unwrap());
    let mut value = [0u8; VALUE_SIZE];
    value.copy_from_slice(&whole[25..25 + VALUE_SIZE]);
    Ok(Some(match op {
        OP_INSERT => DecodedOp::Insert { seq, key, value },
        OP_TXN_INSERT => DecodedOp::TxnInsert { seq, txn_id, key, value },
        _ => DecodedOp::TxnCommit { txn_id },
    }))
}

/// The operation log itself: append-only, fsync'd on every durable write
/// (a single autocommit insert, or a whole transaction's commit batch).
pub struct Wal {
    file: File,
    next_seq: u64,
}

impl Wal {
    /// Open (or create) the WAL at `path`. Does NOT replay it — call
    /// `replay` separately so the caller controls where replayed operations
    /// are applied (normally into a fresh `BTree`).
    pub fn open<P: AsRef<Path>>(path: P) -> io::Result<Self> {
        let file = OpenOptions::new()
            .create(true)
            .read(true)
            .append(true)
            .open(path)?;
        Ok(Self { file, next_seq: 0 })
    }

    /// Replay every confirmed record from the start of the file, calling
    /// `apply` for each one in order. An operation is "confirmed" if it's an
    /// autocommit insert, or a transaction insert whose matching commit
    /// record was also found intact. Returns (records replayed, stopped
    /// early due to a torn/corrupt trailing record OR an abandoned
    /// never-committed transaction). Truncates any such unconfirmed tail off
    /// the file, same as a torn record always has, and resumes sequence
    /// numbering from the last *applied* record only — an abandoned
    /// transaction's reserved seq numbers are never handed out again; they
    /// simply never existed as far as recovery is concerned.
    pub fn replay<F: FnMut(&WalRecord)>(&mut self, mut apply: F) -> io::Result<(usize, bool)> {
        use std::io::{Seek, SeekFrom};
        self.file.seek(SeekFrom::Start(0))?;
        let mut replayed = 0usize;
        let mut last_applied_seq: Option<u64> = None;
        // txn_id -> (file offset of its first record, buffered inserts not yet applied)
        let mut pending: HashMap<u64, (u64, Vec<WalRecord>)> = HashMap::new();
        let stopped_early;
        loop {
            let pos_before = self.file.stream_position()?;
            match try_decode_one(&mut self.file)? {
                Some(DecodedOp::Insert { seq, key, value }) => {
                    let record = WalRecord { seq, key, value };
                    last_applied_seq = Some(seq);
                    apply(&record);
                    replayed += 1;
                }
                Some(DecodedOp::TxnInsert { seq, txn_id, key, value }) => {
                    let entry = pending.entry(txn_id).or_insert_with(|| (pos_before, Vec::new()));
                    entry.1.push(WalRecord { seq, key, value });
                }
                Some(DecodedOp::TxnCommit { txn_id }) => {
                    if let Some((_, records)) = pending.remove(&txn_id) {
                        for record in &records {
                            last_applied_seq = Some(record.seq);
                            apply(record);
                            replayed += 1;
                        }
                    }
                    // A commit record for an unknown/already-handled txn_id
                    // is ignored, not an error — it cannot occur through
                    // this module's own API, but replay stays robust to it
                    // rather than panicking on a hand-crafted or corrupted-
                    // but-checksum-valid file.
                }
                None => {
                    let end = self.file.seek(SeekFrom::End(0))?;
                    let torn = end > pos_before;
                    // Truncate back to the earliest point that is still
                    // fully confirmed: either where the torn/corrupt bytes
                    // begin, or the start of the oldest still-pending
                    // (never-committed) transaction, whichever is earlier.
                    let mut truncate_to = pos_before;
                    for (offset, _) in pending.values() {
                        if *offset < truncate_to {
                            truncate_to = *offset;
                        }
                    }
                    stopped_early = torn || !pending.is_empty();
                    if stopped_early {
                        self.file.set_len(truncate_to)?;
                        self.file.seek(SeekFrom::Start(truncate_to))?;
                    }
                    break;
                }
            }
        }
        self.file.seek(SeekFrom::End(0))?;
        self.next_seq = last_applied_seq.map_or(0, |s| s + 1);
        Ok((replayed, stopped_early))
    }

    /// Append one autocommit insert operation and fsync before returning.
    /// This is the durability boundary: once this returns `Ok`, the write
    /// survives a crash, full stop.
    pub fn append_insert(&mut self, key: u64, value: &[u8; VALUE_SIZE]) -> io::Result<u64> {
        let seq = self.next_seq;
        self.next_seq += 1;
        let record = encode(OP_INSERT, seq, 0, key, value);
        self.file.write_all(&record)?;
        self.file.sync_data()?;
        Ok(seq)
    }

    /// Append a whole transaction's writes plus its commit marker as ONE
    /// `write_all` + ONE `sync_data` — the atomicity boundary for a
    /// transaction: once this returns `Ok`, every write in `writes` is
    /// durable; if it never returns `Ok` (crash mid-write), replay will see
    /// either all of it or none of it, never a partial subset (see this
    /// module's doc comment). Returns the seq numbers assigned to each
    /// write, in order.
    pub fn commit_transaction(&mut self, txn_id: u64, writes: &[(u64, [u8; VALUE_SIZE])]) -> io::Result<Vec<u64>> {
        let start_seq = self.next_seq;
        let mut seqs = Vec::with_capacity(writes.len());
        let mut batch = vec![0u8; RECORD_LEN * (writes.len() + 1)];
        for (i, (key, value)) in writes.iter().enumerate() {
            let seq = start_seq + i as u64;
            seqs.push(seq);
            encode_into(&mut batch[i * RECORD_LEN..(i + 1) * RECORD_LEN], OP_TXN_INSERT, seq, txn_id, *key, value);
        }
        let commit_off = writes.len() * RECORD_LEN;
        encode_into(
            &mut batch[commit_off..commit_off + RECORD_LEN],
            OP_TXN_COMMIT,
            start_seq + writes.len() as u64,
            txn_id,
            0,
            &[0u8; VALUE_SIZE],
        );
        self.file.write_all(&batch)?;
        self.file.sync_data()?;
        self.next_seq = start_seq + writes.len() as u64;
        Ok(seqs)
    }

    /// The number of operations ever durably applied (0 = empty). This is
    /// the "current version" for time-travel queries — see db.rs's
    /// `Database::as_of`.
    pub fn op_count(&self) -> u64 {
        self.next_seq
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;

    fn tmp_path(name: &str) -> std::path::PathBuf {
        let mut p = std::env::temp_dir();
        p.push(format!("storage-wal-test-{name}-{}.wal", std::process::id()));
        let _ = fs::remove_file(&p);
        p
    }

    fn val(b: u8) -> [u8; VALUE_SIZE] {
        let mut v = [0u8; VALUE_SIZE];
        v[0] = b;
        v
    }

    #[test]
    fn append_then_replay_recovers_all_records_in_order() {
        let path = tmp_path("replay");
        {
            let mut wal = Wal::open(&path).unwrap();
            wal.append_insert(1, &val(1)).unwrap();
            wal.append_insert(2, &val(2)).unwrap();
            wal.append_insert(1, &val(9)).unwrap(); // overwrite of key 1
        }

        let mut wal2 = Wal::open(&path).unwrap();
        let mut applied = Vec::new();
        let (replayed, stopped_early) = wal2.replay(|r| applied.push((r.key, r.value))).unwrap();
        assert_eq!(replayed, 3);
        assert!(!stopped_early);
        assert_eq!(applied, vec![(1, val(1)), (2, val(2)), (1, val(9))]);
    }

    #[test]
    fn torn_trailing_record_is_truncated_and_future_writes_survive_reopen() {
        let path = tmp_path("torn");
        {
            let mut wal = Wal::open(&path).unwrap();
            wal.append_insert(1, &val(1)).unwrap();
        }
        // Append garbage that looks like the start of a record but never completes.
        {
            let mut f = OpenOptions::new().append(true).open(&path).unwrap();
            f.write_all(&[OP_INSERT, 0, 0, 0, 0, 0, 0, 0, 0]).unwrap(); // op + partial seq
        }

        let mut wal2 = Wal::open(&path).unwrap();
        let (replayed, stopped_early) = wal2.replay(|_| {}).unwrap();
        assert_eq!(replayed, 1);
        assert!(stopped_early);

        // The real regression check (same class of bug found in the warm-up):
        // a write made right after this recovery must survive yet ANOTHER
        // reopen, proving the torn garbage was actually truncated off, not
        // just skipped over in memory.
        wal2.append_insert(2, &val(2)).unwrap();
        drop(wal2);

        let mut wal3 = Wal::open(&path).unwrap();
        let mut applied = Vec::new();
        let (replayed3, stopped_early3) = wal3.replay(|r| applied.push(r.key)).unwrap();
        assert_eq!(replayed3, 2, "the garbage must be gone, both real records present");
        assert!(!stopped_early3);
        assert_eq!(applied, vec![1, 2]);
    }

    #[test]
    fn bitflip_corruption_is_caught_by_checksum() {
        let path = tmp_path("bitflip");
        {
            let mut wal = Wal::open(&path).unwrap();
            wal.append_insert(1, &val(1)).unwrap();
        }
        {
            use std::io::{Seek, SeekFrom};
            let mut f = OpenOptions::new().write(true).open(&path).unwrap();
            f.seek(SeekFrom::Start(10)).unwrap(); // inside the key/value payload
            f.write_all(&[0xFF]).unwrap();
        }
        let mut wal2 = Wal::open(&path).unwrap();
        let (replayed, stopped_early) = wal2.replay(|_| {}).unwrap();
        assert_eq!(replayed, 0);
        assert!(stopped_early);
    }

    #[test]
    fn committed_transaction_applies_all_its_writes_atomically() {
        let path = tmp_path("txn-commit");
        {
            let mut wal = Wal::open(&path).unwrap();
            let seqs = wal
                .commit_transaction(42, &[(1, val(1)), (2, val(2)), (3, val(3))])
                .unwrap();
            assert_eq!(seqs, vec![0, 1, 2]);
        }

        let mut wal2 = Wal::open(&path).unwrap();
        let mut applied = Vec::new();
        let (replayed, stopped_early) = wal2.replay(|r| applied.push(r.key)).unwrap();
        assert_eq!(replayed, 3);
        assert!(!stopped_early);
        assert_eq!(applied, vec![1, 2, 3]);
        assert_eq!(wal2.op_count(), 3);
    }

    #[test]
    fn a_transaction_abandoned_before_its_commit_record_applies_nothing() {
        // Simulates a crash after the insert records were durably written
        // but before the commit record — hand-crafted here (bypassing the
        // normal single-write-call API) specifically to exercise this edge
        // case directly, the same way the original torn-tail test does.
        let path = tmp_path("txn-abandoned");
        {
            let mut wal = Wal::open(&path).unwrap();
            // One real committed operation first, so we can prove it survives.
            wal.append_insert(100, &val(100)).unwrap();
        }
        {
            let mut f = OpenOptions::new().append(true).open(&path).unwrap();
            // Two complete, valid OP_TXN_INSERT records for txn_id=7 — but
            // NO commit record ever follows, as if the process died right
            // there.
            let r1 = encode(OP_TXN_INSERT, 1, 7, 1, &val(1));
            let r2 = encode(OP_TXN_INSERT, 2, 7, 2, &val(2));
            f.write_all(&r1).unwrap();
            f.write_all(&r2).unwrap();
        }

        let mut wal2 = Wal::open(&path).unwrap();
        let mut applied = Vec::new();
        let (replayed, stopped_early) = wal2.replay(|r| applied.push(r.key)).unwrap();
        assert_eq!(replayed, 1, "only the real autocommit insert, none of the abandoned transaction");
        assert_eq!(applied, vec![100]);
        assert!(stopped_early);
        assert_eq!(wal2.op_count(), 1);

        // The real regression check: a write right after this recovery must
        // survive yet ANOTHER reopen, proving the abandoned transaction's
        // records were actually truncated off, not just skipped in memory.
        wal2.append_insert(200, &val(200)).unwrap();
        drop(wal2);

        let mut wal3 = Wal::open(&path).unwrap();
        let mut applied3 = Vec::new();
        let (replayed3, stopped_early3) = wal3.replay(|r| applied3.push(r.key)).unwrap();
        assert_eq!(replayed3, 2);
        assert!(!stopped_early3);
        assert_eq!(applied3, vec![100, 200]);
    }

    #[test]
    fn interleaved_autocommit_and_transaction_ops_replay_in_order() {
        let path = tmp_path("interleaved");
        {
            let mut wal = Wal::open(&path).unwrap();
            wal.append_insert(1, &val(1)).unwrap(); // seq 0
            wal.commit_transaction(5, &[(2, val(2)), (3, val(3))]).unwrap(); // seq 1, 2
            wal.append_insert(4, &val(4)).unwrap(); // seq 3
        }

        let mut wal2 = Wal::open(&path).unwrap();
        let mut applied = Vec::new();
        let (replayed, stopped_early) = wal2.replay(|r| applied.push((r.seq, r.key))).unwrap();
        assert_eq!(replayed, 4);
        assert!(!stopped_early);
        assert_eq!(applied, vec![(0, 1), (1, 2), (2, 3), (3, 4)]);
    }
}
