# intelligence — the Python estimator service

v0.4's "Python estimator service with feedback from real queries" from `docs/architecture.md`.
Learns `WHERE col = value` selectivity from real query outcomes; optional, and the Go planner
falls back to a static guess if this is down (see `estimator.py`'s module docstring for the full
scope and honest limitations).

## Running it

```bash
python3 intelligence/service.py 8090
```

Stdlib only — nothing to `pip install`.

## API

- `POST /estimate {"table", "column", "value", "total_rows"?}` → `{"learned_estimate", "static_estimate"?}`
  (`static_estimate` is only included if `total_rows` was given).
- `POST /feedback {"table", "column", "value", "actual_rows"}` → `{"ok": true}` — tell it the real
  answer after a query actually ran.
- `GET /health` / `POST /health` → `{"ok": true}`.

## Tests

```bash
cd intelligence && python3 -m unittest test_estimator test_service -v
```

## What this is not (yet)

- No persistence across restarts — the model is in-memory only for the life of the process.
- No wiring into the Go engine yet (`server/sql/engine.go`'s `fullScan` doesn't call this service) —
  tracked in `docs/roadmap.md` as the next integration step, not silently assumed done.
- Equality predicates on one column only — no ranges, no multi-column correlation.
