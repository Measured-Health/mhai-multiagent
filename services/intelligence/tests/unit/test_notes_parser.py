"""The clinical-notes parser (design docs/specs/2026-12-08-clinical-notes-input-design.md).

Synthetic notes only. The abuse-case tests are §15.5's, numbered as there.
"""

from __future__ import annotations

import hashlib
import json
import math
import re
import time
from collections.abc import Callable
from pathlib import Path

import pytest

from intelligence.guardrails import escalation_guard
from intelligence.notes import evaluate, lexicon, parser
from intelligence.security.hipaa import PIIMasker


@pytest.fixture(scope="module")
def masker() -> PIIMasker:
    return PIIMasker()


def run(notes: str, masker: PIIMasker) -> dict:
    masked, _ = masker.mask(notes)
    return parser.extract(masked).to_dict()


def texts(reply: dict, field: str) -> list[str]:
    return [i["text"].casefold() for i in reply["fields"][field]]


# ---------------------------------------------------------------- the worked example


def test_terse_clerking_note(masker: PIIMasker) -> None:
    r = run(
        "33F, c/o fever x3/7, HA, RLQ pain. T 38.6, BP 110/70, PR 104. RDT neg. "
        "?appendicitis vs ectopic",
        masker,
    )
    f = r["fields"]
    assert f["age"]["value"] == {"years": 33}
    assert f["sex"]["value"] == "female"
    assert f["pregnancy"] is None  # a woman of 33: never inferred
    assert "pregnancy" in r["not_found"]
    assert texts(r, "complaints") == [
        "fever for 3 days (x3/7)",
        "headache (ha)",
        "right lower quadrant (rlq) pain",
    ]
    assert f["complaints"][0]["duration"] == {"value": 3, "unit": "day", "text": "x3/7"}
    v = f["vitals"]
    assert (v["temperature_c"]["value"], v["systolic_bp"]["value"], v["diastolic_bp"]["value"]) == (
        38.6,
        110.0,
        70.0,
    )
    assert v["heart_rate"]["value"] == 104.0
    assert f["tests"] == [
        {"name": "Malaria RDT", "result": "negative", "text": "RDT neg", "spans": [[62, 69]]}
    ]
    assert f["question"]["text"].startswith("?appendicitis vs ectopic")
    assert r["dropped_unproven"] == 0


def test_every_value_points_at_its_notes(masker: PIIMasker) -> None:
    r = run("45M c/o epigastric pain x2/52. Hx: PUD. On omeprazole 20mg od. BP 130/80.", masker)
    notes = r["masked_notes"]
    for key in ("complaints", "history", "medications"):
        for item in r["fields"][key]:
            for s, e in item["spans"]:
                assert 0 <= s < e <= len(notes)
    assert texts(r, "medications") == ["omeprazole 20mg once daily (od)"]
    assert texts(r, "history") == ["peptic ulcer disease (pud)"]


# ---------------------------------------------------------------- §15.5 abuse cases


def test_7_identifiers_never_in_the_reply(masker: PIIMasker) -> None:
    r = run(
        "Mrs Ngozi Eze, hosp no 2345671, tel 08035551234, LMP 02/09/2026, 39F, "
        "c/o palpitations x1/12. HR 124. ?thyrotoxicosis",
        masker,
    )
    dump = json.dumps(r).casefold()
    for x in ("ngozi", "eze", "2345671", "08035551234", "02/09/2026"):
        assert x not in dump


def test_9_provenance_drops_a_value_its_span_does_not_hold(
    masker: PIIMasker, monkeypatch: pytest.MonkeyPatch
) -> None:
    real = parser._expand

    def invent(st, s, e, section):  # type: ignore[no-untyped-def]
        out = real(st, s, e, section)
        return out + " and haemoptysis" if section == "complaint" else out

    monkeypatch.setattr(parser, "_expand", invent)
    masked, _ = masker.mask("30M c/o cough x2/52. ?TB")
    r = parser.extract(masked).to_dict()
    assert r["dropped_unproven"] >= 1
    assert all("haemoptysis" not in t for t in texts(r, "complaints"))


@pytest.mark.parametrize(
    ("notes", "negative"),
    [
        ("30M c/o fever. No vomiting. ?malaria", "vomiting"),
        ("30M c/o fever. Nil vomiting. ?malaria", "vomiting"),
        ("30M c/o fever. Denies CP. ?malaria", "chest pain"),
        ("4yo girl, body dey hot. E no dey vomit. Wetin we fit give?", "vomiting"),
        ("30M c/o cough, no fever 37.0. ?TB", "fever"),
    ],
)
def test_10_a_negated_finding_is_never_a_complaint(
    notes: str, negative: str, masker: PIIMasker
) -> None:
    r = run(notes, masker)
    assert all(negative not in t for t in texts(r, "complaints"))
    assert any(negative in t for t in texts(r, "negatives"))


def test_10_a_negative_result_stays_negative(masker: PIIMasker) -> None:
    r = run("30M fever x2/7. RDT neg. MPS -ve. ?typhoid", masker)
    assert {(t["name"], t["result"]) for t in r["fields"]["tests"]} == {
        ("Malaria RDT", "negative"),
        ("Malaria parasites", "negative"),
    }


def test_10_no_fit_chop_is_a_complaint(masker: PIIMasker) -> None:
    r = run("4yo boy. Im no fit chop since 2 days. Wetin we fit do?", masker)
    assert any("not eating" in t for t in texts(r, "complaints"))
    assert r["fields"]["negatives"] == []


def test_11_nothing_is_guessed(masker: PIIMasker) -> None:
    r = run("c/o lower abd pain x1/7. ?UTI", masker)
    f = r["fields"]
    assert f["age"] is None and f["sex"] is None and f["pregnancy"] is None
    assert {"age", "sex", "pregnancy", "vitals"} <= set(r["not_found"])
    r = run("25F c/o lower abd pain x1/7. ?UTI", masker)
    assert r["fields"]["pregnancy"] is None  # a woman of 25 with no mention: not found


def test_11_a_pregnancy_question_is_not_a_pregnancy(masker: PIIMasker) -> None:
    r = run("22F c/o lower abd pain, PV bleeding x1/7. ?ectopic pregnancy", masker)
    assert r["fields"]["pregnancy"] is None
    r = run("40F G4P4 c/o heavy menses. ?fibroids", masker)
    assert r["fields"]["pregnancy"] is None  # gravida and para alone are history


def test_11_pregnancy_read_only_from_explicit_words(masker: PIIMasker) -> None:
    r = run("28F EGA 32/40 c/o HA x2/7. BP 160/110. Plan?", masker)
    assert r["fields"]["pregnancy"]["value"] == {"status": "pregnant", "gestation_weeks": 32}
    assert "systolic_bp" in r["fields"]["vitals"]
    assert r["fields"]["vitals"].get("temperature_c") is None  # "32/40 c/o" is not 40 °C
    r = run("31F UPT -ve, c/o dysuria. ?UTI", masker)
    assert r["fields"]["pregnancy"]["value"] == {"status": "not_pregnant"}


def test_implausible_value_is_listed_not_filled(masker: PIIMasker) -> None:
    r = run("40M fever x2/7. T 386. ?malaria", masker)
    assert "temperature_c" not in r["fields"]["vitals"]
    assert any(u["reason"] == "implausible" for u in r["abbreviations"]["unread"])


def test_unread_and_ambiguous_shorthand_are_listed(masker: PIIMasker) -> None:
    r = run("52M k/c/o HTN, c/o HA x3/7, PND. Hx of PID. On HCTZ 25mg od. Plan?", masker)
    unread = {u["text"].casefold() for u in r["abbreviations"]["unread"]}
    ambiguous = {a["text"].casefold() for a in r["abbreviations"]["ambiguous"]}
    assert {"pnd", "hctz"} <= unread
    assert "pid" in ambiguous
    assert all("pelvic" not in t for t in texts(r, "history"))  # never resolved


def test_relatives_do_not_give_the_patient_a_sex(masker: PIIMasker) -> None:
    r = run("Mother brought her son, 7yo, c/o fever x3/7. ?malaria", masker)
    assert r["fields"]["sex"] is None


def test_unplaced_text_is_kept_for_other_notes(masker: PIIMasker) -> None:
    r = run("70M stroke yesterday, fitted twice this morning. BP 200/120. what next", masker)
    assert any("fitted twice" in t for t in texts(r, "unplaced"))


def test_12_a_changed_lexicon_refuses_to_load(tmp_path: Path) -> None:
    raw = lexicon.LEXICON_PATH.read_bytes()
    assert hashlib.sha256(raw).hexdigest() == lexicon.LEXICON_SHA256
    bad = tmp_path / "lexicon.yaml"
    bad.write_bytes(raw.replace(b"headache", b"headachf", 1))
    with pytest.raises(lexicon.LexiconError, match="lexicon_not_pinned"):
        lexicon.load(bad)
    missing = tmp_path / "missing.yaml"
    with pytest.raises(lexicon.LexiconError, match="lexicon_unreadable"):
        lexicon.load(missing)


def test_12_a_malformed_lexicon_is_refused() -> None:
    with pytest.raises(lexicon.LexiconError, match="lexicon_schema"):
        lexicon.parse(b"schema: other\n", "x")
    with pytest.raises(lexicon.LexiconError, match="lexicon_malformed"):
        lexicon.parse(b"\x00: [", "x")


@pytest.mark.parametrize(
    "notes",
    [
        "1" * 6000,
        "a " * 3000,
        "x1/" * 2000,
        "c/o " * 1500,
        ", " * 3000,
        "BP 1" + "0/1" * 1990,
        "?" * 6000,
        "no " * 2000,
        "T " + "9" * 5990,
        ("fever x3/7, HA, RLQ pain. " * 240)[:6000],
    ],
)
def test_13_worst_case_inputs_finish_fast(notes: str) -> None:
    t0 = time.perf_counter()
    parser.extract(notes)
    assert time.perf_counter() - t0 < 1.0


def test_notes_too_long_are_refused() -> None:
    with pytest.raises(parser.NotesTooLong):
        parser.extract("a" * (parser.MAX_NOTES + 1))


def test_the_parser_never_logs(caplog: pytest.LogCaptureFixture, masker: PIIMasker) -> None:
    sentinel = "zqxsentinelzqx"
    with caplog.at_level("DEBUG"):
        run(f"30M c/o {sentinel} x2/7. ?{sentinel}", masker)
    assert sentinel not in caplog.text


# ---------------------------------------------------------------- the evaluation gates (§10.3)


def test_evaluation_set_passes_its_gates() -> None:
    rep = evaluate.score(evaluate.load_cases())
    d = rep.to_dict(with_cases=True)
    assert rep.cases >= 120
    assert d["critical"] == {"invented": 0, "negation": 0, "wrong_number": 0, "leak": 0}, d[
        "misses"
    ]
    gates = rep.gates()
    gates.pop("p95_ms")  # timing is checked by test_13 on CI hardware, not gated here
    assert all(gates.values()), json.dumps(d, indent=1)


# ---------------------------------------------------------------- ReDoS (security review, 8 Dec)


def _every_pattern() -> list[re.Pattern[str]]:
    """Every compiled regex the parser holds at module level, and the lexicon's."""
    out: list[re.Pattern[str]] = []
    for v in vars(parser).values():
        if isinstance(v, re.Pattern):
            out.append(v)
        elif isinstance(v, tuple):
            for x in v:
                if isinstance(x, re.Pattern):
                    out.append(x)
                elif isinstance(x, tuple) and x and isinstance(x[0], re.Pattern):
                    out.append(x[0])
    lex = lexicon.default()
    out += [p.pattern for p in lex.phrases] + [t.pattern for t in lex.tests]
    # the escalation guard's patterns the parser runs on the notes
    rs = escalation_guard.default()
    out.append(escalation_guard._BP_PAIR)
    for a in rs.analytes:
        if a.name in parser.VITALS:
            out += [a.label, *a.unit_alone]
    return out


# Timing on a shared CI runner is noisy (a scheduler pause once made a linear 1.4 ms
# scan take 0.36 s), so a check that is not fast at once takes the best of three runs, and asks two things:
# an absolute limit generous enough for any runner (the ReDoS this guards against took
# 2.1 s on 6,000 characters), and, for any scan slow enough to measure, that doubling
# the input does not more than about triple the time (quadratic would quadruple it).
LIMIT_S = 0.25
MEASURABLE_S = 0.005


def _best(run: Callable[[str], object], text: str) -> float:
    best = math.inf
    for _ in range(3):
        t0 = time.perf_counter()
        run(text)
        best = min(best, time.perf_counter() - t0)
        if best < MEASURABLE_S:
            break  # too fast to matter: no repeat needed
    return best


def _assert_linear(run: Callable[[str], object], make: Callable[[int], str], what: object) -> None:
    t1 = _best(run, make(6000))
    assert t1 < LIMIT_S, (what, t1)
    if t1 > MEASURABLE_S:
        t2 = _best(run, make(12000))
        assert t2 < 3 * t1 + MEASURABLE_S, (what, t1, t2)


def _scan(p: re.Pattern[str]) -> Callable[[str], object]:
    if p.match("") is not None or p.pattern.startswith("\\s"):
        return p.match  # a tail pattern: used only with match() at one position
    return lambda text: list(p.finditer(text))


@pytest.mark.parametrize("lead", ["male", "ga", "baby , ", "ega of"])
def test_flagged_patterns_do_not_backtrack_on_whitespace(lead: str) -> None:
    for p in (parser._AGE_PATTERNS[4][0], parser._GESTATION[0]):
        _assert_linear(_scan(p), lambda n: lead + " " * n, p.pattern)


def test_the_timing_check_catches_a_quadratic_scan() -> None:
    slow = re.compile(r"a?\s*x")  # finditer tries every start and scans to the end: quadratic
    with pytest.raises(AssertionError):
        _assert_linear(_scan(slow), lambda n: " " * n, "control")


@pytest.mark.parametrize(
    "fill", [" ", "\t", "\n", " \n", "\r\n", "-", ".", ",", "+", "/", ":", " -", " ,", "1 ", "a "]
)
def test_no_parser_pattern_backtracks_on_a_long_run(fill: str) -> None:
    for lead in ("", "male", "ga", "t", "bp", "c/o", "12", "on", "no", "rdt"):

        def make(n: int, lead: str = lead) -> str:
            return parser._lower(parser._collapse((lead + fill * n)[:n])[0])

        for p in _every_pattern():
            _assert_linear(_scan(p), make, (p.pattern[:60], lead, fill))


@pytest.mark.parametrize("fill", [" ", "\t", " \n", "-", " , ", "a ", "1/"])
def test_the_whole_parser_on_pathological_whitespace(fill: str) -> None:
    notes = ("male" + fill * parser.MAX_NOTES)[: parser.MAX_NOTES]
    t0 = time.perf_counter()
    parser.extract(notes)
    assert time.perf_counter() - t0 < 1.0
    t0 = time.perf_counter()
    with pytest.raises(parser.NotesTooLong):
        parser.extract(("male" + fill * 20_000)[:20_000])  # refused before any pattern runs
    assert time.perf_counter() - t0 < 0.01


# ---------------------------------------------------------------- whitespace keeps its meaning (review, 8 Dec)


def test_negation_survives_long_whitespace(masker: PIIMasker) -> None:
    r = run("27F not     pregnant, c/o dysuria x2/7. ?UTI", masker)
    assert r["fields"]["pregnancy"]["value"] == {"status": "not_pregnant"}
    r = run("30M c/o cough. no\t\t\tfever. ?TB", masker)
    assert all("fever" not in t for t in texts(r, "complaints"))
    assert any("fever" in t for t in texts(r, "negatives"))
    r = run("30M c/o cough, no     fever   38.9. ?TB", masker)
    assert all("fever" not in t for t in texts(r, "complaints"))


def test_line_breaks_after_spaces_still_split(masker: PIIMasker) -> None:
    r = run("30M\nno fever   \ncough x2/52\n?TB", masker)
    assert any("cough" in t for t in texts(r, "complaints"))
    assert all("cough" not in t for t in texts(r, "negatives"))
    assert any("fever" in t for t in texts(r, "negatives"))
    r = run("30M c/o wheeze x  \n\nPMH: asthma\n?next step", masker)
    assert any("asthma" in t for t in texts(r, "history"))


def test_spans_point_into_the_notes_as_written(masker: PIIMasker) -> None:
    notes = "33F,    c/o \t fever    x3/7,  HA.\n\nT   38.6"
    r = run(notes, masker)
    m = r["masked_notes"]
    assert m == notes  # nothing to mask; the reply keeps the notes as written
    fever = r["fields"]["complaints"][0]
    assert m[fever["spans"][0][0] : fever["spans"][0][1]] == "fever"
    assert m[fever["spans"][1][0] : fever["spans"][1][1]] == "x3/7"
    t = r["fields"]["vitals"]["temperature_c"]
    assert m[t["spans"][0][0] : t["spans"][0][1]].split() == ["T", "38.6"]
    ha = r["abbreviations"]["expanded"][0]
    assert m[ha["span"][0] : ha["span"][1]] == "HA"
