"""pipeline.extract_notes: paste your clinical notes (design
docs/specs/2026-12-08-clinical-notes-input-design.md §5, §8.2).

The worker has verified core's token (signature, subject, body hash, deadline,
replay, role, hospital) before this runs. The handler:

1. refuses notes that are empty or over MAX_NOTES_CHARS (core refuses them first);
2. masks them with a fresh PIIMasker, as every other path that reads clinical text;
3. parses the masked notes with the notes parser (intelligence/notes/parser.py);
4. answers with the parser's reply as typed messages.

Nothing is stored and nothing is logged here (the worker logs a failure's type): never the notes, the
masked notes or any value. No audit fact either: core records notes.extracted with
counts only. Steps 2 and 3 run in a thread, so the event loop keeps answering; the
input cap and the parser's bounded patterns keep a run to milliseconds, which matters
because Python's re can't be interrupted (the 5-second deadline answers the caller, but
can't stop a thread).
"""

from __future__ import annotations

import asyncio
from typing import Any

from google.protobuf.message import Message

from intelligence.boundary.pb import envelope_pb2, pipeline_pb2
from intelligence.boundary.verify import Verified
from intelligence.notes import parser

MAX_NOTES_CHARS = 6_000  # core's POST /notes/extract cap (code points)


class NotesRefused(ValueError):
    """The notes are empty or too long. ``str()`` is a fixed code, never the notes."""


def _spans(pairs: list[list[int]]) -> list[pipeline_pb2.NotesSpan]:
    return [pipeline_pb2.NotesSpan(start=s, end=e) for s, e in pairs]


def _item(d: dict[str, Any]) -> pipeline_pb2.NotesItem:
    out = pipeline_pb2.NotesItem(text=d["text"], spans=_spans(d["spans"]))
    dur = d.get("duration")
    if dur is not None:
        out.duration.unit = dur["unit"] or ""
        out.duration.text = dur["text"]
        if dur["value"] is not None:
            out.duration.value = float(dur["value"])
    return out


def _abbr(d: dict[str, Any]) -> pipeline_pb2.NotesAbbreviation:
    s, e = d["span"]
    return pipeline_pb2.NotesAbbreviation(
        text=d["text"],
        span=pipeline_pb2.NotesSpan(start=s, end=e),
        meaning=d.get("meaning", ""),
        meanings=list(d.get("meanings", [])),
        reason=d.get("reason", ""),
    )


_AGE_UNITS = {"years": "year", "months": "month", "weeks": "week", "days": "day"}


def to_proto(x: dict[str, Any]) -> pipeline_pb2.ExtractNotesResponse:
    """The parser's reply (Extraction.to_dict()) as an ExtractNotesResponse."""
    f = x["fields"]
    fields = pipeline_pb2.NotesFields()
    if f["age"] is not None:
        ((key, n),) = f["age"]["value"].items()
        fields.age.CopyFrom(
            pipeline_pb2.NotesAge(
                value=n,
                unit=_AGE_UNITS[key],
                text=f["age"].get("text", ""),
                spans=_spans(f["age"]["spans"]),
            )
        )
    if f["sex"] is not None:
        fields.sex.CopyFrom(
            pipeline_pb2.NotesSex(value=f["sex"]["value"], spans=_spans(f["sex"]["spans"]))
        )
    if f["pregnancy"] is not None:
        v = f["pregnancy"]["value"]
        fields.pregnancy.status = v["status"]
        if v.get("gestation_weeks") is not None:
            fields.pregnancy.gestation_weeks = v["gestation_weeks"]
        fields.pregnancy.spans.extend(_spans(f["pregnancy"]["spans"]))
    fields.complaints.extend(_item(d) for d in f["complaints"])
    for k, v in f["vitals"].items():
        fields.vitals[k].CopyFrom(
            pipeline_pb2.NotesVital(
                value=float(v["value"]), text=v["text"], raw=v["raw"], spans=_spans(v["spans"])
            )
        )
    fields.tests.extend(
        pipeline_pb2.NotesTest(
            name=t["name"], result=str(t["result"]), text=t["text"], spans=_spans(t["spans"])
        )
        for t in f["tests"]
    )
    fields.findings.extend(_item(d) for d in f["findings"] or [])
    fields.medications.extend(_item(d) for d in f["medications"] or [])
    fields.history.extend(_item(d) for d in f["history"] or [])
    fields.allergies.extend(_item(d) for d in f["allergies"] or [])
    fields.negatives.extend(_item(d) for d in f["negatives"] or [])
    fields.unplaced.extend(_item(d) for d in f["unplaced"] or [])
    if f["question"] is not None:
        fields.question.CopyFrom(_item(f["question"]))
    a = x["abbreviations"]
    return pipeline_pb2.ExtractNotesResponse(
        lexicon_version=x["lexicon_version"],
        masked_notes=x["masked_notes"],
        fields=fields,
        not_found=x["not_found"],
        expanded=[_abbr(d) for d in a["expanded"]],
        unread=[_abbr(d) for d in a["unread"]],
        ambiguous=[_abbr(d) for d in a["ambiguous"]],
        conflicts=x["conflicts"],
        dropped_unproven=x["dropped_unproven"],
    )


def extract(notes: str) -> pipeline_pb2.ExtractNotesResponse:
    """Mask, then parse. Raises NotesRefused for empty or over-long notes, before any
    pattern runs; any masker or parser failure raises too (the caller answers an error,
    never a partial reply)."""
    if not notes.strip():
        raise NotesRefused("notes_empty")
    if len(notes) > MAX_NOTES_CHARS:
        raise NotesRefused("notes_too_long")
    from intelligence.security.hipaa import PIIMasker

    masked, _ = PIIMasker().mask(notes)  # a fresh masker: its detections stay in this call
    return to_proto(parser.extract(masked).to_dict())


async def extract_notes(
    verified: Verified, request: Message
) -> tuple[envelope_pb2.ResponseMeta, Message]:
    if not isinstance(request, pipeline_pb2.ExtractNotesRequest):
        raise TypeError("not an ExtractNotesRequest")
    # A refusal or failure raises: the worker logs its type only and answers "internal",
    # which core turns into 503 without the worker's words.
    out = await asyncio.to_thread(extract, request.notes)
    return envelope_pb2.ResponseMeta(), out
