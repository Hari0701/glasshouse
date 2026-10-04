//! The disk manager: the only thing in this crate allowed to call `read`/`write`
//! on the backing file. Everything above it (buffer pool, B+ tree) works in
//! terms of `PageId`s and never touches a byte offset directly.
//!
//! v0.1 known gap, stated honestly: page allocation state (`next_page_id`) is
//! kept in memory only and is NOT itself persisted to disk. Reopening a file
//! after a process restart currently restarts allocation from where the file's
//! length implies, which works for the single-writer, single-process case this
//! crate targets today, but a real engine persists the allocator's own state
//! (in a header page) so this is correct under future crash/recovery work.
//! Tracked here rather than silently assumed away.

use crate::page::{PageId, NULL_PAGE, PAGE_SIZE};
use std::fs::{File, OpenOptions};
use std::io::{self, Read, Seek, SeekFrom, Write};
use std::path::Path;

pub struct DiskManager {
    file: File,
    next_page_id: PageId,
}

impl DiskManager {
    pub fn open<P: AsRef<Path>>(path: P) -> io::Result<Self> {
        let file = OpenOptions::new()
            .create(true)
            .read(true)
            .write(true)
            .open(path)?;
        let len = file.metadata()?.len();
        let num_pages = len / PAGE_SIZE as u64;
        // Page id 0 is reserved (NULL_PAGE), so real pages start at id 1.
        let next_page_id = (num_pages + 1).max(1);
        Ok(Self { file, next_page_id })
    }

    /// Allocate a fresh page id. Does not write anything — the caller writes
    /// the page's initial content via `write_page`.
    pub fn allocate_page(&mut self) -> PageId {
        let id = self.next_page_id;
        self.next_page_id += 1;
        debug_assert_ne!(id, NULL_PAGE);
        id
    }

    pub fn read_page(&mut self, id: PageId) -> io::Result<[u8; PAGE_SIZE]> {
        debug_assert_ne!(id, NULL_PAGE, "attempted to read the null page");
        let mut buf = [0u8; PAGE_SIZE];
        self.file.seek(SeekFrom::Start(offset_of(id)))?;
        self.file.read_exact(&mut buf)?;
        Ok(buf)
    }

    pub fn write_page(&mut self, id: PageId, data: &[u8; PAGE_SIZE]) -> io::Result<()> {
        debug_assert_ne!(id, NULL_PAGE, "attempted to write the null page");
        self.file.seek(SeekFrom::Start(offset_of(id)))?;
        self.file.write_all(data)?;
        Ok(())
    }

    pub fn sync(&mut self) -> io::Result<()> {
        self.file.sync_data()
    }
}

fn offset_of(id: PageId) -> u64 {
    // id 1 -> file offset 0, id 2 -> offset PAGE_SIZE, etc. (id 0/NULL_PAGE
    // is never passed in — enforced by the debug_assert above).
    (id - 1) * PAGE_SIZE as u64
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;

    fn tmp_path(name: &str) -> std::path::PathBuf {
        let mut p = std::env::temp_dir();
        p.push(format!("storage-disk-test-{name}-{}.db", std::process::id()));
        let _ = fs::remove_file(&p);
        p
    }

    #[test]
    fn allocate_write_read_roundtrip() {
        let path = tmp_path("roundtrip");
        let mut dm = DiskManager::open(&path).unwrap();
        let id = dm.allocate_page();
        assert_ne!(id, NULL_PAGE);

        let mut data = [0u8; PAGE_SIZE];
        data[0] = 7;
        data[PAGE_SIZE - 1] = 9;
        dm.write_page(id, &data).unwrap();

        let read_back = dm.read_page(id).unwrap();
        assert_eq!(data, read_back);

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn allocations_are_distinct_pages() {
        let path = tmp_path("distinct");
        let mut dm = DiskManager::open(&path).unwrap();
        let a = dm.allocate_page();
        let b = dm.allocate_page();
        assert_ne!(a, b);

        let mut da = [0u8; PAGE_SIZE];
        da[0] = 1;
        let mut db = [0u8; PAGE_SIZE];
        db[0] = 2;
        dm.write_page(a, &da).unwrap();
        dm.write_page(b, &db).unwrap();

        assert_eq!(dm.read_page(a).unwrap()[0], 1);
        assert_eq!(dm.read_page(b).unwrap()[0], 2);

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn reopen_continues_allocation_after_existing_pages() {
        let path = tmp_path("reopen");
        {
            let mut dm = DiskManager::open(&path).unwrap();
            let a = dm.allocate_page();
            dm.write_page(a, &[0u8; PAGE_SIZE]).unwrap();
            let b = dm.allocate_page();
            dm.write_page(b, &[0u8; PAGE_SIZE]).unwrap();
        }
        let mut dm2 = DiskManager::open(&path).unwrap();
        let c = dm2.allocate_page();
        assert_eq!(c, 3, "should continue after the 2 existing pages");
        fs::remove_file(&path).unwrap();
    }
}
