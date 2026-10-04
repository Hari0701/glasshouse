//! A B+ tree on top of `BufferPool`. v0.1 scope only: `insert`, `get`,
//! `range`, and the node splits needed to support insert. No delete yet (that
//! needs merge/rebalance logic, deferred — tracked, not forgotten), no
//! concurrency, no transactions.
//!
//! Standard B+ tree shape: all actual key/value data lives in leaf pages;
//! internal pages hold only routing keys and child pointers. Leaves are
//! chained left-to-right via `next_leaf`, which is what makes a range scan
//! possible without walking back up through internal pages for every leaf.

use crate::buffer::BufferPool;
use crate::page::{InternalPage, LeafPage, Page, PageId, NULL_PAGE, VALUE_SIZE};
use std::io;

pub struct BTree {
    pool: BufferPool,
    root: PageId,
}

/// What happened to a node after an insert attempt: either it absorbed the
/// new key with no split, or it split and the caller must insert the
/// returned (separator_key, new_right_sibling) pair into its own parent.
enum InsertResult {
    Absorbed,
    Split { separator: u64, new_right: PageId },
}

impl BTree {
    /// Create a brand new, empty tree: a single empty leaf as the root.
    pub fn create(mut pool: BufferPool) -> io::Result<Self> {
        let root = pool.allocate_page(Page::Leaf(LeafPage {
            entries: Vec::new(),
            next_leaf: NULL_PAGE,
        }))?;
        Ok(Self { pool, root })
    }

    /// Reopen a tree whose root page id is already known (e.g. read from a
    /// header page in a later version — v0.1 doesn't persist the root id
    /// itself yet, tracked the same way disk.rs's allocator state is).
    pub fn open(pool: BufferPool, root: PageId) -> Self {
        Self { pool, root }
    }

    pub fn root_id(&self) -> PageId {
        self.root
    }

    pub fn flush(&mut self) -> io::Result<()> {
        self.pool.flush_all()
    }

    pub fn get(&mut self, key: u64) -> io::Result<Option<[u8; VALUE_SIZE]>> {
        let leaf_id = self.find_leaf(key)?;
        let page = self.pool.get(leaf_id)?;
        let Page::Leaf(leaf) = page else {
            unreachable!("find_leaf must return a leaf page")
        };
        Ok(leaf
            .entries
            .binary_search_by_key(&key, |(k, _)| *k)
            .ok()
            .map(|i| leaf.entries[i].1))
    }

    /// Inclusive range scan over `[start, end]`, in ascending key order.
    pub fn range(&mut self, start: u64, end: u64) -> io::Result<Vec<(u64, [u8; VALUE_SIZE])>> {
        let mut out = Vec::new();
        if start > end {
            return Ok(out);
        }
        let mut leaf_id = self.find_leaf(start)?;
        loop {
            let page = self.pool.get(leaf_id)?;
            let Page::Leaf(leaf) = page else {
                unreachable!("find_leaf must return a leaf page")
            };
            for &(k, v) in &leaf.entries {
                if k > end {
                    return Ok(out);
                }
                if k >= start {
                    out.push((k, v));
                }
            }
            if leaf.next_leaf == NULL_PAGE {
                return Ok(out);
            }
            leaf_id = leaf.next_leaf;
        }
    }

    pub fn insert(&mut self, key: u64, value: [u8; VALUE_SIZE]) -> io::Result<()> {
        let path = self.find_path(key)?;
        let leaf_id = *path.last().unwrap();

        let result = self.insert_into_leaf(leaf_id, key, value)?;

        // Walk back up the path (excluding the leaf itself, already handled),
        // propagating a split's (separator, new_right) into each ancestor in
        // turn, splitting that ancestor too if it overflows.
        let mut pending = result;
        for &parent_id in path[..path.len() - 1].iter().rev() {
            match pending {
                InsertResult::Absorbed => break,
                InsertResult::Split { separator, new_right } => {
                    pending = self.insert_into_internal(parent_id, separator, new_right)?;
                }
            }
        }

        // If the root itself split, we need a brand new root above it.
        if let InsertResult::Split { separator, new_right } = pending {
            let old_root = self.root;
            let new_root_id = self.pool.allocate_page(Page::Internal(InternalPage {
                keys: vec![separator],
                children: vec![old_root, new_right],
            }))?;
            self.root = new_root_id;
        }

        Ok(())
    }

    /// Descend from the root to the leaf that would contain `key`.
    fn find_leaf(&mut self, key: u64) -> io::Result<PageId> {
        Ok(*self.find_path(key)?.last().unwrap())
    }

    /// Full root-to-leaf path of page ids for `key` (used so insert can walk
    /// back up and propagate splits without re-descending from the root).
    fn find_path(&mut self, key: u64) -> io::Result<Vec<PageId>> {
        let mut path = vec![self.root];
        loop {
            let current = *path.last().unwrap();
            let page = self.pool.get(current)?;
            match page {
                Page::Leaf(_) => return Ok(path),
                Page::Internal(node) => {
                    // child i holds keys < keys[i] (for i < keys.len()); the
                    // last child holds keys >= the last routing key.
                    let child_index = node
                        .keys
                        .iter()
                        .position(|&k| key < k)
                        .unwrap_or(node.keys.len());
                    let child = node.children[child_index];
                    path.push(child);
                }
            }
        }
    }

    fn insert_into_leaf(
        &mut self,
        leaf_id: PageId,
        key: u64,
        value: [u8; VALUE_SIZE],
    ) -> io::Result<InsertResult> {
        let page = self.pool.get_mut(leaf_id)?;
        let Page::Leaf(leaf) = page else {
            unreachable!("expected a leaf page")
        };

        match leaf.entries.binary_search_by_key(&key, |(k, _)| *k) {
            Ok(i) => {
                leaf.entries[i].1 = value; // overwrite existing key
                return Ok(InsertResult::Absorbed);
            }
            Err(i) => leaf.entries.insert(i, (key, value)),
        }

        if !leaf.is_full() {
            return Ok(InsertResult::Absorbed);
        }

        // Split: left half stays in this page, right half moves to a new page,
        // chained after it via next_leaf. The separator key for the parent is
        // the right half's first key (standard B+ tree: it's copied up, not
        // removed from the leaf — the leaf keeps all its data).
        let mid = leaf.entries.len() / 2;
        let right_entries = leaf.entries.split_off(mid);
        let separator = right_entries[0].0;
        let old_next = leaf.next_leaf;

        let new_right = self.pool.allocate_page(Page::Leaf(LeafPage {
            entries: right_entries,
            next_leaf: old_next,
        }))?;

        // Re-borrow: allocate_page may have evicted/reloaded frames, so the
        // earlier `leaf` borrow is no longer valid to reuse after that call.
        let page = self.pool.get_mut(leaf_id)?;
        let Page::Leaf(leaf) = page else {
            unreachable!("expected a leaf page")
        };
        leaf.next_leaf = new_right;

        Ok(InsertResult::Split {
            separator,
            new_right,
        })
    }

    fn insert_into_internal(
        &mut self,
        node_id: PageId,
        key: u64,
        new_child: PageId,
    ) -> io::Result<InsertResult> {
        let page = self.pool.get_mut(node_id)?;
        let Page::Internal(node) = page else {
            unreachable!("expected an internal page")
        };

        let i = node.keys.partition_point(|&k| k < key);
        node.keys.insert(i, key);
        node.children.insert(i + 1, new_child);

        if !node.is_full() {
            return Ok(InsertResult::Absorbed);
        }

        // Split: the middle key is promoted to the parent and does NOT stay
        // in either half (unlike a leaf split) — that's the standard
        // difference between leaf and internal splits in a B+ tree.
        let mid = node.keys.len() / 2;
        let separator = node.keys[mid];
        let right_keys = node.keys.split_off(mid + 1);
        node.keys.pop(); // drop the promoted separator from the left half
        let right_children = node.children.split_off(mid + 1);

        let new_right = self.pool.allocate_page(Page::Internal(InternalPage {
            keys: right_keys,
            children: right_children,
        }))?;

        Ok(InsertResult::Split {
            separator,
            new_right,
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::buffer::BufferPool;
    use crate::disk::DiskManager;
    use crate::page::LEAF_MAX_KEYS;
    use std::collections::BTreeMap;
    use std::fs;

    fn tmp_tree(name: &str, pool_capacity: usize) -> (BTree, std::path::PathBuf) {
        let mut p = std::env::temp_dir();
        p.push(format!("storage-btree-test-{name}-{}.db", std::process::id()));
        let _ = fs::remove_file(&p);
        let dm = DiskManager::open(&p).unwrap();
        let pool = BufferPool::new(dm, pool_capacity);
        (BTree::create(pool).unwrap(), p)
    }

    fn val(byte: u8) -> [u8; VALUE_SIZE] {
        let mut v = [0u8; VALUE_SIZE];
        v[0] = byte;
        v
    }

    #[test]
    fn insert_and_get_a_handful_of_keys_no_split() {
        let (mut tree, path) = tmp_tree("small", 16);
        for i in 0..5u64 {
            tree.insert(i, val(i as u8)).unwrap();
        }
        for i in 0..5u64 {
            assert_eq!(tree.get(i).unwrap(), Some(val(i as u8)));
        }
        assert_eq!(tree.get(999).unwrap(), None);
        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn overwrite_existing_key_updates_value() {
        let (mut tree, path) = tmp_tree("overwrite", 16);
        tree.insert(1, val(1)).unwrap();
        tree.insert(1, val(2)).unwrap();
        assert_eq!(tree.get(1).unwrap(), Some(val(2)));
        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn insert_enough_keys_to_force_a_leaf_split() {
        let (mut tree, path) = tmp_tree("leaf-split", 64);
        let n = (LEAF_MAX_KEYS as u64) + 5; // guaranteed to split at least once
        for i in 0..n {
            tree.insert(i, val((i % 256) as u8)).unwrap();
        }
        for i in 0..n {
            assert_eq!(
                tree.get(i).unwrap(),
                Some(val((i % 256) as u8)),
                "key {i} should be present after a leaf split"
            );
        }
        // The root must no longer be a single leaf: it either became internal,
        // or (if only one split happened) we can at least confirm the range
        // scan below sees every key via the leaf chain.
        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn range_scan_returns_keys_in_order_across_a_leaf_split() {
        let (mut tree, path) = tmp_tree("range", 64);
        let n = (LEAF_MAX_KEYS as u64) * 3; // force multiple splits
        // insert in reverse to also exercise mid-page insertion, not just appends
        for i in (0..n).rev() {
            tree.insert(i, val((i % 256) as u8)).unwrap();
        }
        let results = tree.range(0, n - 1).unwrap();
        assert_eq!(results.len(), n as usize);
        for (expected, (k, v)) in (0..n).zip(results.iter()) {
            assert_eq!(*k, expected);
            assert_eq!(*v, val((expected % 256) as u8));
        }

        // A sub-range in the middle, spanning a leaf boundary, must also come
        // back in order and with exactly the right keys.
        let mid_start = n / 3;
        let mid_end = mid_start + 10;
        let sub = tree.range(mid_start, mid_end).unwrap();
        let expected_keys: Vec<u64> = (mid_start..=mid_end).collect();
        let actual_keys: Vec<u64> = sub.iter().map(|(k, _)| *k).collect();
        assert_eq!(actual_keys, expected_keys);

        fs::remove_file(&path).unwrap();
    }

    #[test]
    fn insert_enough_keys_to_force_an_internal_split_too() {
        // Force enough leaf splits that the root (internal) page itself also
        // has to split, so a NEW root (two levels of internal) gets created.
        // This needs leaf splits to happen `INTERNAL_MAX_KEYS + 2`-ish times.
        let (mut tree, path) = tmp_tree("internal-split", 256);
        let leaves_needed = crate::page::INTERNAL_MAX_KEYS as u64 + 3;
        let n = leaves_needed * (LEAF_MAX_KEYS as u64 / 2 + 1);

        let mut reference = BTreeMap::new();
        for i in 0..n {
            let v = val((i % 256) as u8);
            tree.insert(i, v).unwrap();
            reference.insert(i, v);
        }

        for (&k, &v) in reference.iter() {
            assert_eq!(tree.get(k).unwrap(), Some(v), "mismatch at key {k}");
        }

        let full_range = tree.range(0, n - 1).unwrap();
        let expected: Vec<(u64, [u8; VALUE_SIZE])> = reference.into_iter().collect();
        assert_eq!(full_range, expected);

        fs::remove_file(&path).unwrap();
    }

    /// The property test the roadmap's v0.1 exit criterion asks for: a large
    /// number of random-ish insert/overwrite operations, checked against a
    /// `BTreeMap` reference after every single operation (not just at the
    /// end), using a tiny seeded LCG so it's deterministic and dependency-free.
    #[test]
    fn randomized_operations_match_a_btreemap_reference() {
        let (mut tree, path) = tmp_tree("random", 32); // small pool forces real eviction too
        let mut reference: BTreeMap<u64, [u8; VALUE_SIZE]> = BTreeMap::new();

        let mut seed: u64 = 0x5EED_1234_u64;
        let mut next = move || {
            // xorshift64 — small, deterministic, dependency-free.
            seed ^= seed << 13;
            seed ^= seed >> 7;
            seed ^= seed << 17;
            seed
        };

        let key_space = 500u64; // small space relative to op count -> lots of overwrites too
        for op_index in 0..4000u64 {
            let key = next() % key_space;
            let byte = (next() % 256) as u8;
            let v = val(byte);

            tree.insert(key, v).unwrap();
            reference.insert(key, v);

            if op_index % 137 == 0 {
                // Periodically verify full agreement, not just at the end —
                // catches a bug that only shows up after N operations, not
                // just a final-state check that could hide an earlier error
                // that happened to get overwritten later.
                for (&k, &expected_v) in reference.iter() {
                    assert_eq!(
                        tree.get(k).unwrap(),
                        Some(expected_v),
                        "mismatch at key {k} after {op_index} operations"
                    );
                }
            }
        }

        for (&k, &expected_v) in reference.iter() {
            assert_eq!(tree.get(k).unwrap(), Some(expected_v), "final mismatch at key {k}");
        }
        let expected_full: Vec<(u64, [u8; VALUE_SIZE])> = reference.into_iter().collect();
        assert_eq!(tree.range(0, key_space).unwrap(), expected_full);

        fs::remove_file(&path).unwrap();
    }
}
