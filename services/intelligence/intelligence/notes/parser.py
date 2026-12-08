"""The clinical-notes parser: a clinician's free-text notes to the consultation form's fields.

Design: docs/specs/2026-12-08-clinical-notes-input-design.md §5. Deterministic: rules and
the reviewed lexicon (``lexicon.yaml``), no model. It reads **masked** notes only (the
caller masks first, §5.2) and never invents a value: every value it returns carries the
span of the notes it came from, and :func:`extract` drops any value its provenance check
cannot tie to its span (§5.5). What it can't find is ``None`` (shown as "Not found").

Vital signs are read with the escalation guard's analyte patterns, so what the form shows
and what the guard reads agree (§5.3). Nothing here logs the notes or any value.
"""

from __future__ import annotations

import re
from collections.abc import Iterator
from dataclasses import dataclass, field
from typing import Any

from intelligence.guardrails import escalation_guard as guard
from intelligence.notes import lexicon as lexmod
from intelligence.security import ng_pii

MAX_NOTES = 6_600  # masked notes (core caps the clinician's notes at 6,000; masking lengthens)
MAX_COMPLAINTS = 20
MAX_ITEMS = 30
MAX_MEDICATIONS = 20

VITALS = ("temperature", "heart_rate", "respiratory_rate", "spo2", "weight", "glucose")
VITAL_KEYS = {
    "temperature": "temperature_c",
    "heart_rate": "heart_rate",
    "respiratory_rate": "respiratory_rate",
    "spo2": "spo2",
    "weight": "weight_kg",
    "glucose": "glucose_mg_dl",
}
FIELDS = (
    "age",
    "sex",
    "pregnancy",
    "complaints",
    "vitals",
    "findings",
    "tests",
    "medications",
    "history",
    "allergies",
    "negatives",
    "question",
)


class NotesTooLong(ValueError):
    """The masked notes are over MAX_NOTES characters."""


# ---------------------------------------------------------------- text helpers

_DASHES = str.maketrans({c: "-" for c in "‐‑‒–—−"} | {"°": " ", "º": " "})


def _lower(text: str) -> str:
    """Lower case with the same length and offsets as ``text`` (one character for one)."""
    out = []
    for c in text.translate(_DASHES):
        lc = c.lower()
        out.append(lc if len(lc) == 1 else c)
    return "".join(out)


def _collapse(text: str) -> tuple[str, list[int]]:
    """``text`` with every whitespace run made short, and the map from each character back
    to its offset in ``text`` (one more entry for the end).

    A run with no line break becomes one space. A run with line breaks keeps them, up to
    two (a blank line still ends a section; more blank lines mean nothing more), and drops
    the spaces around them. So clause and section breaks stay, and no pattern (the
    parser's or the escalation guard's) ever sees a long whitespace run (security review,
    8 Dec). Every span is mapped back with the map, so evidence spans point into the notes
    as written."""
    out: list[str] = []
    where: list[int] = []
    i, n = 0, len(text)
    while i < n:
        if not text[i].isspace():
            out.append(text[i])
            where.append(i)
            i += 1
            continue
        j = i
        breaks: list[int] = []
        while j < n and text[j].isspace():
            if text[j] == "\n" or (text[j] == "\r" and text[j + 1 : j + 2] != "\n"):
                breaks.append(j)
            j += 1
        if breaks:
            for b in breaks[:2]:
                out.append("\n")
                where.append(b)
        else:
            out.append(" ")
            where.append(i)
        i = j
    where.append(n)
    return "".join(out), where


def _map_spans(node: Any, where: list[int]) -> None:
    """Rewrite every ``spans`` and ``span`` in ``node`` from collapsed to original offsets."""

    def back(pair: list[int]) -> list[int]:
        s, e = pair
        return [where[s], where[e - 1] + 1 if e > s else where[s]]

    if isinstance(node, dict):
        for k, v in node.items():
            if k == "spans" and isinstance(v, list):
                node[k] = [back(x) for x in v]
            elif k == "span" and isinstance(v, list):
                node[k] = back(v)
            else:
                _map_spans(v, where)
    elif isinstance(node, list):
        for v in node:
            _map_spans(v, where)


_TOKEN = re.compile(r"[A-Za-z][A-Za-z0-9_]*(?:[/&][A-Za-z0-9]+)*")
_WORD = re.compile(r"[a-z0-9]+(?:[.\-'][a-z0-9]+)*")
_NUM = re.compile(r"\d+(?:\.\d+)?")

_AGE_PATTERNS: tuple[tuple[re.Pattern[str], str], ...] = (
    # years, with an optional sex right after ("33F", "33 yo F", "33-year-old woman")
    (
        re.compile(
            r"(?<![\d./:x])(\d{1,3})[\s-]{0,4}(?:yo|y/o|y\.o\.?|yrs?|years?|yr)(?:[\s-]{0,4}old)?"
            r"(?![a-z0-9])(?:\s{0,4}([mf])(?![a-z0-9]))?"
        ),
        "year",
    ),
    (re.compile(r"(?<![a-z0-9./:x])(\d{1,3})\s{0,4}([mf])(?![a-z0-9/])"), "year"),
    (
        re.compile(
            r"\b(?:baby|infant|child|boy|girl|male|female)(?:\s{0,3},)?(?:\s{0,3}(?:boy|girl))?"
            r"(?:\s{0,3},)?\s{0,3}(\d{1,2})\s{0,3}(?:months?|mos)\b(?!\s{0,3}(?:ago|hx|history))"
        ),
        "month",
    ),
    (
        re.compile(
            r"\baged?\s{0,4}[:=]?\s{0,4}(\d{1,3})(?![\d./])(?!\s{0,4}(?:months?|mo|wks?|weeks?|days?))"
        ),
        "year",
    ),
    (
        re.compile(
            r"(?<![\d.x/])(\d{1,2})\s{0,4}/\s{0,4}12\s{0,4}(?:old|-old)?(?:\s{0,4}([mf])(?![a-z0-9]))?(?=\s{0,4}(?:old|[mf]\b|,|$|\s))"
        ),
        "month",
    ),
    (
        re.compile(
            r"(?<![\d.])(\d{1,2})[\s-]{0,4}(?:months?|mo|mos)[\s-]{0,4}old(?:\s{0,4}([mf])(?![a-z0-9]))?"
        ),
        "month",
    ),
    (
        re.compile(
            r"(?<![\d.])(\d{1,2})[\s-]{0,4}(?:weeks?|wks?)[\s-]{0,4}old(?:\s{0,4}([mf])(?![a-z0-9]))?"
        ),
        "week",
    ),
    (
        re.compile(
            r"(?<![\d.])(\d{1,2})[\s-]{0,4}(?:days?|d)[\s-]{0,4}old(?:\s{0,4}([mf])(?![a-z0-9]))?"
        ),
        "day",
    ),
)
# "F 34", "M, 60": the sex first, at the start of a line or clause.
_SEX_FIRST = re.compile(r"(?:^|(?<=[\n,.;:]))\s{0,4}([mf])\s{0,4},?\s{0,4}(\d{1,3})(?![\d./a-z])")
_AGE_LIMITS = {"year": 120, "month": 24, "week": 52, "day": 60}
_SEX_WORDS = re.compile(
    r"\b(female|male|woman|man|boy|girl|lady|gentleman|mrs|mr|miss|baby girl|baby boy|"
    r"son|daughter|mother|father|wife|husband)\b"
)
_SEX_OF = {
    "female": "female",
    "male": "male",
    "woman": "female",
    "man": "male",
    "boy": "male",
    "girl": "female",
    "lady": "female",
    "gentleman": "male",
    "mrs": "female",
    "mr": "male",
    "miss": "female",
    "baby girl": "female",
    "baby boy": "male",
}
# Relatives name someone else's sex: never read.
_RELATIVES = frozenset({"son", "daughter", "mother", "father", "wife", "husband"})

_UNIT_TAIL = re.compile(
    r"\s{0,4}(?:%|mm ?hg|bpm|b/min|/ ?min|breaths?/min|kgs?\b|mmol/ ?l|mg/ ?dl|degrees? c\b|"
    r"c\b|f\b)?"
)
_DURATION = re.compile(
    r"x\s{0,4}(\d{1,3})\s{0,4}/\s{0,4}(7|52|12|365|24)(?!\d)"
    r"|(?:for|since|x)\s{0,4}(?:the\s{1,4})?(?:last\s{1,4}|past\s{1,4})?(\d{1,3}|one|two|three|four|five|six|seven)\s{0,4}"
    r"(days?|dys?|d|weeks?|wks?|w|months?|mo|mos|hours?|hrs?|h|years?|yrs?)(?![a-z])"
    r"|(\d{1,3})\s{0,4}(days?|dys?|weeks?|wks?|months?|mos?|hours?|hrs?|years?|yrs?)(?:\s{1,4}ago)?(?![a-z])"
    r"|since\s{1,4}(yesterday|last night|this morning|morning|last week|birth)"
)
_DURATION_UNITS = {
    "7": "day",
    "52": "week",
    "12": "month",
    "365": "day",
    "24": "hour",
}
_WORDNUM = {"one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7}

_TEST_RESULT = re.compile(
    r"\s{0,4}(?:[:=\-]|was|is|came back|showed|result)?\s{0,4}"
    r"(\+ve|-ve|\+\s{0,4}ve|-\s{0,4}ve|positive|negative|pos|neg|non-?reactive|reactive|nr|r|"
    r"\+{1,4}|trace|nil|not done|pending|awaited|sent|requested|normal|abnormal|"
    r"(?:nitrites?|ketones?|leu[ck]ocytes?|prot(?:ein)?|glucose|blood|bilirubin)\s{0,4}(?:\+{1,4}|trace|positive|negative|pos|neg)?|"
    r"1\s{0,4}:\s{0,4}\d{2,4}|\d+(?:\.\d+)?\s{0,4}(?:%|g/ ?dl|g/ ?l|mmol/ ?l|mg/ ?dl|x\s{0,4}10\^?9/ ?l|/ ?ul|/ ?mm3|k)?)"
    r"(?![a-z0-9])"
)
_FREE_RESULT = frozenset({"ECG", "Chest X-ray", "Ultrasound", "Urinalysis", "Culture"})
_FREE_TEXT_RESULT = re.compile(r"\s{0,4}(?::|showed|shows|revealed|-)\s{0,4}([a-z][^,.;\n?]{1,60})")
_POSITIVE = re.compile(r"^(?:\+\s{0,4}ve|positive|pos|reactive|r|\+{1,4})$")
_NEGATIVE = re.compile(r"^(?:-\s{0,4}ve|negative|neg|non-?reactive|nr|nil)$")

_PREGNANT = re.compile(r"(?<![a-z?])pregnant\b")
_NOT_PREGNANT = re.compile(r"\b(?:not|non-?|nil)\s{0,4}pregnant\b")
_GESTATION = (
    re.compile(
        r"\b(?:ega|ga|gestation(?:al age)?|gest)(?:\s{0,3}of)?(?:\s{0,3}[:=])?\s{0,3}(\d{1,2})"
        r"(?:\s{0,3}(?:/\s{0,3}40|wks?|weeks?))?\b"
    ),
    re.compile(r"(?<![\d/])(\d{1,2})\s{0,4}/\s{0,4}40(?!\d)"),
    re.compile(
        r"\b(\d{1,2})\s{0,4}(?:wks?|weeks?)\s{0,4}(?:gestation|pregnant|pregnancy|ga|ega)\b"
    ),
)
_IN_LABOUR = re.compile(r"\bin (?:active )?labou?r\b")

_MED_CUE = re.compile(
    r"\b(?:on|taking|takes|took|has taken|had taken|given|received|using|"
    r"self[\s-]?medicated with|bought)\s{1,4}"
)
_MED_STOP = frozenset(
    "exam examination admission arrival and off the day her his account ward bed o2 oxygen "
    "presentation arrival a an this that it him her them call duty leave ill sick review "
    "examining palpation auscultation inspection percussion further same right left both top "
    "treatment therapy medication medications drugs meds follow follow-up it room air "
    "time".split()
)
_DOSE = r"(?:\s{0,4}\d+(?:\.\d+)?\s{0,4}(?:mg|g|mcg|ug|ml|iu|units?|tabs?|caps?)\b(?:\s{0,4}/\s{0,4}\d+(?:\.\d+)?\s{0,4}(?:mg|ml))?)?"
_FREQ = (
    r"(?:\s{1,4}(?:od|bd|tds|qds|nocte|prn|stat|daily|twice daily|once daily|weekly|"
    r"three times daily|at night|in the morning|as needed|when needed))?"
)
_SECOND = (
    r"(?:\s{1,4}(?:acid|sulphate|sulfate|inhaler|gluconate|sodium|potassium|hydrochloride|"
    r"injection|syrup|suspension|tablets?|cream|drops|b12|b complex|inhalers))?"
)
_DRUG = re.compile(r"([a-z][a-z0-9\-]{2,})" + _SECOND + _DOSE + _FREQ + r"(?![a-z])")
_MED_JOIN = re.compile(r"\s{0,4}(?:,|and|\+|&|/)\s{0,4}")

_ALLERGY = re.compile(
    r"\b(nkda|nka|no known (?:drug )?allerg(?:y|ies))\b|\ballerg(?:ic|y) to\s{1,4}([a-z][a-z\- ]{2,40}?)(?=[,.;\n]|$)"
)
_GPAL = re.compile(r"\bg\s{0,4}(\d{1,2})\s{0,4}p\s{0,4}(\d{1,2})(?:\s{0,4}\+\s{0,4}(\d{1,2}))?\b")


# ---------------------------------------------------------------- the result


@dataclass
class Extraction:
    lexicon_version: str
    masked_notes: str
    fields: dict[str, Any]
    not_found: list[str]
    expanded: list[dict[str, Any]]
    unread: list[dict[str, Any]]
    ambiguous: list[dict[str, Any]]
    conflicts: list[str]
    dropped_unproven: int

    def to_dict(self) -> dict[str, Any]:
        return {
            "lexicon_version": self.lexicon_version,
            "masked_notes": self.masked_notes,
            "fields": self.fields,
            "not_found": self.not_found,
            "abbreviations": {
                "expanded": self.expanded,
                "unread": self.unread,
                "ambiguous": self.ambiguous,
            },
            "conflicts": self.conflicts,
            "dropped_unproven": self.dropped_unproven,
        }


@dataclass
class _Clause:
    start: int
    end: int
    sentence: int
    line_section: str | None


@dataclass
class _State:
    text: str
    low: str
    lex: lexmod.Lexicon
    used: bytearray
    understood: bytearray
    section_at: list[str | None]
    fields: dict[str, Any] = field(default_factory=dict)
    expanded: dict[str, dict[str, Any]] = field(default_factory=dict)
    ambiguous: dict[str, dict[str, Any]] = field(default_factory=dict)
    unread: dict[str, dict[str, Any]] = field(default_factory=dict)
    conflicts: list[str] = field(default_factory=list)
    gestation: list[tuple[int, int, int]] = field(default_factory=list)

    def understand(self, start: int, end: int) -> None:
        """Mark a span read by a structured reader (its words are not unread shorthand)."""
        for i in range(max(0, start), min(len(self.used), end)):
            self.understood[i] = 1
        self.take(start, end)

    def take(self, start: int, end: int) -> None:
        for i in range(max(0, start), min(len(self.used), end)):
            self.used[i] = 1

    def free(self, start: int, end: int) -> bool:
        return not any(self.used[start:end])


# ---------------------------------------------------------------- entry point


def extract(masked: str, lex: lexmod.Lexicon | None = None) -> Extraction:
    """The form's fields from ``masked`` notes (already masked by the caller)."""
    if len(masked) > MAX_NOTES:
        raise NotesTooLong("notes_too_long")
    lex = lex or lexmod.default()
    text, where = _collapse(masked)
    low = _lower(text)
    st = _State(
        text=text,
        low=low,
        lex=lex,
        used=bytearray(len(text)),
        understood=bytearray(len(text)),
        section_at=[None] * len(text),
        fields={
            "age": None,
            "sex": None,
            "pregnancy": None,
            "complaints": [],
            "vitals": {},
            "findings": [],
            "tests": [],
            "medications": [],
            "history": [],
            "allergies": [],
            "negatives": [],
            "question": None,
            "unplaced": [],
        },
    )
    clauses = list(_clauses(st))
    _age_sex(st, clauses)
    _identifiers(st)
    _gestation(st)
    _vitals(st)
    _tests(st)
    _pregnancy(st)
    _allergies(st)
    _medications(st, clauses)
    _clause_pass(st, clauses)
    _unread(st)
    dropped = _prove(st)
    f = st.fields
    _map_spans(f, where)
    for d in (st.expanded, st.unread, st.ambiguous):
        _map_spans(d, where)
    not_found = [
        k
        for k in FIELDS
        if f.get(k) is None or (isinstance(f.get(k), list | dict) and not f.get(k))
    ]
    if f["sex"] is not None and f["sex"]["value"] == "male" and "pregnancy" in not_found:
        not_found.remove("pregnancy")
    return Extraction(
        lexicon_version=lex.version,
        masked_notes=masked,
        fields=f,
        not_found=not_found,
        expanded=list(st.expanded.values()),
        unread=list(st.unread.values())[:MAX_ITEMS],
        ambiguous=list(st.ambiguous.values())[:MAX_ITEMS],
        conflicts=st.conflicts,
        dropped_unproven=dropped,
    )


# ---------------------------------------------------------------- clauses and sections


def _heading_re(lex: lexmod.Lexicon) -> re.Pattern[str]:
    keys = sorted(lex.headings, key=len, reverse=True)
    return re.compile(
        r"[\s\-*•>]{0,6}(" + "|".join(re.escape(k) for k in keys) + r")\s{0,4}[:\-]\s{0,4}"
    )


def _clauses(st: _State) -> Iterator[_Clause]:
    """Clauses: split at line ends, sentence ends, commas and semicolons. A heading at the
    start of a line ("PMH:") sets the section for the rest of that line."""
    heading = _heading_re(st.lex)
    low = st.low
    sentence = 0
    pos = 0
    for line in re.finditer(r"[^\n]*", low):
        if line.start() < pos:
            continue
        ls, le = line.start(), line.end()
        pos = le + 1
        if ls == le:
            sentence += 1
            continue
        section: str | None = None
        hm = heading.match(low, ls, le)
        start = ls
        if hm:
            section = st.lex.headings[hm.group(1)]
            st.understand(hm.start(1), hm.end())
            start = hm.end()
        cs = start
        i = start
        while i <= le:
            end_here = i == le
            ch = low[i] if i < le else ""
            boundary = (
                end_here
                or ch in ",;"
                or (
                    ch == "."
                    and (i + 1 >= le or low[i + 1] in " \t")
                    and not low[max(ls, i - 1)].isdigit()
                )
                or (ch == "." and i + 1 < le and low[i + 1] in " \t")
            )
            if (
                ch == "."
                and i > ls
                and low[i - 1].isdigit()
                and i + 1 < le
                and low[i + 1].isdigit()
            ):
                boundary = False
            if (
                ch == "."
                and i > ls
                and low[i - 1].isalpha()
                and (i - 1 == ls or not low[i - 2].isalpha())
            ):
                boundary = False  # an initial ("H. pylori"), not a sentence end
            if boundary:
                if i > cs:
                    for s, e in _split_but(low, cs, i):
                        yield _Clause(s, e, sentence, section)
                if ch == "." or end_here:
                    sentence += 1
                cs = i + 1
            i += 1


def _split_but(low: str, s: int, e: int) -> Iterator[tuple[int, int]]:
    cur = s
    for m in re.finditer(r"\b(?:but|however|though)\b", low[s:e]):
        yield cur, s + m.start()
        cur = s + m.end()
    yield cur, e


# ---------------------------------------------------------------- age and sex


def _age_sex(st: _State, clauses: list[_Clause]) -> None:
    low = st.low
    sexes: list[tuple[int, str, int, int]] = []  # (priority, value, start, end)
    for pattern, unit in _AGE_PATTERNS:
        for m in pattern.finditer(low):
            if not st.free(m.start(), m.end()):
                continue
            n = int(m.group(1))
            if n > _AGE_LIMITS[unit] or (unit == "year" and n == 0):
                continue
            if _vital_before(low, m.start()):
                continue
            if st.fields["age"] is None:
                value = {"years": n} if unit == "year" else {"years": 0, unit + "s": n}
                st.fields["age"] = {
                    "value": value,
                    "text": st.text[m.start() : m.end()].strip(),
                    "spans": [[m.start(), m.end()]],
                }
                st.understand(m.start(), m.end())
            if m.lastindex and m.lastindex >= 2 and m.group(2):
                sexes.append((0, "female" if m.group(2) == "f" else "male", m.start(2), m.end(2)))
                st.understand(m.start(), m.end())
    for m in _SEX_FIRST.finditer(low):
        if st.free(m.start(1), m.end(2)) and 0 < int(m.group(2)) <= 120:
            if st.fields["age"] is None:
                st.fields["age"] = {
                    "value": {"years": int(m.group(2))},
                    "text": st.text[m.start(1) : m.end(2)],
                    "spans": [[m.start(2), m.end(2)]],
                }
            sexes.append((0, "female" if m.group(1) == "f" else "male", m.start(1), m.end(1)))
            st.understand(m.start(1), m.end(2))
    for m in _SEX_WORDS.finditer(low):
        w = m.group(1)
        if w in _RELATIVES:
            continue
        sexes.append((1, _SEX_OF[w], m.start(), m.end()))
    if not sexes:
        return
    sexes.sort()
    best = sexes[0]
    rivals = {s[1] for s in sexes if s[0] == best[0]}
    if len(rivals) > 1:
        st.conflicts.append("sex")
        return
    if best[0] == 1 and len({s[1] for s in sexes}) > 1:
        st.conflicts.append("sex")
        return
    st.fields["sex"] = {"value": best[1], "spans": [[best[2], best[3]]]}
    st.understand(best[2], best[3])


def _vital_before(low: str, start: int) -> bool:
    """A vital-sign label just before a number ("T 38 C", "temp 101 F") is not an age."""
    before = low[max(0, start - 12) : start]
    return bool(
        re.search(
            r"\b(?:t|temp|temperature|hr|pr|pulse|rr|bp|spo2|sats|wt|rbs)\s{0,4}[:=]?\s{0,4}$",
            before,
        )
    )


# ---------------------------------------------------------------- vital signs


def _rules() -> guard.RuleSet:
    return guard.default()


def _vitals(st: _State) -> None:
    rs = _rules()
    low = st.low
    by_name = {a.name: a for a in rs.analytes}
    found: dict[str, dict[str, Any]] = {}

    def put(key: str, value: float, start: int, end: int, raw: str) -> None:
        found[key] = {
            "value": round(value, 1),
            "text": st.text[start:end].strip(),
            "raw": raw,
            "spans": [[start, end]],
        }
        st.understand(start, end)

    for m in guard._BP_PAIR.finditer(low):  # noqa: SLF001 - the guard's own BP reading
        sbp, dbp = float(m.group(2)), float(m.group(3))
        labelled = bool(m.group(1) or m.group(4))
        if not labelled and not re.search(
            r"\bbp\b|blood pressure", low[max(0, m.start() - 20) : m.start()]
        ):
            if not (sbp > dbp and sbp >= 70):
                continue
        if not st.free(m.start(2), m.end(3)):
            continue
        if 40 <= sbp <= 300 and 20 <= dbp <= 200 and sbp > dbp:
            start = m.start(1) if m.group(1) else m.start(2)
            found["systolic_bp"] = {
                "value": sbp,
                "text": st.text[start : m.end()].strip(),
                "raw": m.group(2),
                "spans": [[start, m.end()]],
            }
            found["diastolic_bp"] = {
                "value": dbp,
                "text": st.text[start : m.end()].strip(),
                "raw": m.group(3),
                "spans": [[start, m.end()]],
            }
            st.understand(start, m.end())
        else:
            _unread_value(st, m.start(), m.end(), "implausible")
    for name in VITALS:
        a = by_name.get(name)
        if a is None:
            continue
        for m in a.label.finditer(low):
            if not st.free(m.start(1), m.end(1)):
                continue
            v = float(m.group(1))
            after = low[m.end() : m.end() + 40]
            got = guard._convert(a, v, after)  # noqa: SLF001 - the guard's own unit reading
            if name == "temperature" and got is None and re.match(r"\s{0,4}(?:x|/)", after):
                continue  # "fever x3/7": a duration, not a temperature
            if (
                got is None
                and name == "temperature"
                and re.match(r"(?:t|temp|temperature)\b", low[m.start() : m.end()])
            ):
                if not _UNITS_AFTER.match(after):
                    _unread_value(st, m.start(), m.end(), "implausible")
                continue
            if got is None:
                continue
            tail = _UNIT_TAIL.match(low, m.end())
            end = tail.end() if tail else m.end()
            if not (a.low <= got <= a.high):
                if (
                    name != "temperature"
                    or re.match(r"\s{0,4}(?:c\b|f\b|degrees)", after)
                    or re.match(r"(?:t|temp|temperature)\b", low[m.start() : m.end()])
                ):
                    _unread_value(st, m.start(), end, "implausible")
                continue
            put(VITAL_KEYS[name], got, m.start(), end, m.group(1))
            word = re.match(r"(fever|febrile|pyrexia|pyrexial)\b", low[m.start() : m.end()])
            negated = re.search(
                r"\b(?:no|not|nil|denies|without)\s{0,4}$", low[max(0, m.start() - 10) : m.start()]
            )
            if name == "temperature" and word:
                item: dict[str, Any] = {
                    "text": word.group(1).capitalize(),
                    "spans": [[m.start(), m.start() + len(word.group(1))]],
                }
                if negated:
                    st.understand(m.start() - len(negated.group(0)), m.start())
                st.fields["negatives" if negated else "complaints"].append(item)
        for p in a.unit_alone:
            for m in p.finditer(low):
                if not st.free(m.start(), m.end()):
                    continue
                if (m.start() > 0 and low[m.start() - 1] in "/:") or low[
                    m.end() : m.end() + 1
                ] == "/":
                    continue  # "32/40 c/o": a fraction and a cue, not a reading
                v = float(m.group(1))
                if a.low <= v <= a.high and VITAL_KEYS[name] not in found:
                    put(VITAL_KEYS[name], v, m.start(), m.end(), m.group(1))
    st.fields["vitals"] = found


_UNITS_AFTER = re.compile(r"\s{0,4}(?:days?|wks?|weeks?|months?|hrs?|hours?|/|x\b|mg|ml)")


def _unread_value(st: _State, start: int, end: int, reason: str) -> None:
    text = st.text[start:end].strip()
    key = text.casefold()
    if key and key not in st.unread:
        st.unread[key] = {"text": text, "span": [start, end], "reason": reason}
    st.take(start, end)


# ---------------------------------------------------------------- tests


def _tests(st: _State) -> None:
    low = st.low
    out: list[dict[str, Any]] = []
    for t in st.lex.tests:
        for m in t.pattern.finditer(low):
            if not st.free(m.start(), m.end()):
                continue
            r = _TEST_RESULT.match(low, m.end())
            if r is None and t.name in _FREE_RESULT:
                r = _FREE_TEXT_RESULT.match(low, m.end())
            if r is None:
                continue
            raw = r.group(1)
            if raw == "r" and not re.match(
                r"\s{0,4}[:=]?\s{0,4}r\s{0,4}$|\s{0,4}[:=]?\s{0,4}r\s{0,4}[,.;\n]",
                low[m.end() : r.end() + 2],
            ):
                continue
            norm = re.sub(r"\s{1,4}", "", raw)
            if _POSITIVE.match(norm):
                result = "positive" if not norm.startswith("++") else f"positive ({norm})"
            elif _NEGATIVE.match(norm):
                result = "negative"
            elif raw in ("sent", "requested", "pending", "awaited"):
                result = "requested, no result"
            else:
                result = st.text[r.start(1) : r.end(1)].strip()
            out.append(
                {
                    "name": t.name,
                    "result": result,
                    "text": st.text[m.start() : r.end()].strip(),
                    "spans": [[m.start(), r.end()]],
                }
            )
            st.understand(m.start(), r.end())
    out.sort(key=lambda x: x["spans"][0][0])
    st.fields["tests"] = out[:MAX_ITEMS]


# ---------------------------------------------------------------- pregnancy


def _pregnancy(st: _State) -> None:
    low = st.low
    yes: list[tuple[int, int]] = []
    no: list[tuple[int, int]] = []
    weeks: tuple[int, int, int] | None = None
    for m in _NOT_PREGNANT.finditer(low):
        no.append((m.start(), m.end()))
    for m in _PREGNANT.finditer(low):
        if any(s <= m.start() < e for s, e in no):
            continue
        if _in_question(low, m.start()):
            continue
        yes.append((m.start(), m.end()))
    for g in st.gestation:
        yes.append((g[1], g[2]))
        if weeks is None:
            weeks = g
    for m in _IN_LABOUR.finditer(low):
        yes.append((m.start(), m.end()))
    for t in st.fields["tests"]:
        if t["name"] == "Urine pregnancy test":
            span = (t["spans"][0][0], t["spans"][0][1])
            if t["result"] == "positive":
                yes.append(span)
            elif t["result"] == "negative":
                no.append(span)
    if yes and no:
        st.conflicts.append("pregnancy")
        return
    if yes:
        spans = sorted({s for s in yes})
        value: dict[str, Any] = {"status": "pregnant"}
        if weeks is not None:
            value["gestation_weeks"] = weeks[0]
        st.fields["pregnancy"] = {"value": value, "spans": [list(s) for s in spans]}
        for s, e in yes:
            if low[s:e].strip().startswith("pregnant") or "labo" in low[s:e]:
                st.take(s, e)
    elif no:
        st.fields["pregnancy"] = {
            "value": {"status": "not_pregnant"},
            "spans": [list(s) for s in sorted(set(no))],
        }
        for s, e in no:
            st.take(s, e)


def _gestation(st: _State) -> None:
    """Weeks of gestation ("32/40", "EGA 32 wks"), read before the vital signs so that
    "32/40" is never a blood pressure or a temperature."""
    for p in _GESTATION:
        for m in p.finditer(st.low):
            n = int(m.group(1))
            if 4 <= n <= 44 and st.free(m.start(), m.end()) and not _in_question(st.low, m.start()):
                st.gestation.append((n, m.start(), m.end()))
                st.understand(m.start(), m.end())


_TITLED_NAME = re.compile(
    r"\b(?:mrs|mr|miss|ms|dr|pt|patient|baby|master)\.?\s{0,4}\[name_redacted\]|\[name_redacted\]"
)


def _identifiers(st: _State) -> None:
    """A hidden name (and its title) is not clinical text: never placed in a field."""
    for m in _TITLED_NAME.finditer(st.low):
        st.understand(m.start(), m.end())


def _in_question(low: str, at: int) -> bool:
    """``at`` is inside a clause that asks something ("?pregnant", "is she pregnant?")."""
    s = max(low.rfind(c, 0, at) for c in ",;\n.") + 1
    ends = [i for i in (low.find(c, at) for c in ",;\n.") if i != -1]
    e = min(ends) if ends else len(low)
    return "?" in low[s:e]


# ---------------------------------------------------------------- allergies


def _allergies(st: _State) -> None:
    for m in _ALLERGY.finditer(st.low):
        if not st.free(m.start(), m.end()):
            continue
        if m.group(1):
            text = "No known drug allergies"
        else:
            text = "Allergic to " + st.text[m.start(2) : m.end(2)].strip()
        st.fields["allergies"].append({"text": text, "spans": [[m.start(), m.end()]]})
        st.understand(m.start(), m.end())


# ---------------------------------------------------------------- medications


def _medications(st: _State, clauses: list[_Clause]) -> None:
    low = st.low
    meds: list[dict[str, Any]] = []

    def drug_at(pos: int, limit: int) -> re.Match[str] | None:
        m = _DRUG.match(low, pos, limit)
        if m is None or m.group(1) in _MED_STOP or m.group(1) in st.lex.complaints:
            return None
        return m

    def add(m: re.Match[str]) -> None:
        meds.append(
            {"text": _expand(st, m.start(), m.end(), "medication"), "spans": [[m.start(), m.end()]]}
        )
        st.take(m.start(), m.end())

    for cue in _MED_CUE.finditer(low):
        if not st.free(cue.start(), cue.end()) or _in_question(low, cue.start()):
            continue
        if re.search(
            r"\b(?:not|no|never|stopped|off)\s{0,4}$", low[max(0, cue.start() - 8) : cue.start()]
        ):
            continue  # "not on ART": not a current medicine
        limit = _sentence_end(low, cue.end())
        m = drug_at(cue.end(), limit)
        if m is None:
            continue
        st.understand(cue.start(), cue.end())
        add(m)
        while True:
            j = _MED_JOIN.match(low, m.end(), limit)
            if j is None:
                break
            nxt = drug_at(j.end(), limit)
            if nxt is None or (
                j.group(0).strip() != "+" and not _DOSE_OR_FREQ.search(low, nxt.start(), nxt.end())
            ):
                break
            st.understand(j.start(), j.end())
            add(nxt)
            m = nxt
    for c in clauses:
        if c.line_section != "medication":
            continue
        s, e = _trim(low, c.start, c.end, st)
        if s >= e:
            continue
        m = drug_at(s, e)
        if m is not None:
            add(m)
            s2, e2 = _trim(low, m.end(), e, st)
            if s2 < e2:
                meds.append({"text": _expand(st, s2, e2, "medication"), "spans": [[s2, e2]]})
                st.take(s2, e2)
    meds.sort(key=lambda x: x["spans"][0][0])
    st.fields["medications"] = meds[:MAX_MEDICATIONS]


_DOSE_OR_FREQ = re.compile(r"\d|\b(?:od|bd|tds|qds|nocte|prn|stat|daily)\b")


def _sentence_end(low: str, pos: int) -> int:
    m = re.compile(r"\n|\.(?:\s|$)|;").search(low, pos)
    return m.start() if m else len(low)


# ---------------------------------------------------------------- the clause pass


def _clause_pass(st: _State, clauses: list[_Clause]) -> None:
    lex = st.lex
    low = st.low
    cues = sorted(lex.cues, key=len, reverse=True)
    cue_re = re.compile(
        r"(?<![a-z0-9/])(" + "|".join(re.escape(c) for c in cues) + r")(?![a-z0-9/])"
    )
    neg_re = re.compile(
        r"(?:and\s{1,4})?("
        + "|".join(re.escape(n) for n in sorted(lex.negation, key=len, reverse=True))
        + r")\b\s{0,4}"
    )
    neg_tail = re.compile(r"\s{1,4}(?:-\s{0,4}ve|neg|negative|absent|nil)\s{0,4}$")
    q_words = [q for q in lex.question if q != "?"]
    q_re = re.compile(r"(?:" + "|".join(q_words) + r")\b")
    f = st.fields
    sentence_section: dict[int, str] = {}
    last_complaint: dict[int, dict[str, Any]] = {}
    questions: list[tuple[int, int]] = []

    split: list[_Clause] = []
    for c in clauses:
        cut = next(
            (cm for cm in cue_re.finditer(low, c.start, c.end) if st.free(cm.start(), cm.end())),
            None,
        )
        if cut is not None and _trim(low, c.start, cut.start(), st)[0] < cut.start():
            split.append(_Clause(c.start, cut.start(), c.sentence, c.line_section))
            split.append(_Clause(cut.start(), c.end, c.sentence, c.line_section))
        else:
            split.append(c)
    for c in split:
        section = sentence_section.get(c.sentence) or c.line_section
        for cm in cue_re.finditer(low, c.start, c.end):
            if st.free(cm.start(), cm.end()):
                section = lex.cues[cm.group(1)]
                if section == "history" and _HPC.search(low, max(0, cm.start() - 24), cm.start()):
                    section = "complaint"  # "4 days hx of fever": the presenting history
                sentence_section[c.sentence] = section
                st.understand(cm.start(), cm.end())
                break
        for i in range(c.start, c.end):
            st.section_at[i] = section
        raw = low[c.start : c.end]
        # the question: a clause with "?", a question heading, or a question word first
        s, e = _trim(low, c.start, c.end, st)
        if s >= e and "?" not in raw:
            continue
        if section == "question" or "?" in raw or (s < e and q_re.match(low, s, e)):
            if raw.lstrip().startswith("?") or (s < e and q_re.match(low, s, e)):
                sentence_section[c.sentence] = "question"
            qs, qe = _trim(low, c.start, c.end, st, keep_q=True)
            if qs < qe:
                questions.append((qs, qe))
                st.take(qs, qe)
            continue
        # Pidgin and Nigerian English phrases
        for p in lex.phrases:
            for m in p.pattern.finditer(low, s, e):
                if not st.free(m.start(), m.end()):
                    continue
                st.understand(m.start(), m.end())
                written = st.text[m.start() : m.end()]
                if len(p.meanings) > 1:
                    st.ambiguous.setdefault(
                        written.casefold(),
                        {
                            "text": written,
                            "meanings": list(p.meanings),
                            "span": [m.start(), m.end()],
                        },
                    )
                    text = written
                else:
                    text = f"{p.meanings[0][:1].upper()}{p.meanings[0][1:]} ({written})"
                item: dict[str, Any] = {"text": text, "spans": [[m.start(), m.end()]]}
                if p.kind == "negative":
                    f["negatives"].append(item)
                else:
                    f["complaints"].append(item)
                    last_complaint[c.sentence] = item
        s, e = _trim(low, c.start, c.end, st)
        # duration
        dur: dict[str, Any] | None = None
        for dm in _DURATION.finditer(low, s, e):
            if st.free(dm.start(), dm.end()):
                dur = _duration(st, dm)
                st.understand(dm.start(), dm.end())
                break
        s, e = _trim(low, c.start, c.end, st)
        if s >= e:
            if dur is not None:
                prev = last_complaint.get(c.sentence)
                if prev is not None and "duration" not in prev:
                    _attach(prev, dur)
                else:
                    f["unplaced"].append({"text": dur["text"], "spans": [dur["span"]]})
            continue
        # pertinent negatives
        nm = neg_re.match(low, s, e)
        tail = neg_tail.search(low, s, e)
        if nm or (tail and section not in ("test",)):
            if nm:
                st.understand(nm.start(), nm.end())
                ns, ne = nm.end(), e
            else:
                assert tail is not None
                st.understand(tail.start(), tail.end())
                ns, ne = s, tail.start()
            for part_s, part_e in _split_or(low, ns, ne):
                ps, pe = _trim(low, part_s, part_e, st)
                if ps < pe:
                    f["negatives"].append(
                        {"text": _expand(st, ps, pe, "complaint"), "spans": [[ps, pe]]}
                    )
                    st.take(ps, pe)
            continue
        kind = _kind(st, section, s, e)
        if kind is None:
            segs = _free_segments(st, s, e)
            if segs:
                f["unplaced"].append(
                    {
                        "text": " ".join(st.text[a:b].strip() for a, b in segs),
                        "spans": [[a, b] for a, b in segs],
                    }
                )
            st.take(s, e)
            continue
        target = {
            "complaint": "complaints",
            "history": "history",
            "finding": "findings",
            "medication": "medications",
            "allergy": "allergies",
            "test": "unplaced",
        }[kind]
        segs = _free_segments(st, s, e) or [(s, e)]
        item = {
            "text": " ".join(_expand(st, a, b, kind) for a, b in segs),
            "spans": [[a, b] for a, b in segs],
        }
        item["text"] = item["text"][:1].upper() + item["text"][1:]
        st.take(s, e)
        if kind == "complaint":
            if dur is not None:
                _attach(item, dur)
            last_complaint[c.sentence] = item
        elif dur is not None:
            item["text"] += " " + dur["text"]
            item["spans"].append(dur["span"])
        f[target].append(item)

    if questions:
        text = " ".join(_expand(st, s, e, "question") for s, e in questions)
        f["question"] = {"text": text, "spans": [[s, e] for s, e in questions]}
    f["complaints"] = f["complaints"][:MAX_COMPLAINTS]
    for k in ("findings", "history", "negatives", "unplaced", "allergies"):
        f[k] = f[k][:MAX_ITEMS]


def _free_segments(st: _State, s: int, e: int) -> list[tuple[int, int]]:
    out: list[tuple[int, int]] = []
    i = s
    while i < e:
        while i < e and (st.used[i] or st.low[i].isspace()):
            i += 1
        j = i
        while j < e and not st.used[j]:
            j += 1
        a, b = _trim(st.low, i, j, st)
        if a < b and re.search(r"[a-z0-9]", st.low[a:b]):
            out.append((a, b))
        i = j
    return out


_HPC = re.compile(
    r"(?:\d+\s{0,4}(?:/\s{0,4}\d+|days?|dys?|weeks?|wks?|months?|hrs?|hours?)|x\s{0,4}\d+/\d+)\s{0,4}(?:'s)?\s{0,4}$"
)


def _kind(st: _State, section: str | None, s: int, e: int) -> str | None:
    if section in ("complaint", "history", "finding", "medication", "allergy", "test"):
        return section
    words = _WORD.findall(st.low[s:e])
    if any(w in st.lex.findings for w in words) or re.search(
        r"\b(?:tender|tenderness|guarding)\b", st.low[s:e]
    ):
        return "finding"
    if any(w in st.lex.complaints for w in words):
        return "complaint"
    for w in words:
        lk = st.lex.lookup(w, "complaint")
        if lk is not None and not lk.ambiguous and "complaint" in st.lex.abbreviations.get(w, {}):
            return "complaint"
    for w in words:
        entry = st.lex.abbreviations.get(w, {})
        if "history" in entry:
            return "history"
    if any(w in st.lex.history_words for w in words):
        return "history"
    if _GPAL.search(st.low, s, e):
        return "history"
    return None


def _split_or(low: str, s: int, e: int) -> Iterator[tuple[int, int]]:
    cur = s
    for m in re.finditer(r"\s{1,4}(?:or|nor|and)\s{1,4}|/(?![a-z]/)", low[s:e]):
        yield cur, s + m.start()
        cur = s + m.end()
    yield cur, e


def _trim(low: str, s: int, e: int, st: _State, keep_q: bool = False) -> tuple[int, int]:
    """The clause's free text, without consumed edges, spaces and joining punctuation."""
    junk = " \t\r\n,;:.-+&*•>()" + ("" if keep_q else "?")
    while s < e and (st.used[s] or low[s] in junk):
        s += 1
    while e > s and (st.used[e - 1] or low[e - 1] in junk):
        e -= 1
    # a clause that is only joining words is empty
    if s < e and re.fullmatch(
        r"(?:nil|nothing|nad)(?: (?:of note|significant|else))?|nad", low[s:e]
    ):
        return e, e
    if s < e and re.fullmatch(
        r"(?:and|with|also|plus|then|now|pt|patient|the|a|an|has|had|is|was)(?:\s{1,4}(?:and|with|also|plus|then|now|the|a|an|has|had|is|was))*",
        low[s:e],
    ):
        return e, e
    return s, e


def _duration(st: _State, m: re.Match[str]) -> dict[str, Any]:
    g = m.groups()
    text = st.text[m.start() : m.end()].strip()
    if g[0] is not None:
        return {
            "value": int(g[0]),
            "unit": _DURATION_UNITS[g[1]],
            "text": text,
            "span": [m.start(), m.end()],
        }
    if g[2] is not None:
        n = int(g[2]) if g[2].isdigit() else _WORDNUM[g[2]]
        return {"value": n, "unit": _unit(g[3]), "text": text, "span": [m.start(), m.end()]}
    if g[4] is not None:
        return {"value": int(g[4]), "unit": _unit(g[5]), "text": text, "span": [m.start(), m.end()]}
    return {"value": None, "unit": None, "text": text, "span": [m.start(), m.end()]}


def _unit(u: str) -> str:
    u = u.casefold()
    if u.startswith(("d",)):
        return "day"
    if u.startswith("w"):
        return "week"
    if u.startswith("mo"):
        return "month"
    if u.startswith("h"):
        return "hour"
    return "year"


def _attach(item: dict[str, Any], dur: dict[str, Any]) -> None:
    item["duration"] = {"value": dur["value"], "unit": dur["unit"], "text": dur["text"]}
    if dur["value"] is not None and dur["text"].casefold().startswith("x"):
        unit = dur["unit"] + ("s" if dur["value"] != 1 else "")
        item["text"] += f" for {dur['value']} {unit} ({dur['text']})"
    else:
        item["text"] += f" {dur['text']}"
    item["spans"].append(dur["span"])


# ---------------------------------------------------------------- abbreviations


def _expand(st: _State, s: int, e: int, section: str | None) -> str:
    """The span as written, each unambiguous lexicon token followed by its meaning:
    "Headache (HA)"; an ambiguous one kept as written and listed."""
    text = st.text
    out: list[str] = []
    pos = s
    for m in _TOKEN.finditer(text, s, e):
        tok = m.group(0)
        key = tok.casefold()
        lk = st.lex.lookup(key, section)
        if lk is None:
            continue
        if lk.ambiguous:
            st.ambiguous.setdefault(
                key, {"text": tok, "meanings": list(lk.meanings), "span": [m.start(), m.end()]}
            )
            continue
        meaning = lk.meanings[0]
        if meaning.casefold() == key:
            continue
        out.append(text[pos : m.start()])
        if key in re.findall(r"[a-z0-9/&\-]+", meaning.casefold()):
            out.append(f"{tok} ({meaning})")
        else:
            out.append(f"{meaning} ({tok})")
        st.expanded.setdefault(key, {"text": tok, "meaning": meaning, "span": [m.start(), m.end()]})
        pos = m.end()
    out.append(text[pos:e])
    joined = " ".join("".join(out).split())
    return joined[:1].upper() + joined[1:] if joined else joined


_ABBREV_SHAPE = re.compile(r"^(?:[A-Z][A-Z0-9]{1,5}|[A-Za-z]{1,4}(?:/[A-Za-z]{1,4})+)$")


def _english() -> frozenset[str]:
    return ng_pii.gazetteer().known


def _unread(st: _State) -> None:
    """List shorthand MHAI can't read: not in the lexicon, not a known word."""
    text = st.text
    letters = [c for c in text if c.isalpha()]
    shouting = bool(letters) and sum(c.isupper() for c in letters) / len(letters) > 0.6
    english = _english()
    tests = [t.pattern for t in st.lex.tests]
    for m in _TOKEN.finditer(text):
        tok = m.group(0)
        key = tok.casefold()
        if all(st.understood[m.start() : m.end()]):
            continue
        if "_redacted" in key or key in st.unread or key in st.ambiguous or key in st.expanded:
            continue
        if (
            key in st.lex.known
            or key in st.lex.negation
            or key in st.lex.complaints
            or key in st.lex.findings
        ):
            continue
        if _GPAL.fullmatch(key) or re.fullmatch(r"x\d+|\d.*", key):
            continue
        if any(t.fullmatch(key) for t in tests):
            continue
        lk = st.lex.lookup(
            key, st.section_at[m.start()] if m.start() < len(st.section_at) else None
        )
        if lk is not None:
            if lk.ambiguous:
                st.ambiguous[key] = {
                    "text": tok,
                    "meanings": list(lk.meanings),
                    "span": [m.start(), m.end()],
                }
            continue
        if key in st.lex.abbreviations:
            continue
        shaped = bool(_ABBREV_SHAPE.match(tok)) and not shouting
        short_unknown = (
            tok.isalpha()
            and 2 <= len(tok) <= 4
            and key not in english
            and (tok.islower() or shouting)
        )
        if shaped and key in english and not tok.isupper():
            shaped = False
        if shaped or short_unknown:
            st.unread[key] = {"text": tok, "span": [m.start(), m.end()], "reason": "unknown"}


# ---------------------------------------------------------------- provenance (§5.5)

_FORMAT_WORDS = frozenset(
    "for day days week weeks month months hour hours year years allergic to no known drug "
    "allergies".split()
)


def _prove(st: _State) -> int:
    """Drop any value its spans can't support; return how many were dropped."""
    meanings = st.lex.meaning_words()
    low = st.low
    dropped = 0

    def ok(text: str, spans: list[list[int]]) -> bool:
        if not spans:
            return False
        src = ""
        for s, e in spans:
            if not (0 <= s < e <= len(low)):
                return False
            src += " " + low[s:e]
        src_words = set(_WORD.findall(src)) | set(re.findall(r"[a-z0-9]+", src))
        for w in re.findall(r"[a-z0-9]+(?:\.[0-9]+)?", _lower(text)):
            if w in src_words or w in src or w in meanings or w in _FORMAT_WORDS:
                continue
            if w.isdigit() and w in src:
                continue
            return False
        return True

    f = st.fields
    for key in (
        "complaints",
        "findings",
        "history",
        "medications",
        "allergies",
        "negatives",
        "unplaced",
        "tests",
    ):
        kept = []
        for item in f[key]:
            text = item["text"] if key != "tests" else item["text"]
            if ok(text, item["spans"]):
                kept.append(item)
            else:
                dropped += 1
        f[key] = kept
    for key in ("question",):
        if f[key] is not None and not ok(f[key]["text"], f[key]["spans"]):
            f[key] = None
            dropped += 1
    vitals: dict[str, Any] = {}
    for k, v in f["vitals"].items():
        if ok(v["raw"], v["spans"]):
            vitals[k] = v
        else:
            dropped += 1
    f["vitals"] = vitals
    age = f["age"]
    if age is not None:
        n = [v for k, v in age["value"].items() if k != "years"] or [age["value"]["years"]]
        if not ok(str(n[0]), age["spans"]):
            f["age"] = None
            dropped += 1
    return dropped
