//! v0.0 warm-up toy: a key-value store backed by a write-ahead log (WAL).
//!
//! This is deliberately small and is NOT the real storage engine (that's `storage/`,
//! starting at v0.1 with a page-based B+ tree). The point of this crate is to learn,
//! end to end, in a single afternoon:
//!   - why every write needs to hit disk (fsync) before it's acknowledged
//!   - how a WAL record format has to defend itself against a crash mid-write
//!   - how recovery replays the log to rebuild in-memory state
//!
//! Format of one WAL record on disk:
//!   [1 byte op][4 bytes key_len][key bytes][4 bytes value_len][value bytes][4 bytes crc32]
//! `op` is 0 for Put and 1 for Delete. A Delete record omits value_len/value (value_len
//! field is written as 0 and not followed by bytes) to keep the format uniform to parse.
//! The crc32 covers everything before it; on replay, a record whose crc32 doesn't match
//! (including a record truncated by a crash before it finished writing) stops replay —
//! it is treated as "the crash caught this write in flight," not a corruption error.

use std::collections::HashMap;
use std::fs::{File, OpenOptions};
use std::io::{self, Read, Seek, SeekFrom, Write};
use std::path::Path;

const OP_PUT: u8 = 0;
const OP_DELETE: u8 = 1;

/// A tiny, dependency-free CRC32 (the standard IEEE polynomial), computed via a
/// 256-entry table built at first use. Good enough to catch torn writes; not meant
/// to be cryptographically strong.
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

enum Record {
    Put { key: Vec<u8>, value: Vec<u8> },
    Delete { key: Vec<u8> },
}

impl Record {
    /// Serialize this record, including its trailing crc32, ready to append to the WAL.
    fn encode(&self) -> Vec<u8> {
        let mut body = Vec::new();
        match self {
            Record::Put { key, value } => {
                body.push(OP_PUT);
                body.extend_from_slice(&(key.len() as u32).to_le_bytes());
                body.extend_from_slice(key);
                body.extend_from_slice(&(value.len() as u32).to_le_bytes());
                body.extend_from_slice(value);
            }
            Record::Delete { key } => {
                body.push(OP_DELETE);
                body.extend_from_slice(&(key.len() as u32).to_le_bytes());
                body.extend_from_slice(key);
                body.extend_from_slice(&0u32.to_le_bytes()); // value_len = 0, no value bytes
            }
        }
        let checksum = crc32(&body);
        body.extend_from_slice(&checksum.to_le_bytes());
        body
    }
}

/// Read exactly `n` bytes, or fewer if the file ends first (a crash can truncate a
/// record mid-write). Returns `Ok(None)` on a clean end-of-file with zero bytes read,
/// and `Ok(Some(buf))` with `buf.len() < n` for a torn/truncated read.
fn read_up_to<R: Read>(r: &mut R, n: usize) -> io::Result<Option<Vec<u8>>> {
    let mut buf = vec![0u8; n];
    let mut read = 0;
    while read < n {
        match r.read(&mut buf[read..])? {
            0 => break,
            k => read += k,
        }
    }
    if read == 0 {
        Ok(None)
    } else {
        buf.truncate(read);
        Ok(Some(buf))
    }
}

/// Try to decode exactly one record starting at the file's current position.
/// Returns:
///   `Ok(Some(record))`   — a complete, checksum-valid record
///   `Ok(None)`           — end of file, or a torn/invalid record (crash mid-write);
///                          either way, replay should stop here
fn try_decode_one<R: Read>(r: &mut R) -> io::Result<Option<Record>> {
    let op = match read_up_to(r, 1)? {
        Some(b) if b.len() == 1 => b[0],
        _ => return Ok(None),
    };
    if op != OP_PUT && op != OP_DELETE {
        return Ok(None); // not a record we recognize -> treat as torn/corrupt, stop here
    }
    let key_len_bytes = match read_up_to(r, 4)? {
        Some(b) if b.len() == 4 => b,
        _ => return Ok(None),
    };
    let key_len = u32::from_le_bytes(key_len_bytes.try_into().unwrap()) as usize;
    let key = match read_up_to(r, key_len)? {
        Some(b) if b.len() == key_len => b,
        _ => return Ok(None),
    };
    let value_len_bytes = match read_up_to(r, 4)? {
        Some(b) if b.len() == 4 => b,
        _ => return Ok(None),
    };
    let value_len = u32::from_le_bytes(value_len_bytes.try_into().unwrap()) as usize;
    let value = if op == OP_PUT {
        match read_up_to(r, value_len)? {
            Some(b) if b.len() == value_len => b,
            _ => return Ok(None),
        }
    } else {
        Vec::new()
    };
    let crc_bytes = match read_up_to(r, 4)? {
        Some(b) if b.len() == 4 => b,
        _ => return Ok(None),
    };
    let stored_crc = u32::from_le_bytes(crc_bytes.try_into().unwrap());

    // Recompute the body exactly as encode() built it, to check the checksum.
    let mut body = Vec::new();
    body.push(op);
    body.extend_from_slice(&(key_len as u32).to_le_bytes());
    body.extend_from_slice(&key);
    body.extend_from_slice(&(value_len as u32).to_le_bytes());
    if op == OP_PUT {
        body.extend_from_slice(&value);
    }
    if crc32(&body) != stored_crc {
        return Ok(None); // checksum mismatch -> torn or corrupt, stop replay here
    }

    Ok(Some(if op == OP_PUT {
        Record::Put { key, value }
    } else {
        Record::Delete { key }
    }))
}

/// A key-value store: an in-memory map, kept durable by a write-ahead log.
/// Every `put`/`delete` appends a record to the WAL and fsyncs before returning,
/// so a crash immediately after a call returns can never lose that write.
pub struct KvStore {
    wal: File,
    map: HashMap<Vec<u8>, Vec<u8>>,
}

impl KvStore {
    /// Open (or create) the WAL at `path`, replaying every valid record to rebuild
    /// the in-memory map. Returns how many records were replayed and, separately,
    /// whether replay stopped early due to a torn/incomplete final record (which is
    /// the expected shape of "a crash happened mid-write," not an error).
    pub fn open<P: AsRef<Path>>(path: P) -> io::Result<(Self, usize, bool)> {
        let mut wal = OpenOptions::new()
            .create(true)
            .read(true)
            .append(true)
            .open(path)?;

        let mut map = HashMap::new();
        let mut replayed = 0usize;
        let stopped_early;

        // Read from the start for replay; we'll seek back to the end afterwards
        // since the file handle is opened in append mode for writes.
        wal.seek(SeekFrom::Start(0))?;
        loop {
            let pos_before = wal.stream_position()?;
            match try_decode_one(&mut wal)? {
                Some(Record::Put { key, value }) => {
                    map.insert(key, value);
                    replayed += 1;
                }
                Some(Record::Delete { key }) => {
                    map.remove(&key);
                    replayed += 1;
                }
                None => {
                    let end = wal.seek(SeekFrom::End(0))?;
                    stopped_early = end > pos_before;
                    if stopped_early {
                        // A torn/corrupt record is lingering garbage, not data:
                        // truncate back to the last valid record boundary.
                        // Otherwise a future append would land after the
                        // garbage, and the NEXT replay would stop at the
                        // garbage before ever reaching that new record.
                        wal.set_len(pos_before)?;
                        wal.seek(SeekFrom::Start(pos_before))?;
                    }
                    break;
                }
            }
        }
        wal.seek(SeekFrom::End(0))?;

        Ok((Self { wal, map }, replayed, stopped_early))
    }

    /// Insert or overwrite `key` with `value`. Durable once this returns `Ok`.
    pub fn put(&mut self, key: &[u8], value: &[u8]) -> io::Result<()> {
        let record = Record::Put {
            key: key.to_vec(),
            value: value.to_vec(),
        };
        self.wal.write_all(&record.encode())?;
        self.wal.sync_data()?; // the whole point: on disk before we return
        self.map.insert(key.to_vec(), value.to_vec());
        Ok(())
    }

    /// Remove `key`, if present. A no-op WAL append still happens (a delete of a
    /// nonexistent key is itself a fact worth recording for crash recovery).
    pub fn delete(&mut self, key: &[u8]) -> io::Result<()> {
        let record = Record::Delete { key: key.to_vec() };
        self.wal.write_all(&record.encode())?;
        self.wal.sync_data()?;
        self.map.remove(key);
        Ok(())
    }

    /// Read `key` from the in-memory map (never touches disk — the map is always
    /// kept in sync with the WAL by `put`/`delete`/`open`'s replay).
    pub fn get(&self, key: &[u8]) -> Option<&Vec<u8>> {
        self.map.get(key)
    }

    /// Number of live keys currently in the store.
    pub fn len(&self) -> usize {
        self.map.len()
    }

    pub fn is_empty(&self) -> bool {
        self.map.is_empty()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;

    fn tmp_path(name: &str) -> std::path::PathBuf {
        let mut p = std::env::temp_dir();
        p.push(format!("rust-kv-test-{name}-{}.wal", std::process::id()));
        let _ = fs::remove_file(&p);
        p
    }

    #[test]
    fn put_get_delete_roundtrip() {
        let path = tmp_path("roundtrip");
        let (mut kv, replayed, stopped_early) = KvStore::open(&path).unwrap();
        assert_eq!(replayed, 0);
        assert!(!stopped_early);

        kv.put(b"a", b"1").unwrap();
        kv.put(b"b", b"2").unwrap();
        assert_eq!(kv.get(b"a"), Some(&b"1".to_vec()));
        assert_eq!(kv.get(b"b"), Some(&b"2".to_vec()));
        assert_eq!(kv.len(), 2);

        kv.delete(b"a").unwrap();
        assert_eq!(kv.get(b"a"), None);
        assert_eq!(kv.len(), 1);

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn overwrite_keeps_latest_value() {
        let path = tmp_path("overwrite");
        let (mut kv, _, _) = KvStore::open(&path).unwrap();
        kv.put(b"k", b"first").unwrap();
        kv.put(b"k", b"second").unwrap();
        assert_eq!(kv.get(b"k"), Some(&b"second".to_vec()));
        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn replay_rebuilds_state_after_reopen() {
        let path = tmp_path("replay");
        {
            let (mut kv, _, _) = KvStore::open(&path).unwrap();
            kv.put(b"x", b"1").unwrap();
            kv.put(b"y", b"2").unwrap();
            kv.delete(b"x").unwrap();
            kv.put(b"z", b"3").unwrap();
        } // dropped: simulates process exit, WAL file remains on disk

        let (kv2, replayed, stopped_early) = KvStore::open(&path).unwrap();
        assert_eq!(replayed, 4); // put x, put y, delete x, put z
        assert!(!stopped_early);
        assert_eq!(kv2.get(b"x"), None);
        assert_eq!(kv2.get(b"y"), Some(&b"2".to_vec()));
        assert_eq!(kv2.get(b"z"), Some(&b"3".to_vec()));
        assert_eq!(kv2.len(), 2);

        fs::remove_file(&path).unwrap();
    }

    /// The crash test: write two good records, then truncate the file mid-way
    /// through what would have been a third record, simulating a crash that hit
    /// disk partway through a write. Recovery must restore exactly the first two
    /// records' effect and silently drop the torn one — not panic, not error.
    #[test]
    fn crash_mid_write_is_recovered_not_corrupted() {
        let path = tmp_path("crash");
        {
            let (mut kv, _, _) = KvStore::open(&path).unwrap();
            kv.put(b"good1", b"v1").unwrap();
            kv.put(b"good2", b"v2").unwrap();
        }

        // Simulate "the crash happened mid-write": append a few garbage/truncated
        // bytes that look like the start of a record but never complete.
        {
            use std::io::Write as _;
            let mut f = OpenOptions::new().append(true).open(&path).unwrap();
            // op=PUT, key_len=4, but then only 2 bytes of key follow -> torn record
            f.write_all(&[OP_PUT, 4, 0, 0, 0, b'h', b'i']).unwrap();
        }

        let (kv2, replayed, stopped_early) = KvStore::open(&path).unwrap();
        assert_eq!(replayed, 2);
        assert!(stopped_early, "replay should detect the torn trailing record");
        assert_eq!(kv2.get(b"good1"), Some(&b"v1".to_vec()));
        assert_eq!(kv2.get(b"good2"), Some(&b"v2".to_vec()));
        assert_eq!(kv2.len(), 2);

        // And the store must still be writable after a recovered-from crash —
        // and that write must survive yet another reopen (this is the part that
        // catches a recovery that forgot to truncate the torn garbage: without
        // truncation, good3's record lands after the garbage, and this next
        // open() would stop replay at the garbage before ever reaching it).
        drop(kv2);
        let (mut kv3, _, _) = KvStore::open(&path).unwrap();
        kv3.put(b"good3", b"v3").unwrap();
        assert_eq!(kv3.get(b"good3"), Some(&b"v3".to_vec()));
        drop(kv3);

        let (kv4, replayed4, stopped_early4) = KvStore::open(&path).unwrap();
        assert_eq!(replayed4, 3, "good1, good2, good3 — the garbage must be gone");
        assert!(!stopped_early4, "recovery should have truncated the torn record");
        assert_eq!(kv4.get(b"good3"), Some(&b"v3".to_vec()));

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn checksum_catches_bitflip_corruption() {
        let path = tmp_path("bitflip");
        {
            let (mut kv, _, _) = KvStore::open(&path).unwrap();
            kv.put(b"only", b"value").unwrap();
        }

        // Flip a byte inside the already-written record (simulates disk bit rot,
        // not a crash) and confirm the checksum catches it rather than silently
        // reading back the wrong value.
        {
            use std::io::{Seek as _, Write as _};
            let mut f = OpenOptions::new().write(true).open(&path).unwrap();
            f.seek(SeekFrom::Start(6)).unwrap(); // inside the key/value payload
            f.write_all(&[0xFF]).unwrap();
        }

        let (kv2, replayed, stopped_early) = KvStore::open(&path).unwrap();
        assert_eq!(replayed, 0, "a corrupted record must not be trusted");
        assert!(stopped_early);
        assert_eq!(kv2.get(b"only"), None);

        fs::remove_file(&path).unwrap();
    }
}
