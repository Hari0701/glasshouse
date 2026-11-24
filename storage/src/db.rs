//! `Database`: the WAL and the B+ tree wired together into one durability
//! contract. `insert` appends + fsyncs the operation to the WAL *before*
//! applying it to the in-memory tree, so `Ok(())` from `insert` is a real
//! promise: that write survives a crash immediately afterward, full stop.
//!
//! v0.2 design, stated honestly: the page file backing the B+ tree is treated
//! as disposable working state, not itself a durable source of truth — on
//! every `open`, a fresh in-memory tree is built by replaying the *entire*
//! WAL from scratch. This sidesteps needing to persist the B+ tree's root
//! page id (a gap flagged back in `btree.rs`'s v0.1 comments) at the cost of
//! replay time growing with total history, not just since the last
//! checkpoint. A snapshot/checkpoint step that lets recovery skip already-
//! durable state is real future work, tracked in `docs/roadmap.md`, not
//! silently assumed away.

use crate::btree::BTree;
use crate::buffer::BufferPool;
use crate::disk::DiskManager;
use crate::page::VALUE_SIZE;
use crate::walops::Wal;
use std::io;
use std::path::{Path, PathBuf};

pub struct Database {
    wal: Wal,
    tree: BTree,
    /// Kept so `as_of` can open its own independent read-only replay of the
    /// same WAL file (see `as_of` below) — opening the same path twice is
    /// safe here since both handles only ever read it.
    wal_path: PathBuf,
    /// The page file is rebuilt fresh on every open (see module docs) — kept
    /// around only so it gets cleaned up predictably, not reused across runs.
    _page_file_path: PathBuf,
}

/// How many operations were replayed from the WAL on open, and whether
/// replay stopped early due to a torn/corrupt trailing record (the expected
/// shape of "a crash happened mid-write," not an error).
pub struct RecoveryInfo {
    pub replayed: usize,
    pub stopped_early: bool,
}

impl Database {
    /// Open (or create) a database at `wal_path`. The page file used for the
    /// in-memory working tree is derived from `wal_path` with a different
    /// extension and is treated as scratch space: it's recreated fresh every
    /// time, since the WAL is what's actually replayed for durability.
    pub fn open<P: AsRef<Path>>(wal_path: P, buffer_pool_capacity: usize) -> io::Result<(Self, RecoveryInfo)> {
        let wal_path = wal_path.as_ref().to_path_buf();
        let mut page_file_path = wal_path.clone();
        page_file_path.set_extension("pages");
        let _ = std::fs::remove_file(&page_file_path); // always start the working tree fresh

        let disk = DiskManager::open(&page_file_path)?;
        let pool = BufferPool::new(disk, buffer_pool_capacity);
        let mut tree = BTree::create(pool)?;

        let mut wal = Wal::open(&wal_path)?;
        let mut replay_error = None;
        let (replayed, stopped_early) = wal.replay(|record| {
            if replay_error.is_some() {
                return;
            }
            if let Err(e) = tree.insert(record.key, record.value) {
                replay_error = Some(e);
            }
        })?;
        if let Some(e) = replay_error {
            return Err(e);
        }

        Ok((
            Self {
                wal,
                tree,
                wal_path,
                _page_file_path: page_file_path,
            },
            RecoveryInfo {
                replayed,
                stopped_early,
            },
        ))
    }

    /// Insert `key`/`value`. Durable once this returns `Ok`: the WAL record
    /// is fsync'd before the in-memory tree is touched.
    pub fn insert(&mut self, key: u64, value: [u8; VALUE_SIZE]) -> io::Result<()> {
        self.wal.append_insert(key, &value)?;
        self.tree.insert(key, value)
    }

    pub fn get(&mut self, key: u64) -> io::Result<Option<[u8; VALUE_SIZE]>> {
        self.tree.get(key)
    }

    pub fn range(&mut self, start: u64, end: u64) -> io::Result<Vec<(u64, [u8; VALUE_SIZE])>> {
        self.tree.range(start, end)
    }

    /// The current version: the number of insert operations ever durably
    /// applied (0 = empty). "AS OF VERSION N" means "as it looked after the
    /// Nth insert" — see `as_of`.
    pub fn current_version(&self) -> u64 {
        self.wal.op_count()
    }

    /// A read-only view of the database as it looked after exactly
    /// `as_of_version` operations had been applied (operations with
    /// `seq >= as_of_version` are excluded). This is a genuine historical
    /// replay into a fresh, separate in-memory tree — not a cached snapshot
    /// — so it costs O(as_of_version), the same honestly-stated tradeoff
    /// v0.2's docs already flagged for crash recovery. A periodic checkpoint
    /// that makes this cheaper is real future work, tracked in
    /// `docs/roadmap.md`, not silently assumed solved.
    pub fn as_of(&self, as_of_version: u64) -> io::Result<AsOfView> {
        let mut page_file_path = self.wal_path.clone();
        page_file_path.set_extension(format!("asof-{as_of_version}-{}.pages", std::process::id()));
        let _ = std::fs::remove_file(&page_file_path);

        let disk = DiskManager::open(&page_file_path)?;
        let pool = BufferPool::new(disk, 16);
        let mut tree = BTree::create(pool)?;

        let mut replay_wal = Wal::open(&self.wal_path)?;
        let mut replay_error = None;
        replay_wal.replay(|record| {
            if replay_error.is_some() || record.seq >= as_of_version {
                return;
            }
            if let Err(e) = tree.insert(record.key, record.value) {
                replay_error = Some(e);
            }
        })?;
        if let Some(e) = replay_error {
            return Err(e);
        }

        Ok(AsOfView {
            tree,
            _page_file_path: page_file_path,
        })
    }
}

impl Drop for Database {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self._page_file_path);
    }
}

/// A historical, read-only view of the database produced by `Database::as_of`.
pub struct AsOfView {
    tree: BTree,
    _page_file_path: PathBuf,
}

impl AsOfView {
    pub fn get(&mut self, key: u64) -> io::Result<Option<[u8; VALUE_SIZE]>> {
        self.tree.get(key)
    }

    pub fn range(&mut self, start: u64, end: u64) -> io::Result<Vec<(u64, [u8; VALUE_SIZE])>> {
        self.tree.range(start, end)
    }
}

impl Drop for AsOfView {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self._page_file_path);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;
    use std::fs;

    fn tmp_path(name: &str) -> std::path::PathBuf {
        let mut p = std::env::temp_dir();
        p.push(format!("storage-db-test-{name}-{}.wal", std::process::id()));
        let _ = fs::remove_file(&p);
        let mut pages = p.clone();
        pages.set_extension("pages");
        let _ = fs::remove_file(&pages);
        p
    }

    fn val(b: u8) -> [u8; VALUE_SIZE] {
        let mut v = [0u8; VALUE_SIZE];
        v[0] = b;
        v
    }

    #[test]
    fn insert_get_survive_a_clean_reopen() {
        let path = tmp_path("clean-reopen");
        {
            let (mut db, info) = Database::open(&path, 32).unwrap();
            assert_eq!(info.replayed, 0);
            db.insert(1, val(1)).unwrap();
            db.insert(2, val(2)).unwrap();
        } // dropped: simulates a clean process exit

        let (mut db2, info2) = Database::open(&path, 32).unwrap();
        assert_eq!(info2.replayed, 2);
        assert!(!info2.stopped_early);
        assert_eq!(db2.get(1).unwrap(), Some(val(1)));
        assert_eq!(db2.get(2).unwrap(), Some(val(2)));

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn randomized_operations_survive_reopen_matching_a_reference() {
        // Same spirit as btree.rs's randomized test, but through the full
        // Database (WAL + tree) API, and split across TWO separate opens to
        // also exercise "insert some, close, reopen, insert more."
        let path = tmp_path("random-reopen");
        let mut reference: BTreeMap<u64, [u8; VALUE_SIZE]> = BTreeMap::new();
        let mut seed: u64 = 0xABCD_EF01;
        let mut next = move || {
            seed ^= seed << 13;
            seed ^= seed >> 7;
            seed ^= seed << 17;
            seed
        };
        let key_space = 300u64;

        {
            let (mut db, _) = Database::open(&path, 16).unwrap();
            for _ in 0..1000u64 {
                let key = next() % key_space;
                let v = val((next() % 256) as u8);
                db.insert(key, v).unwrap();
                reference.insert(key, v);
            }
        }
        {
            let (mut db, info) = Database::open(&path, 16).unwrap();
            assert!(!info.stopped_early);
            for _ in 0..1000u64 {
                let key = next() % key_space;
                let v = val((next() % 256) as u8);
                db.insert(key, v).unwrap();
                reference.insert(key, v);
            }
            for (&k, &expected) in reference.iter() {
                assert_eq!(db.get(k).unwrap(), Some(expected), "mismatch at key {k}");
            }
        }

        // And a THIRD open, from nothing but the WAL on disk, must still
        // agree completely.
        let (mut db3, info3) = Database::open(&path, 16).unwrap();
        assert_eq!(info3.replayed as u64, 2000);
        for (&k, &expected) in reference.iter() {
            assert_eq!(db3.get(k).unwrap(), Some(expected), "mismatch at key {k} on 3rd open");
        }

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn as_of_reflects_the_database_at_that_point_in_history_not_now() {
        let path = tmp_path("as-of-basic");
        let (mut db, _) = Database::open(&path, 16).unwrap();
        assert_eq!(db.current_version(), 0);

        db.insert(1, val(1)).unwrap();
        assert_eq!(db.current_version(), 1);
        db.insert(2, val(2)).unwrap();
        assert_eq!(db.current_version(), 2);
        db.insert(1, val(99)).unwrap(); // overwrite of key 1
        assert_eq!(db.current_version(), 3);

        // Empty: nothing had happened yet.
        let mut v0 = db.as_of(0).unwrap();
        assert_eq!(v0.get(1).unwrap(), None);
        assert_eq!(v0.get(2).unwrap(), None);

        // After the first insert only.
        let mut v1 = db.as_of(1).unwrap();
        assert_eq!(v1.get(1).unwrap(), Some(val(1)));
        assert_eq!(v1.get(2).unwrap(), None);

        // After the first two inserts, before the overwrite.
        let mut v2 = db.as_of(2).unwrap();
        assert_eq!(v2.get(1).unwrap(), Some(val(1)));
        assert_eq!(v2.get(2).unwrap(), Some(val(2)));

        // The live database reflects the overwrite; history does not.
        assert_eq!(db.get(1).unwrap(), Some(val(99)));
        assert_eq!(v2.get(1).unwrap(), Some(val(1)));

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn as_of_survives_reopen_using_only_the_wal_on_disk() {
        let path = tmp_path("as-of-reopen");
        {
            let (mut db, _) = Database::open(&path, 16).unwrap();
            db.insert(10, val(10)).unwrap();
            db.insert(20, val(20)).unwrap();
            db.insert(10, val(111)).unwrap();
        }

        let (mut db2, _) = Database::open(&path, 16).unwrap();
        assert_eq!(db2.current_version(), 3);
        let mut historical = db2.as_of(2).unwrap();
        assert_eq!(historical.get(10).unwrap(), Some(val(10)));
        assert_eq!(historical.get(20).unwrap(), Some(val(20)));
        assert_eq!(db2.get(10).unwrap(), Some(val(111)));

        fs::remove_file(&path).unwrap();
    }
}
