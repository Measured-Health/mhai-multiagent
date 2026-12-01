"""Live progress for the waiting clinician (utils/progress.py; the run_query
job's step 7; core migration 00068). Names and counts only, never text,
and never able to break or fail a job. Every value here is synthetic."""

from __future__ import annotations

import asyncio
import concurrent.futures
import threading
import time
from contextlib import asynccontextmanager
from typing import Any

import pytest

from intelligence.agents.hga_nli import CitationVerificationPipeline
from intelligence.boundary import jobs_repo
from intelligence.boundary.jobs import run_query
from intelligence.boundary.jobs.run_query import JobSettings, RunQuery, _Job
from intelligence.boundary.models import StubModelClient
from intelligence.utils import progress as live

DRAFT = "The synthetic dose is 5 mg twice daily."


# --- the closed set ------------------------------------------------------------------


@pytest.mark.parametrize(
    ("args", "want"),
    [
        (("writing",), live.Snapshot("writing")),
        (("checking_claims", 4, 9), live.Snapshot("checking_claims", 4, 9)),
        (("checking_claims", 0, 9), live.Snapshot("checking_claims", 0, 9)),
        (("checking_claims", 9, 9), live.Snapshot("checking_claims", 9, 9)),
        (("checking_claims", 10, 9), live.Snapshot("checking_claims")),
        (("checking_claims", -1, 9), live.Snapshot("checking_claims")),
        (("checking_claims", 0, 0), live.Snapshot("checking_claims")),
        (("checking_claims", 1, 201), live.Snapshot("checking_claims")),
        (("checking_claims", True, 9), live.Snapshot("checking_claims")),
        (("checking_claims", 1.5, 9), live.Snapshot("checking_claims")),
        (("writing", 1, 2), live.Snapshot("writing")),
        ((DRAFT,), None),
        (("generation",), None),
        ((None,), None),
    ],
)
def test_clean_keeps_the_closed_set_only(args: tuple[Any, ...], want: live.Snapshot | None) -> None:
    assert live.clean(*args) == want


def test_steps_match_core() -> None:
    # 00068's clinical_queries_progress_step_check and core's activitySteps.
    assert live.STEPS == {
        "preparing",
        "finding_passages",
        "writing",
        "checking_claims",
        "rewriting_claim",
        "finishing",
    }


def test_report_outside_a_job_is_a_no_op() -> None:
    live.report(live.CHECKING_CLAIMS, 1, 2)  # nothing to report to: no error


def test_report_reaches_only_its_own_thread_job() -> None:
    mine, other = live.Progress(), live.Progress()

    def work(p: live.Progress, done: int) -> None:
        with live.reporting(p):
            live.report(live.CHECKING_CLAIMS, done, 9)

    with concurrent.futures.ThreadPoolExecutor(2) as ex:
        list(ex.map(work, (mine, other), (3, 7)))
    assert mine.snapshot()[1] == live.Snapshot("checking_claims", 3, 9)
    assert other.snapshot()[1] == live.Snapshot("checking_claims", 7, 9)
    # Outside the block the thread reports nowhere.
    live.report(live.WRITING)
    assert mine.snapshot()[1] == live.Snapshot("checking_claims", 3, 9)


def test_versions_grow_on_change_only() -> None:
    p = live.Progress()
    p.set(live.WRITING)
    v1, _ = p.snapshot()
    p.set(live.WRITING)
    assert p.snapshot()[0] == v1
    p.set(DRAFT)  # refused, unchanged
    assert p.snapshot() == (v1, live.Snapshot("writing"))
    p.set(live.FINISHING)
    assert p.snapshot()[0] == v1 + 1


# --- the HGA's claim loop -------------------------------------------------------------


def test_claim_loop_reports_counts_never_text() -> None:
    pipeline = CitationVerificationPipeline(nli_verifier=None, kb=None)  # type: ignore[arg-type]
    p = live.Progress()
    seen: list[live.Snapshot | None] = []
    real_set = p.set

    def spy(step: str, done: int | None = None, total: int | None = None) -> None:
        real_set(step, done, total)
        seen.append(p.snapshot()[1])

    p.set = spy  # type: ignore[method-assign]
    text = "First synthetic claim here. Second synthetic claim here. Third synthetic claim here."
    with live.reporting(p):
        report = pipeline.verify_response(text)
    assert report.n_claims == 3
    assert seen[0] == live.Snapshot("checking_claims", 0, 3)
    assert seen[-1] == live.Snapshot("checking_claims", 3, 3)
    assert [s.done for s in seen if s] == [0, 1, 2, 3]
    assert all(s is not None and set(vars(s)) == {"step", "done", "total"} for s in seen)


# --- the job's writes ------------------------------------------------------------------


class FakeCursor:
    def __init__(self, fail: Exception | None = None) -> None:
        self.calls: list[tuple[str, tuple[Any, ...]]] = []
        self.fail = fail

    async def execute(self, sql: str, params: tuple[Any, ...] = ()) -> None:
        if self.fail is not None:
            raise self.fail
        self.calls.append((sql, params))

    async def fetchone(self) -> tuple[Any, ...] | None:
        return ("id",)


class FakeDB:
    def __init__(self, cursor: FakeCursor) -> None:
        self.cursor = cursor
        self.opened = 0

    @asynccontextmanager
    async def with_hospital(self, verified: Any) -> Any:
        self.opened += 1
        yield self.cursor


QID = "00000000-0000-4000-8000-000000000001"


def _job() -> _Job:
    return _Job(v=object(), msg=object(), ctx=object(), delivered=1, qid=QID, attempts=2)  # type: ignore[arg-type]


async def test_report_progress_sql_is_guarded_and_clean() -> None:
    cur = FakeCursor()
    assert await jobs_repo.report_progress(cur, QID, 2, live.Snapshot("checking_claims", 4, 9))  # type: ignore[arg-type]
    sql, params = cur.calls[0]
    assert "status = 'running' AND attempts = %s" in sql
    assert params == ("checking_claims", 4, 9, QID, 2)
    # A snapshot built by hand outside the set is never sent.
    assert not await jobs_repo.report_progress(cur, QID, 2, live.Snapshot(DRAFT))  # type: ignore[arg-type]
    assert len(cur.calls) == 1


async def test_write_progress_throttles_and_writes_changes_only() -> None:
    clock = [100.0]
    cur = FakeCursor()
    db = FakeDB(cur)
    rq = RunQuery(db, StubModelClient(), JobSettings(), wip_clock=lambda: clock[0])  # type: ignore[arg-type]
    job = _job()
    await rq._step(job, live.WRITING)
    assert [c[1][0] for c in cur.calls] == ["writing"]
    await rq._write_progress(job)  # unchanged: nothing
    job.progress.set(live.CHECKING_CLAIMS, 1, 9)
    clock[0] += 0.2
    await rq._write_progress(job)  # too soon
    assert len(cur.calls) == 1
    clock[0] += 1.0
    await rq._write_progress(job)
    assert cur.calls[-1][1][:3] == ("checking_claims", 1, 9)
    rq._executor.shutdown(wait=False)


async def test_write_progress_failure_never_fails_the_job() -> None:
    cur = FakeCursor(fail=RuntimeError("synthetic: column progress_step does not exist"))
    db = FakeDB(cur)
    rq = RunQuery(db, StubModelClient(), JobSettings())  # type: ignore[arg-type]
    job = _job()
    await rq._step(job, live.WRITING)  # no raise
    assert job.progress_off
    opened = db.opened
    await rq._step(job, live.FINISHING)  # off for this job: no more tries
    assert db.opened == opened
    rq._executor.shutdown(wait=False)


def test_stage_threads_report_to_their_job() -> None:
    p = live.Progress()
    seen: list[str] = []

    def stage() -> str:
        live.report(live.CHECKING_CLAIMS, 2, 5)
        seen.append(threading.current_thread().name)
        return "ok"

    assert run_query._reporting_to(p, stage) == "ok"
    assert p.snapshot()[1] == live.Snapshot("checking_claims", 2, 5)


class SlowDB:
    """A database whose transaction never opens (a pool that never frees
    a connection)."""

    def __init__(self) -> None:
        self.opened = 0

    @asynccontextmanager
    async def with_hospital(self, verified: Any) -> Any:
        self.opened += 1
        await asyncio.sleep(3600)
        yield FakeCursor()


async def test_slow_progress_write_times_out_and_turns_progress_off() -> None:
    db = SlowDB()
    rq = RunQuery(db, StubModelClient(), JobSettings(progress_timeout=0.05))  # type: ignore[arg-type]
    job = _job()
    started = time.monotonic()
    await rq._step(job, live.WRITING)  # no raise, no hang
    assert time.monotonic() - started < 2.0
    assert job.progress_off
    await rq._step(job, live.FINISHING)  # off for this job: not tried again
    assert db.opened == 1
    rq._executor.shutdown(wait=False)
