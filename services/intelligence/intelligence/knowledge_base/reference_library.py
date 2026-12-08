"""A reference library: a licence-clean shared corpus, built once per pinned
version and loaded into kb_chunks (migration 00040).

Several libraries can be active at once, one version of each name
(:data:`LIBRARIES`): ``medref`` (below), ``local-formulary`` (the pilot
site's local brand names, :mod:`intelligence.knowledge_base.local_formulary`)
and the guideline documents, one library per document or several documents
sharing a licence in one library
(:mod:`intelligence.knowledge_base.guideline_pdf`). Each name has its own
block of chunk ids (``KB#<block>nnnnnn``), so the libraries never collide in
kb_chunks, and its own approved kinds and sources, checked row by row at
load.

Library v1, ``medref``, is two sources only (the licence review):

- openFDA drug labels (``drug_label``; CC0): the safety-critical sections
  (boxed warning, contraindications, warnings, interactions, specific
  populations, adverse reactions) first, then dosage and indications.
- MedlinePlus health topics (``health_topic``; public domain), English only,
  labelled patient-facing.

Everything else in a source bundle is refused: every synthetic patient type,
question-answer references, abstracts, phenotype profiles, ontology terms,
trials and the placeholder guidelines. A patient row is refused by name
(:data:`PATIENT_TYPES`, or a reference row whose source fields are not its
source's name), and so is anything carrying the demo's source name
(:data:`DEMO_SOURCE`): at convert (:func:`classify`) and again, row by row,
at load (:func:`row_refusal`), so an artefact can never put either on the
live site (docs/models/reference-library.md, "The live site").

Three steps, each its own command:

``convert`` (scripts/reflib_convert.py, an operator on a build machine)
    Streams a bundle's ``chunks.jsonl.gz`` line by line, keeps the approved
    rows (:func:`select`), orders them (safety-critical first) and numbers
    them ``KB#1000001`` up (00040's reference namespace), embeds them with
    OUR pinned embedder (``models/answer-gate-models.lock``, role dense) and
    writes the artefact.
``verify``
    The artefact's SHA-256 against ``models/reference-library.lock``.
``load`` (scripts/reflib_load.py: database access stays out of this
package, tests/boundary/test_no_direct_db.py)
    One transaction with the migration DSN: the library row, the rows (COPY),
    the previous version of the same name retired and its rows deleted, the
    new one active. Loading the active version again changes nothing; a
    version already loaded with other bytes is refused.

The artefact is one gzip file (mtime 0, so the same input gives the same
bytes): a header line (:data:`SCHEMA`, name, version, licence, attribution,
embedder, dimension, count, the input's SHA-256, the retrieval date), then
one line per row: ``chunk_id``, ``content`` and ``metadata`` (kind, source,
title, url, licence, set_id or topic_id, the retrieval date, the
attribution) and ``embedding``. Rows carry no patient and no source fields:
00002's kb_shared_has_no_patient holds.

Nothing here logs row text.
"""

from __future__ import annotations

import argparse
import gzip
import hashlib
import io
import json
import math
import os
import re
import stat
import sys
import unicodedata
import zipfile
from collections import Counter
from collections.abc import Callable, Iterable, Iterator, Mapping, Sequence
from dataclasses import dataclass, field
from pathlib import Path
from typing import IO, Any

import numpy as np

SCHEMA = "mhai.reflib/1"
LOCK_SCHEMA = "mhai.reflib.lock/1"
NAME = "medref"
REPO = Path(__file__).resolve().parents[4]
LOCK_PATH = REPO / "models" / "reference-library.lock"
BUNDLE_MEMBER = "bundle/kb/chunks.jsonl.gz"

FIRST_ID = 1_000_001  # medref's first id; first_id(name) for any library
LAST_ID = 1_999_999
BLOCK_SIZE = 1_000_000
MAX_ROWS = BLOCK_SIZE - 1
# Blocks 1-9 are whole blocks of a million ids (KB#<block>nnnnnn). Blocks
# 10-99 are sub-blocks of 100,000 ids (KB#<block>nnnnn), so a small library
# (a guideline document of a few hundred rows) does not use up one of the
# nine whole blocks: KB#60nnnnn is sub-block 60, inside whole block 6, which
# no library may then use as a whole block.
SUB_BLOCK_SIZE = 100_000
CHUNK_ID = re.compile(r"KB#[1-9][0-9]{6}")
CHUNK_TYPE = "guideline"  # chunk_visible_to shows a shared guideline to everyone
MAX_LINE_BYTES = 1 << 20
MAX_CONTENT_CHARS = 4000
MAX_TITLE_CHARS = 300
MAX_DIM = 4096

FDA_NOTICE = "Data provided by the U.S. Food and Drug Administration (open.fda.gov)."
NLM_NOTICE = "Source: MedlinePlus, National Library of Medicine."
NO_WARRANTY = (
    "Provided as is, without warranty of any kind. FDA and NLM do not endorse MHAI. "
    "Not a substitute for the full prescribing information or clinical judgement."
)
ATTRIBUTION = f"{NLM_NOTICE} {FDA_NOTICE} {NO_WARRANTY}"
LICENCE = (
    "openFDA drug labels: CC0-1.0; MedlinePlus health topics: public domain (U.S. government work)"
)

# Drug label sections, safety-critical first: the order ids are given in.
SECTIONS: tuple[tuple[str, str, bool], ...] = (
    ("boxed_warning", "Boxed warning", True),
    ("contraindications", "Contraindications", True),
    ("warnings_and_cautions", "Warnings and precautions", True),
    ("warnings", "Warnings", True),
    ("drug_interactions", "Drug interactions", True),
    ("use_in_specific_populations", "Use in specific populations", True),
    ("adverse_reactions", "Adverse reactions", True),
    ("dosage_and_administration", "Dosage and administration", False),
    ("indications_and_usage", "Indications and usage", False),
)
_SECTION = {s: (i, label, safety) for i, (s, label, safety) in enumerate(SECTIONS)}

_SET_ID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}")
_DAILYMED = "https://dailymed.nlm.nih.gov/dailymed/lookup.cfm?setid="
_MEDLINEPLUS = re.compile(r"https://medlineplus\.gov/([a-z0-9][a-z0-9_-]{0,120})\.html")
_TOPIC_ID = re.compile(r"[0-9]{1,9}")
_VERSION = re.compile(r"(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})")
_NAME = re.compile(r"[a-z0-9][a-z0-9-]{1,62}")
_SHA = re.compile(r"[0-9a-f]{64}")
# Marks of Spanish text, for a page that isn't under /spanish/ but is.
_SPANISH = ("¿", "¡")


# The synthetic patient record types of a source bundle (Synthea). Refused
# by name, whatever else a row carries.
PATIENT_TYPES = frozenset(
    {
        "demographics",
        "encounter",
        "diagnosis",
        "lab",
        "medication",
        "plan",
        "procedure",
        "condition",
        "observation",
        "immunization",
        "allergy",
        "patient",
    }
)
# The public demo's six synthetic guidelines carry this source name (core's
# demo seed). They must never reach the live site: refused at convert and
# at load, in any case.
DEMO_SOURCE = "Sample reference (synthetic demo)"
_DEMO_MARKS = (DEMO_SOURCE.lower(), "(synthetic demo)", "synthetic demo data")

# The approved kinds, their source names in the artefact, and the metadata
# keys an artefact row may carry (a closed set: nothing patient-shaped).
APPROVED_SOURCES = {"drug_label": "openFDA", "health_topic": "MedlinePlus"}

# The publishers whose guideline documents may be converted
# (models/guideline-documents.lock names each document and its publisher).
WHO = "World Health Organization"
FMOH_NG = "Federal Ministry of Health, Nigeria"
# Other Nigerian federal issuers of national guidelines: the national public
# health institute (outbreak case management) and the board that issues the
# National Standing Orders for community health practitioners, with NPHCDA.
NCDC_NG = "Nigeria Centre for Disease Control"
CHPRBN_NG = "Community Health Practitioners Registration Board of Nigeria"
# U.S. federal government publishers (works in the public domain,
# 17 U.S.C. 105): their documents share one library.
CDC = "Centers for Disease Control and Prevention"
NHLBI = "National Heart, Lung, and Blood Institute"
# The local formulary is our own curation (licence: CC0-1.0).
OWN_SOURCE = "Measured Health"


@dataclass(frozen=True)
class LibrarySpec:
    """A library name's block of chunk ids (``KB#<block>nnnnnn``) and the
    kinds its rows may have, each with its approved source names."""

    block: int
    sources: Mapping[str, frozenset[str]]


# The libraries that may be built and loaded. Mirrored in core
# (services/core/cmd/core/reflib.go, reflibLibraries); a new library is
# added to both by one pull request.
LIBRARIES: Mapping[str, LibrarySpec] = {
    "medref": LibrarySpec(
        1,
        {"drug_label": frozenset({"openFDA"}), "health_topic": frozenset({"MedlinePlus"})},
    ),
    "local-formulary": LibrarySpec(2, {"local_formulary": frozenset({OWN_SOURCE})}),
    "who-malaria": LibrarySpec(3, {"guideline": frozenset({WHO})}),
    "ng-malaria": LibrarySpec(4, {"guideline": frozenset({FMOH_NG})}),
    "ng-stg": LibrarySpec(5, {"guideline": frozenset({FMOH_NG})}),
    # Several documents, one licence (models/guideline-documents.lock,
    # "library"): CDC MMWR guidelines and NHLBI expert panel reports.
    "us-federal-guidelines": LibrarySpec(9, {"guideline": frozenset({CDC, NHLBI})}),
    # WHO guideline documents beyond malaria, in sub-blocks of block 6
    # (docs/models/reference-library.md, "Guideline documents").
    "who-pen": LibrarySpec(60, {"guideline": frozenset({WHO})}),
    "who-hearts": LibrarySpec(65, {"guideline": frozenset({WHO})}),
    "who-imci": LibrarySpec(61, {"guideline": frozenset({WHO})}),
    "who-pocket-book-children": LibrarySpec(62, {"guideline": frozenset({WHO})}),
    "who-anc": LibrarySpec(63, {"guideline": frozenset({WHO})}),
    "who-pnc": LibrarySpec(64, {"guideline": frozenset({WHO})}),
    # Nigerian national guidelines beyond malaria (owner decision, 2 Dec
    # 2026), in sub-blocks of block 7 (docs/models/reference-library.md,
    # "Nigerian national guidelines").
    # Two TB documents of the national programme (NTBLCP), one licence.
    "ng-tb": LibrarySpec(70, {"guideline": frozenset({FMOH_NG})}),
    "ng-drtb": LibrarySpec(71, {"guideline": frozenset({FMOH_NG})}),
    "ng-diabetes": LibrarySpec(72, {"guideline": frozenset({FMOH_NG})}),
    "ng-scd": LibrarySpec(73, {"guideline": frozenset({FMOH_NG})}),
    "ng-pph": LibrarySpec(74, {"guideline": frozenset({FMOH_NG})}),
    "ng-newborn-care": LibrarySpec(75, {"guideline": frozenset({FMOH_NG})}),
    "ng-cholera": LibrarySpec(76, {"guideline": frozenset({NCDC_NG})}),
    "ng-standing-orders": LibrarySpec(77, {"guideline": frozenset({CHPRBN_NG})}),
    "ng-eml": LibrarySpec(78, {"guideline": frozenset({FMOH_NG})}),
}


def span(block: int) -> int:
    """The number of ids in a block: a whole block (1-9) or a sub-block (10-99)."""
    return BLOCK_SIZE if block < 10 else SUB_BLOCK_SIZE


def max_rows(name: str) -> int:
    """The most rows a library's block can number."""
    spec = LIBRARIES.get(name)
    return MAX_ROWS if spec is None else span(spec.block) - 1


def first_id(name: str) -> int:
    """The first chunk id number of a library's block."""
    spec = LIBRARIES.get(name)
    if spec is None:
        raise LibraryError("unknown_library")
    return spec.block * span(spec.block) + 1


def in_block(chunk_id: str, name: str) -> bool:
    """Whether a chunk id is in the library's own block."""
    spec = LIBRARIES.get(name)
    return (
        spec is not None
        and CHUNK_ID.fullmatch(chunk_id) is not None
        and int(chunk_id[3:]) // span(spec.block) == spec.block
        and int(chunk_id[3:]) % span(spec.block) != 0
    )


ROW_KEYS = frozenset(
    {
        "kind",
        "source",
        "title",
        "url",
        "licence",
        "set_id",
        "topic_id",
        "section",
        "safety_critical",
        "part",
        "audience",
        "retrieved",
        "attribution",
        # local_formulary rows
        "brand",
        "generic",
        "drug_class",
        "confidence",
        # guideline rows
        "document",
        "publisher",
        "edition",
        "page_start",
        "page_end",
    }
)


def demo_marked(text: Any) -> bool:
    """Whether text names the demo's synthetic source (any case or spacing)."""
    if not isinstance(text, str):
        return False
    folded = " ".join(unicodedata.normalize("NFKC", text).lower().split())
    return any(m in folded for m in _DEMO_MARKS)


# Sequences a row may never hold (security review): a prompt's block
# delimiters and a citation. Checked on the NFKC-folded, upper-cased text,
# with spaces removed, at convert and again at load.
FORGERY_MARKS = ("<<", ">>", "KB#")


def forged(text: Any) -> bool:
    """Whether text holds a delimiter or citation sequence (any case,
    spacing or full-width form)."""
    if not isinstance(text, str):
        return False
    folded = "".join(unicodedata.normalize("NFKC", text).upper().split())
    return any(m in folded for m in FORGERY_MARKS)


class LibraryError(Exception):
    """A bundle, artefact, lock or load the library refuses. The text is a
    reason code, never row content."""


@dataclass(frozen=True)
class Entry:
    """One approved row, before it has an id."""

    kind: str
    content: str = field(repr=False)
    metadata: Mapping[str, Any]
    order: tuple[Any, ...]


@dataclass(frozen=True)
class Header:
    name: str
    version: str
    licence: str
    attribution: str
    embedder: str
    dim: int
    count: int
    built_from: str
    retrieved: str

    def as_json(self) -> dict[str, Any]:
        return {"schema": SCHEMA, **self.__dict__}


@dataclass(frozen=True)
class Row:
    chunk_id: str
    content: str = field(repr=False)
    metadata: Mapping[str, Any]
    embedding: tuple[float, ...] = field(repr=False)


# --- convert ------------------------------------------------------------------------------


def _clean(text: Any, limit: int) -> str:
    """Text without control or format characters, whitespace collapsed; ""
    if not a string or too long."""
    if not isinstance(text, str):
        return ""
    out = "".join(" " if unicodedata.category(c) in ("Cc", "Cf", "Zl", "Zp") else c for c in text)
    out = " ".join(out.split())
    return out if len(out) <= limit else ""


def _drug_label(record: Mapping[str, Any], meta: Mapping[str, Any], retrieved: str) -> Entry | None:
    section = meta.get("section")
    set_id = meta.get("set_id")
    if section not in _SECTION or not isinstance(set_id, str) or not _SET_ID.fullmatch(set_id):
        return None
    if meta.get("url") != _DAILYMED + set_id or meta.get("source") != "openfda":
        return None
    drug = _clean(meta.get("drug"), MAX_TITLE_CHARS)
    content = _clean(record.get("content"), MAX_CONTENT_CHARS)
    if not drug or not content or forged(drug) or forged(content):
        return None
    rank, label, safety = _SECTION[section]
    return Entry(
        kind="drug_label",
        content=content,
        metadata={
            "kind": "drug_label",
            "source": "openFDA",
            "title": f"{drug} ({label})",
            "url": _DAILYMED + set_id,
            "licence": "CC0-1.0",
            "set_id": set_id,
            "section": section,
            "safety_critical": safety,
            "audience": "clinician",
            "retrieved": retrieved,
            "attribution": f"{FDA_NOTICE} {NO_WARRANTY}",
        },
        order=(0, rank, drug.lower(), set_id),
    )


def _health_topic(
    record: Mapping[str, Any], meta: Mapping[str, Any], retrieved: str
) -> Entry | None:
    url = meta.get("url")
    topic_id = record.get("source_subject_id")
    if not isinstance(url, str) or not _MEDLINEPLUS.fullmatch(url) or "/spanish/" in url:
        return None  # English only: Spanish pages live under /spanish/
    if meta.get("source") != "medlineplus":
        return None
    if not isinstance(topic_id, str) or not _TOPIC_ID.fullmatch(topic_id):
        return None
    title = _clean(meta.get("title"), MAX_TITLE_CHARS)
    text = _clean(record.get("content"), MAX_CONTENT_CHARS)
    part = meta.get("part")
    if not title or not text or any(m in text for m in _SPANISH):
        return None
    if forged(title) or forged(text):
        return None
    if type(part) is not int or not 0 <= part < 1000:
        return None
    return Entry(
        kind="health_topic",
        content=f"Patient-facing information (MedlinePlus): {text}",
        metadata={
            "kind": "health_topic",
            "source": "MedlinePlus",
            "title": title,
            "url": url,
            "licence": "public domain (U.S. government work)",
            "topic_id": topic_id,
            "part": part,
            "audience": "patient",
            "retrieved": retrieved,
            "attribution": f"{NLM_NOTICE} {NO_WARRANTY}",
        },
        order=(1, title.lower(), part, topic_id),
    )


# Why a bundle record was refused (classify's reason codes).
APPROVED = "approved"
REFUSED_PATIENT = "patient"
REFUSED_DEMO = "demo"
REFUSED_TYPE = "type_not_approved"
REFUSED_ROW = "row_not_approved"
REFUSED_SHAPE = "not_a_record"

# A bundle's reference rows carry their source's name in source_patient_id
# (e.g. "openfda"); a patient row carries a patient id there.
_BUNDLE_SOURCE = {"drug_label": "openfda", "health_topic": "medlineplus"}


def _strings(obj: Any) -> Iterator[str]:
    if isinstance(obj, str):
        yield obj
    elif isinstance(obj, dict):
        for k, v in obj.items():
            yield from _strings(k)
            yield from _strings(v)
    elif isinstance(obj, list):
        for v in obj:
            yield from _strings(v)


def classify(record: Any, retrieved: str) -> tuple[Entry | None, str]:
    """The approved row a bundle record maps to and :data:`APPROVED`, or
    None and the reason it was refused. Patient rows are refused first, by
    type or by their source fields; then anything naming the demo's
    source; then every type but drug_label and English health_topic."""
    if not isinstance(record, dict):
        return None, REFUSED_SHAPE
    kind = record.get("chunk_type")
    if kind in PATIENT_TYPES:
        return None, REFUSED_PATIENT
    meta = record.get("metadata")
    if not isinstance(meta, dict):
        return None, REFUSED_SHAPE
    if any(demo_marked(t) for t in _strings(record)):
        return None, REFUSED_DEMO
    if kind not in _BUNDLE_SOURCE:
        return None, REFUSED_TYPE
    if record.get("source_patient_id") != _BUNDLE_SOURCE[kind]:
        return None, REFUSED_PATIENT
    if kind == "drug_label":
        entry = _drug_label(record, meta, retrieved)
    else:
        entry = _health_topic(record, meta, retrieved)
    return (entry, APPROVED) if entry is not None else (None, REFUSED_ROW)


def select(record: Any, retrieved: str) -> Entry | None:
    """The approved row a bundle record maps to, or None (refused). Only
    drug_label and English health_topic pass (:func:`classify`)."""
    return classify(record, retrieved)[0]


def read_bundle_lines(stream: IO[bytes]) -> Iterator[Any]:
    """JSON records from a gzip'd JSON Lines stream, one at a time. A line
    that is too long or not JSON is skipped (it can't be approved)."""
    with gzip.open(stream, "rb") as g:
        while True:
            line = g.readline(MAX_LINE_BYTES + 1)
            if not line:
                return
            if len(line) > MAX_LINE_BYTES:
                # Skip the rest of an over-long line.
                while line and not line.endswith(b"\n"):
                    line = g.readline(MAX_LINE_BYTES)
                continue
            try:
                yield json.loads(line)
            except ValueError:
                continue


def open_chunks(path: Path) -> IO[bytes]:
    """The chunks stream: the one member ``bundle/kb/chunks.jsonl.gz`` of a
    bundle zip (nothing else in it is opened), or a .jsonl.gz file."""
    if zipfile.is_zipfile(path):
        z = zipfile.ZipFile(path)
        try:
            return z.open(BUNDLE_MEMBER)
        except KeyError:
            raise LibraryError("no_chunks_member") from None
    return open(path, "rb")


def collect(
    records: Iterable[Any], retrieved: str, refused: Counter[tuple[str, str, str]] | None = None
) -> list[Entry]:
    """The approved entries, exact duplicates (same kind and text) once, in
    library order: drug labels by section (safety-critical first), then
    health topics. ``refused``, if given, counts every record left out by
    (chunk type, bundle source, reason); a duplicate's reason is
    ``duplicate``."""
    seen: set[tuple[str, str]] = set()
    out: list[Entry] = []
    for record in records:
        e, why = classify(record, retrieved)
        if e is not None and (e.kind, e.content) in seen:
            why = "duplicate"
        if e is None or why == "duplicate":
            if refused is not None:
                refused[_where(record) + (why,)] += 1
            continue
        seen.add((e.kind, e.content))
        out.append(e)
    out.sort(key=lambda e: e.order)
    if len(out) > MAX_ROWS:
        raise LibraryError("too_many_rows")
    return out


def _where(record: Any) -> tuple[str, str]:
    """A record's chunk type and bundle source, for counts only (bounded
    labels, never row text)."""
    if not isinstance(record, dict):
        return ("?", "?")
    meta = record.get("metadata")
    src = meta.get("source") if isinstance(meta, dict) else None
    kind = record.get("chunk_type")

    def label(v: Any) -> str:
        return v if isinstance(v, str) and _LABEL.fullmatch(v) else "?"

    return (label(kind), label(src) if src is not None else "none")


_LABEL = re.compile(r"[a-z][a-z0-9_]{0,31}")

Embedder = Callable[[Sequence[str]], np.ndarray]


def build(
    entries: Sequence[Entry],
    embed: Embedder,
    *,
    version: str,
    embedder: str,
    built_from: str,
    retrieved: str,
    batch: int = 256,
    name: str = NAME,
    licence: str = LICENCE,
    attribution: str = ATTRIBUTION,
) -> tuple[Header, list[Row]]:
    """Number the entries from the library's own block and embed them: the
    artefact's header and rows. Every entry must be a row the library may
    hold (:func:`row_refusal`)."""
    if not _VERSION.fullmatch(version):
        raise LibraryError("bad_version")
    base = first_id(name)
    if len(entries) > max_rows(name):
        raise LibraryError("too_many_rows")
    for e in entries:
        why = row_refusal(e.content, e.metadata, name)
        if why:
            raise LibraryError(why)
    rows: list[Row] = []
    dim = 0
    for start in range(0, len(entries), batch):
        part = entries[start : start + batch]
        vectors = np.asarray(embed([e.content for e in part]), dtype=np.float32)
        if vectors.ndim != 2 or vectors.shape[0] != len(part) or not np.all(np.isfinite(vectors)):
            raise LibraryError("bad_embedding")
        if dim and vectors.shape[1] != dim:
            raise LibraryError("bad_embedding")
        dim = int(vectors.shape[1])
        for i, (e, v) in enumerate(zip(part, vectors, strict=True)):
            rows.append(
                Row(
                    chunk_id=f"KB#{base + start + i}",
                    content=e.content,
                    metadata=dict(e.metadata),
                    embedding=tuple(round(float(x), 6) for x in v),
                )
            )
    header = Header(
        name=name,
        version=version,
        licence=licence,
        attribution=attribution,
        embedder=embedder,
        dim=dim,
        count=len(rows),
        built_from=built_from,
        retrieved=retrieved,
    )
    return header, rows


def _dumps(obj: Any) -> bytes:
    return json.dumps(obj, sort_keys=True, ensure_ascii=False, separators=(",", ":")).encode()


def write_artefact(header: Header, rows: Sequence[Row], out_dir: Path) -> tuple[Path, str]:
    """Write ``<name>-<version>.jsonl.gz`` (deterministic bytes); returns the
    path and its SHA-256."""
    path = Path(out_dir) / f"{header.name}-{header.version}.jsonl.gz"
    buf = io.BytesIO()
    with gzip.GzipFile(filename="", mode="wb", fileobj=buf, mtime=0) as g:
        g.write(_dumps(header.as_json()) + b"\n")
        for r in rows:
            line = {
                "chunk_id": r.chunk_id,
                "content": r.content,
                "metadata": dict(r.metadata),
                "embedding": list(r.embedding),
            }
            g.write(_dumps(line) + b"\n")
    data = buf.getvalue()
    path.write_bytes(data)
    return path, hashlib.sha256(data).hexdigest()


# --- verify and read ----------------------------------------------------------------------


def sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with open(path, "rb") as f:
        while block := f.read(1 << 20):
            digest.update(block)
    return digest.hexdigest()


@dataclass(frozen=True)
class Pin:
    version: str
    sha256: str
    count: int


def load_lock(path: Path | None = None) -> dict[str, Pin]:
    """models/reference-library.lock: each library's pinned version."""
    try:
        obj = json.loads(Path(path or LOCK_PATH).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        raise LibraryError("lock_invalid") from None
    libs = obj.get("libraries") if isinstance(obj, dict) else None
    if not isinstance(obj, dict) or obj.get("schema") != LOCK_SCHEMA or not isinstance(libs, dict):
        raise LibraryError("lock_invalid")
    out: dict[str, Pin] = {}
    for name, p in libs.items():
        ok = (
            isinstance(name, str)
            and _NAME.fullmatch(name)
            and isinstance(p, dict)
            and set(p) == {"version", "sha256", "count"}
            and isinstance(p["version"], str)
            and _VERSION.fullmatch(p["version"])
            and isinstance(p["sha256"], str)
            and _SHA.fullmatch(p["sha256"])
            and type(p["count"]) is int
            and p["count"] >= 0
        )
        if not ok:
            raise LibraryError("lock_invalid")
        out[name] = Pin(p["version"], p["sha256"], p["count"])
    return out


MAX_ARTEFACT_BYTES = 1 << 30


def _read_once(path: Path) -> bytes:
    """The file's bytes, read once from one descriptor opened without
    following a link (security review: no check-then-reopen)."""
    flags = os.O_RDONLY | getattr(os, "O_NOFOLLOW", 0) | getattr(os, "O_CLOEXEC", 0)
    try:
        fd = os.open(path, flags)
    except OSError:
        raise LibraryError("unreadable") from None
    try:
        if not stat.S_ISREG(os.fstat(fd).st_mode):
            raise LibraryError("not_a_file")
        parts: list[bytes] = []
        total = 0
        while block := os.read(fd, 1 << 20):
            total += len(block)
            if total > MAX_ARTEFACT_BYTES:
                raise LibraryError("too_large")
            parts.append(block)
    except OSError:
        raise LibraryError("unreadable") from None
    finally:
        os.close(fd)
    return b"".join(parts)


def check_pin(header: Header, sha: str, pins: Mapping[str, Pin]) -> None:
    """The header and digest are the ones a lock pins, or LibraryError."""
    pin = pins.get(header.name)
    if pin is None or pin.version != header.version:
        raise LibraryError("not_pinned")
    if sha != pin.sha256:
        raise LibraryError("hash_mismatch")
    if pin.count != header.count:
        raise LibraryError("count_mismatch")


def read_pinned(path: Path, pins: Mapping[str, Pin]) -> tuple[Header, str, bytes]:
    """The artefact's header, digest and bytes, once those bytes are the ones
    a lock pins. Parse these bytes (read_rows(data, header)), never the file
    again: it may have changed since."""
    data = _read_once(path)
    sha = hashlib.sha256(data).hexdigest()
    header = read_header(data)
    check_pin(header, sha, pins)
    return header, sha, data


def verify(path: Path, pins: Mapping[str, Pin]) -> tuple[Header, str]:
    """The artefact's header and digest, once its bytes are the ones a lock pins."""
    header, sha, _ = read_pinned(path, pins)
    return header, sha


def _header(obj: Any) -> Header:
    keys = {"schema", *Header.__dataclass_fields__}
    if not isinstance(obj, dict) or set(obj) != keys or obj["schema"] != SCHEMA:
        raise LibraryError("bad_header")
    ok = (
        isinstance(obj["name"], str)
        and _NAME.fullmatch(obj["name"])
        and obj["name"] in LIBRARIES
        and isinstance(obj["version"], str)
        and _VERSION.fullmatch(obj["version"])
        and all(isinstance(obj[k], str) and obj[k] for k in ("licence", "attribution", "embedder"))
        and len(obj["licence"]) <= 512
        and len(obj["attribution"]) <= 2048
        and len(obj["embedder"]) <= 200
        and type(obj["dim"]) is int
        and 1 <= obj["dim"] <= MAX_DIM
        and type(obj["count"]) is int
        and 0 <= obj["count"] <= max_rows(obj["name"])
        and isinstance(obj["built_from"], str)
        and isinstance(obj["retrieved"], str)
    )
    if not ok:
        raise LibraryError("bad_header")
    return Header(**{k: obj[k] for k in Header.__dataclass_fields__})


def _gunzip(source: Path | bytes) -> Any:
    return gzip.open(io.BytesIO(source) if isinstance(source, bytes) else source, "rb")


def read_header(source: Path | bytes) -> Header:
    with _gunzip(source) as g:
        line = g.readline(MAX_LINE_BYTES + 1)
    try:
        return _header(json.loads(line))
    except ValueError:
        raise LibraryError("bad_header") from None


def _row(obj: Any, dim: int, library: str | None = None) -> Row:
    if not isinstance(obj, dict) or set(obj) != {"chunk_id", "content", "metadata", "embedding"}:
        raise LibraryError("bad_row")
    cid, content, meta, emb = obj["chunk_id"], obj["content"], obj["metadata"], obj["embedding"]
    ok = (
        isinstance(cid, str)
        and CHUNK_ID.fullmatch(cid)
        and isinstance(content, str)
        and 0 < len(content) <= MAX_CONTENT_CHARS + 100
        and isinstance(meta, dict)
        and not forged(content)
        and not forged(meta.get("title"))
        and isinstance(emb, list)
        and len(emb) == dim
        and all(type(x) in (int, float) and math.isfinite(x) for x in emb)
    )
    if not ok:
        raise LibraryError("bad_row")
    if library is not None and not in_block(cid, library):
        raise LibraryError("id_outside_block")
    why = row_refusal(content, meta, library)
    if why:
        raise LibraryError(why)
    return Row(cid, content, meta, tuple(float(x) for x in emb))


def _approved(kind: Any, source: Any, library: str | None) -> bool:
    if library is None:
        specs = list(LIBRARIES.values())
    else:
        spec = LIBRARIES.get(library)
        specs = [spec] if spec is not None else []
    return any(
        isinstance(kind, str) and kind in s.sources and source in s.sources[kind] for s in specs
    )


def row_refusal(content: str, meta: Mapping[str, Any], library: str | None = None) -> str:
    """Why an artefact row may not be loaded, or "": its metadata keys are
    a closed set (nothing patient-shaped), its kind and source are ones the
    library (any library when None) approves, and nothing in it names the
    demo's source."""
    if not set(meta) <= ROW_KEYS:
        return "row_patient_or_unknown_field"
    if not _approved(meta.get("kind"), meta.get("source"), library):
        return "row_kind_not_approved"
    if not isinstance(meta.get("title"), str) or not isinstance(meta.get("licence"), str):
        return "bad_row"
    if demo_marked(content) or any(demo_marked(t) for t in _strings(dict(meta))):
        return "row_demo_source"
    return ""


def read_rows(source: Path | bytes, header: Header) -> Iterator[Row]:
    """The artefact's rows (from read_pinned's bytes when loading), each
    checked; the count must be the header's."""
    seen: set[str] = set()
    with _gunzip(source) as g:
        g.readline(MAX_LINE_BYTES + 1)
        n = 0
        for line in g:
            if len(line) > MAX_LINE_BYTES:
                raise LibraryError("bad_row")
            try:
                row = _row(json.loads(line), header.dim, header.name)
            except ValueError:
                raise LibraryError("bad_row") from None
            if row.chunk_id in seen:
                raise LibraryError("duplicate_id")
            seen.add(row.chunk_id)
            n += 1
            yield row
    if n != header.count:
        raise LibraryError("count_mismatch")


# --- the pinned embedder (build machine only) ---------------------------------------------


def pinned_embedder(models: Path, fetch: bool) -> tuple[Embedder, str]:  # pragma: no cover
    """OUR pinned dense embedder (role dense of models/answer-gate-models.lock),
    verified file by file and loaded offline, and its ``repo@revision``.
    Heavy: a build machine only, never a worker or a laptop."""
    from intelligence.doceval.answers import gate_models

    lock = gate_models.load_lock()
    gate_models.check_config(lock)
    if fetch:
        gate_models.fetch_role(lock, models, "dense")
    dense = gate_models.verify_role(lock, models, "dense")
    pin = lock["dense"]

    from intelligence.boundary.models import set_hub_offline

    set_hub_offline()
    from sentence_transformers import SentenceTransformer

    model = SentenceTransformer(str(dense), device="cpu", local_files_only=True)

    def embed(texts: Sequence[str]) -> Any:
        return model.encode(
            list(texts), batch_size=64, normalize_embeddings=True, show_progress_bar=False
        )

    return embed, f"{pin.repo}@{pin.revision}"


# --- the operator's commands -------------------------------------------------------------


def main(argv: Sequence[str] | None = None) -> int:  # pragma: no cover - thin CLI
    p = argparse.ArgumentParser(prog="python -m intelligence.knowledge_base.reference_library")
    sub = p.add_subparsers(dest="cmd", required=True)
    v = sub.add_parser("verify", help="check an artefact against the lock")
    v.add_argument("artefact", type=Path)
    args = p.parse_args(argv)
    try:
        header, sha = verify(args.artefact, load_lock())
    except LibraryError as e:
        print(f"refused: {e}", file=sys.stderr)
        return 1
    print(f"ok {header.name} {header.version} rows={header.count} sha256={sha}")
    return 0


if __name__ == "__main__":  # pragma: no cover
    raise SystemExit(main())
