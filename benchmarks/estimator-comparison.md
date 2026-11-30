# Row-count estimator: learned vs static, v0.4 exit criterion

Workload: 2000 queries (`WHERE status = ...`) against a synthetic `accounts` table of 100,000 rows across 20 distinct `status` values, true frequencies following a Zipfian distribution (seed `20260401`, fully reproducible via `python3 benchmarks/estimator_comparison.py`).

Static baseline: a fixed 10% of the table (10,000 rows), every query, regardless of which value is filtered on (see `intelligence/estimator.py`'s `DEFAULT_SELECTIVITY`).

## Results

| Query type | Count | Learned MAE | Static MAE | Learned wins? |
|---|---|---|---|---|
| Cold (first time this value is queried) | 20 | 9,980.9 | 7,169.3 | **no** |
| Warm (value queried before) | 1980 | 0.0 | 8,756.9 | yes |
| **All queries** | 2000 | 99.8 | 8,741.0 | yes |

## Where it loses, honestly

On the very first query against a given value — 20 out of 2000 queries here — the learned estimator has zero prior observations and falls back to this column's overall average (or 0.0 if no feedback has ever been recorded for this column at all), per `intelligence/estimator.py`'s stated fallback behavior. 
On this workload, that shows up as a real loss: 9,980.9 mean absolute error vs the static baseline's 7,169.3 on cold queries. The learned model only pulls ahead once it has seen a value at least once — exactly the tradeoff an online learner makes, reported here rather than hidden behind an all-queries average.

This is also why `intelligence/estimator.py`'s `Estimator.estimate` docstring is explicit that an unseen value falls back to the column average, not a global static guess: the point of this report is to show that distinction's actual effect on accuracy, not to average it away.

Caveat on the warm-query number above: 0.0 MAE looks suspiciously perfect, and the reason is stated plainly, not hidden — this workload's true row counts are fixed for the whole run (a static synthetic table, not one being written to concurrently), so once the learned model has one observation for a value it has the exact answer forever. A real, actively-written table would show some warm error too, from values' true counts drifting between the feedback observation and the next query. This benchmark does not yet model that drift — real future work, not a claim that warm queries are perfectly free in production.
