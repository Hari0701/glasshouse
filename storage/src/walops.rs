//! v0.2: an operation-log write-ahead log for the real engine.
//!
//! Design choice, stated honestly: this is a *logical* WAL (it logs the
//! operation — "insert this key/value" — not raw page bytes), not a physical
//! redo log over pages. That means recovery works by replaying every logged
//! operation into a fresh B+ tree from scratch, rather than patching specific
//! pages. Simpler to get right, at a real cost: recovery time is O(total
//! operations ever made), not O(operations since the last checkpoint). A
//! periodic checkpoint/snapshot that lets recovery skip already-applied
//! operations is real future work (tracked in `docs/roadmap.md`), not
//! forgotten — v0.2's scope is "no committed write is lost," not "recovery is
//! fast."
//!
//! Record format (same framing style as `warmup/*-kv`, extended with a
//! sequence number so recovery can report exactly how many operations were
//! replayed and from where):
//!   [1 byte op=0 (Insert)][8 bytes seq LE][8 bytes key LE][32 bytes value][4 bytes crc32 LE]
//! A record whose crc32 doesn't match (including one truncated by a crash
//! mid-write) stops replay at that point — that's "the crash caught this
//! write in flight," not a corruption error.

use crate::page::VALUE_SIZE;
use std::fs::{File, OpenOptions};
use std::io::{self, Read, Write};
use std::path::Path;

const OP_INSERT: u8 = 0;
const RECORD_LEN: usize = 1 + 8 + 8 + VALUE_SIZE + 4;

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

fn encode(seq: u64, key: u64, value: &[u8; VALUE_SIZE]) -> [u8; RECORD_LEN] {
    let mut buf = [0u8; RECORD_LEN];
    let mut off = 0;
    buf[off] = OP_INSERT;
    off += 1;
    buf[off..off + 8].copy_from_slice(&seq.to_le_bytes());
    off += 8;
    buf[off..off + 8].copy_from_slice(&key.to_le_bytes());
    off += 8;
    buf[off..off + VALUE_SIZE].copy_from_slice(value);
    off += VALUE_SIZE;
    let checksum = crc32(&buf[..off]);
    buf[off..off + 4].copy_from_slice(&checksum.to_le_bytes());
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
fn try_decode_one<R: Read>(r: &mut R) -> io::Result<Option<WalRecord>> {
    let whole = read_up_to(r, RECORD_LEN)?;
    if whole.len() != RECORD_LEN {
        return Ok(None);
    }
    if whole[0] != OP_INSERT {
        return Ok(None);
    }
    let body = &whole[..RECORD_LEN - 4];
    let stored_crc = u32::from_le_bytes(whole[RECORD_LEN - 4..].try_into().unwrap());
    if crc32(body) != stored_crc {
        return Ok(None);
    }
    let seq = u64::from_le_bytes(whole[1..9].try_into().unwrap());
    let key = u64::from_le_bytes(whole[9..17].try_into().unwrap());
    let mut value = [0u8; VALUE_SIZE];
    value.copy_from_slice(&whole[17..17 + VALUE_SIZE]);
    Ok(Some(WalRecord { seq, key, value }))
}

/// The operation log itself: append-only, fsync'd on every write.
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

    /// Replay every valid record from the start of the file, calling `apply`
    /// for each one in order. Returns (records replayed, stopped early due to
    /// a torn/corrupt trailing record). Also truncates any such trailing
    /// garbage off the file, and sets up sequence numbering to continue
    /// correctly from the last replayed record — see `warmup/rust-kv` for why
    /// this truncation step matters (a real bug was found and fixed there).
    pub fn replay<F: FnMut(&WalRecord)>(&mut self, mut apply: F) -> io::Result<(usize, bool)> {
        use std::io::{Seek, SeekFrom};
        self.file.seek(SeekFrom::Start(0))?;
        let mut replayed = 0usize;
        let mut last_seq = 0u64;
        let stopped_early;
        loop {
            let pos_before = self.file.stream_position()?;
            match try_decode_one(&mut self.file)? {
                Some(record) => {
                    last_seq = record.seq;
                    apply(&record);
                    replayed += 1;
                }
                None => {
                    let end = self.file.seek(SeekFrom::End(0))?;
                    stopped_early = end > pos_before;
                    if stopped_early {
                        self.file.set_len(pos_before)?;
                        self.file.seek(SeekFrom::Start(pos_before))?;
                    }
                    break;
                }
            }
        }
        self.file.seek(SeekFrom::End(0))?;
        self.next_seq = if replayed > 0 { last_seq + 1 } else { 0 };
        Ok((replayed, stopped_early))
    }

    /// Append one insert operation and fsync before returning. This is the
    /// durability boundary: once this returns `Ok`, the write survives a
    /// crash, full stop.
    pub fn append_insert(&mut self, key: u64, value: &[u8; VALUE_SIZE]) -> io::Result<u64> {
        let seq = self.next_seq;
        self.next_seq += 1;
        let record = encode(seq, key, value);
        self.file.write_all(&record)?;
        self.file.sync_data()?;
        Ok(seq)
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
}
