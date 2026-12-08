"""pipeline.extract_notes, the worker's side (design 2026-12-08 §8.2, §15): masks
before parsing, refuses empty and over-long notes before any work, answers typed
messages whose spans index the masked notes, never a partial reply. Synthetic notes
only; the names and numbers below belong to no one.
"""

from __future__ import annotations

import asyncio
import time
from typing import Any

import pytest

from intelligence.boundary.operations import Operations
from intelligence.boundary.pb import pipeline_pb2
from intelligence.boundary.services import notes, pipeline
from intelligence.notes import parser

RICH = (
    "34F G3P2 32/40 c/o fever x3/7, HA, RLQ pain, no vomiting. T 38.6 BP 110/70 PR 104 "
    "SpO2 97% wt 60kg. RDT -ve, Hb 9.1. PMH: SCD. On ACT, paracetamol 1g tds. NKDA. "
    "?appendicitis vs ectopic. UPT ? xyzq"
)


def call(text: str) -> pipeline_pb2.ExtractNotesResponse:
    _, out = asyncio.run(
        notes.extract_notes(None, pipeline_pb2.ExtractNotesRequest(notes=text))  # type: ignore[arg-type]
    )
    assert isinstance(out, pipeline_pb2.ExtractNotesResponse)
    return out


def at(out: pipeline_pb2.ExtractNotesResponse, span: Any) -> str:
    return out.masked_notes[span.start : span.end]


def test_the_operation_entry() -> None:
    op = Operations.load().by_name("pipeline.extract_notes")
    assert op is not None
    assert op.kind == "req" and op.any_role == ("clinician",) or list(op.any_role) == ["clinician"]
    assert op.needs_hospital and not op.svc_core and not op.bff_direct and not op.test_only
    assert op.timeout_ms == 5000
    assert op.request_schema == "mhai.intelligence.v1.ExtractNotesRequest"
    assert op.response_schema == "mhai.intelligence.v1.ExtractNotesResponse"
    assert "extract_notes" in pipeline.handlers()


def test_a_full_reply_as_typed_messages() -> None:
    out = call(RICH)
    f = out.fields
    assert out.lexicon_version == parser.lexmod.default().version
    assert (f.age.value, f.age.unit) == (34, "year") and f.sex.value == "female"
    assert f.pregnancy.status == "pregnant" and f.pregnancy.gestation_weeks == 32
    fever = f.complaints[0]
    assert fever.text.startswith("Fever") and fever.duration.value == 3
    assert fever.duration.unit == "day" and fever.duration.text == "x3/7"
    assert f.vitals["temperature_c"].value == pytest.approx(38.6)
    assert (f.vitals["systolic_bp"].value, f.vitals["diastolic_bp"].value) == (110, 70)
    assert {(t.name, t.result) for t in f.tests} >= {("Malaria RDT", "negative")}
    assert any("Vomiting" == n.text for n in f.negatives)
    assert any("appendicitis" in at(out, s) for s in f.question.spans)
    assert [a.text for a in out.unread] == ["xyzq"] and out.unread[0].reason == "unknown"
    assert any(a.text == "HA" and a.meaning == "headache" for a in out.expanded)
    assert out.dropped_unproven == 0
    # every span points into the masked notes at what it claims
    assert at(out, fever.spans[0]).casefold() == "fever"
    assert at(out, f.vitals["temperature_c"].spans[0]).split() == ["T", "38.6"]
    for a in out.expanded:
        assert at(out, a.span) == a.text


def test_nothing_found_is_empty_not_invented() -> None:
    out = call("seen today, review tomorrow")
    f = out.fields
    for name in ("age", "sex", "pregnancy", "question"):
        assert not f.HasField(name)
    assert not f.vitals and not f.complaints and not f.tests
    assert "age" in out.not_found


def test_identifiers_are_masked_before_parsing() -> None:
    out = call(
        "Mrs Ngozi Okafor-Bello, tel 08031234567, MRN 4471-209, seen 03/12/2026. "
        "45F c/o cough x2/52. ?TB"
    )
    dump = str(out)
    for x in ("Ngozi", "Okafor", "08031234567", "4471-209", "03/12/2026"):
        assert x not in dump
    assert out.fields.age.value == 45 and out.fields.complaints


@pytest.mark.parametrize("text", ["", "   \n\t ", "x" * (notes.MAX_NOTES_CHARS + 1)])
def test_refused_before_masking_or_parsing(monkeypatch: pytest.MonkeyPatch, text: str) -> None:
    def never(*_: Any, **__: Any) -> Any:
        raise AssertionError("masked or parsed")

    monkeypatch.setattr("intelligence.security.hipaa.PIIMasker.mask", never)
    monkeypatch.setattr(parser, "extract", never)
    with pytest.raises(notes.NotesRefused):
        call(text)


def test_the_cap_is_inclusive() -> None:
    out = call(("33F c/o cough. " * 400)[: notes.MAX_NOTES_CHARS])
    assert out.fields.age.value == 33


def test_a_masker_failure_is_an_error_not_a_partial_reply(monkeypatch: pytest.MonkeyPatch) -> None:
    def boom(*_: Any, **__: Any) -> Any:
        raise RuntimeError("synthetic")

    monkeypatch.setattr("intelligence.security.hipaa.PIIMasker.mask", boom)
    with pytest.raises(RuntimeError):
        call("33F c/o cough")


def test_not_an_extract_request() -> None:
    with pytest.raises(TypeError):
        asyncio.run(notes.extract_notes(None, pipeline_pb2.HealthRequest()))  # type: ignore[arg-type]


def test_pathological_notes_answer_well_inside_the_deadline() -> None:
    for fill in (" ", "\t", "\n", " \n", "-", " , ", "a ", "1/"):
        text = ("male" + fill * notes.MAX_NOTES_CHARS)[: notes.MAX_NOTES_CHARS]
        t0 = time.perf_counter()
        call(text)
        assert time.perf_counter() - t0 < 2.0, repr(fill)


def test_the_reply_fits_the_reply_limit() -> None:
    out = call(("33F c/o cough x2/52, HA, fever. T 38.1. RDT -ve. xyzq " * 120)[:6000])
    assert out.ByteSize() < 1024 * 1024
