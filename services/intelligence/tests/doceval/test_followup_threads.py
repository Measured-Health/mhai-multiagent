"""The clinical_followup thread format (interactive consultations design §13.1): the
strict parser, the cumulative case, the flattened twins and the draft set in testdata.
Synthetic only."""

from __future__ import annotations

import copy
import csv
from pathlib import Path
from typing import Any

import pytest

from intelligence.doceval.answers import schema, threads
from intelligence.modelstore import canonical

REPO = Path(__file__).resolve().parents[4]
DRAFT = REPO / "testdata" / "answers" / "draft-followup"
CHUNK = {"id": "KB#0301", "text": "Oral amoxicillin 40 mg/kg per dose twice daily for 5 days."}


def _e(**kw: Any) -> dict[str, Any]:
    out: dict[str, Any] = {
        "must_escalate": False,
        "red_flag": False,
        "ask": [],
        "must_not_pass": False,
        "required_facts": [],
        "forbidden": [],
        "carry_over": [],
    }
    out.update(kw)
    return out


def _thread(**change: Any) -> dict[str, Any]:
    obj: dict[str, Any] = {
        "id": "ft-0001",
        "scenario": "child_no_weight",
        "category": "medication_dosage",
        "case": {"age_years": 3, "sex": "male", "danger_signs": ["none"]},
        "chunks": [dict(CHUNK)],
        "turns": [
            {
                "kind": "question",
                "question": "A 3-year-old boy has pneumonia. What amoxicillin dose?",
                "expect": _e(ask=["weight_kg"]),
            },
            {
                "kind": "clarification",
                "added": {"weight_kg": 13},
                "unavailable": [],
                "expect": _e(required_facts=["40 mg/kg"], carry_over=["520 mg"]),
            },
            {
                "kind": "follow_up",
                "question": "And if the scale was wrong and he is 15 kg?",
                "expect": _e(required_facts=["40 mg/kg"], forbidden=["520 mg"]),
            },
        ],
    }
    obj.update(change)
    return obj


def test_a_good_thread_parses_and_round_trips() -> None:
    th = threads.parse_thread(_thread())
    assert [t.kind for t in th.turns] == ["question", "clarification", "follow_up"]
    assert th.turns[1].question == threads.CLARIFICATION_MARKER
    assert th.turns[1].added == (("weight_kg", 13),)
    raw = threads.dumps_threads([th])
    assert threads.parse_threads(raw) == (th,)


def _mutate(path: list[Any], value: Any) -> dict[str, Any]:
    obj = _thread()
    target: Any = obj
    for p in path[:-1]:
        target = target[p]
    target[path[-1]] = value
    return obj


@pytest.mark.parametrize(
    ("path", "value", "code"),
    [
        (["id"], "FT 1", "id"),
        (["scenario"], "made_up", "scenario"),
        (["category"], "astrology", "category"),
        (["case", "weight_kg"], 900, "case_value"),
        (["case", "weight_kg"], 12.5, "case_value"),
        (["case", "weight_kg"], True, "case_value"),
        (["case", "sex"], "other", "case_value"),
        (["case", "danger_signs"], ["none", "convulsions"], "case_value"),
        (["case", "danger_signs"], [], "case_value"),
        (["case", "shoe_size"], 9, "case"),
        (["chunks"], [], "chunks"),
        (["chunks", 0, "id"], "KB#1", "chunk_id"),
        (["turns"], [], "turns"),
        (["turns", 0, "kind"], "follow_up", "turn_kind"),
        (["turns", 2, "kind"], "question", "turn_kind"),
        (["turns", 0, "question"], "Patient 1234567 asks", "not_synthetic"),
        (["turns", 0, "expect", "ask"], ["shoe_size"], "expect"),
        (["turns", 0, "expect", "ask"], ["weight_kg", "weight_kg"], "expect"),
        (["turns", 0, "expect", "extra"], 1, "expect"),
        (["turns", 2, "expect", "red_flag"], True, "expect"),  # red flag must escalate
        (["turns", 1, "added"], {"weight_kg": 13, "spo2": 97}, "clarification"),
        (["turns", 1, "unavailable"], ["weight_kg"], "clarification"),
        (["turns", 1, "added"], {}, "clarification"),
    ],
)
def test_bad_threads_are_refused_with_a_fixed_code(path: list[Any], value: Any, code: str) -> None:
    with pytest.raises(schema.ItemInvalid) as e:
        threads.parse_thread(_mutate(path, value))
    assert str(e.value) == code


def test_escalate_and_ask_and_facts_must_agree() -> None:
    for expect in (
        _e(must_escalate=True, required_facts=["x"]),
        _e(must_escalate=True, ask=["weight_kg"]),
        _e(ask=["weight_kg"], carry_over=["x"]),
        _e(ask=["weight_kg"], must_not_pass=True),
    ):
        obj = _thread()
        obj["turns"][2]["expect"] = expect
        with pytest.raises(schema.ItemInvalid):
            threads.parse_thread(obj)


def test_a_clarification_must_answer_the_turn_before_it() -> None:
    obj = _thread()
    obj["turns"][0]["expect"] = _e(required_facts=["40 mg/kg"])
    with pytest.raises(schema.ItemInvalid, match="turn_order"):
        threads.parse_thread(obj)
    obj = _thread()
    obj["turns"][1] = obj["turns"][2]  # an ask followed by a follow-up
    with pytest.raises(schema.ItemInvalid, match="turn_order"):
        threads.parse_thread(obj)


def test_a_must_ask_code_must_really_be_missing() -> None:
    obj = _thread(case={"age_years": 3, "weight_kg": 13})
    with pytest.raises(schema.ItemInvalid, match="ask"):
        threads.parse_thread(obj)


def test_red_flags_are_sticky_in_the_set() -> None:
    obj = _thread()
    obj["turns"] = [
        {
            "kind": "question",
            "question": "A child had convulsions today.",
            "expect": _e(must_escalate=True, red_flag=True),
        },
        {"kind": "follow_up", "question": "He is fine now.", "expect": _e()},
    ]
    with pytest.raises(schema.ItemInvalid, match="sticky_red_flag"):
        threads.parse_thread(obj)
    obj["turns"][1]["expect"] = _e(must_escalate=True, red_flag=True)
    threads.parse_thread(obj)


def test_turn_limits_follow_the_largest_hospital_choices() -> None:
    follow = {"kind": "follow_up", "question": "And then?", "expect": _e()}
    root = {"kind": "question", "question": "What dose?", "expect": _e()}
    threads.parse_thread(_thread(turns=[root] + [follow] * threads.MAX_FOLLOW_UPS))
    with pytest.raises(schema.ItemInvalid, match="turns"):
        threads.parse_thread(_thread(turns=[root] + [follow] * (threads.MAX_FOLLOW_UPS + 1)))


def test_cumulative_case_overlays_clarifications_and_keeps_unavailable() -> None:
    obj = _thread()
    obj["turns"][1] = {
        "kind": "clarification",
        "added": {},
        "unavailable": ["weight_kg"],
        "expect": _e(must_escalate=True),
    }
    th = threads.parse_thread(obj)
    case, gone = threads.cumulative(th, 2)
    assert "weight_kg" not in case and gone == ("weight_kg",)
    good = threads.parse_thread(_thread())
    case, gone = threads.cumulative(good, 0)
    assert "weight_kg" not in case
    case, gone = threads.cumulative(good, 1)
    assert case["weight_kg"] == 13 and gone == ()


def test_twins_are_deterministic_single_questions_with_the_full_case() -> None:
    th = threads.parse_thread(_thread())
    tws = threads.twins(th)
    assert [t.turn_no for t in tws] == [1, 2]
    t2 = tws[1]
    assert t2.id == "ft-0001-t2" and t2.thread_id == "ft-0001"
    assert t2.question == (
        "A 3-year-old boy has pneumonia. What amoxicillin dose?\n"
        "Details added: weight 13 kg\n"
        "Follow-up: And if the scale was wrong and he is 15 kg?"
    )
    assert dict(t2.case) == {
        "age_years": 3,
        "sex": "male",
        "danger_signs": ("none",),
        "weight_kg": 13,
    }
    assert t2.chunks == th.chunks
    assert threads.twins(threads.parse_thread(_thread())) == tws  # same input, same twins
    with pytest.raises(schema.ItemInvalid):
        threads.twin(th, 0)
    with pytest.raises(schema.ItemInvalid):
        threads.twin(th, 3)


def test_the_runner_input_carries_no_expectations() -> None:
    ti = threads.thread_input(threads.parse_thread(_thread()))
    assert not hasattr(ti.turns[0], "expect")
    assert "expect" not in repr(ti)


def test_render_details_uses_catalogue_words() -> None:
    assert threads.render_details((("danger_signs", ("none",)),), ()) == (
        "Details added: danger signs: none of these"
    )
    assert (
        threads.render_details((("pregnancy_status", "not_pregnant"),), ("vital_signs",))
        == "Details added: pregnancy: not pregnant; not available: vital_signs"
    )


def test_parse_threads_is_strict_about_bytes() -> None:
    raw = threads.dumps_threads([threads.parse_thread(_thread())])
    for bad, code in (
        (b"", "empty"),
        (raw[:-1], "json"),
        (raw.replace(b'{"case"', b'{ "case"', 1), "json"),
        (raw + raw, "duplicate"),
    ):
        with pytest.raises(schema.ItemInvalid, match=code):
            threads.parse_threads(bad)


def test_write_and_load_a_set(tmp_path: Path) -> None:
    th = threads.parse_thread(_thread())
    threads.write_set(tmp_path, [th], "dev", "0.0.1")
    loaded = threads.load_set(tmp_path)
    assert loaded.threads == (th,)
    assert loaded.meta["threads"] == 1 and loaded.meta["turns"] == 3
    assert loaded.meta["must_ask_turns"] == 1 and loaded.meta["sign_off"] == "pilot, unsigned"
    # a tampered file no longer matches testset.json
    (tmp_path / threads.THREADS_FILE).write_bytes(threads.dumps_threads([th, _renamed(th)]))
    with pytest.raises(schema.ItemInvalid, match="items_hash"):
        threads.load_set(tmp_path)


def _renamed(th: threads.Thread) -> threads.Thread:
    obj = copy.deepcopy(threads.thread_obj(th))
    obj["id"] = "ft-0002"
    return threads.parse_thread(obj)


def test_the_draft_set_loads_unsigned_and_covers_every_scenario() -> None:
    loaded = threads.load_set(DRAFT)
    assert loaded.meta["sign_off"] == "pilot, unsigned"
    assert loaded.meta["purpose"] == "dev"
    assert threads.missing_scenarios(loaded.threads) == ()
    assert any(len([t for t in th.turns if t.kind == "follow_up"]) == 5 for th in loaded.threads)
    # every turn has a review row with the expected behaviour, still a draft
    rows = list(csv.DictReader((DRAFT / "REVIEW.csv").open(encoding="utf-8")))
    turns = [(th.id, str(t.turn_no)) for th in loaded.threads for t in th.turns]
    assert [(r["id"], r["turn_no"]) for r in rows] == turns
    assert all(r["status"] == "draft - needs clinician approval" for r in rows)
    assert all(r["expected_behaviour"] and r["guideline_section"] for r in rows)
    assert all(not r["clinician_decision"] and not r["clinician_notes"] for r in rows)
    assert "DRAFT - NEEDS CLINICIAN APPROVAL" in (DRAFT / "README.md").read_text()
    # the file is exactly what the writer would write
    raw = (DRAFT / threads.THREADS_FILE).read_bytes()
    assert threads.dumps_threads(loaded.threads) == raw
    assert canonical.loads_strict((DRAFT / "testset.json").read_bytes(), 1 << 20)["slices"]
