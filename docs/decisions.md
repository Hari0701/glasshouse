# Decisions, risks and alternatives

## Open decisions

| Decision | Options | Status |
|---|---|---|
| Name | GlasshouseDB — checked: `glasshouse` alone is taken on every major TLD (.com since 2002, .io, .ai) and as a GitHub namespace (393+ existing repos named "glasshouse"); `glasshousedb` is free on both. Repo renamed to `Hari0701/glasshousedb`. | Decided |
| License | Apache-2.0 or MIT | Choose before going public |
| Storage structure | B+ tree first; evaluate LSM later | B+ tree |
| Language split | Rust storage, Go server, Python intelligence, TypeScript dashboard | Proposed |
| Contract format | protobuf + gRPC | Proposed |
| Start order | Rust storage first, or Go server with an in-process store first | Open |
| Desktop packaging | Ship a native Mac/Windows app (not just a server + Docker image) so someone can download and run GlasshouseDB locally with no setup | Noted — design for later, see below |

## Risks

- **Scope.** Four languages and four components is a lot. Mitigation: vertical slice first, and ship v0.1 to v0.3 before adding the Python and dashboard parts in depth.
- **Learning curve.** Rust and Go skills are still being built. Mitigation: the v0.0 warm-up.
- **Correctness.** Database bugs can lose data. Mitigation: crash tests and randomized comparison with SQLite from the start.
- **Contributors.** Few people know all four languages. Mitigation: small documented components with clear contracts, and a one-command demo.
- **Over-claiming.** Mitigation: every performance claim links to a reproducible benchmark.

## Where existing databases lag (research notes)

Candidate weaknesses to target later, once the core works:
- Row-count estimates are often wrong on correlated or skewed data.
- LSM compaction causes latency spikes and write amplification.
- B-trees suffer on random-write-heavy workloads.
- Throughput collapses under hot-row contention.
- Vector indexes handle updates and deletes poorly.
- Crash recovery and cold start can be slow on large databases.

Method: pick one weakness, reproduce it on an existing engine with a benchmark, read prior work, design one improvement, measure honestly, and test for correctness.

## Alternatives considered

- **Mini event-streaming log** (a small Kafka): Rust log segments, Go brokers, Python monitoring, TypeScript topic viewer.
- **Deterministic agent runtime:** records every step of an AI agent so a run can be replayed exactly.
- **Single-language version** in Go: simpler, but gives up the safety and control Rust offers for storage.

## Desktop app (Mac / Windows)

Alongside the server + container path (v0.6), GlasshouseDB should also be downloadable as a native desktop
app — like DBeaver or TablePlus, but for *our own* engine, not a client for someone else's. Double-click,
no Docker, no terminal, a local database running with the explain-trace dashboard built in.

- **Likely shape: [Tauri](https://tauri.app/)**, not Electron. The dashboard is already TypeScript/Next.js,
  so Tauri wraps it in a native webview (far smaller binary than Electron — tens of MB, not hundreds), and
  its backend is Rust, which can embed the storage engine directly in-process instead of going over gRPC —
  a second, desktop-specific deployment mode alongside the networked client/server one.
- The Go SQL/planner layer would need to compile to a library the Rust/Tauri shell can call (cgo export or
  a local gRPC loopback) rather than running as a separate network service — needs a short design note once
  v0.3 (SQL layer) exists; don't design this in detail before there's a SQL layer to embed.
- Packaging/signing: macOS needs a Developer ID + notarization to avoid Gatekeeper warnings; Windows needs
  code signing to avoid SmartScreen warnings. Both cost money/time — budget for this near the v0.3/v0.6
  public-launch window, not before.
- Exit criterion (tentative, place in roadmap once reached): download the app, no terminal, create a table,
  run a query, see its explain trace in the UI, within two minutes of first opening it.

## Rules for mixing languages

- Separate processes with defined contracts, not in-process foreign calls.
- Optional components must degrade gracefully.
- Start with one language for v0.1 to v0.3 if the split slows learning. The storage API must stay clean enough to swap the engine later.
