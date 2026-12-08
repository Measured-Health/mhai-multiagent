"""The retrieval query of a question: what the reference library read and the retriever rank by.

A clinician's question often leaves out the words the guideline uses. "Adult 28, fever 3
days, RDT positive, first-line treatment?" never says *malaria*, and "which ACTs are
recommended?" says *ACT* where the WHO malaria guideline says *artemisinin-based
combination therapy*. Ranked by those words alone, drug labels and patient leaflets win
and the guideline section that answers is never shown (doctors' evaluation, 3 Dec 2026).

:func:`retrieval_query` is the question, then:

* **the form:** the patient's symptoms and history as the clinician wrote them, and the
  structured findings a clarification added (a positive malaria test, a pregnancy), so a
  symptom typed on the form ("right lower abdominal pain") ranks passages as if it were
  in the question;
* **expansions:** the guideline's words for common abbreviations, Nigerian Pidgin and
  typos (``RDT`` is a malaria rapid diagnostic test, ``belle`` the abdomen, ``malria``
  malaria). Each is a fixed list here, never a model's output;
* **a confirmed malaria diagnosis asking for treatment** adds the guideline's treatment
  words (``treatment of uncomplicated malaria``, ``artemisinin-based combination
  therapy``), so the treatment section is a candidate.

The query only chooses and orders passages. What an answer may say is still checked
against the passages shown (NLI, the support gate, the escalation guard): nothing here
loosens a check. Everything is masked text (the job masks the question and the patient
data first). Nothing here logs.
"""

from __future__ import annotations

import re
from collections.abc import Mapping
from typing import Any

# The longest query: the reference library read takes 2,000 characters
# (kb_repo.MAX_QUESTION_CHARS); a turn's query has the same bound (thread.py).
MAX_QUERY_CHARS = 2000
# The form's free text read into the query: each symptom, and the history.
MAX_SYMPTOMS = 20
MAX_SYMPTOM_CHARS = 120
MAX_HISTORY_CHARS = 300

# (pattern over the lower-cased question and form, the guideline's words). Fixed data.
_EXPANSIONS: tuple[tuple[re.Pattern[str], str], ...] = tuple(
    (re.compile(p), words)
    for p, words in (
        # malaria
        (r"\brdts?\b|\bmrdt\b", "malaria rapid diagnostic test"),
        (r"\bmps?\b(?= (?:positive|negative|\+|seen|present|test|smear))", "malaria parasites"),
        (r"\bp\.? ?f(?:alciparum)?\b|\bpf\b", "plasmodium falciparum malaria"),
        (r"\bp\.? ?v(?:ivax)?\b(?= malaria)|\bvivax\b", "plasmodium vivax malaria"),
        (r"\bacts?\b", "artemisinin-based combination therapy"),
        (
            r"\bartemether[- ]?lumefantrine\b|\ba/?l\b(?= (?:tablets?|dose|dosing|\d))",
            "artemether lumefantrine",
        ),
        (r"\biptp\b", "intermittent preventive treatment in pregnancy sulfadoxine-pyrimethamine"),
        (r"\bsmc\b", "seasonal malaria chemoprevention"),
        (r"\bsp\b(?! ?o2)", "sulfadoxine-pyrimethamine"),
        (r"\bmal(?:a?r[iy]?a|aira|era|ria|lria|aria)\b|\bmalaria\b", "malaria"),
        # common abbreviations
        (r"\buti\b", "urinary tract infection"),
        (r"\bhtn\b", "hypertension"),
        (r"\bt2dm\b|\bt2d\b", "type 2 diabetes"),
        (r"\bpid\b", "pelvic inflammatory disease"),
        (r"\bnpep\b|\bpep\b", "post-exposure prophylaxis"),
        (r"\bscd\b|\bhbss\b|\bsickler\b", "sickle cell disease"),
        (r"\bors\b", "oral rehydration salts"),
        (r"\brlq\b|\brif\b|right iliac fossa", "right lower quadrant abdominal pain"),
        (r"\bllq\b|left iliac fossa", "left lower quadrant abdominal pain"),
        (r"\bupt\b", "urine pregnancy test"),
        # Nigerian Pidgin
        (r"\bpikin\b", "child"),
        (r"\bbelle woman\b|\b(?:get|carry) belle\b(?! (?:pain|dey pain|ache))", "pregnant"),
        (r"(?<!get )(?<!carry )\bbelle\b(?! woman)", "abdomen abdominal"),
        (r"\bwetin\b.{0,30}\b(?:treatment|medicine|drug)\b|\bwhich medicine\b", "treatment"),
        (r"\bdey hot\b|\bbody dey hot\b|\bhot body\b", "fever"),
        # typos seen in questions
        (r"\btreatmn?e?n?t\b|\btretment\b|\btreatement\b", "treatment"),
        (r"\buncomplicatd\b|\buncomplicted\b", "uncomplicated"),
        (r"\babdomin(?:al|l|e)?\b|\babdomnal\b|\babdominl\b|\babdomal\b", "abdominal"),
        (r"\bpregnan(?:cy|t)?\b|\bpregant\b|\bpreganant\b", "pregnancy"),
    )
)

# A malaria diagnosis the clinician states as confirmed (a positive test, or the
# disease named as the patient's).
_MALARIA_CONFIRMED = re.compile(
    r"\b(?:rdt|mrdt|mps?|microscopy|smear|blood film|thick film|malaria (?:test|rdt))"
    r"\s*(?:is |was |came back |shows? |showed |result )?(?:positive|\+|\+ve|pos)\b"
    r"|\b(?:positive|\+ve) (?:malaria )?(?:rdt|mrdt|microscopy|smear|blood film|test)\b"
    r"|\bmalaria parasites? (?:seen|present|detected)\b"
    r"|\b(?:has|have|get|with|for|treat(?:ing)?|confirmed|uncomplicated) (?:\w+ )?mal(?:a?r[iy]?a|ria|lria|aria|era)\b"
)
# The question asks what to do or give.
_ASKS_TREATMENT = re.compile(
    r"\btreat|\bmanag|\bfirst[- ]line\b|\b(?:which|what) (?:drug|medicine|medication|antimalarial|act|regimen)s?\b"
    r"|\bwhat (?:should|do|can|to) (?:i|we)? ?(?:give|do|start|prescribe)\b|\bwhat (?:to )?(?:give|do)\b"
    r"|\bprescri|\bwetin\b|\bwhich medicine\b|\bdos(?:e|es|ing|age)\b|\brecommended\b"
)
_TREATMENT_WORDS = "treatment of uncomplicated malaria artemisinin-based combination therapy"
_SEVERE = re.compile(r"(?<!un)(?<!non-)(?<!non )\b(?:severe|complicated)\b")
_SEVERE_TREATMENT_WORDS = "treatment of severe malaria artesunate"


def _form_text(patient: Mapping[str, Any]) -> list[str]:
    """The form's words: the symptoms and history as written, and the structured findings
    a clarification added, as words."""
    out: list[str] = []
    symptoms = patient.get("symptoms")
    if isinstance(symptoms, list | tuple):
        for s in symptoms[:MAX_SYMPTOMS]:
            if isinstance(s, str) and s.strip():
                out.append(s.strip()[:MAX_SYMPTOM_CHARS])
    history = patient.get("medical_history")
    if isinstance(history, str) and history.strip():
        out.append(history.strip()[:MAX_HISTORY_CHARS])
    malaria_test = patient.get("malaria_test")
    if isinstance(malaria_test, str):
        if malaria_test.strip().lower() == "positive":
            out.append("malaria test positive")
        elif malaria_test.strip().lower() == "negative":
            out.append("malaria test negative")
    if isinstance(patient.get("pregnancy_status"), str):
        if patient["pregnancy_status"].strip().lower() == "pregnant":
            out.append("pregnant")
    return out


def malaria_confirmed(text: str) -> bool:
    """The lower-cased text states a confirmed malaria diagnosis."""
    return bool(_MALARIA_CONFIRMED.search(text))


def retrieval_query(question: str, patient: Mapping[str, Any] | None = None) -> str:
    """The question, the form's words and the expansions they call for, in that order, at
    most :data:`MAX_QUERY_CHARS` (the question first, so a long form never pushes it
    out). Never raises on odd patient data: anything not a string is skipped."""
    q = " ".join(str(question).split())
    form = _form_text(patient) if isinstance(patient, Mapping) else []
    if isinstance(patient, Mapping) and isinstance(patient.get("malaria_test"), str):
        confirmed_by_form = patient["malaria_test"].strip().lower() == "positive"
    else:
        confirmed_by_form = False
    seen = " ".join([q, *form]).lower()
    extra: list[str] = []
    for pattern, words in _EXPANSIONS:
        if pattern.search(seen) and words not in extra and words not in seen:
            extra.append(words)
    if (confirmed_by_form or malaria_confirmed(seen)) and _ASKS_TREATMENT.search(q.lower()):
        severe = _SEVERE.search(seen) is not None
        extra.append(_SEVERE_TREATMENT_WORDS if severe else _TREATMENT_WORDS)
    parts = [q, *form, *extra]
    return " ".join(" ".join(parts).split())[:MAX_QUERY_CHARS]


__all__ = ["MAX_QUERY_CHARS", "malaria_confirmed", "retrieval_query"]
