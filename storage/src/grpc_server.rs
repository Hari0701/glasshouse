//! The gRPC server side of the Storage API contract (`proto/storage.proto`).
//! Go is the client of this (see `server/`); nothing else in this codebase
//! should call into `Database` directly except through here once a process
//! boundary is involved — in-process Rust code (tests, `bin/bench.rs`) still
//! uses `Database` directly, which is fine, since this module is purely the
//! network-facing wrapper around it.
//!
//! Every RPC's actual database work runs via `spawn_blocking`: `Database`'s
//! operations are synchronous and `insert` calls `fsync` (a few ms on a real
//! disk), which would stall the whole async runtime if called directly on a
//! tokio worker thread. `spawn_blocking` moves that work to a thread pool
//! meant for exactly this.
//!
//! v0.5 transactions: `Database::begin` returns a `Transaction<'_>` that
//! borrows `Database` exclusively — perfect for in-process use, but a
//! borrow can't survive across separate gRPC calls (Begin, Insert, Commit
//! are three different requests, often milliseconds to minutes apart). So
//! this service keeps its own transaction buffer (`txn`, a plain
//! `Vec<(key, value)>` behind its own mutex, entirely separate from
//! `Database`'s lock) and only calls into `Database` at Commit time, via
//! `commit_transaction_batch` — the same atomic-batch path `Transaction`
//! itself uses in-process. "Simple concurrency model" (the v0.5 roadmap's
//! own words): only one transaction may be open at a time, server-wide;
//! `Begin` while one is already open is rejected outright rather than
//! queued, and an autocommit `Insert` is rejected the same way — this is a
//! deliberate scope cut (documented in docs/decisions.md), not an
//! oversight.

use crate::db::Database;
use crate::page::VALUE_SIZE;
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, Mutex};
use tonic::{Request, Response, Status};

pub mod pb {
    tonic::include_proto!("glasshouse.storage.v1");
}

use pb::storage_server::{Storage, StorageServer};
use pb::{
    BeginRequest, BeginResponse, CommitRequest, CommitResponse, CurrentVersionRequest, CurrentVersionResponse,
    Entry, GetRequest, GetResponse, InsertRequest, InsertResponse, RangeRequest, RangeResponse, RollbackRequest,
    RollbackResponse,
};

struct OpenTxn {
    id: u64,
    writes: Vec<(u64, [u8; VALUE_SIZE])>,
}

pub struct StorageService {
    db: Arc<Mutex<Database>>,
    txn: Arc<Mutex<Option<OpenTxn>>>,
    next_txn_id: Arc<AtomicU64>,
}

impl StorageService {
    pub fn new(db: Database) -> Self {
        Self {
            db: Arc::new(Mutex::new(db)),
            txn: Arc::new(Mutex::new(None)),
            next_txn_id: Arc::new(AtomicU64::new(1)),
        }
    }

    pub fn into_server(self) -> StorageServer<Self> {
        StorageServer::new(self)
    }
}

fn bad_value_len(len: usize) -> Status {
    Status::invalid_argument(format!(
        "value must be exactly {VALUE_SIZE} bytes (page.rs's fixed VALUE_SIZE for v0.1/v0.2 — \
         variable-length values are real future work, not yet implemented), got {len}"
    ))
}

fn no_such_txn(id: u64) -> Status {
    Status::failed_precondition(format!("no open transaction with id {id} (never begun, already committed/rolled back, or wrong id)"))
}

#[tonic::async_trait]
impl Storage for StorageService {
    async fn insert(&self, request: Request<InsertRequest>) -> Result<Response<InsertResponse>, Status> {
        let req = request.into_inner();
        if req.value.len() != VALUE_SIZE {
            return Err(bad_value_len(req.value.len()));
        }
        let mut value = [0u8; VALUE_SIZE];
        value.copy_from_slice(&req.value);

        match req.txn_id {
            Some(txn_id) => {
                let txn = Arc::clone(&self.txn);
                let key = req.key;
                tokio::task::spawn_blocking(move || {
                    let mut guard = txn.lock().expect("txn mutex poisoned");
                    match guard.as_mut() {
                        Some(open) if open.id == txn_id => {
                            open.writes.push((key, value));
                            Ok(())
                        }
                        _ => Err(no_such_txn(txn_id)),
                    }
                })
                .await
                .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))??;
            }
            None => {
                let db = Arc::clone(&self.db);
                let txn = Arc::clone(&self.txn);
                let key = req.key;
                tokio::task::spawn_blocking(move || {
                    if txn.lock().expect("txn mutex poisoned").is_some() {
                        return Err(Status::failed_precondition(
                            "a transaction is in progress; commit or roll it back before an autocommit insert",
                        ));
                    }
                    let mut db = db.lock().expect("db mutex poisoned");
                    db.insert(key, value).map_err(|e| Status::internal(format!("insert failed: {e}")))
                })
                .await
                .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))??;
            }
        }

        Ok(Response::new(InsertResponse {}))
    }

    async fn get(&self, request: Request<GetRequest>) -> Result<Response<GetResponse>, Status> {
        let req = request.into_inner();
        if req.txn_id.is_some() && req.as_of_version.is_some() {
            return Err(Status::invalid_argument(
                "txn_id and as_of_version are mutually exclusive: reading historically inside an open transaction isn't supported yet",
            ));
        }
        let db = Arc::clone(&self.db);
        let txn = Arc::clone(&self.txn);
        let result = tokio::task::spawn_blocking(move || -> Result<Option<Vec<u8>>, Status> {
            if let Some(txn_id) = req.txn_id {
                let guard = txn.lock().expect("txn mutex poisoned");
                let open = guard.as_ref().filter(|t| t.id == txn_id).ok_or_else(|| no_such_txn(txn_id))?;
                if let Some((_, v)) = open.writes.iter().rev().find(|(k, _)| *k == req.key) {
                    return Ok(Some(v.to_vec()));
                }
                // fall through to the committed database for anything this
                // transaction hasn't itself written yet.
            }
            let mut db = db.lock().expect("db mutex poisoned");
            let result = match req.as_of_version {
                None => db.get(req.key),
                Some(v) => db.as_of(v).map_err(|e| Status::internal(format!("as_of failed: {e}")))?.get(req.key),
            };
            result
                .map(|opt| opt.map(|v| v.to_vec()))
                .map_err(|e| Status::internal(format!("get failed: {e}")))
        })
        .await
        .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))??;

        match result {
            Some(value) => Ok(Response::new(GetResponse { found: true, value })),
            None => Ok(Response::new(GetResponse {
                found: false,
                value: Vec::new(),
            })),
        }
    }

    async fn range(&self, request: Request<RangeRequest>) -> Result<Response<RangeResponse>, Status> {
        let req = request.into_inner();
        if req.txn_id.is_some() && req.as_of_version.is_some() {
            return Err(Status::invalid_argument(
                "txn_id and as_of_version are mutually exclusive: reading historically inside an open transaction isn't supported yet",
            ));
        }
        let db = Arc::clone(&self.db);
        let txn = Arc::clone(&self.txn);
        let entries = tokio::task::spawn_blocking(move || -> Result<Vec<(u64, Vec<u8>)>, Status> {
            let mut db = db.lock().expect("db mutex poisoned");
            let committed = match req.as_of_version {
                None => db.range(req.start_key, req.end_key),
                Some(v) => db
                    .as_of(v)
                    .map_err(|e| Status::internal(format!("as_of failed: {e}")))?
                    .range(req.start_key, req.end_key),
            }
            .map_err(|e| Status::internal(format!("range failed: {e}")))?;

            if let Some(txn_id) = req.txn_id {
                let guard = txn.lock().expect("txn mutex poisoned");
                let open = guard.as_ref().filter(|t| t.id == txn_id).ok_or_else(|| no_such_txn(txn_id))?;
                let mut merged: std::collections::BTreeMap<u64, [u8; VALUE_SIZE]> =
                    committed.into_iter().collect();
                for (k, v) in &open.writes {
                    if *k >= req.start_key && *k <= req.end_key {
                        merged.insert(*k, *v);
                    }
                }
                return Ok(merged.into_iter().map(|(k, v)| (k, v.to_vec())).collect());
            }
            Ok(committed.into_iter().map(|(k, v)| (k, v.to_vec())).collect())
        })
        .await
        .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))??;

        Ok(Response::new(RangeResponse {
            entries: entries.into_iter().map(|(key, value)| Entry { key, value }).collect(),
        }))
    }

    async fn current_version(
        &self,
        _request: Request<CurrentVersionRequest>,
    ) -> Result<Response<CurrentVersionResponse>, Status> {
        let db = Arc::clone(&self.db);
        let version = tokio::task::spawn_blocking(move || {
            let db = db.lock().expect("db mutex poisoned");
            db.current_version()
        })
        .await
        .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))?;

        Ok(Response::new(CurrentVersionResponse { version }))
    }

    async fn begin(&self, _request: Request<BeginRequest>) -> Result<Response<BeginResponse>, Status> {
        let txn = Arc::clone(&self.txn);
        let next_id = Arc::clone(&self.next_txn_id);
        let id = tokio::task::spawn_blocking(move || {
            let mut guard = txn.lock().expect("txn mutex poisoned");
            if let Some(open) = guard.as_ref() {
                return Err(Status::failed_precondition(format!(
                    "a transaction is already in progress (id {}); this server allows only one at a time",
                    open.id
                )));
            }
            let id = next_id.fetch_add(1, Ordering::SeqCst);
            *guard = Some(OpenTxn { id, writes: Vec::new() });
            Ok(id)
        })
        .await
        .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))??;

        Ok(Response::new(BeginResponse { txn_id: id }))
    }

    async fn commit(&self, request: Request<CommitRequest>) -> Result<Response<CommitResponse>, Status> {
        let txn_id = request.into_inner().txn_id;
        let db = Arc::clone(&self.db);
        let txn = Arc::clone(&self.txn);
        tokio::task::spawn_blocking(move || -> Result<(), Status> {
            let writes = {
                let mut guard = txn.lock().expect("txn mutex poisoned");
                match guard.take() {
                    Some(open) if open.id == txn_id => open.writes,
                    Some(open) => {
                        // Not ours — put it back; this request named the
                        // wrong id, don't silently commit someone else's.
                        let their_id = open.id;
                        *guard = Some(open);
                        return Err(no_such_txn(their_id));
                    }
                    None => return Err(no_such_txn(txn_id)),
                }
            };
            let mut db = db.lock().expect("db mutex poisoned");
            db.commit_transaction_batch(txn_id, &writes)
                .map_err(|e| Status::internal(format!("commit failed: {e}")))
        })
        .await
        .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))??;

        Ok(Response::new(CommitResponse {}))
    }

    async fn rollback(&self, request: Request<RollbackRequest>) -> Result<Response<RollbackResponse>, Status> {
        let txn_id = request.into_inner().txn_id;
        let txn = Arc::clone(&self.txn);
        tokio::task::spawn_blocking(move || {
            let mut guard = txn.lock().expect("txn mutex poisoned");
            match guard.as_ref() {
                Some(open) if open.id == txn_id => {
                    *guard = None; // nothing durable was ever written — just drop the buffer.
                    Ok(())
                }
                _ => Err(no_such_txn(txn_id)),
            }
        })
        .await
        .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))??;

        Ok(Response::new(RollbackResponse {}))
    }
}
