"""The clinical-notes lexicon: reviewed clinical content, pinned by SHA-256.

Design: docs/specs/2026-12-08-clinical-notes-input-design.md §5.4. The file is
``lexicon.yaml`` beside this module. A file that is missing, malformed or not the pinned
one raises :class:`LexiconError` (whose ``str()`` is a fixed code, never file content):
the worker refuses to start, as with the escalation guard's rules.
"""

from __future__ import annotations

import functools
import hashlib
import re
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import yaml

SCHEMA = "mhai.notes_lexicon/1"
LEXICON_PATH = Path(__file__).resolve().parent / "lexicon.yaml"
# The reviewed file's SHA-256. An edit to the YAML must change this too (and the version).
LEXICON_SHA256 = "366c0ef4f27bf424e0d993823199035fb7c1ea113ffa6061a6a10536bee48d46"
MAX_LEXICON_BYTES = 256 * 1024

SECTIONS = frozenset(
    {"complaint", "history", "finding", "test", "medication", "frequency", "allergy", "question"}
)
ENTRY_SECTIONS = frozenset(
    {"complaint", "history", "finding", "test", "medication", "frequency", "any"}
)
_TOKEN = re.compile(r"[a-z0-9&/\-]+")


class LexiconError(Exception):
    """The lexicon can't be used. ``str()`` is a fixed code, never file content."""


@dataclass(frozen=True)
class Phrase:
    pattern: re.Pattern[str]
    meanings: tuple[str, ...]  # more than one: ambiguous, never resolved
    kind: str  # complaint | negative


@dataclass(frozen=True)
class Test:
    pattern: re.Pattern[str]
    name: str


@dataclass(frozen=True)
class Lookup:
    """A token's reading in a section: one meaning, or several (ambiguous)."""

    meanings: tuple[str, ...]

    @property
    def ambiguous(self) -> bool:
        return len(self.meanings) > 1


@dataclass(frozen=True)
class Lexicon:
    version: str
    sha256: str
    abbreviations: dict[str, dict[str, tuple[str, ...]]]
    phrases: tuple[Phrase, ...]
    complaints: frozenset[str]
    findings: frozenset[str]
    history_words: frozenset[str]
    tests: tuple[Test, ...]
    headings: dict[str, str]
    cues: dict[str, str]
    negation: tuple[str, ...]
    question: tuple[str, ...]
    known: frozenset[str]

    def lookup(self, token: str, section: str | None) -> Lookup | None:
        """The meaning of ``token`` (lower case) in ``section``; None when the lexicon has no
        entry, or the token is a known plain word outside the sections its entry names."""
        entry = self.abbreviations.get(token)
        if entry is None:
            return None
        if section is not None and section in entry:
            return Lookup(entry[section])
        if "any" in entry:
            return Lookup(entry["any"])
        if token in self.known:
            return None
        every = tuple(dict.fromkeys(m for ms in entry.values() for m in ms))
        return Lookup(every)

    def meaning_words(self) -> frozenset[str]:
        """Every word any meaning, test name or phrase meaning uses (the provenance check)."""
        out: set[str] = set()
        texts = [m for e in self.abbreviations.values() for ms in e.values() for m in ms]
        texts += [t.name for t in self.tests]
        texts += [m for p in self.phrases for m in p.meanings]
        for t in texts:
            out.update(_TOKEN.findall(t.casefold()))
            out.update(re.findall(r"[a-z0-9]+", t.casefold()))
        return frozenset(out)


def _bad(code: str) -> LexiconError:
    return LexiconError(code)


def _str(v: Any, code: str) -> str:
    if not isinstance(v, str) or not v.strip() or len(v) > 200:
        raise _bad(code)
    return v


def _str_list(v: Any, code: str) -> tuple[str, ...]:
    if not isinstance(v, list) or not v:
        raise _bad(code)
    return tuple(_str(x, code) for x in v)


def _meanings(v: Any, code: str) -> tuple[str, ...]:
    return _str_list(v, code) if isinstance(v, list) else (_str(v, code),)


def _regex(p: Any, code: str) -> re.Pattern[str]:
    s = _str(p, code)
    try:
        return re.compile(r"(?<![a-z0-9])(?:" + s + r")(?![a-z0-9])")
    except re.error as e:
        raise _bad(code) from e


def parse(raw: bytes, sha256: str) -> Lexicon:
    """The lexicon in ``raw`` (whose SHA-256 is ``sha256``), checked whole."""
    if len(raw) > MAX_LEXICON_BYTES:
        raise _bad("lexicon_too_large")
    try:
        doc = yaml.safe_load(raw.decode("utf-8"))
    except (UnicodeDecodeError, yaml.YAMLError) as e:
        raise _bad("lexicon_malformed") from e
    if not isinstance(doc, dict) or doc.get("schema") != SCHEMA:
        raise _bad("lexicon_schema")
    version = _str(doc.get("version"), "lexicon_version")

    abbreviations: dict[str, dict[str, tuple[str, ...]]] = {}
    raw_abbr = doc.get("abbreviations")
    if not isinstance(raw_abbr, dict) or not raw_abbr:
        raise _bad("lexicon_abbreviations")
    for token, entry in raw_abbr.items():
        if not isinstance(token, str) or token != token.casefold() or not isinstance(entry, dict):
            raise _bad("lexicon_abbreviations")
        if not entry or any(k not in ENTRY_SECTIONS for k in entry):
            raise _bad("lexicon_abbreviations")
        abbreviations[token] = {k: _meanings(v, "lexicon_abbreviations") for k, v in entry.items()}

    phrases = []
    for p in doc.get("phrases") or []:
        if not isinstance(p, dict) or set(p) != {"match", "meaning", "kind"}:
            raise _bad("lexicon_phrases")
        if p["kind"] not in ("complaint", "negative"):
            raise _bad("lexicon_phrases")
        phrases.append(
            Phrase(
                _regex(p["match"], "lexicon_phrases"),
                _meanings(p["meaning"], "lexicon_phrases"),
                p["kind"],
            )
        )

    tests = []
    for t in doc.get("tests") or []:
        if not isinstance(t, dict) or set(t) != {"match", "name"}:
            raise _bad("lexicon_tests")
        tests.append(Test(_regex(t["match"], "lexicon_tests"), _str(t["name"], "lexicon_tests")))

    def sections(key: str) -> dict[str, str]:
        v = doc.get(key)
        if not isinstance(v, dict) or not v:
            raise _bad("lexicon_" + key)
        out: dict[str, str] = {}
        for k, s in v.items():
            if not isinstance(k, str) or s not in SECTIONS:
                raise _bad("lexicon_" + key)
            out[k.casefold()] = s
        return out

    return Lexicon(
        version=version,
        sha256=sha256,
        abbreviations=abbreviations,
        phrases=tuple(phrases),
        complaints=frozenset(w.casefold() for w in _str_list(doc.get("complaints"), "lexicon_c")),
        findings=frozenset(w.casefold() for w in _str_list(doc.get("findings"), "lexicon_f")),
        history_words=frozenset(
            w.casefold() for w in _str_list(doc.get("history_words"), "lexicon_h")
        ),
        tests=tuple(tests),
        headings=sections("headings"),
        cues=sections("cues"),
        negation=_str_list(doc.get("negation"), "lexicon_negation"),
        question=_str_list(doc.get("question"), "lexicon_question"),
        known=frozenset(w.casefold() for w in _str_list(doc.get("known"), "lexicon_known")),
    )


def load(path: Path | str = LEXICON_PATH, expected_sha256: str | None = LEXICON_SHA256) -> Lexicon:
    """The lexicon at ``path``; refuses a file that is not the pinned one."""
    try:
        raw = Path(path).read_bytes()
    except OSError as e:
        raise _bad("lexicon_unreadable") from e
    digest = hashlib.sha256(raw).hexdigest()
    if expected_sha256 is not None and digest != expected_sha256:
        raise _bad("lexicon_not_pinned")
    return parse(raw, digest)


@functools.lru_cache(maxsize=1)
def default() -> Lexicon:
    """The pinned lexicon, loaded once."""
    return load()
