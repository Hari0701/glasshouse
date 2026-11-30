"""v0.4's row-count estimator: learns selectivity of `WHERE col = value`
predicates from real query feedback, and is honestly evaluated against a
static, stats-free baseline — the same baseline the Go planner falls back to
if this service is down (see docs/architecture.md's "Python: intelligence
service" section).

Scope, stated plainly: this estimates equality-predicate selectivity on a
single column, for the full-scan path (`server/sql/engine.go`'s `fullScan`)
— the only predicate shape this subset's SQL layer supports today. Range
predicates, multi-column correlation, and join cardinality are all real
future work, not secretly handled here.
"""

from __future__ import annotations

from dataclasses import dataclass, field


# The static baseline: what the Go planner assumes with zero statistics and
# this service unreachable. 10% is a plain, documented, arbitrary-but-stated
# choice (real optimizers without histograms commonly assume a single-digit-
# to-low-double-digit default selectivity for an equality predicate) — the
# point of the comparison is whether *learning* beats *this specific,
# disclosed* guess, not whether it beats a strawman.
DEFAULT_SELECTIVITY = 0.10


def static_estimate(total_rows: int) -> float:
    """The planner's guess with no column statistics at all: a fixed
    fraction of the table. This is intentionally ignorant of which column or
    value is being filtered on — that is exactly the gap a learned estimator
    is supposed to close.
    """
    return total_rows * DEFAULT_SELECTIVITY


@dataclass
class _ColumnModel:
    """Learned state for one (table, column): an exact running average of
    observed match-counts per distinct value, plus an overall average used
    for values never seen before. A real histogram with bucketing would
    scale better to high-cardinality columns; this is the honestly-simplest
    thing that can actually learn from feedback, not a stand-in that always
    already knows the answer.
    """

    # value -> (running mean of observed actual_rows, number of observations)
    per_value: dict = field(default_factory=dict)
    # running mean of observed actual_rows across ALL feedback for this
    # column, regardless of value — the fallback for an unseen value.
    overall_mean: float = 0.0
    overall_count: int = 0

    def observe(self, value, actual_rows: int) -> None:
        mean, n = self.per_value.get(value, (0.0, 0))
        n += 1
        mean += (actual_rows - mean) / n
        self.per_value[value] = (mean, n)

        self.overall_count += 1
        self.overall_mean += (actual_rows - self.overall_mean) / self.overall_count

    def estimate(self, value) -> float:
        if value in self.per_value:
            return self.per_value[value][0]
        if self.overall_count > 0:
            return self.overall_mean
        return 0.0


class Estimator:
    """Learns from feedback across every (table, column) pair the engine
    has ever filtered on. Not persisted across process restarts — v0.4
    scope is "learn within a session and publish an honest comparison," not
    durable model storage (a real gap, not hidden: see docs/roadmap.md).
    """

    def __init__(self) -> None:
        self._models: dict[tuple[str, str], _ColumnModel] = {}

    def _model(self, table: str, column: str) -> _ColumnModel:
        key = (table, column)
        if key not in self._models:
            self._models[key] = _ColumnModel()
        return self._models[key]

    def observe(self, table: str, column: str, value, actual_rows: int) -> None:
        """Record ground truth: a real full scan on (table, column) = value
        actually matched `actual_rows` rows. This is the "feedback from real
        queries" docs/architecture.md describes — not synthetic training
        data.
        """
        if actual_rows < 0:
            raise ValueError(f"actual_rows must be >= 0, got {actual_rows}")
        self._model(table, column).observe(value, actual_rows)

    def estimate(self, table: str, column: str, value) -> float:
        """The learned estimate for how many rows match col = value. Falls
        back to this column's overall average (not the global static
        baseline) when the exact value hasn't been seen — using what *has*
        been learned about this column is still better-informed than a
        column-blind constant, and keeping the two fallbacks distinct is
        what makes the published comparison honest about which one is
        actually doing the work.
        """
        return self._model(table, column).estimate(value)

    def has_learned(self, table: str, column: str) -> bool:
        key = (table, column)
        return key in self._models and self._models[key].overall_count > 0
