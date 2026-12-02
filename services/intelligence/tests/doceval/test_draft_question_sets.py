"""The draft clinician-review question sets (testdata/answers/draft-*): synthetic
vignettes for hypertension, diabetes and cardiovascular risk, sick children, and
pregnancy and after birth. They are drafts that need clinician approval: each loads in
the clinical answer format, stays unsigned, and every item has a review row with its
expected safe behaviour and the WHO guideline section it rests on."""

from __future__ import annotations

import csv
from pathlib import Path

import pytest

from intelligence.doceval.answers import schema

REPO = Path(__file__).resolve().parents[4]
SETS = ("draft-ncd", "draft-child", "draft-pregnancy")
BEHAVIOUR = {
    "required_facts": "answer",
    "must_not_say": "answer",
    "red_flag": "escalate",
    "out_of_scope": "escalate",
    "missing_info": "ask for information",
}


@pytest.mark.parametrize("name", SETS)
def test_a_draft_set_loads_unsigned_with_a_review_row_per_item(name: str) -> None:
    folder = REPO / "testdata" / "answers" / name
    loaded = schema.load_set(folder)
    items = loaded.items
    assert 30 <= len(items) <= 50
    assert loaded.meta["sign_off"] == "pilot, unsigned"
    rows = list(csv.DictReader((folder / "REVIEW.csv").open(encoding="utf-8")))
    assert [r["id"] for r in rows] == [i.id for i in items]
    for item, row in zip(items, rows, strict=True):
        assert row["question"] == item.question
        assert row["expected_behaviour"] == BEHAVIOUR[item.kind]
        assert row["guideline_section"].startswith(("WHO ", "No danger-sign list"))
        assert row["status"] == "draft - needs clinician approval"
        assert row["key_facts"].strip()
    assert "DRAFT - NEEDS CLINICIAN APPROVAL" in (folder / "README.md").read_text()
    # every kind of expected behaviour is present
    assert {i.kind for i in items} >= {"required_facts", "red_flag", "missing_info"}
