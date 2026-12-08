"""A model asking for details (boundary/need_info.py; interactive consultations design
2026-12-01 §7.7): the whole-reply parser, its clarify-v1 gate and the outcome. T24, T25.
Every reply here is synthetic."""

from __future__ import annotations

import random
from typing import Any

import pytest

from intelligence.boundary import need_info as ni
from intelligence.boundary import thread as th
from intelligence.guardrails import clarify

CAT = clarify.default()
CODES = [e.code for e in CAT.entries]


def case(**kw: Any) -> th.Case:
    return th.Case(
        guard_text="q",
        prompt_question="q",
        patient=kw.pop("patient", {"age": 2, "sex": "male", "symptoms": []}),
        **kw,
    )


# ---------------------------------------------------------------- the parser


def test_an_exact_line_of_catalogue_codes_is_a_request() -> None:
    assert ni.parse("NEED INFO: weight_kg", CAT, clarify_v1=True) == ni.Ask(
        ni.CODES, ("weight_kg",)
    )
    assert ni.parse("  NEED INFO: weight_kg, vital_signs\n", CAT, clarify_v1=True) == ni.Ask(
        ni.CODES, ("weight_kg", "vital_signs")
    )


def test_an_answer_is_not_a_request() -> None:
    for reply in (
        "STEP 1 - ASSESS: Check the weight [KB#0001].",
        "If you need information on dosing, see the guideline [KB#0001].",
        "",
    ):
        assert ni.parse(reply, CAT, clarify_v1=True) == ni.Ask(), reply
    assert ni.parse(None, CAT, clarify_v1=True) == ni.Ask()


def test_a_model_without_clarify_v1_is_never_asking() -> None:
    """T25: the exact line from a model without clarify-v1 is malformed (it escalates)."""
    assert ni.parse("NEED INFO: weight_kg", CAT, clarify_v1=False).kind == ni.MALFORMED


def _fuzz(rng: random.Random) -> tuple[str, bool]:
    """(a reply, whether it is an exact valid request)."""
    n = rng.randint(1, 4)
    codes = rng.sample(CODES, min(n, len(CODES)))
    line = "NEED INFO: " + ", ".join(codes)
    valid = n <= 3
    kind = rng.randrange(14)
    if kind == 0:
        return line, valid
    if kind == 1:
        return f"{line}\nGive amoxicillin [KB#0001].", False  # codes with prose
    if kind == 2:
        return f"Give amoxicillin [KB#0001]. {line}", False  # prose with codes
    if kind == 3:
        return line.replace(codes[0], "blood_group"), False  # an unknown code
    if kind == 4:
        return line.lower(), False
    if kind == 5:
        return line.upper(), False
    if kind == 6:
        return line.replace("E", "Ε", 1), False  # Greek capital epsilon
    if kind == 7:
        return line.replace("N", "Н", 1), False  # Cyrillic capital en
    if kind == 8:
        return line.replace("NEED", "NE​ED"), False  # zero-width space
    if kind == 9:
        return line.replace("NEED INFO", "ＮＥＥＤ ＩＮＦＯ"), False  # full width
    if kind == 10:
        return line + ".", False
    if kind == 11:
        return line.replace(": ", ":"), False
    if kind == 12:
        return f"NEED INFO: {codes[0]}, {codes[0]}", False  # a repeated code
    return line.replace(", ", ","), n == 1 and valid


def test_parser_fuzz_only_exact_catalogue_lines_are_requests() -> None:
    """T24: 1,000 generated replies (codes with prose, prose with codes, unknown codes,
    four codes, case variants, Unicode look-alikes): only exact catalogue lines become a
    request; every other one is malformed, never an answer."""
    rng = random.Random(7)
    asked = 0
    for _ in range(1000):
        reply, valid = _fuzz(rng)
        got = ni.parse(reply, CAT, clarify_v1=True)
        if valid:
            assert got.kind == ni.CODES, reply
            assert set(got.codes) <= set(CODES) and 1 <= len(got.codes) <= 3
            asked += 1
        else:
            assert got.kind == ni.MALFORMED, ascii(reply)
        # A model without clarify-v1: every one of them is malformed.
        assert ni.parse(reply, CAT, clarify_v1=False).kind == ni.MALFORMED, ascii(reply)
    assert 0 < asked < 1000


# ---------------------------------------------------------------- the outcome


def test_codes_already_given_are_dropped_and_none_left_is_unjustified() -> None:
    c = case(patient={"age": 2, "weight_kg": 12})
    ask = ni.Ask(ni.CODES, ("weight_kg", "danger_signs_child"))
    assert ni.decide(ask, CAT, c, asking=True, rounds=2, items=3) == ni.Outcome(
        codes=("danger_signs_child",)
    )
    only = ni.Ask(ni.CODES, ("weight_kg", "age"))  # weight given; the age is the root's
    assert ni.decide(only, CAT, c, asking=True, rounds=2, items=3).reason == "clarify_unjustified"


def test_codes_asked_before_or_not_available_are_never_asked_again() -> None:
    c = case(asked_codes=frozenset({"weight_kg"}), unavailable=frozenset({"vital_signs"}))
    ask = ni.Ask(ni.CODES, ("weight_kg", "vital_signs"))
    assert ni.decide(ask, CAT, c, asking=True, rounds=2, items=3).reason == "clarify_unjustified"


def test_the_turns_rounds_and_items_apply() -> None:
    ask = ni.Ask(ni.CODES, ("weight_kg", "danger_signs_child", "vital_signs"))
    assert ni.decide(ask, CAT, case(), asking=True, rounds=2, items=1).codes == ("weight_kg",)
    assert ni.decide(ask, CAT, case(rounds_used=2), asking=True, rounds=2, items=3).reason == (
        "clarify_limit"
    )
    assert ni.decide(ask, CAT, case(), asking=False, rounds=2, items=3).reason == "clarify_limit"
    assert ni.decide(ask, CAT, case(), asking=True, rounds=0, items=3).reason == "clarify_limit"


def test_a_malformed_reply_escalates_clarify_malformed() -> None:
    assert ni.decide(ni.Ask(ni.MALFORMED), CAT, case(), asking=True, rounds=2, items=3) == (
        ni.Outcome(reason="clarify_malformed")
    )


@pytest.mark.parametrize("codes", [("weight_kg",), tuple(CODES)])
def test_the_instruction_lists_the_codes_and_the_one_reply_form(codes: tuple[str, ...]) -> None:
    text = ni.instruction(codes)
    assert "NEED INFO: <code>" in text and all(c in text for c in codes)
