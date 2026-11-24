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

use crate::db::Database;
use crate::page::VALUE_SIZE;
use std::sync::{Arc, Mutex};
use tonic::{Request, Response, Status};

pub mod pb {
    tonic::include_proto!("glasshouse.storage.v1");
}

use pb::storage_server::{Storage, StorageServer};
use pb::{
    CurrentVersionRequest, CurrentVersionResponse, Entry, GetRequest, GetResponse, InsertRequest,
    InsertResponse, RangeRequest, RangeResponse,
};

pub struct StorageService {
    db: Arc<Mutex<Database>>,
}

impl StorageService {
    pub fn new(db: Database) -> Self {
        Self {
            db: Arc::new(Mutex::new(db)),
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

#[tonic::async_trait]
impl Storage for StorageService {
    async fn insert(&self, request: Request<InsertRequest>) -> Result<Response<InsertResponse>, Status> {
        let req = request.into_inner();
        if req.value.len() != VALUE_SIZE {
            return Err(bad_value_len(req.value.len()));
        }
        let mut value = [0u8; VALUE_SIZE];
        value.copy_from_slice(&req.value);

        let db = Arc::clone(&self.db);
        let key = req.key;
        tokio::task::spawn_blocking(move || {
            let mut db = db.lock().expect("db mutex poisoned");
            db.insert(key, value)
        })
        .await
        .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))?
        .map_err(|e| Status::internal(format!("insert failed: {e}")))?;

        Ok(Response::new(InsertResponse {}))
    }

    async fn get(&self, request: Request<GetRequest>) -> Result<Response<GetResponse>, Status> {
        let req = request.into_inner();
        let db = Arc::clone(&self.db);
        let result = tokio::task::spawn_blocking(move || {
            let mut db = db.lock().expect("db mutex poisoned");
            match req.as_of_version {
                None => db.get(req.key),
                Some(v) => db.as_of(v)?.get(req.key),
            }
        })
        .await
        .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))?
        .map_err(|e| Status::internal(format!("get failed: {e}")))?;

        match result {
            Some(value) => Ok(Response::new(GetResponse {
                found: true,
                value: value.to_vec(),
            })),
            None => Ok(Response::new(GetResponse {
                found: false,
                value: Vec::new(),
            })),
        }
    }

    async fn range(&self, request: Request<RangeRequest>) -> Result<Response<RangeResponse>, Status> {
        let req = request.into_inner();
        let db = Arc::clone(&self.db);
        let entries = tokio::task::spawn_blocking(move || {
            let mut db = db.lock().expect("db mutex poisoned");
            match req.as_of_version {
                None => db.range(req.start_key, req.end_key),
                Some(v) => db.as_of(v)?.range(req.start_key, req.end_key),
            }
        })
        .await
        .map_err(|e| Status::internal(format!("worker thread panicked: {e}")))?
        .map_err(|e| Status::internal(format!("range failed: {e}")))?;

        Ok(Response::new(RangeResponse {
            entries: entries
                .into_iter()
                .map(|(key, value)| Entry {
                    key,
                    value: value.to_vec(),
                })
                .collect(),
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
}
