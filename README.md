# Glasshouse (working name)

A transparent data platform: it stores data, answers queries, and **shows its work**.

Every result comes with a trace of why it came back. Every change is versioned, so you can ask what the data looked like at any earlier moment. A learned component estimates query costs, and a live dashboard shows what the engine is doing.

> Status: planning. Nothing is built yet. This repository is private until v0.3.

## The claim

Most databases are black boxes. Glasshouse is built so you can see inside:

1. **Explain everything.** Each query returns rows plus a trace of the pages, indexes and plan steps that produced them.
2. **Time travel.** All changes are versioned. Query or diff any earlier state.
3. **Learned planner.** A Python service learns row-count estimates from real queries, and the system reports honestly when it beats a static guess.
4. **Live visibility.** A dashboard shows the cache, write-ahead log and compaction as they happen.

## Why several languages

Each layer has different needs, so each uses the language that fits it. See [docs/architecture.md](docs/architecture.md).

| Layer | Language |
|---|---|
| Storage engine | Rust |
| Server, SQL and cluster layer | Go |
| Estimation and advice | Python |
| Dashboard and explain view | TypeScript (Next.js) |

## What this is not

- Not a replacement for PostgreSQL, MySQL or ClickHouse.
- Not production-ready. The goal is a clear, correct, well-explained engine that is better at one thing: being understandable and inspectable.

## Docs

- [docs/architecture.md](docs/architecture.md): components, boundaries and contracts
- [docs/roadmap.md](docs/roadmap.md): versions, tasks and exit criteria
- [docs/decisions.md](docs/decisions.md): open decisions, risks and alternatives

## Principles

- Correctness before speed. A database that loses data loses all trust.
- Measure honestly, and publish results where we lose too.
- Keep each component small and documented, so people can contribute without knowing every language.
- Build a thin vertical slice first, then widen it.
