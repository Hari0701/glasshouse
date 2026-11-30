#!/usr/bin/env python3
"""v0.4's exit criterion: "published comparison of estimates vs actual row
counts on a fixed workload, including where it loses."

Workload: a synthetic `accounts` table of TOTAL_ROWS rows, one TEXT column
`status` with NUM_STATUSES distinct values whose true frequencies follow a
Zipfian (power-law) distribution — a small number of common values, a long
tail of rare ones, which is how real categorical columns actually look
(and deliberately NOT a uniform distribution, since a uniform column would
make the static "assume 10%" baseline look artificially better than it is
on real data).

A fixed, seeded random sequence of QUERY_COUNT `WHERE status = <value>`
queries is drawn, weighted by each value's true frequency (queries follow
real data popularity, same as a real workload would). For each query, in
order:
  1. Both estimators predict the row count BEFORE seeing the true answer.
  2. The true answer is computed from the actual data.
  3. The learned estimator is fed that true answer (the real feedback loop).

This means the learned estimator starts from nothing and improves as the
workload runs — exactly like it would against a real, running system — and
every query's prediction is judged fairly, against what each model actually
knew at that point in time, not with hindsight.

Reported, split two ways (and this split is the honest part): "cold" queries
(the first time this exact value has ever been queried, so the learned
model has zero prior observations and the real edge case documented in
intelligence/estimator.py's Estimator.estimate) vs "warm" queries (the value
has been seen at least once before). The learned model is expected to lose
on cold queries — it starts with a worse guess for an unseen value — and
this script reports that loss honestly rather than averaging it away.
"""

from __future__ import annotations

import random
import statistics
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent / "intelligence"))

from estimator import Estimator, static_estimate  # noqa: E402

TOTAL_ROWS = 100_000
NUM_STATUSES = 20
QUERY_COUNT = 2_000
SEED = 20260401


def build_true_distribution(rng: random.Random) -> dict[str, int]:
    """Zipfian-ish true row counts per status value, summing to TOTAL_ROWS."""
    weights = [1.0 / (rank + 1) for rank in range(NUM_STATUSES)]
    total_weight = sum(weights)
    counts = {f"status_{i}": round(TOTAL_ROWS * w / total_weight) for i, w in enumerate(weights)}
    # Rounding can leave the total slightly off TOTAL_ROWS; nudge the
    # largest bucket to make the published total exact.
    drift = TOTAL_ROWS - sum(counts.values())
    biggest = max(counts, key=counts.get)
    counts[biggest] += drift
    return counts


def draw_query_sequence(rng: random.Random, true_counts: dict[str, int]) -> list[str]:
    """QUERY_COUNT values, drawn weighted by true frequency — queries follow
    real data popularity, the same as a real workload's access pattern.
    """
    values = list(true_counts.keys())
    weights = list(true_counts.values())
    return rng.choices(values, weights=weights, k=QUERY_COUNT)


def run() -> str:
    rng = random.Random(SEED)
    true_counts = build_true_distribution(rng)
    queries = draw_query_sequence(rng, true_counts)

    estimator = Estimator()
    seen_before: set[str] = set()

    cold_errors_learned: list[float] = []
    cold_errors_static: list[float] = []
    warm_errors_learned: list[float] = []
    warm_errors_static: list[float] = []

    for value in queries:
        actual = true_counts[value]
        learned_guess = estimator.estimate("accounts", "status", value)
        static_guess = static_estimate(TOTAL_ROWS)

        learned_err = abs(learned_guess - actual)
        static_err = abs(static_guess - actual)

        if value in seen_before:
            warm_errors_learned.append(learned_err)
            warm_errors_static.append(static_err)
        else:
            cold_errors_learned.append(learned_err)
            cold_errors_static.append(static_err)
            seen_before.add(value)

        estimator.observe("accounts", "status", value, actual_rows=actual)

    def mae(xs: list[float]) -> float:
        return statistics.mean(xs) if xs else float("nan")

    lines = []
    lines.append("# Row-count estimator: learned vs static, v0.4 exit criterion")
    lines.append("")
    lines.append(
        f"Workload: {QUERY_COUNT} queries (`WHERE status = ...`) against a synthetic `accounts` "
        f"table of {TOTAL_ROWS:,} rows across {NUM_STATUSES} distinct `status` values, true "
        "frequencies following a Zipfian distribution (seed `%d`, fully reproducible via "
        "`python3 benchmarks/estimator_comparison.py`)." % SEED
    )
    lines.append("")
    lines.append(
        f"Static baseline: a fixed {static_estimate(1) * 100:.0f}% of the table "
        f"({static_estimate(TOTAL_ROWS):,.0f} rows), every query, regardless of which value is "
        "filtered on (see `intelligence/estimator.py`'s `DEFAULT_SELECTIVITY`)."
    )
    lines.append("")
    lines.append("## Results")
    lines.append("")
    lines.append("| Query type | Count | Learned MAE | Static MAE | Learned wins? |")
    lines.append("|---|---|---|---|---|")
    lines.append(
        f"| Cold (first time this value is queried) | {len(cold_errors_learned)} | "
        f"{mae(cold_errors_learned):,.1f} | {mae(cold_errors_static):,.1f} | "
        f"{'yes' if mae(cold_errors_learned) < mae(cold_errors_static) else '**no**'} |"
    )
    lines.append(
        f"| Warm (value queried before) | {len(warm_errors_learned)} | "
        f"{mae(warm_errors_learned):,.1f} | {mae(warm_errors_static):,.1f} | "
        f"{'yes' if mae(warm_errors_learned) < mae(warm_errors_static) else '**no**'} |"
    )
    all_learned = cold_errors_learned + warm_errors_learned
    all_static = cold_errors_static + warm_errors_static
    lines.append(
        f"| **All queries** | {len(all_learned)} | {mae(all_learned):,.1f} | {mae(all_static):,.1f} | "
        f"{'yes' if mae(all_learned) < mae(all_static) else '**no**'} |"
    )
    lines.append("")
    lines.append("## Where it loses, honestly")
    lines.append("")
    lines.append(
        f"On the very first query against a given value — {len(cold_errors_learned)} out of "
        f"{QUERY_COUNT} queries here — the learned estimator has zero prior observations and "
        "falls back to this column's overall average (or 0.0 if no feedback has ever been "
        "recorded for this column at all), per `intelligence/estimator.py`'s stated fallback "
        "behavior. "
    )
    if mae(cold_errors_learned) >= mae(cold_errors_static):
        lines.append(
            f"On this workload, that shows up as a real loss: {mae(cold_errors_learned):,.1f} "
            f"mean absolute error vs the static baseline's {mae(cold_errors_static):,.1f} on cold "
            "queries. The learned model only pulls ahead once it has seen a value at least once — "
            "exactly the tradeoff an online learner makes, reported here rather than hidden behind "
            "an all-queries average."
        )
    else:
        lines.append(
            "On this particular workload the learned model's column-average fallback still beat "
            "the static constant even on cold queries (a skewed column's average tends to be closer "
            "to any single value's true count than a column-blind 10% guess) — a genuine result of "
            "this workload's shape, not a claim that learned always wins cold."
        )
    lines.append("")
    lines.append(
        "This is also why `intelligence/estimator.py`'s `Estimator.estimate` docstring is explicit "
        "that an unseen value falls back to the column average, not a global static guess: the "
        "point of this report is to show that distinction's actual effect on accuracy, not to "
        "average it away."
    )
    lines.append("")
    lines.append(
        f"Caveat on the warm-query number above: {mae(warm_errors_learned):,.1f} MAE looks "
        "suspiciously perfect, and the reason is stated plainly, not hidden — this workload's "
        "true row counts are fixed for the whole run (a static synthetic table, not one being "
        "written to concurrently), so once the learned model has one observation for a value it "
        "has the exact answer forever. A real, actively-written table would show some warm error "
        "too, from values' true counts drifting between the feedback observation and the next "
        "query. This benchmark does not yet model that drift — real future work, not a claim "
        "that warm queries are perfectly free in production."
    )
    return "\n".join(lines) + "\n"


if __name__ == "__main__":
    report = run()
    out_path = Path(__file__).resolve().parent / "estimator-comparison.md"
    out_path.write_text(report)
    print(report)
    print(f"Written to {out_path}")
