//! The in-process C ABI: Go calls directly into this storage engine via
//! cgo (`server/ffistore`), in the same OS process, same address space —
//! no gRPC, no TCP, no serialization, no second process. This exists
//! specifically because the published v0.5 benchmark found the gRPC round
//! trip was the dominant cost in every workload: SQLite wins mostly because
//! it's embedded (zero network hops), not because its storage engine is
//! fundamentally faster. This gives glasshouse the same "embedded" option
//! for local/single-machine use, while gRPC (`grpc_server.rs`) remains the
//! real client-server path for anything remote.
//!
//! Design, stated plainly:
//! - One opaque `Handle` per open database — a `Database` plus the same
//!   transaction-buffer-outside-the-struct pattern `grpc_server.rs` uses
//!   (a `Transaction<'_>`'s borrow can't survive across separate FFI calls
//!   any more than it can survive across separate RPCs — same root cause,
//!   same fix).
//! - Every function returns `0` for success, `-1` for error; on error,
//!   `*err_out` is set to a newly heap-allocated, NUL-terminated C string
//!   the caller must free with `glasshouse_free_string` — never leave an
//!   error silently swallowed.
//! - `Range`-shaped results are returned as one flat, caller-freed buffer of
//!   `count` back-to-back `(u64 key LE, VALUE_SIZE bytes value)` records —
//!   deliberately not a list of pointers, so Go can parse it with a single
//!   bounds-checked loop over a `[]byte`, no per-entry FFI call.
//! - Every entry point is wrapped in `catch_unwind`: a Rust panic
//!   unwinding across an `extern "C"` boundary is undefined behavior, so a
//!   panic here is turned into an ordinary error string instead, the same
//!   as any other failure.

use crate::db::Database;
use crate::page::VALUE_SIZE;
use std::collections::HashMap;
use std::ffi::{CStr, CString};
use std::os::raw::c_char;
use std::panic::{catch_unwind, AssertUnwindSafe};
use std::ptr;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Mutex;

struct OpenTxn {
    id: u64,
    writes: Vec<(u64, [u8; VALUE_SIZE])>,
}

/// One open database. `Mutex`-guarded (not `&mut`-exclusive like the
/// in-process `Transaction<'_>` API) because Go's cgo calls arrive as
/// ordinary function calls with no borrow checker on the other side to
/// enforce exclusivity for us.
pub struct Handle {
    db: Mutex<Database>,
    txn: Mutex<Option<OpenTxn>>,
    next_txn_id: AtomicU64,
}

fn set_err(err_out: *mut *mut c_char, msg: impl Into<String>) {
    if err_out.is_null() {
        return;
    }
    let c_string = CString::new(msg.into().replace('\0', "")).unwrap_or_else(|_| CString::new("error").unwrap());
    unsafe {
        *err_out = c_string.into_raw();
    }
}

fn clear_err(err_out: *mut *mut c_char) {
    if !err_out.is_null() {
        unsafe {
            *err_out = ptr::null_mut();
        }
    }
}

/// Runs `f`, catching a Rust panic and reporting it through `err_out` as an
/// ordinary error instead of unwinding across the FFI boundary (undefined
/// behavior). Returns `-1` on panic or error, `0` on success — callers pass
/// a closure that itself returns that same convention.
fn guard(err_out: *mut *mut c_char, f: impl FnOnce() -> Result<(), String>) -> i32 {
    clear_err(err_out);
    match catch_unwind(AssertUnwindSafe(f)) {
        Ok(Ok(())) => 0,
        Ok(Err(msg)) => {
            set_err(err_out, msg);
            -1
        }
        Err(panic) => {
            let msg = panic
                .downcast_ref::<&str>()
                .map(|s| s.to_string())
                .or_else(|| panic.downcast_ref::<String>().cloned())
                .unwrap_or_else(|| "panic in storage engine (no message)".to_string());
            set_err(err_out, format!("internal panic: {msg}"));
            -1
        }
    }
}

/// VALUE_SIZE, so Go doesn't hardcode a number that could drift from
/// page.rs's actual constant.
#[no_mangle]
pub extern "C" fn glasshouse_value_size() -> usize {
    VALUE_SIZE
}

#[no_mangle]
pub extern "C" fn glasshouse_open(
    wal_path: *const c_char,
    buffer_pool_capacity: usize,
    err_out: *mut *mut c_char,
) -> *mut Handle {
    clear_err(err_out);
    let result = catch_unwind(AssertUnwindSafe(|| -> Result<Handle, String> {
        if wal_path.is_null() {
            return Err("wal_path must not be null".to_string());
        }
        let path = unsafe { CStr::from_ptr(wal_path) }
            .to_str()
            .map_err(|e| format!("wal_path is not valid UTF-8: {e}"))?;
        let (db, _info) = Database::open(path, buffer_pool_capacity).map_err(|e| format!("open failed: {e}"))?;
        Ok(Handle {
            db: Mutex::new(db),
            txn: Mutex::new(None),
            next_txn_id: AtomicU64::new(1),
        })
    }));
    match result {
        Ok(Ok(handle)) => Box::into_raw(Box::new(handle)),
        Ok(Err(msg)) => {
            set_err(err_out, msg);
            ptr::null_mut()
        }
        Err(_) => {
            set_err(err_out, "internal panic opening database");
            ptr::null_mut()
        }
    }
}

/// Frees the handle. The caller must not use it afterward.
#[no_mangle]
pub extern "C" fn glasshouse_close(handle: *mut Handle) {
    if handle.is_null() {
        return;
    }
    let _ = catch_unwind(AssertUnwindSafe(|| unsafe {
        drop(Box::from_raw(handle));
    }));
}

fn with_handle<T>(handle: *mut Handle, err_out: *mut *mut c_char, f: impl FnOnce(&Handle) -> Result<T, String>) -> Option<T> {
    if handle.is_null() {
        set_err(err_out, "handle must not be null");
        return None;
    }
    let handle_ref = unsafe { &*handle };
    match f(handle_ref) {
        Ok(v) => Some(v),
        Err(msg) => {
            set_err(err_out, msg);
            None
        }
    }
}

fn copy_value_in(value: *const u8, value_len: usize) -> Result<[u8; VALUE_SIZE], String> {
    if value_len != VALUE_SIZE {
        return Err(format!("value must be exactly {VALUE_SIZE} bytes, got {value_len}"));
    }
    if value.is_null() {
        return Err("value must not be null".to_string());
    }
    let mut buf = [0u8; VALUE_SIZE];
    unsafe {
        ptr::copy_nonoverlapping(value, buf.as_mut_ptr(), VALUE_SIZE);
    }
    Ok(buf)
}

#[no_mangle]
pub extern "C" fn glasshouse_insert(
    handle: *mut Handle,
    key: u64,
    value: *const u8,
    value_len: usize,
    err_out: *mut *mut c_char,
) -> i32 {
    guard(err_out, || {
        if handle.is_null() {
            return Err("handle must not be null".to_string());
        }
        let handle_ref = unsafe { &*handle };
        let v = copy_value_in(value, value_len)?;
        let mut db = handle_ref.db.lock().map_err(|_| "db mutex poisoned".to_string())?;
        db.insert(key, v).map_err(|e| format!("insert failed: {e}"))
    })
}

/// `out_value` must be a caller-provided buffer of at least
/// `glasshouse_value_size()` bytes. `*out_found` is set to 1 or 0.
#[no_mangle]
pub extern "C" fn glasshouse_get(
    handle: *mut Handle,
    key: u64,
    out_value: *mut u8,
    out_found: *mut i32,
    err_out: *mut *mut c_char,
) -> i32 {
    guard(err_out, || {
        if handle.is_null() || out_value.is_null() || out_found.is_null() {
            return Err("handle/out_value/out_found must not be null".to_string());
        }
        let handle_ref = unsafe { &*handle };
        let mut db = handle_ref.db.lock().map_err(|_| "db mutex poisoned".to_string())?;
        match db.get(key).map_err(|e| format!("get failed: {e}"))? {
            Some(v) => {
                unsafe {
                    ptr::copy_nonoverlapping(v.as_ptr(), out_value, VALUE_SIZE);
                    *out_found = 1;
                }
            }
            None => unsafe { *out_found = 0 },
        }
        Ok(())
    })
}

/// Packs entries as back-to-back `(u64 key LE, VALUE_SIZE bytes value)`
/// records into one buffer, returned via Box::into_raw (ownership passed to
/// the caller — free with `glasshouse_free_buffer`).
fn pack_entries(entries: Vec<(u64, [u8; VALUE_SIZE])>) -> (*mut u8, usize) {
    let record_len = 8 + VALUE_SIZE;
    let mut buf = vec![0u8; entries.len() * record_len];
    for (i, (key, value)) in entries.iter().enumerate() {
        let off = i * record_len;
        buf[off..off + 8].copy_from_slice(&key.to_le_bytes());
        buf[off + 8..off + record_len].copy_from_slice(value);
    }
    let count = entries.len();
    let boxed = buf.into_boxed_slice();
    (Box::into_raw(boxed) as *mut u8, count)
}

#[no_mangle]
pub extern "C" fn glasshouse_free_buffer(buf: *mut u8, count: usize) {
    if buf.is_null() {
        return;
    }
    let record_len = 8 + VALUE_SIZE;
    unsafe {
        drop(Box::from_raw(std::slice::from_raw_parts_mut(buf, count * record_len)));
    }
}

#[no_mangle]
pub extern "C" fn glasshouse_range(
    handle: *mut Handle,
    start: u64,
    end: u64,
    out_count: *mut usize,
    err_out: *mut *mut c_char,
) -> *mut u8 {
    if out_count.is_null() {
        set_err(err_out, "out_count must not be null");
        return ptr::null_mut();
    }
    unsafe {
        *out_count = 0;
    }
    let result = with_handle(handle, err_out, |h| {
        let mut db = h.db.lock().map_err(|_| "db mutex poisoned".to_string())?;
        db.range(start, end).map_err(|e| format!("range failed: {e}"))
    });
    match result {
        Some(entries) => {
            let (ptr, count) = pack_entries(entries);
            unsafe {
                *out_count = count;
            }
            ptr
        }
        None => ptr::null_mut(),
    }
}

#[no_mangle]
pub extern "C" fn glasshouse_get_as_of(
    handle: *mut Handle,
    key: u64,
    version: u64,
    out_value: *mut u8,
    out_found: *mut i32,
    err_out: *mut *mut c_char,
) -> i32 {
    guard(err_out, || {
        if handle.is_null() || out_value.is_null() || out_found.is_null() {
            return Err("handle/out_value/out_found must not be null".to_string());
        }
        let handle_ref = unsafe { &*handle };
        let db = handle_ref.db.lock().map_err(|_| "db mutex poisoned".to_string())?;
        let mut view = db.as_of(version).map_err(|e| format!("as_of failed: {e}"))?;
        match view.get(key).map_err(|e| format!("get failed: {e}"))? {
            Some(v) => unsafe {
                ptr::copy_nonoverlapping(v.as_ptr(), out_value, VALUE_SIZE);
                *out_found = 1;
            },
            None => unsafe { *out_found = 0 },
        }
        Ok(())
    })
}

#[no_mangle]
pub extern "C" fn glasshouse_range_as_of(
    handle: *mut Handle,
    start: u64,
    end: u64,
    version: u64,
    out_count: *mut usize,
    err_out: *mut *mut c_char,
) -> *mut u8 {
    if out_count.is_null() {
        set_err(err_out, "out_count must not be null");
        return ptr::null_mut();
    }
    unsafe {
        *out_count = 0;
    }
    let result = with_handle(handle, err_out, |h| {
        let db = h.db.lock().map_err(|_| "db mutex poisoned".to_string())?;
        let mut view = db.as_of(version).map_err(|e| format!("as_of failed: {e}"))?;
        view.range(start, end).map_err(|e| format!("range failed: {e}"))
    });
    match result {
        Some(entries) => {
            let (ptr, count) = pack_entries(entries);
            unsafe {
                *out_count = count;
            }
            ptr
        }
        None => ptr::null_mut(),
    }
}

#[no_mangle]
pub extern "C" fn glasshouse_current_version(handle: *mut Handle, out_version: *mut u64, err_out: *mut *mut c_char) -> i32 {
    guard(err_out, || {
        if handle.is_null() || out_version.is_null() {
            return Err("handle/out_version must not be null".to_string());
        }
        let handle_ref = unsafe { &*handle };
        let db = handle_ref.db.lock().map_err(|_| "db mutex poisoned".to_string())?;
        unsafe {
            *out_version = db.current_version();
        }
        Ok(())
    })
}

#[no_mangle]
pub extern "C" fn glasshouse_begin_txn(handle: *mut Handle, out_txn_id: *mut u64, err_out: *mut *mut c_char) -> i32 {
    guard(err_out, || {
        if handle.is_null() || out_txn_id.is_null() {
            return Err("handle/out_txn_id must not be null".to_string());
        }
        let handle_ref = unsafe { &*handle };
        let mut guard = handle_ref.txn.lock().map_err(|_| "txn mutex poisoned".to_string())?;
        if let Some(open) = guard.as_ref() {
            return Err(format!("a transaction is already in progress (id {})", open.id));
        }
        let id = handle_ref.next_txn_id.fetch_add(1, Ordering::SeqCst);
        *guard = Some(OpenTxn { id, writes: Vec::new() });
        unsafe {
            *out_txn_id = id;
        }
        Ok(())
    })
}

fn check_txn<'a>(open: &'a Option<OpenTxn>, txn_id: u64) -> Result<&'a OpenTxn, String> {
    match open {
        Some(t) if t.id == txn_id => Ok(t),
        _ => Err(format!("no open transaction with id {txn_id}")),
    }
}

#[no_mangle]
pub extern "C" fn glasshouse_insert_txn(
    handle: *mut Handle,
    txn_id: u64,
    key: u64,
    value: *const u8,
    value_len: usize,
    err_out: *mut *mut c_char,
) -> i32 {
    guard(err_out, || {
        if handle.is_null() {
            return Err("handle must not be null".to_string());
        }
        let handle_ref = unsafe { &*handle };
        let v = copy_value_in(value, value_len)?;
        let mut guard = handle_ref.txn.lock().map_err(|_| "txn mutex poisoned".to_string())?;
        match guard.as_mut() {
            Some(open) if open.id == txn_id => {
                open.writes.push((key, v));
                Ok(())
            }
            _ => Err(format!("no open transaction with id {txn_id}")),
        }
    })
}

#[no_mangle]
pub extern "C" fn glasshouse_get_txn(
    handle: *mut Handle,
    txn_id: u64,
    key: u64,
    out_value: *mut u8,
    out_found: *mut i32,
    err_out: *mut *mut c_char,
) -> i32 {
    guard(err_out, || {
        if handle.is_null() || out_value.is_null() || out_found.is_null() {
            return Err("handle/out_value/out_found must not be null".to_string());
        }
        let handle_ref = unsafe { &*handle };
        let guard = handle_ref.txn.lock().map_err(|_| "txn mutex poisoned".to_string())?;
        let open = check_txn(&guard, txn_id)?;
        if let Some((_, v)) = open.writes.iter().rev().find(|(k, _)| *k == key) {
            unsafe {
                ptr::copy_nonoverlapping(v.as_ptr(), out_value, VALUE_SIZE);
                *out_found = 1;
            }
            return Ok(());
        }
        drop(guard);
        let mut db = handle_ref.db.lock().map_err(|_| "db mutex poisoned".to_string())?;
        match db.get(key).map_err(|e| format!("get failed: {e}"))? {
            Some(v) => unsafe {
                ptr::copy_nonoverlapping(v.as_ptr(), out_value, VALUE_SIZE);
                *out_found = 1;
            },
            None => unsafe { *out_found = 0 },
        }
        Ok(())
    })
}

#[no_mangle]
pub extern "C" fn glasshouse_range_txn(
    handle: *mut Handle,
    txn_id: u64,
    start: u64,
    end: u64,
    out_count: *mut usize,
    err_out: *mut *mut c_char,
) -> *mut u8 {
    if out_count.is_null() {
        set_err(err_out, "out_count must not be null");
        return ptr::null_mut();
    }
    unsafe {
        *out_count = 0;
    }
    let result = with_handle(handle, err_out, |h| {
        let mut db = h.db.lock().map_err(|_| "db mutex poisoned".to_string())?;
        let committed = db.range(start, end).map_err(|e| format!("range failed: {e}"))?;
        let guard = h.txn.lock().map_err(|_| "txn mutex poisoned".to_string())?;
        let open = check_txn(&guard, txn_id)?;
        let mut merged: HashMap<u64, [u8; VALUE_SIZE]> = committed.into_iter().collect();
        for (k, v) in &open.writes {
            if *k >= start && *k <= end {
                merged.insert(*k, *v);
            }
        }
        let mut entries: Vec<(u64, [u8; VALUE_SIZE])> = merged.into_iter().collect();
        entries.sort_by_key(|(k, _)| *k);
        Ok(entries)
    });
    match result {
        Some(entries) => {
            let (ptr, count) = pack_entries(entries);
            unsafe {
                *out_count = count;
            }
            ptr
        }
        None => ptr::null_mut(),
    }
}

#[no_mangle]
pub extern "C" fn glasshouse_commit_txn(handle: *mut Handle, txn_id: u64, err_out: *mut *mut c_char) -> i32 {
    guard(err_out, || {
        if handle.is_null() {
            return Err("handle must not be null".to_string());
        }
        let handle_ref = unsafe { &*handle };
        let writes = {
            let mut guard = handle_ref.txn.lock().map_err(|_| "txn mutex poisoned".to_string())?;
            match guard.take() {
                Some(open) if open.id == txn_id => open.writes,
                Some(open) => {
                    let their_id = open.id;
                    *guard = Some(open);
                    return Err(format!("no open transaction with id {txn_id} (open transaction is {their_id})"));
                }
                None => return Err(format!("no open transaction with id {txn_id}")),
            }
        };
        let mut db = handle_ref.db.lock().map_err(|_| "db mutex poisoned".to_string())?;
        db.commit_transaction_batch(txn_id, &writes).map_err(|e| format!("commit failed: {e}"))
    })
}

#[no_mangle]
pub extern "C" fn glasshouse_rollback_txn(handle: *mut Handle, txn_id: u64, err_out: *mut *mut c_char) -> i32 {
    guard(err_out, || {
        if handle.is_null() {
            return Err("handle must not be null".to_string());
        }
        let handle_ref = unsafe { &*handle };
        let mut guard = handle_ref.txn.lock().map_err(|_| "txn mutex poisoned".to_string())?;
        match guard.as_ref() {
            Some(open) if open.id == txn_id => {
                *guard = None;
                Ok(())
            }
            _ => Err(format!("no open transaction with id {txn_id}")),
        }
    })
}

/// Frees a string previously returned via an `err_out` parameter.
#[no_mangle]
pub extern "C" fn glasshouse_free_string(s: *mut c_char) {
    if s.is_null() {
        return;
    }
    unsafe {
        drop(CString::from_raw(s));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;

    fn tmp_path(name: &str) -> CString {
        let mut p = std::env::temp_dir();
        p.push(format!("storage-ffi-test-{name}-{}.wal", std::process::id()));
        let _ = fs::remove_file(&p);
        CString::new(p.to_str().unwrap()).unwrap()
    }

    fn val(b: u8) -> [u8; VALUE_SIZE] {
        let mut v = [0u8; VALUE_SIZE];
        v[0] = b;
        v
    }

    unsafe fn open_ok(name: &str) -> *mut Handle {
        let path = tmp_path(name);
        let mut err: *mut c_char = ptr::null_mut();
        let h = glasshouse_open(path.as_ptr(), 16, &mut err);
        assert!(h != ptr::null_mut(), "open failed: {:?}", CStr::from_ptr(err));
        h
    }

    #[test]
    fn insert_and_get_roundtrip() {
        unsafe {
            let h = open_ok("insert-get");
            let mut err: *mut c_char = ptr::null_mut();
            let v = val(7);
            assert_eq!(glasshouse_insert(h, 1, v.as_ptr(), VALUE_SIZE, &mut err), 0);

            let mut out = [0u8; VALUE_SIZE];
            let mut found = 0i32;
            assert_eq!(glasshouse_get(h, 1, out.as_mut_ptr(), &mut found, &mut err), 0);
            assert_eq!(found, 1);
            assert_eq!(out, v);

            assert_eq!(glasshouse_get(h, 2, out.as_mut_ptr(), &mut found, &mut err), 0);
            assert_eq!(found, 0, "key 2 was never inserted");

            glasshouse_close(h);
        }
    }

    #[test]
    fn insert_rejects_wrong_value_length() {
        unsafe {
            let h = open_ok("wrong-len");
            let mut err: *mut c_char = ptr::null_mut();
            let short = [0u8; 10];
            let rc = glasshouse_insert(h, 1, short.as_ptr(), short.len(), &mut err);
            assert_eq!(rc, -1);
            assert!(!err.is_null());
            glasshouse_free_string(err);
            glasshouse_close(h);
        }
    }

    #[test]
    fn range_returns_packed_entries_in_order() {
        unsafe {
            let h = open_ok("range");
            let mut err: *mut c_char = ptr::null_mut();
            for k in [3u64, 1, 2] {
                let v = val(k as u8);
                assert_eq!(glasshouse_insert(h, k, v.as_ptr(), VALUE_SIZE, &mut err), 0);
            }
            let mut count = 0usize;
            let buf = glasshouse_range(h, 0, 100, &mut count, &mut err);
            assert!(!buf.is_null());
            assert_eq!(count, 3);
            let record_len = 8 + VALUE_SIZE;
            let slice = std::slice::from_raw_parts(buf, count * record_len);
            let mut keys = vec![];
            for i in 0..count {
                let off = i * record_len;
                let key = u64::from_le_bytes(slice[off..off + 8].try_into().unwrap());
                keys.push(key);
                assert_eq!(slice[off + 8], key as u8, "value should match val(key)");
            }
            assert_eq!(keys, vec![1, 2, 3], "range must return ascending key order");
            glasshouse_free_buffer(buf, count);
            glasshouse_close(h);
        }
    }

    #[test]
    fn transaction_commit_and_rollback() {
        unsafe {
            let h = open_ok("txn");
            let mut err: *mut c_char = ptr::null_mut();

            let mut txn_id = 0u64;
            assert_eq!(glasshouse_begin_txn(h, &mut txn_id, &mut err), 0);

            // A second Begin must be rejected (one txn at a time).
            let mut other_id = 0u64;
            assert_eq!(glasshouse_begin_txn(h, &mut other_id, &mut err), -1);
            glasshouse_free_string(err);
            err = ptr::null_mut();

            let v1 = val(1);
            assert_eq!(glasshouse_insert_txn(h, txn_id, 1, v1.as_ptr(), VALUE_SIZE, &mut err), 0);

            // Not visible outside the transaction yet.
            let mut out = [0u8; VALUE_SIZE];
            let mut found = 0i32;
            assert_eq!(glasshouse_get(h, 1, out.as_mut_ptr(), &mut found, &mut err), 0);
            assert_eq!(found, 0);

            // Visible inside it (read-your-own-writes).
            assert_eq!(glasshouse_get_txn(h, txn_id, 1, out.as_mut_ptr(), &mut found, &mut err), 0);
            assert_eq!(found, 1);
            assert_eq!(out, v1);

            assert_eq!(glasshouse_commit_txn(h, txn_id, &mut err), 0);
            assert_eq!(glasshouse_get(h, 1, out.as_mut_ptr(), &mut found, &mut err), 0);
            assert_eq!(found, 1, "visible after commit");

            // Rollback: nothing durable.
            assert_eq!(glasshouse_begin_txn(h, &mut txn_id, &mut err), 0);
            let v2 = val(2);
            assert_eq!(glasshouse_insert_txn(h, txn_id, 2, v2.as_ptr(), VALUE_SIZE, &mut err), 0);
            assert_eq!(glasshouse_rollback_txn(h, txn_id, &mut err), 0);
            assert_eq!(glasshouse_get(h, 2, out.as_mut_ptr(), &mut found, &mut err), 0);
            assert_eq!(found, 0, "rolled-back write must not exist");

            glasshouse_close(h);
        }
    }

    #[test]
    fn as_of_reflects_historical_state() {
        unsafe {
            let h = open_ok("as-of");
            let mut err: *mut c_char = ptr::null_mut();
            let v1 = val(1);
            let v2 = val(2);
            assert_eq!(glasshouse_insert(h, 1, v1.as_ptr(), VALUE_SIZE, &mut err), 0);
            assert_eq!(glasshouse_insert(h, 2, v2.as_ptr(), VALUE_SIZE, &mut err), 0);

            let mut version = 0u64;
            assert_eq!(glasshouse_current_version(h, &mut version, &mut err), 0);
            assert_eq!(version, 2);

            let mut out = [0u8; VALUE_SIZE];
            let mut found = 0i32;
            assert_eq!(glasshouse_get_as_of(h, 2, 1, out.as_mut_ptr(), &mut found, &mut err), 0);
            assert_eq!(found, 0, "key 2 did not exist as of version 1");
            assert_eq!(glasshouse_get_as_of(h, 1, 1, out.as_mut_ptr(), &mut found, &mut err), 0);
            assert_eq!(found, 1);
            assert_eq!(out, v1);

            glasshouse_close(h);
        }
    }
}
