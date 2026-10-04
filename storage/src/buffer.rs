//! A fixed-capacity buffer pool: keeps up to `capacity` pages in memory,
//! evicting the least-recently-used *unpinned* page when a new page needs a
//! frame and the pool is full. Every read/write of a page goes through here —
//! the B+ tree never talks to `DiskManager` directly.
//!
//! v0.1 known gap, stated honestly: this is single-threaded only (no locking),
//! which matches the rest of this crate today — concurrency is explicitly a
//! later milestone (see `docs/roadmap.md`), not an oversight.

use crate::disk::DiskManager;
use crate::page::{Page, PageId};
use std::collections::HashMap;
use std::io;

struct Frame {
    page: Page,
    dirty: bool,
    pin_count: u32,
}

pub struct BufferPool {
    disk: DiskManager,
    capacity: usize,
    frames: HashMap<PageId, Frame>,
    /// Most-recently-used at the back. Only unpinned, present pages are
    /// candidates for eviction, scanned from the front (least-recent first).
    lru: Vec<PageId>,
}

impl BufferPool {
    pub fn new(disk: DiskManager, capacity: usize) -> Self {
        assert!(capacity >= 1, "buffer pool needs room for at least 1 page");
        Self {
            disk,
            capacity,
            frames: HashMap::new(),
            lru: Vec::new(),
        }
    }

    pub fn allocate_page(&mut self, page: Page) -> io::Result<PageId> {
        let id = self.disk.allocate_page();
        self.ensure_room_for_new_frame()?;
        self.frames.insert(
            id,
            Frame {
                page,
                dirty: true,
                pin_count: 0,
            },
        );
        self.touch(id);
        Ok(id)
    }

    /// Borrow a page for reading. Loads it from disk into the pool if it
    /// isn't resident yet.
    pub fn get(&mut self, id: PageId) -> io::Result<&Page> {
        self.load_if_needed(id)?;
        self.touch(id);
        Ok(&self.frames[&id].page)
    }

    /// Borrow a page for writing. Marks it dirty — callers must actually
    /// mutate it; this crate always does, right after calling `get_mut`.
    pub fn get_mut(&mut self, id: PageId) -> io::Result<&mut Page> {
        self.load_if_needed(id)?;
        self.touch(id);
        let frame = self.frames.get_mut(&id).unwrap();
        frame.dirty = true;
        Ok(&mut frame.page)
    }

    /// Flush every dirty page to disk. Call before dropping the pool, or
    /// periodically, since eviction alone already flushes individual pages.
    pub fn flush_all(&mut self) -> io::Result<()> {
        for (id, frame) in self.frames.iter_mut() {
            if frame.dirty {
                self.disk.write_page(*id, &frame.page.encode())?;
                frame.dirty = false;
            }
        }
        self.disk.sync()
    }

    fn load_if_needed(&mut self, id: PageId) -> io::Result<()> {
        if self.frames.contains_key(&id) {
            return Ok(());
        }
        self.ensure_room_for_new_frame()?;
        let bytes = self.disk.read_page(id)?;
        let page = Page::decode(&bytes);
        self.frames.insert(
            id,
            Frame {
                page,
                dirty: false,
                pin_count: 0,
            },
        );
        Ok(())
    }

    fn ensure_room_for_new_frame(&mut self) -> io::Result<()> {
        if self.frames.len() < self.capacity {
            return Ok(());
        }
        // Evict the least-recently-used unpinned page.
        let victim_pos = self
            .lru
            .iter()
            .position(|id| self.frames.get(id).map(|f| f.pin_count == 0).unwrap_or(false));
        match victim_pos {
            Some(pos) => {
                let victim = self.lru.remove(pos);
                if let Some(frame) = self.frames.remove(&victim) {
                    if frame.dirty {
                        self.disk.write_page(victim, &frame.page.encode())?;
                    }
                }
                Ok(())
            }
            None => Err(io::Error::new(
                io::ErrorKind::Other,
                "buffer pool full and every resident page is pinned",
            )),
        }
    }

    fn touch(&mut self, id: PageId) {
        self.lru.retain(|&x| x != id);
        self.lru.push(id);
    }

    #[cfg(test)]
    fn resident_count(&self) -> usize {
        self.frames.len()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::page::LeafPage;
    use std::fs;

    fn tmp_pool(name: &str, capacity: usize) -> (BufferPool, std::path::PathBuf) {
        let mut p = std::env::temp_dir();
        p.push(format!("storage-buffer-test-{name}-{}.db", std::process::id()));
        let _ = fs::remove_file(&p);
        let dm = DiskManager::open(&p).unwrap();
        (BufferPool::new(dm, capacity), p)
    }

    fn leaf_with_marker(byte: u8) -> Page {
        let mut v = [0u8; crate::page::VALUE_SIZE];
        v[0] = byte;
        Page::Leaf(LeafPage {
            entries: vec![(byte as u64, v)],
            next_leaf: 0,
        })
    }

    #[test]
    fn write_then_read_back_same_pool() {
        let (mut pool, path) = tmp_pool("rw", 4);
        let id = pool.allocate_page(leaf_with_marker(5)).unwrap();
        let page = pool.get(id).unwrap().clone();
        assert_eq!(page, leaf_with_marker(5));
        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn eviction_persists_dirty_page_and_reload_gets_same_content() {
        let (mut pool, path) = tmp_pool("evict", 2);
        let a = pool.allocate_page(leaf_with_marker(1)).unwrap();
        let _b = pool.allocate_page(leaf_with_marker(2)).unwrap();
        assert_eq!(pool.resident_count(), 2);

        // Pool is full (capacity 2); allocating a third page must evict the
        // least-recently-used one (a), flushing it to disk first since it was
        // dirty (never explicitly flushed).
        let _c = pool.allocate_page(leaf_with_marker(3)).unwrap();
        assert_eq!(pool.resident_count(), 2);

        // Reading `a` again must transparently reload it from disk with the
        // content intact, proving eviction actually persisted it rather than
        // silently dropping it.
        let reloaded = pool.get(a).unwrap().clone();
        assert_eq!(reloaded, leaf_with_marker(1));

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn get_mut_marks_dirty_and_mutation_survives_eviction() {
        let (mut pool, path) = tmp_pool("mut", 1);
        let a = pool.allocate_page(leaf_with_marker(1)).unwrap();
        {
            let page = pool.get_mut(a).unwrap();
            if let Page::Leaf(leaf) = page {
                leaf.entries[0].1[0] = 99;
            }
        }
        // Force eviction of `a` by loading a second page into a capacity-1 pool.
        let _b = pool.allocate_page(leaf_with_marker(2)).unwrap();
        let reloaded = pool.get(a).unwrap().clone();
        if let Page::Leaf(leaf) = reloaded {
            assert_eq!(leaf.entries[0].1[0], 99);
        } else {
            panic!("expected a leaf page");
        }
        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn flush_all_makes_pages_readable_after_reopen() {
        let (mut pool, path) = {
            let mut p = std::env::temp_dir();
            p.push(format!("storage-buffer-test-flush-{}.db", std::process::id()));
            let _ = fs::remove_file(&p);
            let dm = DiskManager::open(&p).unwrap();
            (BufferPool::new(dm, 8), p)
        };
        let a = pool.allocate_page(leaf_with_marker(42)).unwrap();
        pool.flush_all().unwrap();
        drop(pool);

        let dm2 = DiskManager::open(&path).unwrap();
        let mut pool2 = BufferPool::new(dm2, 8);
        let page = pool2.get(a).unwrap().clone();
        assert_eq!(page, leaf_with_marker(42));

        fs::remove_file(&path).unwrap();
    }
}
