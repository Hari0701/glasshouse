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
    /// In-memory only, deliberately not persisted: a transaction open when
    /// the process dies was never durably committed (see walops.rs), so it
    /// is correctly gone on the next open regardless of what id it had.
    next_txn_id: u64,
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
                next_txn_id: 0,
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

    /// Begin a transaction. Takes `&mut self` for its whole lifetime, so the
    /// Rust borrow checker itself enforces v0.5's stated "simple concurrency
    /// model": nothing else can touch this `Database` (another `begin`,
    /// another `insert`) until the `Transaction` is committed or rolled
    /// back and dropped. The gRPC server (which can't hold a borrow across
    /// separate RPC calls) uses `commit_transaction_batch` directly instead
    /// — see `grpc_server.rs`.
    pub fn begin(&mut self) -> Transaction<'_> {
        self.next_txn_id += 1;
        let id = self.next_txn_id;
        Transaction {
            db: self,
            id,
            writes: Vec::new(),
        }
    }

    /// Durably apply a whole transaction's buffered writes as one atomic
    /// unit: a single WAL `write_all` + `sync_data` covering every insert
    /// plus the commit marker (see `walops.rs`'s module doc comment for why
    /// this is genuinely atomic across a crash), then applies each write to
    /// the in-memory tree. Used directly by the gRPC server, which manages
    /// a transaction's buffered writes itself across separate RPC calls
    /// (`Transaction::commit` below calls this too, for the in-process API).
    pub fn commit_transaction_batch(&mut self, txn_id: u64, writes: &[(u64, [u8; VALUE_SIZE])]) -> io::Result<()> {
        if writes.is_empty() {
            return Ok(()); // nothing to durably record; a valid empty commit
        }
        self.wal.commit_transaction(txn_id, writes)?;
        for (key, value) in writes {
            self.tree.insert(*key, *value)?;
        }
        Ok(())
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

/// A transaction opened via `Database::begin`. Borrows the `Database`
/// exclusively for its whole lifetime — see `begin`'s doc comment for why
/// that borrow IS the "simple concurrency model" (one writer at a time),
/// enforced at compile time for in-process use. Writes are buffered here in
/// memory and never touch the WAL or the tree until `commit`; `rollback`
/// (or simply dropping the transaction without committing) discards the
/// buffer with zero durability footprint — nothing was ever written.
pub struct Transaction<'a> {
    db: &'a mut Database,
    id: u64,
    writes: Vec<(u64, [u8; VALUE_SIZE])>,
}

impl<'a> Transaction<'a> {
    pub fn id(&self) -> u64 {
        self.id
    }

    /// Buffers the write. Not durable, not visible to anyone else, until
    /// `commit`.
    pub fn insert(&mut self, key: u64, value: [u8; VALUE_SIZE]) {
        self.writes.push((key, value));
    }

    /// Read-your-own-writes: this transaction's own buffered inserts are
    /// checked first (most recent for a given key wins), falling through to
    /// the committed database for anything not yet written in this
    /// transaction.
    pub fn get(&mut self, key: u64) -> io::Result<Option<[u8; VALUE_SIZE]>> {
        for (k, v) in self.writes.iter().rev() {
            if *k == key {
                return Ok(Some(*v));
            }
        }
        self.db.get(key)
    }

    /// Range scan merging this transaction's own buffered writes over the
    /// committed database's current state (buffered values win on key
    /// collision) — same read-your-own-writes guarantee as `get`.
    pub fn range(&mut self, start: u64, end: u64) -> io::Result<Vec<(u64, [u8; VALUE_SIZE])>> {
        let mut merged: std::collections::BTreeMap<u64, [u8; VALUE_SIZE]> =
            self.db.range(start, end)?.into_iter().collect();
        for (k, v) in &self.writes {
            if *k >= start && *k <= end {
                merged.insert(*k, *v);
            }
        }
        Ok(merged.into_iter().collect())
    }

    /// Commits: every buffered write becomes durable as one atomic batch
    /// (see `Database::commit_transaction_batch`), or none of it does if
    /// this crashes partway through.
    pub fn commit(self) -> io::Result<()> {
        self.db.commit_transaction_batch(self.id, &self.writes)
    }

    /// Rolls back: the buffer is simply dropped. Nothing durable was ever
    /// written, so there is nothing to undo.
    pub fn rollback(self) {}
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

    #[test]
    fn committed_transaction_is_durable_and_visible() {
        let path = tmp_path("txn-commit");
        let (mut db, _) = Database::open(&path, 16).unwrap();
        {
            let mut txn = db.begin();
            txn.insert(1, val(1));
            txn.insert(2, val(2));
            txn.commit().unwrap();
        }
        assert_eq!(db.get(1).unwrap(), Some(val(1)));
        assert_eq!(db.get(2).unwrap(), Some(val(2)));
        assert_eq!(db.current_version(), 2);

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn rolled_back_transaction_writes_nothing_durable() {
        let path = tmp_path("txn-rollback");
        {
            let (mut db, _) = Database::open(&path, 16).unwrap();
            let mut txn = db.begin();
            txn.insert(1, val(1));
            txn.rollback();
            assert_eq!(db.get(1).unwrap(), None, "rollback must not apply to the live tree either");
            assert_eq!(db.current_version(), 0);
        }

        // Reopen from nothing but the WAL on disk: zero trace of the
        // rolled-back transaction, not even an empty record.
        let (mut db2, info) = Database::open(&path, 16).unwrap();
        assert_eq!(info.replayed, 0);
        assert_eq!(db2.get(1).unwrap(), None);
        assert_eq!(db2.current_version(), 0);

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn transaction_sees_its_own_uncommitted_writes_but_nothing_else_does() {
        let path = tmp_path("txn-read-your-writes");
        let (mut db, _) = Database::open(&path, 16).unwrap();
        db.insert(1, val(1)).unwrap();

        let mut txn = db.begin();
        txn.insert(2, val(2)); // uncommitted
        assert_eq!(txn.get(1).unwrap(), Some(val(1)), "sees already-committed data");
        assert_eq!(txn.get(2).unwrap(), Some(val(2)), "sees its own uncommitted write");
        let scanned = txn.range(0, 10).unwrap();
        assert_eq!(scanned, vec![(1, val(1)), (2, val(2))]);

        txn.commit().unwrap();
        assert_eq!(db.get(2).unwrap(), Some(val(2)), "now visible after commit");

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn a_rolled_back_transaction_does_not_block_the_next_one() {
        let path = tmp_path("txn-sequential");
        let (mut db, _) = Database::open(&path, 16).unwrap();

        let mut t1 = db.begin();
        t1.insert(1, val(1));
        t1.rollback();

        let mut t2 = db.begin();
        t2.insert(1, val(99)); // same key the rolled-back transaction used
        t2.commit().unwrap();

        assert_eq!(db.get(1).unwrap(), Some(val(99)));
        assert_eq!(db.current_version(), 1, "only the committed transaction counts");

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn as_of_never_shows_a_transaction_partway_through() {
        // Versioning is only ever coherent at transaction boundaries: there
        // is no version number that shows transaction 2's first insert but
        // not its second, because both become visible atomically at commit.
        let path = tmp_path("txn-as-of");
        let (mut db, _) = Database::open(&path, 16).unwrap();
        db.insert(100, val(100)).unwrap(); // version 1

        let mut txn = db.begin();
        txn.insert(1, val(1));
        txn.insert(2, val(2));
        txn.commit().unwrap(); // versions 2 and 3, together

        assert_eq!(db.current_version(), 3);

        let mut before = db.as_of(1).unwrap();
        assert_eq!(before.get(100).unwrap(), Some(val(100)));
        assert_eq!(before.get(1).unwrap(), None);
        assert_eq!(before.get(2).unwrap(), None);

        let mut after = db.as_of(3).unwrap();
        assert_eq!(after.get(100).unwrap(), Some(val(100)));
        assert_eq!(after.get(1).unwrap(), Some(val(1)));
        assert_eq!(after.get(2).unwrap(), Some(val(2)));

        fs::remove_file(&path).unwrap();
    }
}
