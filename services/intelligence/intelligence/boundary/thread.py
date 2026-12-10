"""A turn's thread: what the run_query job knows of a consultation's earlier turns
(interactive consultations design 2026-12-01 §7.1-§7.5, §7.8, §8).

Pure functions over what ``jobs_repo.read_thread`` read under RLS by the claimed row's
``thread_id`` (never an id from the message). Nothing here reads the database, calls a
model or logs text.

* :class:`EarlierTurn` is one earlier turn. Of an answer it keeps only what may ever become
  context: the claims that passed (``citation_checks`` with action PASS) and the cited
  chunk ids, and only when the stored decision is PASS or REGENERATE
  (:func:`answer_context`). An escalated turn's draft, though shown to the clinician
  labelled, is never context (§5.4, T17): its response text is never read at all, and its
  claims and citations are dropped here, by the stored decision.
* :func:`build` makes the cumulative case (§7.2): the root's (masked) patient data
  overlaid by each clarification's values in turn order (a later value wins; the earlier
  ones stay in a history line), the clinician's own words of every turn for the escalation
  guard, the flattened question for a model without ``thread-v1`` (§8: the root
  question, the earlier follow-up questions within their 1,200-token budget, oldest
  dropped first, this turn's, the details added; never an earlier answer), the retrieval
  query (§7.8), the case's size against §7.4's budgets, and the codes already asked or marked "Not available" (never asked again).
* :class:`ThreadPrompt` and :func:`fit` are the ``thread-v1`` block (§7.3, §7.4, §8), for a
  model whose answer profile declares it: earlier answers only as their claims that
  passed, neutralised like chunk text with their ``[KB#...]`` tags stripped, under a
  heading that says they are not evidence; an escalated turn gives only its question; the
  block is held to its budget by dropping the oldest entries first.
* :func:`precheck` is the guard pre-check's decision (§7.5): ask for details
  (``needs_info``), record the would-be codes (``shadow``), escalate ``clarify_limit`` or
  carry on.

Clarification answers reach the guard as their structured keys in the case (typed and
bounded by the catalogue), never as rendered words: a label such as "Pregnancy status: Not
pregnant" must not read as a pregnancy. The model's prompt gets the catalogue's wording.
"""

from __future__ import annotations

import json
import math
import re
from collections.abc import Mapping, Sequence
from dataclasses import dataclass, field
from typing import TYPE_CHECKING, Any

if TYPE_CHECKING:
    from intelligence.guardrails.clarify import Catalogue

QUESTION = "question"
FOLLOW_UP = "follow_up"
CLARIFICATION = "clarification"
TURN_KINDS = frozenset({QUESTION, FOLLOW_UP, CLARIFICATION})
# The interactive positions (00069), and those that may ask the clinician for details.
POSITIONS = frozenset({"off", "shadow", "clarify", "clarify_and_follow_ups"})
ASKING = frozenset({"clarify", "clarify_and_follow_ups"})
# The decisions whose answer may ever be context; an ESCALATE (or anything else) never.
CONTEXT_DECISIONS = frozenset({"PASS", "REGENERATE"})
# At most this many turns in a thread (00069: turn_no <= 20).
MAX_TURNS = 21
MAX_CLAIMS = 50
MAX_CITED = 50
_CHUNK_ID = re.compile(r"[A-Za-z0-9#_.:\-]{1,16}")
_CODE = re.compile(r"[a-z][a-z0-9_]{0,63}")
# The cumulative case's budget (§7.4): 600 tokens, counted at 3 characters a token when
# the route offers no tokenizer (none does yet). Over it, the turn escalates
# context_overflow; the case is never trimmed.
CASE_BUDGET_TOKENS = 600
CHARS_PER_TOKEN = 3
# The retrieval query's limit: what the reference library's pre-filter reads
# (kb_repo.MAX_QUESTION_CHARS).
RETRIEVAL_QUERY_CHARS = 2000
FOLLOW_UP_PREFIX = "Follow-up: "
EARLIER_FOLLOW_UP_PREFIX = "Earlier follow-up: "
# The patient's history counted in a turn's budget (§7.4): at most this many characters.
# The flattened prompt never shows the history, and the guard still reads all of it (a
# pregnancy in the history still counts); only the budget's count is capped. Symptoms,
# values and clarification answers are always counted whole.
HISTORY_BUDGET_CHARS = 600
# Prompt markers a clinician's words may not forge in a turn's prompt (§7.3, IC4): the
# words are kept, the marker defused (the colon becomes " -", the case lowered).
_MARKERS = re.compile(
    r"(?im)\b(retrieved clinical evidence|clinical query|consultation so far|triage|answer"
    r"|need info|earlier follow-up|follow-up|details added|earlier values|not available|case"
    r"|step \d+(?: - [a-z]+)?|[qa]\d+(?: \(checked statements\))?)"
    # A heading may carry a bracketed part before its colon, as the thread block's own
    # does ("CONSULTATION SO FAR (context from this consultation, ...):").
    r"(\s*\([^()\n]{0,300}\))?\s*:"
)
# The earlier follow-ups' budget (§7.4's thread block): the flattened question carries
# the earlier follow-up questions (never an answer) within it, oldest dropped first.
THREAD_BUDGET_TOKENS = 1200
# The whole question a turn's model is asked (§7.4): the root question (400), this turn's
# (350), the earlier follow-ups (1,200) and the cumulative case (600).
PROMPT_BUDGET_TOKENS = 400 + 350 + THREAD_BUDGET_TOKENS + CASE_BUDGET_TOKENS
DETAILS_PREFIX = "Details added: "
NOT_AVAILABLE_PREFIX = "Not available: "
EARLIER_PREFIX = "Earlier values: "


class ThreadUnreadable(Exception):
    """The earlier turns can't be read as a thread (a gap, no root): the turn is never
    answered without its thread (it fails unavailable, and is retried as any job)."""


@dataclass(frozen=True)
class EarlierTurn:
    """One earlier turn of the claimed turn's thread. Text fields stay out of repr."""

    turn_no: int
    kind: str
    question: str = field(repr=False)
    patient_data: Any = field(repr=False)
    status: str = ""
    outcome: str | None = None
    decision: str | None = None
    guard_reasons: tuple[str, ...] = ()
    # Only a PASS or REGENERATE answer's: the claims that passed, and its cited chunk ids.
    claims: tuple[str, ...] = field(default=(), repr=False)
    cited_chunk_ids: tuple[str, ...] = ()
    # The codes this turn asked for (a clarifications row), in order.
    asked_codes: tuple[str, ...] = ()
    # Its text was deleted 24 hours after its answer (core migration 00071).
    text_purged: bool = False


def answer_context(
    decision: Any, report: Any, citations: Any
) -> tuple[tuple[str, ...], tuple[str, ...]]:
    """(claims that passed, cited chunk ids) of an earlier answer, by its stored decision:
    an ESCALATE (or unknown, or no decision) gives nothing, whatever its draft holds."""
    if decision not in CONTEXT_DECISIONS:
        return (), ()
    claims: list[str] = []
    checks = report.get("citation_checks") if isinstance(report, Mapping) else None
    for c in checks if isinstance(checks, list) else ():
        if isinstance(c, Mapping) and c.get("action") == "PASS":
            text = c.get("claim_text")
            if isinstance(text, str) and text.strip() and len(claims) < MAX_CLAIMS:
                # IC6 (§7.3): never with a [KB#...] tag or a prompt marker.
                claims.append(clean_claim(text))
    cited = tuple(
        dict.fromkeys(
            c
            for c in (citations if isinstance(citations, list) else ())
            if isinstance(c, str) and _CHUNK_ID.fullmatch(c)
        )
    )[:MAX_CITED]
    return tuple(claims), cited


def clean_claim(text: str) -> str:
    """An earlier claim as it may ever appear in a prompt (§7.3, IC6): its [KB#...] tags
    stripped, then neutralised like chunk text (no forged tag or prompt marker), on one
    line."""
    from intelligence.knowledge_base.kb_builder import neutralise_chunk_text, strip_citation_tags

    return " ".join(neutralise_chunk_text(strip_citation_tags(str(text))).split())


def chars_tokens(text: str) -> int:
    """Tokens at 3 characters a token (conservative)."""
    return math.ceil(len(text) / CHARS_PER_TOKEN)


def defuse(text: str) -> str:
    """Clinician text as it may appear in a turn's prompt (IC4, T22): the prompt-marker
    part of neutralise_chunk_text (no "<<"/">>", no "KB#" tag), and a line that would
    read as one of the prompt's own headings ("CLINICAL QUERY:", "RETRIEVED CLINICAL
    EVIDENCE:", "CONSULTATION SO FAR", "Follow-up:", ...) loses its colon and capitals.
    The words stay."""
    from intelligence.knowledge_base.kb_builder import neutralise_chunk_text

    out = neutralise_chunk_text(str(text))
    return _MARKERS.sub(lambda m: m.group(1).lower() + (m.group(2) or "").lower() + " -", out)


def budget_view(patient: Mapping[str, Any]) -> dict[str, Any]:
    """The patient data as a turn's budget counts it: the history capped at
    HISTORY_BUDGET_CHARS, everything else whole."""
    view = dict(patient)
    history = view.get("medical_history")
    if isinstance(history, str) and len(history) > HISTORY_BUDGET_CHARS:
        view["medical_history"] = history[:HISTORY_BUDGET_CHARS]
    return view


def _data_tokens(patient: Mapping[str, Any]) -> int:
    return chars_tokens(
        json.dumps(budget_view(patient), ensure_ascii=False, sort_keys=True, default=str)
    )


def codes(raw: Any) -> tuple[str, ...]:
    """A list of closed codes (reason or catalogue codes): strings of the code form only."""
    if not isinstance(raw, list):
        return ()
    return tuple(dict.fromkeys(c for c in raw if isinstance(c, str) and _CODE.fullmatch(c)))


def check(turns: Sequence[EarlierTurn], turn_no: int) -> None:
    """The earlier turns are exactly turns 0 .. turn_no - 1, the first a question and the
    rest follow-ups or clarifications, none with its text deleted (core closes such a
    consultation; a follow-up is never answered without the turns it builds on). Raises
    :class:`ThreadUnreadable` otherwise."""
    if turn_no < 1 or turn_no >= MAX_TURNS or len(turns) != turn_no:
        raise ThreadUnreadable("gap")
    for i, t in enumerate(turns):
        if t.turn_no != i or t.kind not in TURN_KINDS or (t.kind == QUESTION) != (i == 0):
            raise ThreadUnreadable("order")
        if t.text_purged:
            raise ThreadUnreadable("purged")


def sticky_red_flag(turns: Sequence[EarlierTurn]) -> bool:
    """An earlier turn escalated with a red flag (§7.8): this turn escalates red_flag too."""
    return any(t.decision == "ESCALATE" and "red_flag" in t.guard_reasons for t in turns)


# The thread-v1 block (§7.4, §8): its heading and budget; at most MAX_EARLIER_CLAIMS
# earlier claims are compared with an answer (§7.8).
THREAD_HEADER = (
    "CONSULTATION SO FAR (context from this consultation, not evidence; do not cite it):"
)
MAX_EARLIER_CLAIMS = 20


@dataclass(frozen=True)
class ThreadEntry:
    """One earlier turn in the thread-v1 block: its question, and the claims of its answer
    that passed (none for an escalated, failed or asking turn). Text stays out of repr."""

    turn_no: int
    question: str = field(repr=False)
    claims: tuple[str, ...] = field(default=(), repr=False)


@dataclass(frozen=True)
class ThreadPrompt:
    """What a thread-v1 model is asked: the case line, the earlier turns, and this turn's
    question (the CLINICAL QUERY)."""

    case_line: str = field(repr=False)
    entries: tuple[ThreadEntry, ...] = field(repr=False)
    question: str = field(repr=False)


def render(case_line: str, entries: Sequence[ThreadEntry], keep: Sequence[Sequence[bool]]) -> str:
    """The block, with entry i's question shown when keep[i][0] and its claims when
    keep[i][1]."""
    lines = [THREAD_HEADER]
    if case_line:
        lines.append(f"Case: {case_line}")
    for e, (q, a) in zip(entries, keep, strict=True):
        if q:
            lines.append(f"Q{e.turn_no}: {e.question}")
        if a and e.claims:
            claims = " ".join(f"{i}. {c}" for i, c in enumerate(e.claims, 1))
            lines.append(f"A{e.turn_no} (checked statements): {claims}")
    return "\n".join(lines)


def fit(prompt: ThreadPrompt, count: Any = None, budget: int | None = None) -> tuple[str, int]:
    """(the thread-v1 block within its budget, the number of earlier turns trimmed).
    Oldest first (§7.4): an earlier answer's claims go before the question they answered;
    the most recent turn is kept whole, and so is the first question (Q0, the
    consultation's own question: §7.4 never trims it; only its answer's claims may go).
    count(text) gives the route's tokens (None or a failure: 3 characters a token)."""
    limit = THREAD_BUDGET_TOKENS if budget is None else budget

    def tokens(text: str) -> int:
        try:
            n = count(text) if count is not None else None
        except Exception:
            n = None
        return n if isinstance(n, int) and n >= 0 else chars_tokens(text)

    entries = prompt.entries
    keep = [[True, True] for _ in entries]
    trimmed: set[int] = set()

    def measured() -> int:
        # The first question has its own allowance (§7.4's root question, 400), outside
        # the thread block's budget: it is never trimmed, so it isn't counted here.
        counted = [list(k) for k in keep]
        if counted:
            counted[0][0] = False
        return tokens(render(prompt.case_line, entries, counted))

    while measured() > limit:
        older = range(len(entries) - 1)
        i = next((j for j in older if keep[j][1] and entries[j].claims), None)
        if i is not None:
            keep[i][1] = False
        else:
            # Questions from the second on: the first question always stays.
            i = next((j for j in older if j > 0 and keep[j][0]), None)
            if i is None:
                break  # only the first question and the most recent turn are left
            keep[i][0] = False
        trimmed.add(i)
    return render(prompt.case_line, entries, keep), len(trimmed)


@dataclass(frozen=True)
class Case:
    """The cumulative case of one turn. guard_text and the prompt are masked text."""

    # The clinician's own words of every turn (root, then each follow-up), for the guard.
    guard_text: Any = field(repr=False)
    # The question the model is asked (the flattened format, §8). For a root, the masked
    # question as it was (unchanged: a cloud route needs its tagged type).
    prompt_question: Any = field(repr=False)
    # The root's masked patient data overlaid by every clarification's values.
    patient: dict[str, Any] = field(repr=False)
    # The case additions in the catalogue's wording, with the history of changed values.
    additions_text: str = field(default="", repr=False)
    # None for a root (the masked question is the query, as before).
    retrieval_query: str | None = field(default=None, repr=False)
    asked_codes: frozenset[str] = frozenset()
    unavailable: frozenset[str] = frozenset()
    rounds_used: int = 0
    sticky_red_flag: bool = False
    # The previous answered turn's cited chunks (candidates for this turn's retrieval).
    previous_cited: tuple[str, ...] = ()
    # The thread-v1 block's parts (None for a root).
    thread: ThreadPrompt | None = field(default=None, repr=False)
    # The earlier answers' claims that passed, oldest first (at most MAX_EARLIER_CLAIMS,
    # the most recent): what changed_from_earlier compares this answer with (§7.8).
    earlier_claims: tuple[str, ...] = field(default=(), repr=False)

    # How many earlier follow-ups the budget dropped from the flattened question.
    earlier_dropped: int = 0

    def case_tokens(self) -> int:
        """The cumulative case's size in tokens (3 characters a token): the patient data
        (the root's, overlaid by the details added; the history capped, budget_view) and
        the details' wording."""
        return _data_tokens(self.patient) + chars_tokens(self.additions_text)

    def prompt_tokens(self) -> int:
        """The whole question the model is asked (root question, earlier follow-ups, this
        turn's question, details added) plus the patient data (budget_view)."""
        return chars_tokens(str(self.prompt_question)) + _data_tokens(self.patient)

    def over_budget(self) -> bool:
        """§7.4: the case over its budget, or the whole prompt over §7.4's (the case is
        never trimmed: the turn escalates context_overflow)."""
        return (
            self.case_tokens() > CASE_BUDGET_TOKENS or self.prompt_tokens() > PROMPT_BUDGET_TOKENS
        )


def _clarification_values(
    catalogue: Catalogue, stored: Any
) -> tuple[dict[str, dict[str, Any]], tuple[str, ...]]:
    data = stored if isinstance(stored, Mapping) else {}
    return catalogue.additions(data), catalogue.unavailable(data)


def build(
    *,
    turn_no: int,
    kind: str,
    texts: Mapping[int, Any],
    root_patient: Mapping[str, Any],
    turns: Sequence[EarlierTurn],
    current_data: Any,
    catalogue: Catalogue,
) -> Case:
    """The cumulative case of turn ``turn_no`` (of kind ``kind``).

    ``texts`` are the masked clinician-written questions by turn number: the root's and
    every follow-up's (this turn's too, when it is a follow-up). ``root_patient`` is the
    root's masked patient data; ``current_data`` is this turn's own stored patient data
    (a clarification's answers; a follow-up has none)."""
    if turn_no == 0:
        q = texts[0]
        return Case(guard_text=q, prompt_question=q, patient=dict(root_patient))
    check(turns, turn_no)
    patient: dict[str, Any] = dict(root_patient)
    asked: set[str] = set()
    unavailable: list[str] = []
    rounds = 0
    # Each answered code's renderings, in the order first answered: (turn, text).
    rendered: dict[str, list[tuple[int, str]]] = {}
    clarifications: list[tuple[int, Any]] = []
    for t in turns:
        if t.asked_codes:
            rounds += 1
            asked.update(t.asked_codes)
        if t.kind == CLARIFICATION:
            clarifications.append((t.turn_no, t.patient_data))
    if kind == CLARIFICATION:
        clarifications.append((turn_no, current_data))
    terms: list[str] = []
    for n, stored in clarifications:
        values, gone = _clarification_values(catalogue, stored)
        for code, vals in values.items():
            patient.update(vals)  # a later value wins
            text = catalogue.render(code, vals)
            if text is not None:
                rendered.setdefault(code, []).append((n, text))
            terms.extend(catalogue.terms(code, vals))
        unavailable.extend(c for c in gone if c not in unavailable)

    follow_ups = [t.turn_no for t in turns if t.kind == FOLLOW_UP]
    if kind == FOLLOW_UP:
        follow_ups.append(turn_no)
    guard_parts = [str(texts[0]), *(str(texts[n]) for n in follow_ups if n in texts)]
    # The question this turn answers: its own, or (a clarification) the latest earlier
    # turn that asked one.
    answered = (
        turn_no
        if kind == FOLLOW_UP
        else max((t.turn_no for t in turns if t.kind != CLARIFICATION), default=0)
    )
    additions: list[str] = []
    history: list[str] = []
    for _code, seen in rendered.items():
        additions.append(seen[-1][1])
        if len({text for _, text in seen}) > 1:
            history.append(", ".join(f"{text} (turn {n})" for n, text in seen[:-1]))
    add_lines: list[str] = []
    if additions:
        add_lines.append(DETAILS_PREFIX + "; ".join(additions))
    if history:
        add_lines.append(EARLIER_PREFIX + "; ".join(history))
    labels = [e.label for c in unavailable if (e := catalogue.entry(c)) is not None]
    if labels:
        add_lines.append(NOT_AVAILABLE_PREFIX + "; ".join(labels))
    additions_text = "\n".join(add_lines)
    # The clinician's words as the prompt shows them: defused (IC4).
    root_line = defuse(str(texts[0]))
    this_line = (
        FOLLOW_UP_PREFIX + defuse(str(texts[answered]))
        if answered != 0 and answered in texts
        else ""
    )
    # The earlier follow-up questions (never an answer or a draft), oldest first, within
    # the thread budget and what the whole prompt has left after the root question, this
    # turn's question, the details and the patient data: the oldest are dropped first
    # (§7.4). Those are never dropped.
    earlier = [str(texts[n]) for n in follow_ups if n != answered and n in texts]
    fixed = chars_tokens(
        "\n\n".join(x for x in (root_line, this_line, additions_text) if x)
    ) + _data_tokens(patient)
    room = min(THREAD_BUDGET_TOKENS, PROMPT_BUDGET_TOKENS - fixed)
    dropped = 0
    while earlier and chars_tokens(
        "\n\n".join(EARLIER_FOLLOW_UP_PREFIX + defuse(q) for q in earlier)
    ) > max(room, 0):
        earlier.pop(0)
        dropped += 1
    lines = [root_line, *(EARLIER_FOLLOW_UP_PREFIX + defuse(q) for q in earlier)]
    if this_line:
        lines.append(this_line)
    prompt = "\n\n".join([*lines, *([additions_text] if additions_text else [])])
    query_parts: list[str] = []
    if answered != 0 and answered in texts:
        query_parts.append(str(texts[answered]))
    query_parts.append(str(texts[0]))
    query_parts.extend(reversed(earlier))  # the most recent earlier follow-up first
    query_parts.extend(dict.fromkeys(terms))
    retrieval = " ".join(" ".join(query_parts).split())[:RETRIEVAL_QUERY_CHARS]
    previous = next(
        (t.cited_chunk_ids for t in reversed(turns) if t.decision in CONTEXT_DECISIONS), ()
    )
    entries = tuple(
        ThreadEntry(
            t.turn_no,
            defuse(str(texts[t.turn_no])),
            tuple(clean_claim(c) for c in t.claims) if t.decision in CONTEXT_DECISIONS else (),
        )
        for t in turns
        if t.kind != CLARIFICATION and t.turn_no != answered and t.turn_no in texts
    )
    answered_text = defuse(str(texts[answered]) if answered in texts else str(texts[0]))
    thread = ThreadPrompt(
        case_line="; ".join(additions_text.splitlines()),
        entries=entries,
        question=answered_text,
    )
    checked = tuple(c for t in turns if t.decision in CONTEXT_DECISIONS for c in t.claims)[
        -MAX_EARLIER_CLAIMS:
    ]
    return Case(
        guard_text="\n".join(guard_parts),
        prompt_question=prompt,
        patient=patient,
        additions_text=additions_text,
        retrieval_query=retrieval,
        asked_codes=frozenset(asked),
        unavailable=frozenset(unavailable),
        rounds_used=rounds,
        sticky_red_flag=sticky_red_flag(turns),
        previous_cited=tuple(previous),
        thread=thread,
        earlier_claims=checked,
        earlier_dropped=dropped,
    )


# ---------------------------------------------------------------- the guard pre-check

CONTINUE = "continue"
NEEDS_INFO = "needs_info"
CLARIFY_LIMIT = "clarify_limit"


@dataclass(frozen=True)
class PreCheck:
    """The pre-check's outcome: codes and rule ids only."""

    action: str = CONTINUE
    codes: tuple[str, ...] = ()
    rule_ids: tuple[str, ...] = ()
    shadow_codes: tuple[str, ...] = ()


def effective_position(position: str | None, *, cloud: bool) -> str:
    """The turn's stored position, read defensively (anything else is off), capped at
    shadow on a cloud route (§11: nothing interactive reaches a cloud prompt; the database
    caps it too)."""
    p = position if position in POSITIONS else "off"
    return "shadow" if cloud and p in ASKING else p


def precheck(
    verdict: Any,
    rules: Any,
    catalogue: Catalogue | None,
    case: Case,
    *,
    position: str | None,
    cloud: bool,
    rounds: int | None,
    items: int | None,
) -> PreCheck:
    """The guard pre-check's decision (§7.5) from the guard's verdict on the cumulative
    text and case, with no chunks (its dose-scope part is ignored here: it needs the
    answer's chunks, and runs later as before).

    * The position off (or none), the guard or catalogue unavailable, a red flag now or
      at an earlier turn: carry on (a red flag reaches a person, never a form).
    * Missing information only: each fired rule's codes, less those already asked or
      marked "Not available" in the thread. A rule left with no code can't be answered by
      a form: carry on (the guard escalates). Otherwise the codes, capped at the turn's
      items; shadow records them; clarify asks (rounds left) or escalates clarify_limit
      (rounds used up; a hospital with 0 rounds escalates as before)."""
    pos = effective_position(position, cloud=cloud)
    if pos == "off" or catalogue is None or rules is None:
        return PreCheck()
    reasons = tuple(getattr(verdict, "reasons", ()))
    # Only missing information asks: a red flag (now or earlier), a question MHAI does not
    # answer (outside_scope), a guard that can't run, or any other reason never does.
    # out_of_scope (a dose no chunk gives) is ignored here: it needs the answer's chunks.
    if case.sticky_red_flag or any(
        r not in ("missing_information", "out_of_scope") for r in reasons
    ):
        return PreCheck()
    missing = {m.id for m in rules.missing}
    fired = [r for r in getattr(verdict, "rule_ids", ()) if r in missing]
    if not fired:
        return PreCheck()
    done = case.asked_codes | case.unavailable
    wanted: list[str] = []
    for mapped in catalogue.codes_for(fired).values():
        left = [c for c in mapped if c not in done]
        if not left:
            return PreCheck()
        wanted.extend(c for c in left if c not in wanted)
    cap = items if isinstance(items, int) and 1 <= items <= 3 else 3
    chosen = tuple(wanted[:cap])
    if pos == "shadow":
        return PreCheck(shadow_codes=chosen)
    limit = rounds if isinstance(rounds, int) and rounds >= 0 else 0
    if case.rounds_used < limit:
        return PreCheck(NEEDS_INFO, chosen, tuple(fired))
    if limit > 0:
        return PreCheck(CLARIFY_LIMIT, (), tuple(fired))
    return PreCheck()


__all__ = [
    "HISTORY_BUDGET_CHARS",
    "budget_view",
    "defuse",
    "CASE_BUDGET_TOKENS",
    "PROMPT_BUDGET_TOKENS",
    "THREAD_BUDGET_TOKENS",
    "THREAD_HEADER",
    "ThreadEntry",
    "ThreadPrompt",
    "chars_tokens",
    "clean_claim",
    "fit",
    "render",
    "CLARIFICATION",
    "CLARIFY_LIMIT",
    "CONTEXT_DECISIONS",
    "CONTINUE",
    "FOLLOW_UP",
    "NEEDS_INFO",
    "QUESTION",
    "Case",
    "EarlierTurn",
    "PreCheck",
    "ThreadUnreadable",
    "answer_context",
    "build",
    "check",
    "codes",
    "effective_position",
    "precheck",
    "sticky_red_flag",
]
