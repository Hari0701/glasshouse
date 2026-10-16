//! Runs the Storage API as a gRPC server. Usage:
//!   grpc_server <wal_path> <listen_addr>
//! e.g. grpc_server my.wal 127.0.0.1:50051
//!
//! Exits cleanly on Ctrl+C / SIGTERM so a test harness can shut it down
//! without a SIGKILL (SIGKILL is reserved for the crash-recovery test, which
//! is a different test on purpose).

use storage::db::Database;
use storage::grpc_server::StorageService;

#[tokio::main]
async fn main() -> Result<(), Box<dyn std::error::Error>> {
    let wal_path = std::env::args()
        .nth(1)
        .expect("usage: grpc_server <wal_path> <listen_addr>");
    let addr: std::net::SocketAddr = std::env::args()
        .nth(2)
        .expect("usage: grpc_server <wal_path> <listen_addr>")
        .parse()?;

    let (db, info) = Database::open(&wal_path, 256)?;
    eprintln!(
        "glasshouse storage gRPC server: replayed {} record(s) from {wal_path}{}",
        info.replayed,
        if info.stopped_early {
            " (recovered from a torn trailing record)"
        } else {
            ""
        }
    );

    let service = StorageService::new(db).into_server();
    eprintln!("listening on {addr}");

    tonic::transport::Server::builder()
        .add_service(service)
        .serve_with_shutdown(addr, async {
            tokio::signal::ctrl_c().await.ok();
            eprintln!("shutting down");
        })
        .await?;

    Ok(())
}
