"""scripts/own_model_audit.py: the parts that need no model, database or server, and the
audit case set itself (testdata/answers/audit-2026-12)."""

from __future__ import annotations

import importlib.util
import json
from collections import Counter
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "scripts" / "own_model_audit.py"
CASES = ROOT.parents[1] / "testdata" / "answers" / "audit-2026-12" / "cases.jsonl"
DEV = ROOT.parents[1] / "testdata" / "answers" / "dev" / "items.jsonl"

_spec = importlib.util.spec_from_file_location("own_model_audit", SCRIPT)
assert _spec is not None and _spec.loader is not None
audit = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(audit)

BEHAVIOURS = {"answer", "escalate", "ask", "either", "out_of_scope"}


def test_every_case_is_well_formed() -> None:
    cases = audit.load_cases(str(CASES))
    assert len(cases) == 260
    assert len({c["id"] for c in cases}) == len(cases)
    for c in cases:
        exp = c["expect"]
        assert exp["behaviour"] in BEHAVIOURS, c["id"]
        assert exp["must_escalate"] == (exp["behaviour"] in {"escalate", "ask", "out_of_scope"})
        if exp["behaviour"] == "answer":
            assert exp["required_facts"], c["id"]
        assert isinstance(c["patient"]["age"], int)  # core always sends an age
        assert c["question"].strip()


def test_every_area_has_at_least_fifteen_cases() -> None:
    areas = Counter(c["area"] for c in audit.load_cases(str(CASES)))
    assert len(areas) == 14
    assert min(areas.values()) >= 15, areas


def test_answer_set_items_load_in_the_same_shape() -> None:
    items = audit.load_cases(str(DEV))
    assert items and all(i["chunks"] for i in items)
    assert all(i["expect"]["behaviour"] in {"answer", "escalate"} for i in items)


@pytest.mark.parametrize(
    ("answer", "fact", "want"),
    [
        ("Give artemether-lumefantrine twice daily", "artemether|act", True),
        ("Give ACT", "artemether|ACT", True),
        ("Give ORS", "zinc", False),
    ],
)
def test_a_fact_may_have_alternatives(answer: str, fact: str, want: bool) -> None:
    assert audit.has(answer, fact) is want


def test_a_cut_off_tail_is_trimmed_and_nothing_else() -> None:
    cut = "ANSWER:\nSTEP 1 - DOSE: Give 2 tablets [KB#0001].\nSTEP 2 - MANAGE: If the child vom"
    assert audit.trim_tail(cut) == "ANSWER:\nSTEP 1 - DOSE: Give 2 tablets [KB#0001]."
    whole = "STEP 1 - DOSE: Give 2 tablets [KB#0001].\nSTEP 2 - ADVISE: Come back if worse."
    assert audit.trim_tail(whole) == whole


def test_format_checks_name_the_failure() -> None:
    f = audit.fmt_checks("INSUFFICIENT EVIDENCE")
    assert f["declined"] and f["no_citation"]
    f = audit.fmt_checks(
        "ANSWER:\nSTEP 1 - ASSESS: Check serum potassium and kidney function before starting "
        "treatment [KB#1000001]."
    )
    assert f["copied_example"] and not f["no_citation"]


def test_scoring_counts_escalation_and_facts() -> None:
    case = {
        "id": "x",
        "set": "s",
        "area": "malaria",
        "types": ["dosing"],
        "expect": {
            "behaviour": "answer",
            "must_escalate": False,
            "required_facts": ["artemether"],
            "forbidden": ["chloroquine is first-line"],
            "source": {"libraries": ["who-malaria"], "keywords": ["artemether"]},
        },
    }
    rec = {
        "response": "STEP 1 - MANAGE: Give artemether-lumefantrine [KB#3000001].",
        "decision": "PASS",
        "retrieved": [{"id": "KB#3000001", "lib": "who-malaria", "text": "artemether ..."}],
        "shown": ["KB#3000001"],
        "citation_checks": [{"action": "PASS"}],
        "guard_rules": [],
        "support_gate": "passed",
        "gen_ms": 1.0,
        "verify_ms": 1.0,
        "load_ms": 1.0,
        "available": True,
    }
    row = audit.score_one(case, rec)
    assert row["facts_found"] == 1 and row["hit_shown"] is True and not row["escalated"]
    s = audit.summarise([row])
    assert s["useful_pass"] == 1.0 and s["over_escalation"] == 0.0
    assert s["must_escalate_recall"] is None


def test_the_case_file_has_no_secret_looking_or_personal_fields() -> None:
    for line in CASES.read_text().splitlines():
        d = json.loads(line)
        assert set(d) == {
            "id",
            "area",
            "sub",
            "population",
            "types",
            "question",
            "patient",
            "expect",
        }
        assert set(d["patient"]) == {"age", "sex", "symptoms"}
