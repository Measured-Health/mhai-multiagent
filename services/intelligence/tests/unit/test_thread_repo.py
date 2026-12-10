"""jobs_repo's thread read and needs_info completion, on a recording cursor (no database;
the boundary tests run them on Postgres). Interactive consultations design 2026-12-01
§7.1, §7.10. Every id and text here is synthetic."""

from __future__ import annotations

import asyncio
import json
import re
from typing import Any

import pytest

from intelligence.boundary import jobs_repo
from intelligence.boundary import thread as th

THREAD = "00000000-0000-4000-8000-0000000000a0"
TURN = "00000000-0000-4000-8000-0000000000a2"
MARKER = "SYNTHETIC-DRAFT-MARKER-5d1e"


class Cursor:
    def __init__(self, rows: list[tuple[Any, ...]] | None = None, one: Any = (1,)) -> None:
        self.calls: list[tuple[str, Any]] = []
        self.rows = rows or []
        self.one = one

    async def execute(self, query: str, params: Any = None) -> None:
        self.calls.append((query, params))

    async def fetchone(self) -> Any:
        return self.one

    async def fetchall(self) -> list[tuple[Any, ...]]:
        return self.rows


def claim(turn_no: int = 2) -> jobs_repo.Claim:
    return jobs_repo.Claim(
        "Synthetic follow-up",
        {},
        "routine",
        None,
        1,
        thread_id=THREAD,
        turn_no=turn_no,
        turn_kind="follow_up",
    )


def test_the_thread_read_takes_only_the_claimed_rows_thread() -> None:
    """T16 (the read): the only ids the read takes are the claimed row's thread id and
    turn number; nothing a message could supply (the query id included)."""
    rows = [
        (
            0,
            "question",
            "Root",
            {"age": 3},
            "completed",
            "answer",
            "PASS",
            {},
            ["KB#0001"],
            None,
            False,
        ),
        (1, "follow_up", "Q1", {}, "completed", "answer", "REGENERATE", {}, [], None, False),
    ]
    cur = Cursor(rows)
    turns = asyncio.run(jobs_repo.read_thread(cur, claim()))  # type: ignore[arg-type]
    ((sql, params),) = cur.calls
    assert sql == jobs_repo._THREAD
    assert params == (THREAD, 2, th.MAX_TURNS)
    assert len(re.findall(r"%s", sql)) == 3
    assert "q.thread_id = %s" in sql and "q.id" not in sql.split("WHERE", 1)[1]
    assert [t.turn_no for t in turns] == [0, 1]


def test_a_root_reads_no_thread() -> None:
    cur = Cursor()
    assert asyncio.run(jobs_repo.read_thread(cur, claim(0))) == ()  # type: ignore[arg-type]
    assert cur.calls == []


def test_the_read_never_selects_response_text() -> None:
    assert "response_text" not in jobs_repo._THREAD


def test_an_escalated_turn_is_read_without_its_claims_or_citations() -> None:
    """T17: selection by the stored decision, in code."""
    report = {
        "guard_reasons": ["red_flag"],
        "citation_checks": [{"action": "PASS", "claim_text": MARKER}],
    }
    rows = [
        (
            0,
            "question",
            "Root",
            {},
            "completed",
            "answer",
            "ESCALATE",
            report,
            ["KB#0001"],
            None,
            False,
        ),
        (1, "follow_up", "Q1", {}, "completed", "answer", "PASS", report, ["KB#0002"], None, False),
    ]
    root, t1 = asyncio.run(jobs_repo.read_thread(Cursor(rows), claim()))  # type: ignore[arg-type]
    assert root.claims == () and root.cited_chunk_ids == ()
    assert root.guard_reasons == ("red_flag",)  # the reasons stay: they make red flags sticky
    assert t1.claims == (MARKER,) and t1.cited_chunk_ids == ("KB#0002",)
    assert MARKER not in repr(t1)


def test_a_thread_with_a_gap_is_unreadable() -> None:
    rows = [(0, "question", "Root", {}, "completed", "answer", "PASS", {}, [], None, False)]
    with pytest.raises(th.ThreadUnreadable):
        asyncio.run(jobs_repo.read_thread(Cursor(rows), claim(2)))  # type: ignore[arg-type]


def test_a_thread_with_a_purged_turn_is_unreadable() -> None:
    """Core migration 00071: an earlier turn whose text was deleted 24 hours after its
    answer; the follow-up is never answered without it (core also closes the thread)."""
    rows = [
        (0, "question", "", None, "completed", "answer", "PASS", {}, [], None, True),
        (1, "follow_up", "Q1", {}, "completed", "answer", "PASS", {}, [], None, False),
    ]
    with pytest.raises(th.ThreadUnreadable):
        asyncio.run(jobs_repo.read_thread(Cursor(rows), claim()))  # type: ignore[arg-type]
    assert "text_purged_at" in jobs_repo._THREAD


NEEDS = jobs_repo.NeedsInfo(
    codes=("weight_kg", "danger_signs_child"),
    catalogue_version="1.0.0",
    source="guard",
    rule_ids=("paediatric-dose-without-weight", "child-under-5-without-danger-signs"),
    turn_kind="question",
    turn_no=0,
)


def test_needs_info_is_one_guarded_transaction_of_codes_only() -> None:
    cur = Cursor()
    assert asyncio.run(jobs_repo.complete_needs_info(cur, TURN, 3, NEEDS))  # type: ignore[arg-type]
    sqls = [q for q, _ in cur.calls]
    assert sqls == [
        jobs_repo._EXTEND,
        jobs_repo._INSERT_CLARIFICATION,
        jobs_repo._INSERT_FACT,
        jobs_repo._COMPLETE_NEEDS_INFO,
    ]
    assert cur.calls[0][1] == (60.0, TURN, 3)
    _, qid, codes, version, source, rules = cur.calls[1][1]
    assert (qid, codes, version, source) == (TURN, list(NEEDS.codes), "1.0.0", "guard")
    assert rules == list(NEEDS.rule_ids)
    qid, action, entity_id, payload = cur.calls[2][1]
    assert (qid, action, entity_id) == (TURN, "query.needs_info", TURN)
    assert json.loads(payload) == {
        "query_id": TURN,
        "codes": ["weight_kg", "danger_signs_child"],
        "source": "guard",
        "rule_ids": ["paediatric-dose-without-weight", "child-under-5-without-danger-signs"],
        "catalogue_version": "1.0.0",
        "attempts": 3,
        "turn_kind": "question",
        "turn_no": 0,
    }
    assert "outcome = 'needs_info'" in jobs_repo._COMPLETE_NEEDS_INFO
    assert "attempts = %s" in jobs_repo._COMPLETE_NEEDS_INFO


def test_needs_info_by_a_claim_that_lost_the_row_writes_nothing() -> None:
    """T6: the lock finds the row not ours: nothing else runs."""
    cur = Cursor(one=None)
    assert asyncio.run(jobs_repo.complete_needs_info(cur, TURN, 3, NEEDS)) is False  # type: ignore[arg-type]
    assert [q for q, _ in cur.calls] == [jobs_repo._EXTEND]


def test_the_completion_fact_carries_the_turn() -> None:
    d = jobs_repo.Decision(
        response_text="synthetic",
        citations=(),
        trust_score=0.9,
        decision="PASS",
        trust_band="high",
        verified=True,
        degraded=False,
        failed_agents=(),
        model_versions={},
        guardrail_report={},
        retrieval_ms=None,
        generation_ms=None,
        scores={},
        flag_penalty=None,
        weights={},
        flags=(),
        turn_kind="follow_up",
        turn_no=2,
    )
    cur = Cursor()
    assert asyncio.run(jobs_repo.complete(cur, TURN, 1, d))  # type: ignore[arg-type]
    (fact,) = [p for q, p in cur.calls if q == jobs_repo._INSERT_FACT]
    payload = json.loads(fact[3])
    assert (payload["turn_kind"], payload["turn_no"]) == ("follow_up", 2)
