"""The clarification catalogue, as the worker reads it (interactive consultations design
2026-12-01 §7.6).

The closed list of details MHAI may ask a clinician for: ``rules/clarification-catalogue.yaml``
(core embeds a byte-identical copy, ``services/core/internal/clarify/catalogue.yaml``, and a
Go test compares the two). Each entry has a code, our own wording (label, reason), the form
input, the escalation guard's structured keys the answer fills, and the guard's
``missing_information`` rule ids it satisfies (``asked_for``).

The worker uses it to:

* map the guard's fired ``missing_information`` rules to the codes it may ask for
  (:meth:`Catalogue.codes_for`);
* read a clarification turn's stored answers back (core validated them; they are checked
  again here, and anything outside the catalogue's keys, types and bounds is dropped:
  :meth:`Catalogue.additions`, :meth:`Catalogue.unavailable`);
* render an answer in the catalogue's wording for the model's prompt
  (:meth:`Catalogue.render`) and give its words for retrieval (:meth:`Catalogue.terms`).

It is loaded and checked at the pipeline worker's start-up, like the guard rules
(``boundary.worker.run_service``): the schema id, the version, every code's form, and that
every ``asked_for`` names one of the loaded guard's ``missing_information`` rules. A
catalogue that doesn't load refuses the worker's start, so no job is taken. Every failure
is :class:`CatalogueError`, whose text is a fixed code, never file content. Nothing here
logs a value.
"""

from __future__ import annotations

import math
import os
import re
import threading
from collections.abc import Iterable, Mapping, Sequence
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import yaml

SCHEMA = "mhai.clarification_catalogue/1"
CATALOGUE_PATH = Path(__file__).resolve().parent / "rules" / "clarification-catalogue.yaml"
MAX_BYTES = 64 * 1024
MAX_ENTRIES = 40
# The most codes one clarification asks for (00069's CHECK; core's clarify.MaxCodes).
MAX_CODES = 3

CODE = re.compile(r"[a-z][a-z0-9_]{1,40}")
_KEY = re.compile(r"[a-z][a-z0-9_]{0,40}")
_RULE_ID = re.compile(r"[a-z0-9][a-z0-9-]{0,63}")
_VERSION = re.compile(r"[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}")
INPUT_TYPES = frozenset({"number", "age", "choice", "checklist", "fields"})
# Hours per unit (the guard's: a month is 730.5 hours).
_AGE_HOURS = {"days": 24.0, "months": 730.5, "years": 8766.0}
UNAVAILABLE_KEY = "unavailable"


class CatalogueError(Exception):
    """The catalogue can't be used. ``str()`` is a fixed code, never file content."""


def _bad(code: str) -> CatalogueError:
    return CatalogueError(code)


@dataclass(frozen=True)
class Field:
    """One field of a ``fields`` input: a number in bounds, or one of its choices."""

    key: str
    label: str
    unit: str
    low: float | None
    high: float | None
    choices: Mapping[str, str] | None  # value -> label


@dataclass(frozen=True)
class Entry:
    code: str
    label: str
    kind: str  # the input type (INPUT_TYPES)
    fills: tuple[str, ...]
    asked_for: tuple[str, ...]
    unit: str = ""
    low: float | None = None
    high: float | None = None
    choices: Mapping[str, str] | None = None  # choice and checklist: value -> label
    none_value: str = ""  # checklist: "None of these"
    none_label: str = ""
    extra_key: str = ""  # choice: the number asked with one choice
    extra_when: str = ""
    extra_low: float = 0.0
    extra_high: float = 0.0
    fields: tuple[Field, ...] = ()


def _num(v: Any) -> float | None:
    if isinstance(v, int | float) and not isinstance(v, bool) and math.isfinite(v):
        return float(v)
    return None


def _fmt(x: float) -> str:
    return str(int(x)) if x == int(x) else f"{x:g}"


def _in(x: float | None, low: float | None, high: float | None) -> bool:
    return x is not None and low is not None and high is not None and low <= x <= high


@dataclass(frozen=True)
class Catalogue:
    version: str
    entries: tuple[Entry, ...]

    def entry(self, code: str) -> Entry | None:
        for e in self.entries:
            if e.code == code:
                return e
        return None

    def has(self, code: str) -> bool:
        return self.entry(code) is not None

    def codes_for(self, rule_ids: Iterable[str]) -> dict[str, tuple[str, ...]]:
        """For each rule id, in order, the codes whose ``asked_for`` names it (catalogue
        order). A rule no code answers maps to ``()``."""
        out: dict[str, tuple[str, ...]] = {}
        for rid in rule_ids:
            out[rid] = tuple(e.code for e in self.entries if rid in e.asked_for)
        return out

    # --- a clarification turn's stored answers

    def unavailable(self, stored: Mapping[str, Any]) -> tuple[str, ...]:
        """The codes marked "Not available" on a clarification turn (catalogue codes only)."""
        raw = stored.get(UNAVAILABLE_KEY) if isinstance(stored, Mapping) else None
        if not isinstance(raw, list):
            return ()
        return tuple(dict.fromkeys(c for c in raw if isinstance(c, str) and self.has(c)))

    def _value(self, e: Entry, stored: Mapping[str, Any]) -> dict[str, Any]:
        """The keys one entry fills, from stored, each checked against the entry's type and
        bounds; {} when the entry wasn't answered (or its answer doesn't fit)."""
        out: dict[str, Any] = {}
        if e.kind == "number":
            x = _num(stored.get(e.fills[0]))
            if _in(x, e.low, e.high):
                out[e.fills[0]] = x
        elif e.kind == "age":
            h = _num(stored.get("age_hours"))
            if h is not None and 0 <= h <= 130 * 8766:
                out["age_hours"] = h
                out["age_years"] = round(h / 8766.0, 2)
        elif e.kind == "choice":
            v = stored.get(e.fills[0])
            if isinstance(v, str) and e.choices is not None and v in e.choices:
                out[e.fills[0]] = v
                if e.extra_key and v == e.extra_when:
                    n = _num(stored.get(e.extra_key))
                    if _in(n, e.extra_low, e.extra_high):
                        out[e.extra_key] = n
        elif e.kind == "checklist":
            vs = stored.get(e.fills[0])
            allowed = set(e.choices or {}) | {e.none_value}
            if (
                isinstance(vs, list)
                and vs
                and all(isinstance(v, str) and v in allowed for v in vs)
                and len(set(vs)) == len(vs)
                and (e.none_value not in vs or len(vs) == 1)
            ):
                out[e.fills[0]] = list(vs)
        elif e.kind == "fields":
            for f in e.fields:
                v = stored.get(f.key)
                if f.choices is not None:
                    if isinstance(v, str) and v in f.choices:
                        out[f.key] = v
                elif _in(_num(v), f.low, f.high):
                    out[f.key] = _num(v)
        return out

    def additions(self, stored: Mapping[str, Any]) -> dict[str, dict[str, Any]]:
        """By code, in catalogue order, the values a clarification turn's stored patient
        data gives (§5.5: the guard's structured keys). Only the catalogue's keys, types and
        bounds: anything else in stored is ignored."""
        if not isinstance(stored, Mapping):
            return {}
        out: dict[str, dict[str, Any]] = {}
        for e in self.entries:
            vals = self._value(e, stored)
            if vals:
                out[e.code] = vals
        return out

    # --- words

    def render(self, code: str, values: Mapping[str, Any]) -> str | None:
        """One answer in the catalogue's wording ("Weight (kg): 12 kg"); None when it
        doesn't fit the entry."""
        e = self.entry(code)
        if e is None:
            return None
        vals = self._value(e, values)
        if not vals:
            return None
        text = ""
        if e.kind == "number":
            text = f"{_fmt(vals[e.fills[0]])} {e.unit}".strip()
        elif e.kind == "age":
            h = vals["age_hours"]
            if h < 24 * 91:
                text = f"{_fmt(round(h / 24))} days"
            elif h < 8766 * 5:
                text = f"{_fmt(round(h / 730.5))} months"
            else:
                text = f"{_fmt(round(h / 8766))} years"
        elif e.kind == "choice":
            assert e.choices is not None
            text = e.choices[vals[e.fills[0]]]
            if e.extra_key in vals:
                text += f", {_fmt(vals[e.extra_key])} weeks"
        elif e.kind == "checklist":
            got = vals[e.fills[0]]
            if got == [e.none_value]:
                text = e.none_label
            else:
                assert e.choices is not None
                text = "; ".join(e.choices[v] for v in got)
        elif e.kind == "fields":
            parts = []
            for f in e.fields:
                if f.key not in vals:
                    continue
                if f.choices is not None:
                    parts.append(f"{f.label}: {f.choices[vals[f.key]]}")
                else:
                    parts.append(f"{f.label} {_fmt(vals[f.key])} {f.unit}".strip())
            text = "; ".join(parts)
        return f"{e.label}: {text}" if text else None

    def terms(self, code: str, values: Mapping[str, Any]) -> list[str]:
        """The words a retrieval query takes from one answer: the entry's label (without
        its unit) and the labels of the choices given. Never a number."""
        e = self.entry(code)
        if e is None:
            return []
        vals = self._value(e, values)
        if not vals:
            return []
        words = [re.sub(r"\s*\([^)]*\)", "", e.label).lower()]
        if e.kind == "choice" and e.choices is not None:
            words.append(e.choices[vals[e.fills[0]]].lower())
        elif e.kind == "checklist" and e.choices is not None:
            words.extend(e.choices[v].lower() for v in vals[e.fills[0]] if v in e.choices)
        elif e.kind == "fields":
            for f in e.fields:
                if f.key in vals:
                    words.append(re.sub(r"\s*\([^)]*\)", "", f.label).lower())
                    if f.choices is not None:
                        words.append(f.choices[vals[f.key]].lower())
        return words


# ---------------------------------------------------------------- loading


def _keys(
    obj: Any,
    required: set[str],
    optional: frozenset[str] | set[str] = frozenset(),
    code: str = "keys",
) -> dict[str, Any]:
    if not isinstance(obj, dict) or not required <= set(obj) or not set(obj) <= required | optional:
        raise _bad(code)
    return obj


def _text(v: Any, limit: int, code: str) -> str:
    if not isinstance(v, str) or not v.strip() or len(v) > limit:
        raise _bad(code)
    return v


def _bound(v: Any, code: str) -> float:
    x = _num(v)
    if x is None:
        raise _bad(code)
    return x


def _choices(raw: Any, code: str) -> dict[str, str]:
    if not isinstance(raw, list) or not raw:
        raise _bad(code)
    out: dict[str, str] = {}
    for c in raw:
        o = _keys(c, {"value", "label"}, code=code)
        v = o["value"]
        if not isinstance(v, str) or not _KEY.fullmatch(v) or v in out:
            raise _bad(code)
        out[v] = _text(o["label"], 80, code)
    return out


def _entry(raw: Any, rule_ids: frozenset[str] | None) -> Entry:
    o = _keys(raw, {"code", "label", "reason", "input", "fills", "asked_for"}, code="entry")
    code = o["code"]
    if not isinstance(code, str) or not CODE.fullmatch(code):
        raise _bad("code")
    label = _text(o["label"], 80, "label")
    _text(o["reason"], 200, "label")
    fills = o["fills"]
    if (
        not isinstance(fills, list)
        or not fills
        or not all(isinstance(f, str) and _KEY.fullmatch(f) for f in fills)
    ):
        raise _bad("fills")
    asked = o["asked_for"]
    if not isinstance(asked, list) or not all(
        isinstance(r, str) and _RULE_ID.fullmatch(r) for r in asked
    ):
        raise _bad("asked_for")
    if rule_ids is not None and not set(asked) <= rule_ids:
        raise _bad("asked_for_unknown_rule")
    inp = o["input"]
    if not isinstance(inp, dict) or inp.get("type") not in INPUT_TYPES:
        raise _bad("input")
    kind = str(inp["type"])
    base: dict[str, Any] = {
        "code": code,
        "label": label,
        "kind": kind,
        "fills": tuple(fills),
        "asked_for": tuple(asked),
    }
    if kind == "number":
        i = _keys(inp, {"type", "unit", "min", "max"}, {"step"}, "input")
        low, high = _bound(i["min"], "input"), _bound(i["max"], "input")
        if low > high or len(fills) != 1 or not isinstance(i["unit"], str):
            raise _bad("input")
        return Entry(**base, unit=i["unit"], low=low, high=high)
    if kind == "age":
        i = _keys(inp, {"type", "units"}, code="input")
        units = i["units"]
        if not isinstance(units, list) or not units:
            raise _bad("input")
        for u in units:
            uu = _keys(u, {"unit", "min", "max"}, code="input")
            if uu["unit"] not in _AGE_HOURS or _bound(uu["min"], "input") > _bound(
                uu["max"], "input"
            ):
                raise _bad("input")
        if set(fills) != {"age_years", "age_hours"}:
            raise _bad("fills")
        return Entry(**base)
    if kind == "choice":
        i = _keys(inp, {"type", "choices"}, {"extra"}, "input")
        choices = _choices(i["choices"], "input")
        extra = i.get("extra")
        if extra is None:
            return Entry(**base, choices=choices)
        x = _keys(extra, {"when", "key", "label", "min", "max"}, {"required"}, "input")
        if x["when"] not in choices or x["key"] not in fills or not isinstance(x["key"], str):
            raise _bad("input")
        low, high = _bound(x["min"], "input"), _bound(x["max"], "input")
        if low > high:
            raise _bad("input")
        return Entry(
            **base,
            choices=choices,
            extra_key=x["key"],
            extra_when=x["when"],
            extra_low=low,
            extra_high=high,
        )
    if kind == "checklist":
        i = _keys(inp, {"type", "choices", "none"}, code="input")
        choices = _choices(i["choices"], "input")
        none = _keys(i["none"], {"value", "label"}, code="input")
        if (
            not isinstance(none["value"], str)
            or not _KEY.fullmatch(none["value"])
            or none["value"] in choices
            or len(fills) != 1
        ):
            raise _bad("input")
        return Entry(
            **base,
            choices=choices,
            none_value=none["value"],
            none_label=_text(none["label"], 80, "input"),
        )
    i = _keys(inp, {"type", "fields", "min_filled"}, code="input")
    raw_fields = i["fields"]
    mf = i["min_filled"]
    if (
        not isinstance(raw_fields, list)
        or not raw_fields
        or not isinstance(mf, int)
        or isinstance(mf, bool)
        or not 1 <= mf <= len(raw_fields)
    ):
        raise _bad("input")
    fields: list[Field] = []
    for f in raw_fields:
        ff = _keys(f, {"key", "label"}, {"unit", "min", "max", "step", "choices"}, "input")
        key = ff["key"]
        if not isinstance(key, str) or not _KEY.fullmatch(key) or key not in fills:
            raise _bad("input")
        if any(x.key == key for x in fields):
            raise _bad("input")
        if ("choices" in ff) == ("min" in ff):
            raise _bad("input")
        if "choices" in ff:
            fields.append(
                Field(
                    key,
                    _text(ff["label"], 80, "input"),
                    "",
                    None,
                    None,
                    _choices(ff["choices"], "input"),
                )
            )
        else:
            low, high = _bound(ff["min"], "input"), _bound(ff.get("max"), "input")
            if low > high:
                raise _bad("input")
            unit = ff.get("unit", "")
            fields.append(Field(key, _text(ff["label"], 80, "input"), str(unit), low, high, None))
    return Entry(**base, fields=tuple(fields))


def parse(raw: bytes, rule_ids: Iterable[str] | None) -> Catalogue:
    """The catalogue in ``raw``, checked whole. With ``rule_ids`` (the guard's
    ``missing_information`` rule ids), every ``asked_for`` must name one of them."""
    try:
        doc = yaml.safe_load(raw.decode("utf-8"))
    except (yaml.YAMLError, UnicodeDecodeError):
        raise _bad("yaml") from None
    top = _keys(doc, {"schema", "version", "signoff", "entries"}, code="top")
    if top["schema"] != SCHEMA:
        raise _bad("schema")
    if not isinstance(top["version"], str) or not _VERSION.fullmatch(top["version"]):
        raise _bad("version")
    entries = top["entries"]
    if not isinstance(entries, list) or not 1 <= len(entries) <= MAX_ENTRIES:
        raise _bad("entries")
    known = frozenset(rule_ids) if rule_ids is not None else None
    out = tuple(_entry(e, known) for e in entries)
    if len({e.code for e in out}) != len(out):
        raise _bad("code")
    return Catalogue(top["version"], out)


def load(path: Path | str = CATALOGUE_PATH, rule_ids: Iterable[str] | None = None) -> Catalogue:
    """The catalogue at ``path``. Every failure is :class:`CatalogueError`."""
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
        with os.fdopen(fd, "rb") as fh:
            raw = fh.read(MAX_BYTES + 1)
    except OSError:
        raise _bad("unreadable") from None
    if not raw or len(raw) > MAX_BYTES:
        raise _bad("size")
    return parse(raw, rule_ids)


_lock = threading.Lock()
_cached: Catalogue | None = None


def default() -> Catalogue:
    """The packaged catalogue, checked against the packaged guard's rule ids, loaded once.
    Raises :class:`CatalogueError` (or the guard's ``RuleSetError``) on every call while it
    can't be loaded: the pipeline worker refuses to start."""
    global _cached
    with _lock:
        if _cached is None:
            from intelligence.guardrails import escalation_guard

            rules = escalation_guard.default()
            _cached = load(CATALOGUE_PATH, [m.id for m in rules.missing])
        return _cached


def missing_rule_ids(rule_ids: Sequence[str], rules: Any) -> list[str]:
    """The ids among ``rule_ids`` that are the rule set's ``missing_information`` rules."""
    missing = {m.id for m in rules.missing}
    return [r for r in rule_ids if r in missing]


__all__ = [
    "CATALOGUE_PATH",
    "MAX_CODES",
    "SCHEMA",
    "Catalogue",
    "CatalogueError",
    "Entry",
    "default",
    "load",
    "missing_rule_ids",
    "parse",
]
