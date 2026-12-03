"""A model asking for details: the ``NEED INFO`` reply (interactive consultations design
2026-12-01 §7.7).

Only a model whose answer profile declares ``clarify-v1`` is told it may ask (the
instruction below, added to its system prompt), and no profile declares it yet. The only
way a model can ask is a reply that is, whole and after trimming whitespace, exactly
``NEED INFO: <code>[, <code>]`` with at most three codes, each in the loaded catalogue.

* :func:`parse` reads a reply: ``NONE`` (not a request: it goes through the checks as an
  answer), ``CODES`` (an exact line of catalogue codes, from a clarify-v1 model), or
  ``MALFORMED`` (anything else that mentions a request for details, in any case, width,
  spacing or with look-alike letters; or any request from a model without clarify-v1).
* :func:`decide` turns a request into the turn's outcome: the codes that are really
  missing from the cumulative case and not asked or "Not available" before, capped at the
  turn's items, as needs_info (source ``model``); none left: ``clarify_unjustified``; the
  turn's position or rounds don't allow asking: ``clarify_limit``.

Nothing a model wrote leaves through here: at most a choice of codes from the catalogue.
The reply is never stored, logged or shown; an escalation here stores no draft.
"""

from __future__ import annotations

import re
import unicodedata
from collections.abc import Sequence
from dataclasses import dataclass, field
from typing import TYPE_CHECKING, Any

if TYPE_CHECKING:
    from intelligence.boundary.thread import Case
    from intelligence.guardrails.clarify import Catalogue

NONE = "none"
CODES = "codes"
MALFORMED = "malformed"

_EXACT = re.compile(r"NEED INFO: [a-z_]+(?:, [a-z_]+){0,2}")
_PREFIX = "NEED INFO: "
# "need info" in any spacing or punctuation between the words, as whole words: a reply
# that mentions a request is never read as an answer. "need information" is not one.
_MENTION = re.compile(r"\bneed[\W_]*info\b")
# Letters that look like the Latin ones a request is written with (Cyrillic and Greek
# capitals and small letters), and invisible characters: folded before looking for a
# mention, so a look-alike request is malformed, never an answer.
_LOOKALIKES = str.maketrans(
    {
        "Ν": "N", "Ε": "E", "Ι": "I", "Ο": "O", "Δ": "D",  # Greek
        "ν": "n", "ε": "e", "ι": "i", "ο": "o",
        "Е": "E", "Н": "N", "І": "I", "О": "O", "Ӏ": "I",  # Cyrillic
        "е": "e", "і": "i", "о": "o", "п": "n", "ԁ": "d", "ſ": "f",
        "​": None, "‌": None, "‍": None, "⁠": None, "﻿": None,
        "­": None,
    }
)  # fmt: skip


@dataclass(frozen=True)
class Ask:
    kind: str = NONE
    codes: tuple[str, ...] = ()


def _mentions(reply: str) -> bool:
    folded = unicodedata.normalize("NFKC", reply).translate(_LOOKALIKES).casefold()
    return bool(_MENTION.search(folded))


def parse(reply: Any, catalogue: Catalogue, *, clarify_v1: bool) -> Ask:
    """How to read a model's reply (module docstring). Never raises."""
    if not isinstance(reply, str):
        return Ask()
    text = reply.strip()
    exact = _EXACT.fullmatch(text) is not None
    if not exact and not _mentions(reply):
        return Ask()
    if not exact or not clarify_v1:
        return Ask(MALFORMED)
    codes = tuple(text[len(_PREFIX) :].split(", "))
    if len(set(codes)) != len(codes) or not all(catalogue.has(c) for c in codes):
        return Ask(MALFORMED)
    return Ask(CODES, codes)


def missing(code: str, catalogue: Catalogue, case: Case) -> bool:
    """The code's value is not in the cumulative case, and the thread hasn't asked for it
    or been told it is not available."""
    if code in case.asked_codes or code in case.unavailable:
        return False
    entry = catalogue.entry(code)
    if entry is None:
        return False
    keys = set(entry.fills) | ({"age"} if code == "age" else set())
    return not any(case.patient.get(k) not in (None, "", []) for k in keys)


@dataclass(frozen=True)
class Outcome:
    """needs_info with codes, or an escalation reason (a guard reason code)."""

    codes: tuple[str, ...] = ()
    reason: str = ""
    rule_ids: tuple[str, ...] = field(default=())


def decide(
    ask: Ask,
    catalogue: Catalogue,
    case: Case,
    *,
    asking: bool,
    rounds: int | None,
    items: int | None,
) -> Outcome:
    """A CODES request's outcome (module docstring). asking: the turn's position allows
    asking (clarify or more, not a cloud route)."""
    if ask.kind == MALFORMED:
        return Outcome(reason="clarify_malformed")
    wanted = tuple(c for c in ask.codes if missing(c, catalogue, case))
    if not wanted:
        return Outcome(reason="clarify_unjustified")
    limit = rounds if isinstance(rounds, int) and rounds >= 0 else 0
    if not asking or case.rounds_used >= limit:
        return Outcome(reason="clarify_limit")
    cap = items if isinstance(items, int) and 1 <= items <= 3 else 3
    return Outcome(codes=wanted[:cap])


def instruction(codes: Sequence[str]) -> str:
    """The system-prompt instruction for a clarify-v1 model (§7.7): the catalogue codes,
    and the one reply form a request may take."""
    listed = ", ".join(codes)
    return (
        "If, and only if, one of these details is needed for a safe answer and is missing "
        f"from the case, reply with exactly one line and nothing else: NEED INFO: <code>[, "
        f"<code>] (at most three codes). The codes: {listed}. Otherwise answer as above."
    )


__all__ = [
    "CODES",
    "MALFORMED",
    "NONE",
    "Ask",
    "Outcome",
    "decide",
    "instruction",
    "missing",
    "parse",
]
