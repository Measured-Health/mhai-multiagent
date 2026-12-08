"""The answer model's prompt, per model: how the CCA asks a trained ``cca`` model.

A trained model answers best when it is asked the way it was trained. The prompt is part
of the model's answer profile (:mod:`intelligence.agents.answer_profile`), so a format here
reaches only the models whose profile names it; every other model gets the default prompt
(``CitationForcingPairGenerator.SYSTEM_PROMPT_CITATION`` and the retriever's context),
unchanged.

:data:`STEPS_V1` is the format the ``gemma4-e4b-cca-v1`` adapter was trained and served
with (the researcher's serving code, reviewed as data, never imported or run):

* **System:** the citation system prompt (one sentence: cite every claim with
  ``[KB#XXXX]``), a blank line, then the step instruction (labels ASSESS, MANAGE, AVOID,
  DOSE, MONITOR, ADVISE, in that order; one sentence per line ending with its tag; reply
  only ``INSUFFICIENT EVIDENCE`` when the evidence doesn't answer).
* **User:** ``RETRIEVED CLINICAL EVIDENCE:`` then one ``[KB#id] text`` line per retrieved
  passage, in retrieval order, within a 3000-character budget (a passage that would pass
  the budget ends the list, except the first, which is cut to the budget so the model
  always sees one); a blank line, ``CLINICAL QUERY:`` and the question; a blank line and
  the answer-format reminder with its three-step example. No triage block: the model was
  never shown one.
* **Evidence order:** the CCA re-ranks the hybrid retriever's top :data:`RERANK_POOL`
  passages with a cross-encoder and keeps the top 5, best first (they are the passages an
  answer may cite, and the first fills most of the budget). Guideline passages run to
  2,500-3,000 characters, so the first passage is usually the only one the model sees; the
  hybrid retriever's first was often not the one that answers. A practice guideline's
  passage that is about as relevant as the best other one comes first
  (``kb_builder.GUIDELINE_BONUS``): guidelines outrank drug labels and leaflets. The
  retriever and the re-rank read the question with the form's words and their expansions
  (``knowledge_base.query_terms``); the model is still asked the question.
* **Generation:** greedy (the local route's settings), a repetition penalty of 1.05, and
  a stop at ``NOTE:`` (the adapter appends a boilerplate note, which is discarded).
* **A last line cut off by the token limit is dropped** (:func:`drop_cut_off_line`): the
  model copies its evidence at length and often runs into ``max_tokens`` mid-sentence. The
  fragment has no citation tag, so it could never be shown as supported; it made the whole
  answer REGENERATE. Only that fragment goes: every line that is shown is still verified,
  and a reply that is a single line is left alone (it fails its own checks as before).

The passages are neutralised as for every prompt (``neutralise_chunk_text``): a passage
can't forge a citation tag or a prompt marker. Nothing here logs a question or a passage.
"""

from __future__ import annotations

import re
from collections.abc import Sequence
from dataclasses import dataclass, field
from typing import Any

DEFAULT = "default"
STEPS_V1 = "steps-v1"
FORMATS = frozenset({DEFAULT, STEPS_V1})

EVIDENCE_HEADER = "RETRIEVED CLINICAL EVIDENCE:"
MAX_EVIDENCE_CHARS = 3000
# The hybrid retriever's candidates the CCA re-ranks for steps-v1 (kb_builder.rerank).
RERANK_POOL = 20

STEPS_V1_SYSTEM = (
    "You are a clinical decision support AI with access to a medical knowledge base. For EVERY "
    "clinical claim you make, you MUST cite the supporting evidence using [KB#XXXX] tags."
)
STEPS_V1_INSTRUCTION = (
    "Write the answer as a step-by-step clinical plan that a doctor could talk a patient through. "
    "Use only these step labels, in this order, and only the steps the evidence supports: "
    "ASSESS (what to check or confirm), MANAGE (what to do), AVOID (what not to use or do), DOSE "
    "(amounts and frequency), MONITOR (what to re-check and when), ADVISE (what to tell the "
    "patient: warning signs and when to seek help). Each line is one complete, plain sentence in "
    "your own words that answers the question, ending with the [KB#XXXX] tag of the evidence that "
    "supports it. Never copy headings, label sections or half sentences from the evidence. Never "
    "state a number that is not in the evidence. If the evidence does not answer the question, "
    "reply only: INSUFFICIENT EVIDENCE."
)
STEPS_V1_REMINDER = (
    "Answer in this format (example):\n"
    "ANSWER:\n"
    "STEP 1 - ASSESS: Check serum potassium and kidney function before starting treatment "
    "[KB#1234].\n"
    "STEP 2 - MANAGE: Reduce the diuretic dose or add potassium if the level is low [KB#1234].\n"
    "STEP 3 - ADVISE: Tell the patient to report muscle weakness, cramps or palpitations "
    "[KB#5678]."
)


# The example's own sentences, without their tags: a model that copies the example
# instead of answering (seen on the live server, 23 Nov 2026) must never have that
# copy count as an answer (hga_nli: such a claim is never supported).
STEPS_V1_EXAMPLE_SENTENCES = (
    "Check serum potassium and kidney function before starting treatment",
    "Reduce the diuretic dose or add potassium if the level is low",
    "Tell the patient to report muscle weakness, cramps or palpitations",
)


_TAG = re.compile(r"\[KB#(?:\d{4}|[1-9]\d{6})\]")
_SENTENCE_END = re.compile(r"[.!?][\"')\]]*\s*$")


def drop_cut_off_line(text: str) -> str:
    """``text`` without its last line when that line was cut off: no citation tag and no
    sentence end. Earlier lines, and a reply of one line, are never changed."""
    if not isinstance(text, str):
        return text
    lines = text.rstrip().split("\n")
    last = lines[-1]
    if len(lines) > 1 and not _TAG.search(last) and not _SENTENCE_END.search(last):
        return "\n".join(lines[:-1]).rstrip()
    return text


@dataclass(frozen=True)
class Prompt:
    """One prompt for the generator: the system and user messages, and the generation
    options the format needs (empty for the default: the generator's own settings)."""

    system: str
    user: str
    options: dict[str, Any] = field(default_factory=dict)


def format_evidence(passages: Sequence[tuple[str, str]], budget: int = MAX_EVIDENCE_CHARS) -> str:
    """The evidence block of :data:`STEPS_V1`: ``passages`` are (chunk id, neutralised text)
    in retrieval order."""
    lines, total = [EVIDENCE_HEADER], 0
    for chunk_id, text in passages:
        line = f"[{chunk_id}] {text}"
        if total + len(line) > budget:
            if total == 0:  # the model always sees one passage
                lines.append(line[:budget])
            break
        lines.append(line)
        total += len(line)
    return "\n".join(lines)


def with_context(prompt: Prompt, thread_block: str | None, system_extra: str | None) -> Prompt:
    """``prompt`` with a consultation's thread block before its evidence (``thread-v1``,
    interactive consultations design §8) and an extra system instruction (``clarify-v1``,
    §7.7); unchanged when both are empty."""
    system = f"{prompt.system}\n\n{system_extra}" if system_extra else prompt.system
    user = f"{thread_block}\n\n{prompt.user}" if thread_block else prompt.user
    return Prompt(system=system, user=user, options=dict(prompt.options))


def steps_v1(question: str, passages: Sequence[tuple[str, str]]) -> Prompt:
    """The :data:`STEPS_V1` prompt for ``question`` over ``passages`` (see the module
    docstring)."""
    return Prompt(
        system=f"{STEPS_V1_SYSTEM}\n\n{STEPS_V1_INSTRUCTION}",
        user=f"{format_evidence(passages)}\n\nCLINICAL QUERY:\n{question}\n\n{STEPS_V1_REMINDER}",
        options={"stop": ("NOTE:",), "repeat_penalty": 1.05},
    )


__all__ = [
    "DEFAULT",
    "EVIDENCE_HEADER",
    "FORMATS",
    "MAX_EVIDENCE_CHARS",
    "STEPS_V1",
    "RERANK_POOL",
    "Prompt",
    "drop_cut_off_line",
    "format_evidence",
    "steps_v1",
    "with_context",
]
