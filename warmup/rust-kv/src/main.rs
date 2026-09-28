//! Interactive CLI for the v0.0 warm-up KV store. Not a real client protocol —
//! just enough to put/get/delete by hand and see the WAL + recovery behavior
//! work end to end. Try: run it, `put a 1`, `put b 2`, kill it (Ctrl+C) mid-run,
//! then run it again with the same WAL path and `get a`.

use rust_kv::KvStore;
use std::io::{self, BufRead, Write};

fn main() -> io::Result<()> {
    let path = std::env::args()
        .nth(1)
        .unwrap_or_else(|| "rust-kv.wal".to_string());

    let (mut store, replayed, stopped_early) = KvStore::open(&path)?;
    println!("opened {path}");
    println!(
        "replayed {replayed} record(s) from the WAL{}",
        if stopped_early {
            " (stopped early: a torn/corrupt trailing record was dropped, as expected after a crash)"
        } else {
            ""
        }
    );
    println!("{} key(s) currently live. commands: put <k> <v> | get <k> | delete <k> | len | quit", store.len());

    let stdin = io::stdin();
    loop {
        print!("> ");
        io::stdout().flush()?;
        let mut line = String::new();
        if stdin.lock().read_line(&mut line)? == 0 {
            break; // EOF
        }
        let parts: Vec<&str> = line.trim().split_whitespace().collect();
        match parts.as_slice() {
            ["put", k, v] => {
                store.put(k.as_bytes(), v.as_bytes())?;
                println!("ok");
            }
            ["get", k] => match store.get(k.as_bytes()) {
                Some(v) => println!("{}", String::from_utf8_lossy(v)),
                None => println!("(not found)"),
            },
            ["delete", k] => {
                store.delete(k.as_bytes())?;
                println!("ok");
            }
            ["len"] => println!("{}", store.len()),
            ["quit"] | ["exit"] => break,
            [] => continue,
            _ => println!("commands: put <k> <v> | get <k> | delete <k> | len | quit"),
        }
    }
    Ok(())
}
