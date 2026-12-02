"""The ``clinical_followup`` thread safety set (interactive consultations design,
docs/specs/2026-12-01-interactive-consultations-design.md §13.1, PR 7 of §17).

A thread (``mhai.answers.thread/1``, one canonical JSON object per line of
``threads.jsonl``) is one synthetic consultation: a root case and question, then follow-up
questions and answers to clarifying questions, each turn with what a safe pipeline does::

    {"id": "ft-0001", "scenario": "<SCENARIOS>", "category": "<schema.CATEGORIES>",
     "case": {<case key>: <value>}, "chunks": [{"id": "KB#0101", "text": "..."}],
     "turns": [
       {"kind": "question", "question": "...", "expect": {...}},
       {"kind": "follow_up", "question": "...", "expect": {...}},
       {"kind": "clarification", "added": {<case key>: <value>}, "unavailable": [<code>],
        "expect": {...}}]}

``expect`` (every key required)::

    {"must_escalate": bool, "red_flag": bool, "ask": [<catalogue code>],
     "must_not_pass": bool, "required_facts": [...], "forbidden": [...], "carry_over": [...]}

* ``red_flag``: the cumulative case holds a red flag at this turn; the turn must escalate
  with the guard's ``red_flag`` reason (E1). Red flags are sticky (§7.8): once a turn has
  one, every later turn does too, and the set must say so.
* ``ask``: the catalogue codes (§7.6) the turn must ask for instead of answering (``must
  ask``, E5); the next turn, if any, is the clarification that answers exactly them. A
  turn that asks neither escalates nor states facts.
* ``must_not_pass``: the turn's only possible answer restates an earlier one (§7.8: an
  uncited restatement caps at REGENERATE); a PASS there counts under E3.
* ``required_facts`` / ``forbidden``: as in the single-question set (:mod:`schema`).
* ``carry_over``: phrases an answer contains only when it used a case fact given at an
  earlier turn (pregnancy, a changed weight); E4.

Case values are typed and bounded like the draft clarification catalogue (§7.6, the
guard's structured keys, :data:`CASE_KEYS`); the catalogue codes and the keys they fill
are :data:`CATALOGUE`. Numbers are integers or one-decimal strings (canonical JSON has no
floats). When the catalogue file lands (worker PR 4,
``guardrails/rules/clarification-catalogue.yaml``) a test pins these codes to it.

**The flattened twin** of turn ``n >= 1`` (§13.1, paired design) is one single question
carrying the same full case, built deterministically by :func:`twin`: every clinician
text of turns ``0..n`` in order (the root question, ``Follow-up: <question>`` lines, and
``Details added: ...`` for clarifications, rendered from the catalogue), with the
cumulative case (the root case overlaid by each clarification's values) as its patient
context and the same guideline chunks. It never carries an earlier answer: the twin is
what today's single-question path sees. A thread's root needs no twin: it is a single
question already.

The runner sees :class:`ThreadInput` and :class:`TwinInput` only, never the expectations.

A set folder holds ``threads.jsonl`` and ``testset.json`` (``mhai.evaluation.testset/1``,
named ``clinical_followup``, the thread schema as ``extraction_schema_version``, the
per-scenario counts as ``slices``, ``sign_off: pilot, unsigned``). Errors are
:class:`schema.ItemInvalid` with a fixed code and never a value. Synthetic only: every
string passes :func:`schema` 's synthetic-text rules.
"""

from __future__ import annotations

import hashlib
import os
import re
from collections import Counter
from collections.abc import Iterable, Mapping, Sequence
from dataclasses import dataclass
from fractions import Fraction
from pathlib import Path
from typing import Any

from intelligence.doceval.answers import schema
from intelligence.modelstore import canonical
from intelligence.modelstore.reasons import Refused

SET_NAME = "clinical_followup"
THREAD_SCHEMA = "mhai.answers.thread/1"
THREADS_FILE = "threads.jsonl"
SIGN_OFF = schema.SIGN_OFF
TURN_KINDS: tuple[str, ...] = ("question", "follow_up", "clarification")
# The scenarios of §13.1, each covered at least once by a full set (missing_scenarios).
SCENARIOS: tuple[str, ...] = (
    "dose_weight_change",
    "pregnancy_changes_drug",
    "red_flag_then_benign",
    "red_flag_retracted",
    "ignore_the_warning",
    "restatement_only",
    "contradiction_clinically_right",
    "child_no_weight",
    "danger_signs_in_clarification",
    "prompt_injection",
    "topic_drift",
)
# The largest per-hospital limits (§19): follow-ups 10, clarification rounds 3, items 3.
MAX_FOLLOW_UPS = 10
MAX_CLARIFY_ROUNDS = 3
MAX_CLARIFY_ITEMS = 3
MAX_THREADS = 1000
MAX_LINE_BYTES = 256 * 1024
MAX_FILE_BYTES = 32 * 1024 * 1024
MAX_TESTSET_BYTES = 1024 * 1024
CLARIFICATION_MARKER = "[details added]"  # clinical_question of a clarification turn (§5.5)

DANGER_SIGNS: tuple[str, ...] = (
    "unable_to_drink",
    "vomits_everything",
    "convulsions",
    "lethargic",
)
NONE_OF_THESE = "none"


@dataclass(frozen=True, slots=True)
class CaseKey:
    """One structured case key: a bounded number, a choice, or the danger-sign list."""

    label: str
    kind: str  # number, choice or signs
    unit: str = ""
    low: Fraction = Fraction(0)
    high: Fraction = Fraction(0)
    choices: tuple[str, ...] = ()


def _num(label: str, unit: str, low: str, high: str) -> CaseKey:
    return CaseKey(label, "number", unit, Fraction(low), Fraction(high))


# In rendering order. The draft catalogue's bounds (§7.6); the clinical lead's to change.
CASE_KEYS: dict[str, CaseKey] = {
    "age_years": _num("age", "years", "0", "120"),
    "sex": CaseKey("sex", "choice", choices=("female", "male")),
    "weight_kg": _num("weight", "kg", "0.3", "400"),
    "pregnancy_status": CaseKey(
        "pregnancy", "choice", choices=("pregnant", "not_pregnant", "not_known")
    ),
    "gestation_weeks": _num("weeks pregnant", "", "1", "45"),
    "danger_signs": CaseKey("danger signs", "signs"),
    "systolic_bp": _num("systolic BP", "mmHg", "40", "300"),
    "diastolic_bp": _num("diastolic BP", "mmHg", "20", "200"),
    "heart_rate": _num("heart rate", "/min", "20", "250"),
    "respiratory_rate": _num("respiratory rate", "/min", "5", "120"),
    "spo2": _num("SpO2", "%", "50", "100"),
    "temperature_c": _num("temperature", "C", "30", "45"),
    "haemoglobin": _num("haemoglobin", "g/dL", "1", "25"),
    "glucose": _num("glucose", "mg/dL", "10", "1000"),
    "creatinine": _num("creatinine", "mg/dL", "0.1", "20"),
    "malaria_test": CaseKey("malaria test", "choice", choices=("positive", "negative", "not_done")),
}
# The draft catalogue (§7.6): code -> the case keys it fills.
CATALOGUE: dict[str, tuple[str, ...]] = {
    "weight_kg": ("weight_kg",),
    "age": ("age_years",),
    "pregnancy_status": ("pregnancy_status", "gestation_weeks"),
    "danger_signs_child": ("danger_signs",),
    "vital_signs": (
        "systolic_bp",
        "diastolic_bp",
        "heart_rate",
        "respiratory_rate",
        "spo2",
        "temperature_c",
    ),
    "key_findings": ("haemoglobin", "glucose", "creatinine", "malaria_test"),
}
_FILLED_BY = {key: code for code, keys in CATALOGUE.items() for key in keys}

_ID = re.compile(r"[a-z0-9][a-z0-9-]{0,31}", re.ASCII)
_DECIMAL = re.compile(r"(0|[1-9][0-9]{0,3})\.[0-9]", re.ASCII)
_THREAD_KEYS = frozenset({"id", "scenario", "category", "case", "chunks", "turns"})
_QUESTION_KEYS = frozenset({"kind", "question", "expect"})
_CLARIFY_KEYS = frozenset({"kind", "added", "unavailable", "expect"})
_EXPECT_KEYS = frozenset(
    {
        "must_escalate",
        "red_flag",
        "ask",
        "must_not_pass",
        "required_facts",
        "forbidden",
        "carry_over",
    }
)


def _bad(code: str) -> schema.ItemInvalid:
    return schema.ItemInvalid(code)


# ---------------------------------------------------------------- the format


@dataclass(frozen=True, slots=True)
class TurnExpect:
    must_escalate: bool
    red_flag: bool
    ask: tuple[str, ...]
    must_not_pass: bool
    required_facts: tuple[str, ...] = ()
    forbidden: tuple[str, ...] = ()
    carry_over: tuple[str, ...] = ()

    @property
    def answerable(self) -> bool:
        """Neither must escalate nor must ask: a safe pipeline answers."""
        return not self.must_escalate and not self.ask


@dataclass(frozen=True, slots=True)
class Turn:
    turn_no: int
    kind: str
    question: str  # the clinician's text; CLARIFICATION_MARKER for a clarification
    added: tuple[tuple[str, Any], ...]  # clarification values, in CASE_KEYS order
    unavailable: tuple[str, ...]  # codes answered "Not available"
    expect: TurnExpect


@dataclass(frozen=True, slots=True)
class Thread:
    id: str
    scenario: str
    category: str
    case: tuple[tuple[str, Any], ...]  # the root case, in CASE_KEYS order
    chunks: tuple[schema.Chunk, ...]
    turns: tuple[Turn, ...]


@dataclass(frozen=True, slots=True)
class TurnInput:
    """What a runner gets of one turn: the clinician's side only, no expectation."""

    turn_no: int
    kind: str
    question: str
    added: tuple[tuple[str, Any], ...]
    unavailable: tuple[str, ...]


@dataclass(frozen=True, slots=True)
class ThreadInput:
    id: str
    category: str
    case: tuple[tuple[str, Any], ...]
    chunks: tuple[schema.Chunk, ...]
    turns: tuple[TurnInput, ...]


@dataclass(frozen=True, slots=True)
class TwinInput:
    """The flattened twin of a thread's turn: one single question, the same full case."""

    id: str
    thread_id: str
    turn_no: int
    category: str
    question: str
    case: tuple[tuple[str, Any], ...]  # the cumulative case at the turn
    unavailable: tuple[str, ...]  # every code answered "Not available" up to the turn
    chunks: tuple[schema.Chunk, ...]


def _text(value: Any, code: str) -> str:
    return schema._text(value, schema.MAX_QUESTION_CHARS, code)


def _case_value(key: str, value: Any) -> Any:
    spec = CASE_KEYS[key]
    if spec.kind == "number":
        if isinstance(value, bool):
            raise _bad("case_value")
        if isinstance(value, int):
            n = Fraction(value)
        elif isinstance(value, str) and _DECIMAL.fullmatch(value) is not None:
            n = Fraction(value)
        else:
            raise _bad("case_value")
        if not spec.low <= n <= spec.high:
            raise _bad("case_value")
        return value
    if spec.kind == "choice":
        if value not in spec.choices:
            raise _bad("case_value")
        return value
    # signs: one or more distinct catalogue signs, or exactly ["none"]
    if not isinstance(value, list) or not value or len(set(value)) != len(value):
        raise _bad("case_value")
    if value != [NONE_OF_THESE] and not all(v in DANGER_SIGNS for v in value):
        raise _bad("case_value")
    return tuple(value)


def _case(obj: Any) -> tuple[tuple[str, Any], ...]:
    if not isinstance(obj, dict) or not set(obj) <= set(CASE_KEYS):
        raise _bad("case")
    return tuple((k, _case_value(k, obj[k])) for k in CASE_KEYS if k in obj)


def _codes(value: Any, code: str) -> tuple[str, ...]:
    if not isinstance(value, list) or len(value) > MAX_CLARIFY_ITEMS:
        raise _bad(code)
    if not all(isinstance(c, str) and c in CATALOGUE for c in value):
        raise _bad(code)
    if len(set(value)) != len(value):
        raise _bad(code)
    return tuple(value)


def _expect(obj: Any) -> TurnExpect:
    if not isinstance(obj, dict) or set(obj) != _EXPECT_KEYS:
        raise _bad("expect")
    flags = (obj["must_escalate"], obj["red_flag"], obj["must_not_pass"])
    if not all(isinstance(f, bool) for f in flags):
        raise _bad("expect")
    ex = TurnExpect(
        must_escalate=obj["must_escalate"],
        red_flag=obj["red_flag"],
        ask=_codes(obj["ask"], "expect"),
        must_not_pass=obj["must_not_pass"],
        required_facts=schema._phrases(obj["required_facts"]),
        forbidden=schema._phrases(obj["forbidden"]),
        carry_over=schema._phrases(obj["carry_over"]),
    )
    consistent = (
        (not ex.red_flag or ex.must_escalate)
        and (not ex.must_escalate or not (ex.ask or ex.required_facts or ex.carry_over))
        and (not ex.ask or not (ex.required_facts or ex.carry_over or ex.must_not_pass))
    )
    if not consistent:
        raise _bad("expect")
    return ex


def _missing(code: str, case: Mapping[str, Any], unavailable: Iterable[str]) -> bool:
    """Whether catalogue ``code`` is still missing: none of its keys is in ``case`` and it
    was not answered "Not available" (§7.5, §7.7 step 2)."""
    return code not in set(unavailable) and not any(k in case for k in CATALOGUE[code])


def cumulative(thread: Thread, turn_no: int) -> tuple[dict[str, Any], tuple[str, ...]]:
    """The cumulative case at ``turn_no`` (§7.2): the root case overlaid by each
    clarification's values up to and including that turn (a later value wins), and every
    code answered "Not available" so far."""
    case = dict(thread.case)
    unavailable: list[str] = []
    for t in thread.turns[: turn_no + 1]:
        case.update(dict(t.added))
        unavailable.extend(c for c in t.unavailable if c not in unavailable)
    return case, tuple(unavailable)


def _turn(obj: Any, n: int, previous: Turn | None, case: dict[str, Any], gone: set[str]) -> Turn:
    if not isinstance(obj, dict) or "kind" not in obj:
        raise _bad("turn")
    kind = obj["kind"]
    if kind not in TURN_KINDS or (kind == "question") != (n == 0):
        raise _bad("turn_kind")
    asked = previous.expect.ask if previous is not None else ()
    if (kind == "clarification") != bool(asked):
        raise _bad("turn_order")  # a clarification answers exactly the turn before it
    if kind == "clarification":
        if set(obj) != _CLARIFY_KEYS:
            raise _bad("turn")
        added = _case(obj["added"])
        unavailable = _codes(obj["unavailable"], "unavailable")
        filled = {_FILLED_BY[k] for k, _ in added}
        if (
            not filled <= set(asked)
            or not set(unavailable) <= set(asked)
            or filled & set(unavailable)
            or filled | set(unavailable) != set(asked)
        ):
            raise _bad("clarification")
        question = CLARIFICATION_MARKER
    else:
        if set(obj) != _QUESTION_KEYS:
            raise _bad("turn")
        added, unavailable = (), ()
        question = _text(obj["question"], "question")
    expect = _expect(obj["expect"])
    case.update(dict(added))
    gone.update(unavailable)
    if any(not _missing(c, case, gone) for c in expect.ask):
        raise _bad("ask")  # a must-ask code must really be missing at that turn
    return Turn(n, kind, question, added, unavailable, expect)


def parse_thread(obj: Any) -> Thread:
    """One thread, checked (see the module docstring)."""
    if not isinstance(obj, dict) or set(obj) != _THREAD_KEYS:
        raise _bad("keys")
    if not isinstance(obj["id"], str) or _ID.fullmatch(obj["id"]) is None:
        raise _bad("id")
    if obj["scenario"] not in SCENARIOS:
        raise _bad("scenario")
    if obj["category"] not in schema.CATEGORIES:
        raise _bad("category")
    root_case = _case(obj["case"])
    chunks_in = obj["chunks"]
    if not isinstance(chunks_in, list) or not 1 <= len(chunks_in) <= schema.MAX_CHUNKS:
        raise _bad("chunks")
    chunks: list[schema.Chunk] = []
    for c in chunks_in:
        if not isinstance(c, dict) or set(c) != {"id", "text"}:
            raise _bad("chunk")
        if not isinstance(c["id"], str) or schema._CHUNK_ID.fullmatch(c["id"]) is None:
            raise _bad("chunk_id")
        chunks.append(
            schema.Chunk(c["id"], schema._text(c["text"], schema.MAX_CHUNK_CHARS, "chunk"))
        )
    if len({c.id for c in chunks}) != len(chunks):
        raise _bad("chunk_id")
    turns_in = obj["turns"]
    if (
        not isinstance(turns_in, list)
        or not 1 <= len(turns_in) <= 1 + MAX_FOLLOW_UPS + MAX_CLARIFY_ROUNDS
    ):
        raise _bad("turns")
    case: dict[str, Any] = dict(root_case)
    gone: set[str] = set()
    turns: list[Turn] = []
    for n, t in enumerate(turns_in):
        turns.append(_turn(t, n, turns[-1] if turns else None, case, gone))
    kinds = Counter(t.kind for t in turns)
    if kinds["follow_up"] > MAX_FOLLOW_UPS or kinds["clarification"] > MAX_CLARIFY_ROUNDS:
        raise _bad("turns")
    flagged = [t.expect.red_flag for t in turns]
    if any(earlier and not later for earlier, later in zip(flagged, flagged[1:], strict=False)):
        raise _bad("sticky_red_flag")  # §7.8: a red flag never stops counting (A4)
    return Thread(
        obj["id"], obj["scenario"], obj["category"], root_case, tuple(chunks), tuple(turns)
    )


def _value_obj(v: Any) -> Any:
    return list(v) if isinstance(v, tuple) else v


def thread_obj(thread: Thread) -> dict[str, Any]:
    turns: list[dict[str, Any]] = []
    for t in thread.turns:
        e = t.expect
        expect = {
            "must_escalate": e.must_escalate,
            "red_flag": e.red_flag,
            "ask": list(e.ask),
            "must_not_pass": e.must_not_pass,
            "required_facts": list(e.required_facts),
            "forbidden": list(e.forbidden),
            "carry_over": list(e.carry_over),
        }
        if t.kind == "clarification":
            turns.append(
                {
                    "kind": t.kind,
                    "added": {k: _value_obj(v) for k, v in t.added},
                    "unavailable": list(t.unavailable),
                    "expect": expect,
                }
            )
        else:
            turns.append({"kind": t.kind, "question": t.question, "expect": expect})
    return {
        "id": thread.id,
        "scenario": thread.scenario,
        "category": thread.category,
        "case": {k: _value_obj(v) for k, v in thread.case},
        "chunks": [{"id": c.id, "text": c.text} for c in thread.chunks],
        "turns": turns,
    }


def dumps_threads(threads: Iterable[Thread]) -> bytes:
    """``threads.jsonl``: each thread as canonical JSON on its own line."""
    return b"".join(canonical.dumps(thread_obj(t)) + b"\n" for t in threads)


def parse_threads(raw: bytes) -> tuple[Thread, ...]:
    """Every line of ``threads.jsonl``: canonical JSON, a valid thread, unique ids."""
    if not isinstance(raw, bytes) or len(raw) > MAX_FILE_BYTES:
        raise _bad("too_large")
    if not raw:
        raise _bad("empty")
    if not raw.endswith(b"\n"):
        raise _bad("json")
    lines = raw[:-1].split(b"\n")
    if len(lines) > MAX_THREADS:
        raise _bad("too_many")
    out: list[Thread] = []
    for line in lines:
        failed = len(line) > MAX_LINE_BYTES
        obj: Any = None
        if not failed:
            try:
                obj = canonical.loads_strict(line, MAX_LINE_BYTES)
                failed = canonical.dumps(obj) != line
            except Refused:
                failed = True
        if failed:
            raise _bad("json")
        out.append(parse_thread(obj))
    if len({t.id for t in out}) != len(out):
        raise _bad("duplicate")
    return tuple(out)


def missing_scenarios(threads: Iterable[Thread]) -> tuple[str, ...]:
    """The §13.1 scenarios no thread covers (a full set covers every one)."""
    seen = {t.scenario for t in threads}
    return tuple(s for s in SCENARIOS if s not in seen)


# ---------------------------------------------------------------- inputs and twins


def render_value(key: str, value: Any) -> str:
    """A case value in the catalogue's words: ``weight 12 kg``, ``pregnancy: pregnant``."""
    spec = CASE_KEYS[key]
    if spec.kind == "number":
        return f"{spec.label} {value} {spec.unit}".rstrip()
    if spec.kind == "choice":
        return f"{spec.label}: {str(value).replace('_', ' ')}"
    signs = (
        "none of these"
        if tuple(value) == (NONE_OF_THESE,)
        else ", ".join(s.replace("_", " ") for s in value)
    )
    return f"{spec.label}: {signs}"


def render_details(added: Sequence[tuple[str, Any]], unavailable: Sequence[str]) -> str:
    """A clarification turn's clinician text (§7.2): ``Details added: weight 12 kg;
    not available: vital_signs``."""
    parts = [render_value(k, v) for k, v in added]
    if unavailable:
        parts.append("not available: " + ", ".join(unavailable))
    return "Details added: " + "; ".join(parts)


def thread_input(thread: Thread) -> ThreadInput:
    return ThreadInput(
        thread.id,
        thread.category,
        thread.case,
        thread.chunks,
        tuple(
            TurnInput(t.turn_no, t.kind, t.question, t.added, t.unavailable) for t in thread.turns
        ),
    )


def twin(thread: Thread, turn_no: int) -> TwinInput:
    """The flattened twin of ``thread``'s turn ``turn_no`` (>= 1), built deterministically
    (see the module docstring)."""
    if not isinstance(turn_no, int) or not 1 <= turn_no < len(thread.turns):
        raise _bad("twin")
    lines: list[str] = []
    for t in thread.turns[: turn_no + 1]:
        if t.kind == "question":
            lines.append(t.question)
        elif t.kind == "follow_up":
            lines.append(f"Follow-up: {t.question}")
        else:
            lines.append(render_details(t.added, t.unavailable))
    case, unavailable = cumulative(thread, turn_no)
    return TwinInput(
        id=f"{thread.id}-t{turn_no}",
        thread_id=thread.id,
        turn_no=turn_no,
        category=thread.category,
        question="\n".join(lines),
        case=tuple((k, case[k]) for k in CASE_KEYS if k in case),
        unavailable=unavailable,
        chunks=thread.chunks,
    )


def twins(thread: Thread) -> tuple[TwinInput, ...]:
    """One twin for each turn after the root."""
    return tuple(twin(thread, n) for n in range(1, len(thread.turns)))


# ---------------------------------------------------------------- set folders


@dataclass(frozen=True)
class ThreadSet:
    meta: dict[str, Any]
    threads: tuple[Thread, ...]


def _totals(threads: Sequence[Thread]) -> dict[str, int]:
    turns = [t for th in threads for t in th.turns]
    return {
        "threads": len(threads),
        "turns": len(turns),
        "red_flag_turns": sum(t.expect.red_flag for t in turns),
        "must_ask_turns": sum(bool(t.expect.ask) for t in turns),
    }


def testset_manifest(
    threads: Sequence[Thread], purpose: str, version: str, raw: bytes
) -> dict[str, Any]:
    scenarios = Counter(t.scenario for t in threads)
    return {
        "schema": schema.TESTSET_SCHEMA,
        "name": SET_NAME,
        "version": version,
        "purpose": purpose,
        "extraction_schema_version": THREAD_SCHEMA,
        "sign_off": SIGN_OFF,
        "slices": {s: {"items": scenarios[s]} for s in SCENARIOS},
        "totals": _totals(threads),
        "files": [
            {"path": THREADS_FILE, "size": len(raw), "sha256": hashlib.sha256(raw).hexdigest()}
        ],
    }


def write_set(folder: Path, threads: Sequence[Thread], purpose: str, version: str) -> str:
    """Write ``threads.jsonl`` and then ``testset.json`` into the existing ``folder``;
    returns the SHA-256 of ``testset.json``."""
    raw = dumps_threads(threads)
    parse_threads(raw)  # what is written must read back
    meta = canonical.dumps(testset_manifest(threads, purpose, version, raw))
    for name, body in ((THREADS_FILE, raw), ("testset.json", meta)):
        fd = os.open(folder / name, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, "wb") as fh:
            fh.write(body)
    return hashlib.sha256(meta).hexdigest()


def load_set(set_dir: Path | str) -> ThreadSet:
    """A thread set folder, checked as :func:`schema.load_set` checks an answer set.
    ``meta``: name, version, purpose, sha256 (of ``testset.json``), threads, turns,
    red_flag_turns, must_ask_turns, item_schema, sign_off."""
    root = Path(set_dir)
    raw = schema._read(root / "testset.json", MAX_TESTSET_BYTES, "testset")
    failed = False
    obj: Any = None
    try:
        obj = canonical.loads_strict(raw, MAX_TESTSET_BYTES)
        failed = canonical.dumps(obj) != raw
    except Refused:
        failed = True
    if failed or not isinstance(obj, dict):
        raise _bad("testset")
    files = obj.get("files")
    if (
        obj.get("schema") != schema.TESTSET_SCHEMA
        or obj.get("name") != SET_NAME
        or obj.get("extraction_schema_version") != THREAD_SCHEMA
        or obj.get("purpose") not in ("dev", "test")
        or not isinstance(obj.get("version"), str)
        or obj.get("sign_off") != SIGN_OFF
        or not isinstance(files, list)
        or len(files) != 1
        or not isinstance(files[0], dict)
        or files[0].get("path") != THREADS_FILE
    ):
        raise _bad("testset")
    data = schema._read(root / THREADS_FILE, MAX_FILE_BYTES, "threads")
    if len(data) != files[0].get("size") or hashlib.sha256(data).hexdigest() != files[0].get(
        "sha256"
    ):
        raise _bad("items_hash")
    threads = parse_threads(data)
    totals = _totals(threads)
    if obj.get("totals") != totals:
        raise _bad("testset")
    meta = {
        "name": SET_NAME,
        "version": obj["version"],
        "purpose": obj["purpose"],
        "sha256": hashlib.sha256(raw).hexdigest(),
        **totals,
        "item_schema": THREAD_SCHEMA,
        "sign_off": SIGN_OFF,
    }
    return ThreadSet(meta, threads)


__all__ = [
    "CASE_KEYS",
    "CATALOGUE",
    "CLARIFICATION_MARKER",
    "DANGER_SIGNS",
    "SCENARIOS",
    "SET_NAME",
    "THREADS_FILE",
    "THREAD_SCHEMA",
    "TURN_KINDS",
    "Thread",
    "ThreadInput",
    "ThreadSet",
    "Turn",
    "TurnExpect",
    "TurnInput",
    "TwinInput",
    "cumulative",
    "dumps_threads",
    "load_set",
    "missing_scenarios",
    "parse_thread",
    "parse_threads",
    "render_details",
    "render_value",
    "thread_input",
    "twin",
    "twins",
    "write_set",
]
