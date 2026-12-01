"""Live progress of one answer, for the clinician who is waiting
(docs/specs/2026-12-01-analysis-progress-design.md).

What may be reported is a step from a closed set and, while claims are
checked, two counts. Never text: nothing of a draft answer can leave the
pipeline before its checks finish. core's migration 00068 holds the same set
in a CHECK, and core checks it again before the app sees it.

How it travels: the job (boundary/jobs/run_query.py) owns a ``Progress``
and runs each stage on a worker thread inside ``reporting(progress)``. Code
deep in a stage (the HGA's claim loop in agents/hga_nli.py) calls
``report(...)``, which finds the job's Progress through a context variable
(None outside a job: a no-op). The job's event loop reads ``snapshot()``
about once a second and writes a change to the database. A report never
raises and never blocks on anything but a short lock, so it can't break or
slow a check.
"""

from __future__ import annotations

import contextlib
import contextvars
import threading
from collections.abc import Iterator
from dataclasses import dataclass

PREPARING = "preparing"
FINDING_PASSAGES = "finding_passages"
WRITING = "writing"
CHECKING_CLAIMS = "checking_claims"
# Reserved for a regenerate loop that rewrites a failed claim; the pipeline
# has none yet, so nothing reports it today.
REWRITING_CLAIM = "rewriting_claim"
FINISHING = "finishing"

STEPS = frozenset(
    {PREPARING, FINDING_PASSAGES, WRITING, CHECKING_CLAIMS, REWRITING_CLAIM, FINISHING}
)
# 00068's clinical_queries_progress_counts_check.
MAX_CLAIMS = 200


@dataclass(frozen=True)
class Snapshot:
    """One report: a step and, for checking_claims only, done of total."""

    step: str
    done: int | None = None
    total: int | None = None


def _int(v: object) -> int | None:
    return v if isinstance(v, int) and not isinstance(v, bool) else None


def clean(step: object, done: object = None, total: object = None) -> Snapshot | None:
    """The report as it may be stored, or None for a step outside the set.
    Counts are kept only for checking_claims with 0 <= done <= total, and
    1 <= total <= MAX_CLAIMS; otherwise the step is kept without them."""
    if not isinstance(step, str) or step not in STEPS:
        return None
    d, t = _int(done), _int(total)
    if (
        step == CHECKING_CLAIMS
        and d is not None
        and t is not None
        and 1 <= t <= MAX_CLAIMS
        and 0 <= d <= t
    ):
        return Snapshot(step, d, t)
    return Snapshot(step)


class Progress:
    """The latest report of one job, safe to set from any thread."""

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._snap: Snapshot | None = None
        self._version = 0

    def set(self, step: str, done: int | None = None, total: int | None = None) -> None:
        snap = clean(step, done, total)
        if snap is None:
            return
        with self._lock:
            if snap != self._snap:
                self._snap = snap
                self._version += 1

    def snapshot(self) -> tuple[int, Snapshot | None]:
        """(a version that grows with each change, the latest report)."""
        with self._lock:
            return self._version, self._snap


_current: contextvars.ContextVar[Progress | None] = contextvars.ContextVar(
    "intelligence_progress", default=None
)


@contextlib.contextmanager
def reporting(progress: Progress | None) -> Iterator[None]:
    """Reports made in this block (on this thread) go to progress."""
    token = _current.set(progress)
    try:
        yield
    finally:
        _current.reset(token)


def report(step: str, done: int | None = None, total: int | None = None) -> None:
    """Report to the job running on this thread, if any. Never raises."""
    try:
        p = _current.get()
        if p is not None:
            p.set(step, done, total)
    except Exception:  # progress must never break a check
        pass
