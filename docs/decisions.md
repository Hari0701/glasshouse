# Decisions, risks and alternatives

## Open decisions

| Decision | Options | Status |
|---|---|---|
| Name | Glasshouse (placeholder); check GitHub and package registries | Open |
| License | Apache-2.0 or MIT | Choose before going public |
| Storage structure | B+ tree first; evaluate LSM later | B+ tree |
| Language split | Rust storage, Go server, Python intelligence, TypeScript dashboard | Proposed |
| Contract format | protobuf + gRPC | Proposed |
| Start order | Rust storage first, or Go server with an in-process store first | Open |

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

## Rules for mixing languages

- Separate processes with defined contracts, not in-process foreign calls.
- Optional components must degrade gracefully.
- Start with one language for v0.1 to v0.3 if the split slows learning. The storage API must stay clean enough to swap the engine later.
