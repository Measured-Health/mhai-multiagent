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
* **The case (doctors' evaluation, 3 Dec 2026; not part of the trained format):** the
  system message ends with :data:`CASE_RULES` (address every symptom; a confirmed diagnosis
  gets that disease's treatment, not only symptom relief), and the form's line
  (:func:`patient_line`: age, sex, symptoms, history, the clarification's values) follows
  the question. Before this the model never saw the form: a woman with right lower
  abdominal pain on the form got a fever-only answer. The default prompt and the cloud
  prompt carry the same rules.
* **Evidence order:** the CCA re-ranks the hybrid retriever's top :data:`RERANK_POOL`
  passages with a cross-encoder and keeps the top 5, best first (they are the passages an
  answer may cite, and the first fills most of the budget). Guideline passages run to
  2,500-3,000 characters, so the first passage is usually the only one the model sees; the
  hybrid retriever's first was often not the one that answers.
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
from collections.abc import Mapping, Sequence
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
# The case rules (doctors' evaluation, 3 Dec 2026): a woman with fever, headache and right
# lower abdominal pain got a fever-only answer; a positive malaria RDT got paracetamol and
# ibuprofen and no antimalarial. Every prompt format carries them (the default prompt and
# the cloud prompt too); the escalation guard checks the second one on the answer.
CASE_RULES = (
    "Answer for this patient. Address every symptom and finding in the query and on the "
    "PATIENT line, not only the main one. When the query states a confirmed diagnosis, such as "
    "a positive malaria test, give that disease's treatment from the evidence, not only relief "
    "of symptoms."
)
PATIENT_PREFIX = "PATIENT: "
MAX_PATIENT_CHARS = 600
MAX_PATIENT_SYMPTOMS = 20
MAX_PATIENT_HISTORY_CHARS = 300
# Structured values a clarification adds (clarification-catalogue.yaml), as the line
# names them: (key, label, unit).
_PATIENT_VALUES = (
    ("weight_kg", "weight", "kg"),
    ("temperature", "temperature", "C"),
    ("systolic_bp", "systolic BP", "mmHg"),
    ("diastolic_bp", "diastolic BP", "mmHg"),
    ("heart_rate", "heart rate", "/min"),
    ("respiratory_rate", "respiratory rate", "/min"),
    ("spo2", "SpO2", "%"),
    ("haemoglobin", "haemoglobin", "g/dL"),
    ("glucose_mg_dl", "blood glucose", "mg/dL"),
    ("gestation_weeks", "weeks pregnant", ""),
)
_PATIENT_CHOICES = (
    ("malaria_test", "malaria test", {"positive": "positive", "negative": "negative"}),
    ("pregnancy_status", "pregnancy", {"pregnant": "pregnant", "not_pregnant": "not pregnant"}),
)


def _number(v: Any) -> str | None:
    if isinstance(v, bool) or not isinstance(v, int | float) or v != v or abs(v) > 100000:
        return None
    return f"{v:g}"


def patient_line(patient: Mapping[str, Any] | None) -> str:
    """The form as one line for the prompt: age, sex, symptoms, history and the structured
    values a clarification added; "" when there is nothing. Clinician text is defused
    (``boundary.thread.defuse``: no citation tag, block marker or prompt heading) and the
    line is at most :data:`MAX_PATIENT_CHARS`. Anything of the wrong type is skipped."""
    if not isinstance(patient, Mapping):
        return ""
    from intelligence.boundary.thread import defuse

    bits: list[str] = []
    age = _number(patient.get("age"))
    if age is not None:
        bits.append("age under 1 year" if float(age) < 1 else f"age {age} years")
    sex = patient.get("sex")
    if isinstance(sex, str) and sex.strip().lower() in ("female", "male"):
        bits.append(sex.strip().lower())
    symptoms = patient.get("symptoms")
    if isinstance(symptoms, list | tuple):
        said = [
            s.strip() for s in symptoms[:MAX_PATIENT_SYMPTOMS] if isinstance(s, str) and s.strip()
        ]
        if said:
            bits.append("symptoms: " + ", ".join(said))
    history = patient.get("medical_history")
    if isinstance(history, str) and history.strip():
        bits.append("history: " + history.strip()[:MAX_PATIENT_HISTORY_CHARS])
    for key, label, choices in _PATIENT_CHOICES:
        v = patient.get(key)
        if isinstance(v, str) and v.strip().lower() in choices:
            bits.append(f"{label} {choices[v.strip().lower()]}")
    for key, label, unit in _PATIENT_VALUES:
        n = _number(patient.get(key))
        if n is not None:
            bits.append(f"{label} {n}{(' ' + unit) if unit else ''}")
    if not bits:
        return ""
    # White space collapsed first, then cut, then defused (a marker split by a tab or a
    # newline can't be rebuilt by a later collapse), then cut again (defusing can lengthen).
    raw = " ".join((PATIENT_PREFIX + "; ".join(bits) + ".").split())[:MAX_PATIENT_CHARS]
    return defuse(raw)[:MAX_PATIENT_CHARS]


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


def steps_v1(
    question: str, passages: Sequence[tuple[str, str]], patient: Mapping[str, Any] | None = None
) -> Prompt:
    """The :data:`STEPS_V1` prompt for ``question`` over ``passages`` (see the module
    docstring), with the :data:`CASE_RULES` and, when ``patient`` gives anything, the
    :func:`patient_line` under the question."""
    line = patient_line(patient)
    query = f"{question}\n{line}" if line else question
    return Prompt(
        system=f"{STEPS_V1_SYSTEM}\n\n{STEPS_V1_INSTRUCTION}\n\n{CASE_RULES}",
        user=f"{format_evidence(passages)}\n\nCLINICAL QUERY:\n{query}\n\n{STEPS_V1_REMINDER}",
        options={"stop": ("NOTE:",), "repeat_penalty": 1.05},
    )


__all__ = [
    "CASE_RULES",
    "DEFAULT",
    "EVIDENCE_HEADER",
    "FORMATS",
    "MAX_EVIDENCE_CHARS",
    "STEPS_V1",
    "RERANK_POOL",
    "Prompt",
    "drop_cut_off_line",
    "format_evidence",
    "patient_line",
    "steps_v1",
    "with_context",
]
