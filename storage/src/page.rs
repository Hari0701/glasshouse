//! On-disk page format.
//!
//! v0.1 simplification, stated honestly up front: keys are fixed-size `u64`
//! and values are fixed-size `[u8; VALUE_SIZE]` byte arrays. Real databases use
//! variable-length slotted pages (a per-page slot directory pointing at
//! variable-size cells) so a value can be any size without wasting space on
//! padding. That's real, nontrivial work on its own and is explicitly deferred
//! — tracked as a later milestone, not forgotten. Fixed-size entries let this
//! version focus on what v0.1's exit criteria actually ask for: a correct page
//! format, a buffer cache, and a B+ tree with splits.
//!
//! Every page is exactly `PAGE_SIZE` bytes, of one of two kinds:
//!
//! Leaf page:
//!   [type: u8 = 0][num_keys: u16][next_leaf: u64]
//!   [key_0: u64][value_0: VALUE_SIZE bytes]
//!   [key_1: u64][value_1: VALUE_SIZE bytes]
//!   ...
//! `next_leaf` is 0 if there is no next leaf (page id 0 is reserved — never a
//! real page — specifically so 0 can mean "no page" here and for child/root
//! pointers below).
//!
//! Internal page:
//!   [type: u8 = 1][num_keys: u16][unused: u64 = 0]
//!   [child_0: u64]
//!   [key_0: u64][child_1: u64]
//!   [key_1: u64][child_2: u64]
//!   ...
//! An internal page with `num_keys` keys has `num_keys + 1` children. Child `i`
//! holds all keys `< key_i` (for i < num_keys) and child `num_keys` holds all
//! keys `>= key_{num_keys-1}`.

pub const PAGE_SIZE: usize = 4096;
// Bumped from 32 to 256 in v0.3 to fit a real SQL row (several columns,
// short TEXT values) inside the fixed-size slot. Still fixed-size on
// purpose — see the module comment above: variable-length slotted pages are
// real future work, not secretly done here by picking a bigger constant.
pub const VALUE_SIZE: usize = 256;

const HEADER_SIZE: usize = 1 + 2 + 8; // type + num_keys + next_leaf/unused
const LEAF_ENTRY_SIZE: usize = 8 + VALUE_SIZE; // key + value
const INTERNAL_CHILD_SIZE: usize = 8;
const INTERNAL_ENTRY_SIZE: usize = 8 + 8; // key + child

/// Max keys a leaf page can hold. Kept deliberately small-ish in practice
/// (hundreds, not tens of thousands) only because PAGE_SIZE is 4096 — this is
/// the real arithmetic, not an artificially lowered constant for testing.
pub const LEAF_MAX_KEYS: usize = (PAGE_SIZE - HEADER_SIZE) / LEAF_ENTRY_SIZE;

/// Max keys an internal page can hold (it also needs room for one more child
/// than it has keys).
pub const INTERNAL_MAX_KEYS: usize =
    (PAGE_SIZE - HEADER_SIZE - INTERNAL_CHILD_SIZE) / INTERNAL_ENTRY_SIZE;

pub type PageId = u64;
/// Page id 0 is reserved and never allocated as a real page — it's used as the
/// "no page"/"null" sentinel for `next_leaf` and (conceptually) for an absent
/// child, the same way a null pointer would be used in memory.
pub const NULL_PAGE: PageId = 0;

#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Page {
    Leaf(LeafPage),
    Internal(InternalPage),
}

#[derive(Clone, Debug, PartialEq, Eq, Default)]
pub struct LeafPage {
    pub entries: Vec<(u64, [u8; VALUE_SIZE])>, // kept sorted by key
    pub next_leaf: PageId,
}

#[derive(Clone, Debug, PartialEq, Eq, Default)]
pub struct InternalPage {
    pub keys: Vec<u64>,      // kept sorted, len() == children.len() - 1
    pub children: Vec<PageId>,
}

impl LeafPage {
    pub fn is_full(&self) -> bool {
        self.entries.len() >= LEAF_MAX_KEYS
    }
}

impl InternalPage {
    pub fn is_full(&self) -> bool {
        self.keys.len() >= INTERNAL_MAX_KEYS
    }
}

impl Page {
    pub fn encode(&self) -> [u8; PAGE_SIZE] {
        let mut buf = [0u8; PAGE_SIZE];
        match self {
            Page::Leaf(leaf) => {
                buf[0] = 0;
                buf[1..3].copy_from_slice(&(leaf.entries.len() as u16).to_le_bytes());
                buf[3..11].copy_from_slice(&leaf.next_leaf.to_le_bytes());
                let mut off = HEADER_SIZE;
                for (k, v) in &leaf.entries {
                    buf[off..off + 8].copy_from_slice(&k.to_le_bytes());
                    off += 8;
                    buf[off..off + VALUE_SIZE].copy_from_slice(v);
                    off += VALUE_SIZE;
                }
            }
            Page::Internal(node) => {
                buf[0] = 1;
                buf[1..3].copy_from_slice(&(node.keys.len() as u16).to_le_bytes());
                // bytes 3..11 unused for internal pages, left as zero
                let mut off = HEADER_SIZE;
                buf[off..off + 8].copy_from_slice(&node.children[0].to_le_bytes());
                off += 8;
                for i in 0..node.keys.len() {
                    buf[off..off + 8].copy_from_slice(&node.keys[i].to_le_bytes());
                    off += 8;
                    buf[off..off + 8].copy_from_slice(&node.children[i + 1].to_le_bytes());
                    off += 8;
                }
            }
        }
        buf
    }

    pub fn decode(buf: &[u8; PAGE_SIZE]) -> Self {
        let num_keys = u16::from_le_bytes([buf[1], buf[2]]) as usize;
        match buf[0] {
            0 => {
                let next_leaf = u64::from_le_bytes(buf[3..11].try_into().unwrap());
                let mut entries = Vec::with_capacity(num_keys);
                let mut off = HEADER_SIZE;
                for _ in 0..num_keys {
                    let k = u64::from_le_bytes(buf[off..off + 8].try_into().unwrap());
                    off += 8;
                    let mut v = [0u8; VALUE_SIZE];
                    v.copy_from_slice(&buf[off..off + VALUE_SIZE]);
                    off += VALUE_SIZE;
                    entries.push((k, v));
                }
                Page::Leaf(LeafPage { entries, next_leaf })
            }
            1 => {
                let mut off = HEADER_SIZE;
                let mut children = Vec::with_capacity(num_keys + 1);
                let mut keys = Vec::with_capacity(num_keys);
                let first_child = u64::from_le_bytes(buf[off..off + 8].try_into().unwrap());
                off += 8;
                children.push(first_child);
                for _ in 0..num_keys {
                    let k = u64::from_le_bytes(buf[off..off + 8].try_into().unwrap());
                    off += 8;
                    let c = u64::from_le_bytes(buf[off..off + 8].try_into().unwrap());
                    off += 8;
                    keys.push(k);
                    children.push(c);
                }
                Page::Internal(InternalPage { keys, children })
            }
            other => panic!("corrupt page: unknown page type byte {other}"),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn leaf_roundtrips_through_encode_decode() {
        let mut entries = Vec::new();
        for i in 0..10u64 {
            let mut v = [0u8; VALUE_SIZE];
            v[0] = i as u8;
            entries.push((i, v));
        }
        let page = Page::Leaf(LeafPage {
            entries,
            next_leaf: 42,
        });
        let encoded = page.encode();
        let decoded = Page::decode(&encoded);
        assert_eq!(page, decoded);
    }

    #[test]
    fn internal_roundtrips_through_encode_decode() {
        let page = Page::Internal(InternalPage {
            keys: vec![10, 20, 30],
            children: vec![1, 2, 3, 4],
        });
        let encoded = page.encode();
        let decoded = Page::decode(&encoded);
        assert_eq!(page, decoded);
    }

    #[test]
    fn leaf_capacity_is_computed_correctly() {
        // sanity: the constant actually fits in one page with room to spare,
        // and one more entry would not fit.
        let used = HEADER_SIZE + LEAF_MAX_KEYS * LEAF_ENTRY_SIZE;
        assert!(used <= PAGE_SIZE);
        assert!(HEADER_SIZE + (LEAF_MAX_KEYS + 1) * LEAF_ENTRY_SIZE > PAGE_SIZE);
    }
}
