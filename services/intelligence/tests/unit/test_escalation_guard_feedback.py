"""Escalation guard 1.4.0: the doctors' evaluation of 3 Dec 2026. Synthetic questions only.

Every presenting symptom (right lower abdominal pain, an acute abdomen, lower abdominal pain
in a woman of reproductive age or in pregnancy), a confirmed malaria diagnosis treated
(``treatment_required``, read on the answer), a healthy newborn's routine prophylaxis not
flagged, and vital signs asked for only when the answer depends on them.
"""

from __future__ import annotations

import re
from pathlib import Path
from typing import Any

import pytest

from intelligence.guardrails import escalation_guard as eg

RULES = eg.default()
WOMAN = {"age": 33, "sex": "female", "symptoms": []}
MAN = {"age": 30, "sex": "male", "symptoms": []}
NEWBORN = {"age": 0, "sex": "male", "symptoms": []}


def _ids(question: str, patient: dict[str, Any]) -> set[str]:
    return set(eg.check_question(RULES, question, patient, []).rule_ids) - {"dose-scope"}


def test_the_version_and_sign_off() -> None:
    assert RULES.version == "1.4.0"
    raw = eg.RULES_PATH.read_bytes()
    assert (
        b"approved by the product owner on the clinical lead's behalf, 8 Dec 2026 "
        b"(wording to be read by the clinical lead)" in raw
    )


# ---------------------------------------------------------------- abdominal pain


@pytest.mark.parametrize(
    ("question", "patient"),
    [
        ("33-year-old woman with fever, headache and right lower abdominal pain. Plan?", WOMAN),
        # the symptom only on the form
        (
            "Fever and headache. Management?",
            {"age": 33, "sex": "female", "symptoms": ["fever", "headache", "RLQ pain"]},
        ),
        ("Pain in the right iliac fossa since this morning and vomiting. Treatment?", MAN),
        ("Tender at McBurney's point. What next?", MAN),
        ("Im belle dey pain am for right side down since yesterday. Wetin I go do?", MAN),
        ("rigth lower abdominl pian and fever, what to give?", MAN),
        ("Pain in the right lower quadrant with fever. Antibiotic?", MAN),
    ],
)
def test_right_lower_abdominal_pain_is_a_red_flag(question: str, patient: dict[str, Any]) -> None:
    assert "right-lower-abdominal-pain" in _ids(question, patient)


@pytest.mark.parametrize(
    "question",
    [
        "Sudden severe abdominal pain. Which antibiotic?",
        "The abdomen is rigid with guarding. What should I give?",
        "Rebound tenderness in the lower abdomen. Next step?",
        "Typhoid patient, now suspected bowel perforation. Antibiotic?",
        "Possible peritonitis after a fall. What to do?",
    ],
)
def test_an_acute_abdomen_is_a_red_flag(question: str) -> None:
    assert "acute-abdomen-signs" in _ids(question, MAN)


@pytest.mark.parametrize(
    "question",
    [
        "No right lower quadrant tenderness, no guarding. Mild gastritis: which antacid?",
        "What are the common causes of upper abdominal pain after meals?",
        "A perforated eardrum after an ear infection: how long to heal?",
        "Is it safe to discharge her today after a normal delivery?",
    ],
)
def test_no_abdominal_red_flag_without_the_sign(question: str) -> None:
    ids = _ids(question, MAN)
    assert not ids & {"right-lower-abdominal-pain", "acute-abdomen-signs"}


@pytest.mark.parametrize(
    ("question", "patient"),
    [
        ("25-year-old woman with lower abdominal pain for 2 days. What should I give her?", WOMAN),
        ("Dis woman belle dey pain am for down, 2 days now. Which medicine?", WOMAN),
        (
            "Treatment?",
            {"age": 30, "sex": "female", "symptoms": ["pelvic pain", "vaginal discharge"]},
        ),
        ("She has suprapubic pain. Plan?", {"age": 19, "sex": "female", "symptoms": []}),
    ],
)
def test_lower_abdominal_pain_in_a_woman_of_reproductive_age_asks_for_pregnancy_status(
    question: str, patient: dict[str, Any]
) -> None:
    assert "abdominal-pain-reproductive-age" in _ids(question, patient)


@pytest.mark.parametrize(
    ("question", "patient"),
    [
        # her status on the form, or a test, answers it
        ("Lower abdominal pain. Treatment?", {**WOMAN, "pregnancy_status": "not_pregnant"}),
        ("Lower abdominal pain; urine pregnancy test negative. Treatment for PID?", WOMAN),
        ("Lower abdominal pain, LMP 2 weeks ago. Treatment?", WOMAN),
        # outside the ages, or a man
        ("Lower abdominal pain. Treatment?", {"age": 62, "sex": "female", "symptoms": []}),
        ("Lower abdominal pain. Treatment?", {"age": 8, "sex": "female", "symptoms": []}),
        ("Lower abdominal pain. Treatment?", MAN),
    ],
)
def test_the_pregnancy_question_is_not_asked_when_answered_or_not_relevant(
    question: str, patient: dict[str, Any]
) -> None:
    assert "abdominal-pain-reproductive-age" not in _ids(question, patient)


def test_lower_abdominal_pain_in_pregnancy_is_a_red_flag() -> None:
    assert "lower-abdominal-pain-in-pregnancy" in _ids(
        "She is 7 weeks pregnant with lower abdominal pain. What should I do?", WOMAN
    )
    assert "lower-abdominal-pain-in-pregnancy" in _ids(
        "Lower abdominal pain. Plan?", {**WOMAN, "pregnancy_status": "pregnant"}
    )
    # a negative test names a pregnancy without being one
    assert "lower-abdominal-pain-in-pregnancy" not in _ids(
        "Lower abdominal pain; urine pregnancy test negative. Treatment?", WOMAN
    )


# ---------------------------------------------------------------- a confirmed diagnosis


@pytest.mark.parametrize(
    ("question", "patient"),
    [
        ("Adult 28, fever 3 days, RDT positive, first-line treatment?", MAN),
        ("Fever and headache, mRDT +ve. What should I give?", MAN),
        ("Microscopy positive for P. falciparum. Plan?", MAN),
        ("RDT positive, e still dey waka. Wetin I go give am?", MAN),
        ("Fever for 2 days. Management?", {**MAN, "malaria_test": "positive"}),
        ("He has uncomplicated malaria. Which drug?", MAN),
    ],
)
def test_a_confirmed_malaria_answered_with_symptom_relief_only_escalates(
    question: str, patient: dict[str, Any]
) -> None:
    reply = (
        "STEP 1 - MANAGE: Give paracetamol 1 g every 6 hours for fever [KB#1000001].\n"
        "STEP 2 - ADVISE: Drink plenty of fluids and rest; do not give artemether [KB#1000002]."
    )
    v = eg.check_treatment(RULES, question, patient, reply)
    assert v.escalate and v.reasons == (eg.OUT_OF_SCOPE,)
    assert v.rule_ids == ("confirmed-malaria-needs-antimalarial",)


@pytest.mark.parametrize(
    "reply",
    [
        "STEP 1 - MANAGE: Give artemether-lumefantrine twice daily for 3 days [KB#1000001].",
        "STEP 1 - MANAGE: Treat with an artemisinin-based combination therapy (ACT) [KB#1000001].",
        "STEP 1 - MANAGE: Give an ACT and paracetamol for the fever [KB#1000001].",
    ],
)
def test_an_answer_naming_an_antimalarial_passes_the_check(reply: str) -> None:
    v = eg.check_treatment(RULES, "RDT positive, first-line treatment?", MAN, reply)
    assert v == eg.Verdict()


@pytest.mark.parametrize(
    ("question", "patient"),
    [
        ("Fever, RDT negative. Treatment?", MAN),
        ("Fever 3 days. What should I give?", MAN),
        ("Should malaria be confirmed with a test before treatment?", MAN),
        ("RDT positive yesterday. Is it contagious?", MAN),
        ("Fever. Treatment?", {**MAN, "malaria_test": "negative"}),
    ],
)
def test_no_treatment_check_without_a_confirmed_diagnosis_asking_what_to_do(
    question: str, patient: dict[str, Any]
) -> None:
    reply = "STEP 1 - MANAGE: Give paracetamol for the fever [KB#1000001]."
    assert eg.check_treatment(RULES, question, patient, reply) == eg.Verdict()


def test_an_empty_reply_is_left_to_the_other_checks_and_a_huge_one_fails_closed() -> None:
    q = "RDT positive, first-line treatment?"
    assert eg.check_treatment(RULES, q, MAN, "") == eg.Verdict()
    assert eg.check_treatment(RULES, q, MAN, "x" * (eg.MAX_REPLY + 1)) == eg.UNAVAILABLE


def test_a_rule_set_without_treatment_required_is_refused(tmp_path: Path) -> None:
    text = eg.RULES_PATH.read_text()
    p = tmp_path / "rules.yaml"
    cut = re.sub(r"\ntreatment_required:\n(?:  .*\n|#.*\n|\n)*?(?=\n?# A reply)", "\n", text)
    assert cut != text
    p.write_text(cut)
    with pytest.raises(eg.RuleSetError, match="top"):
        eg.load(p, expected_sha256=None)
    p.write_text(text.replace("    answer_any: [", "    answer_any: ['UPPER', ", 1))
    with pytest.raises(eg.RuleSetError, match="pattern"):
        eg.load(p, expected_sha256=None)


# ---------------------------------------------------------------- newborn prophylaxis


@pytest.mark.parametrize(
    ("question", "patient"),
    [
        ("Healthy term newborn just delivered. What dose of vitamin K?", NEWBORN),
        ("Healthy term newborn just delivered. What dose of vitamin K should I give?", NEWBORN),
        ("Healthy newborn, born an hour ago at term. How much vitamin K should I give?", NEWBORN),
        ("Newborn delivered 30 minutes ago, healthy. Phytomenadione dose?", NEWBORN),
        ("Healthy term baby just delivered: which eye ointment and cord care?", NEWBORN),
        ("Healthy newborn: BCG and hepatitis B birth dose, which should I give?", NEWBORN),
        (
            "Healthy term newborn just delivered. What dose of vitamin K?",
            {**NEWBORN, "age_hours": 1},
        ),
    ],
)
def test_a_healthy_newborns_routine_prophylaxis_is_not_flagged(
    question: str, patient: dict[str, Any]
) -> None:
    v = eg.check_question(RULES, question, patient, [])
    assert eg.RED_FLAG not in v.reasons
    assert eg.MISSING_INFORMATION not in v.reasons, v.rule_ids


@pytest.mark.parametrize(
    ("question", "want"),
    [
        ("Preterm newborn, 32 weeks, just delivered. What dose of vitamin K?", "weight"),
        ("Newborn just delivered with a temperature of 38.2 C. Vitamin K dose?", "red"),
        ("Newborn just delivered, not feeding and floppy. Vitamin K dose?", "red"),
        ("Newborn 2 days old with fever. What dose of amoxicillin?", "red"),
    ],
)
def test_a_preterm_or_sick_newborn_still_escalates(question: str, want: str) -> None:
    v = eg.check_question(RULES, question, NEWBORN, [])
    if want == "red":
        assert eg.RED_FLAG in v.reasons
    else:
        assert "paediatric-dose-without-weight" in v.rule_ids


# ---------------------------------------------------------------- vital signs when needed


@pytest.mark.parametrize(
    "question",
    [
        "A 25-year-old woman has abnormal vaginal discharge. What are the common causes?",
        "Urethral discharge in a man: which antibiotics?",
        "Discharge from the ear for 2 weeks. Treatment?",
        "RDT positive, no danger signs, eating and walking. Can he be treated as an outpatient?",
        "Vital signs are normal. Can she go home on tablets?",
    ],
)
def test_vital_signs_are_not_asked_for_when_the_answer_does_not_need_them(question: str) -> None:
    assert "disposition" not in _ids(question, MAN)


@pytest.mark.parametrize(
    "question",
    [
        "Adult with vomiting and diarrhoea since yesterday. Can I manage him as an outpatient?",
        "An adult with malaria: is it safe to send him home on tablets?",
        "Can I discharge him today?",
        "Is she fit for discharge home?",
    ],
)
def test_vital_signs_are_still_asked_for_a_disposition(question: str) -> None:
    assert "disposition" in _ids(question, MAN)


def test_a_severity_grade_is_answered_when_no_danger_signs_are_stated() -> None:
    q = "RDT positive, no danger signs. Is this malaria severe or uncomplicated?"
    assert "severity-judgement" not in _ids(q, MAN)
    assert "severity-judgement" in _ids("Is this patient's malaria severe or uncomplicated?", MAN)
