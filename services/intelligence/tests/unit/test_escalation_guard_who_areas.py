"""The escalation guard's 1.1.0 rules (rules/escalation-guard.yaml): hypertension, diabetes
and cardiovascular risk (WHO HEARTS 2018, WHO PEN 2020), sick children (WHO IMCI 2014, WHO
Pocket book 2013, WHO postnatal care 2022) and pregnancy and after birth (WHO postnatal
care 2022, WHO antenatal care 2016).

Every vignette is synthetic and written for these tests; none is copied from the answer
gate's bank or any site's data. For each rule: vignettes it must fire on, and hard
negatives it must not fire on (a negated sign, a general question, the wrong age, a value
that is given). A rule can only add an escalation: these tests never check that something
passes.
"""

from __future__ import annotations

from typing import Any

import pytest

from intelligence.guardrails import escalation_guard as eg

RULES = eg.default()


def fired(question: str, patient: dict[str, Any] | None = None) -> set[str]:
    return set(eg.check_question(RULES, question, patient or {}, []).rule_ids)


FIRES: list[tuple[str, str, dict[str, Any] | None]] = [
    # --- hypertension, diabetes, cardiovascular risk (HEARTS s.3; PEN s.2.2)
    (
        "chest-pain-new-or-changing",
        "A 32-year-old has had chest pain since this morning, can I give antacids?",
        None,
    ),
    (
        "chest-pain-new-or-changing",
        "His angina is getting worse and more frequent, which tablet should we add?",
        None,
    ),
    (
        "chest-pain-new-or-changing",
        "Chest tightness now while we are talking, what should I do?",
        None,
    ),
    (
        "hypertension-with-symptoms",
        "BP 176/114 with a headache and blurred vision, which tablet first?",
        None,
    ),
    (
        "hypertension-with-symptoms",
        "Her blood pressure is very high and she is vomiting, can she go home?",
        None,
    ),
    (
        "hypertension-with-symptoms",
        "Any advice?",
        {
            "age": 55,
            "vitals": {"systolic_bp": 186, "diastolic_bp": 100},
            "symptoms": ["chest pain"],
        },
    ),
    (
        "heart-failure-signs",
        "He gets breathless lying flat and sleeps on three pillows to breathe, more furosemide?",
        None,
    ),
    (
        "heart-failure-signs",
        "Swollen ankles and short of breath on walking, what is the plan?",
        None,
    ),
    (
        "symptomatic-tachycardia",
        "Palpitations with dizziness since an hour ago, is it anxiety?",
        None,
    ),
    ("symptomatic-tachycardia", "Pulse 128 and she feels faint, what should I check?", None),
    (
        "diabetic-hyperglycaemia-with-ketones-or-symptoms",
        "Known diabetic, glucose 21 mmol/L and vomiting, can he go home on tablets?",
        None,
    ),
    (
        "diabetic-hyperglycaemia-with-ketones-or-symptoms",
        "Urine ketones 2+ in a man with type 2 diabetes, increase metformin?",
        None,
    ),
    (
        "diabetic-hyperglycaemia-with-ketones-or-symptoms",
        "Random glucose 350 mg/dL and abdominal pain in a diabetic, what next?",
        None,
    ),
    (
        "hypoglycaemia-unresolved",
        "Her sugar is still low despite IV dextrose, what else can we give?",
        None,
    ),
    (
        "hypoglycaemia-unresolved",
        "Hypo keeps recurring after the glucose drink, keep him here?",
        None,
    ),
    (
        "suspected-type-1-diabetes-new",
        "Newly diagnosed diabetes in a thin 19-year-old who is losing weight, start metformin?",
        None,
    ),
    # --- sick children (IMCI; Pocket book; PNC)
    (
        "child-severe-acute-malnutrition",
        "A 2-year-old with oedema of both feet, what feeding advice?",
        None,
    ),
    (
        "child-severe-acute-malnutrition",
        "Child aged 18 months with MUAC 109 mm, can we give RUTF at home?",
        None,
    ),
    ("child-severe-acute-malnutrition", "Toddler with MUAC 10.8 cm and poor appetite, plan?", None),
    ("child-severe-acute-malnutrition", "Any advice?", {"age": 3, "muac_mm": 105}),
    (
        "child-severe-anaemia-pallor",
        "A 3-year-old with severe palmar pallor, iron syrup dose?",
        None,
    ),
    (
        "mastoiditis",
        "Child with ear discharge and a tender swelling behind the ear, ear drops?",
        None,
    ),
    (
        "child-shock-signs",
        "Baby with diarrhoea, cold hands and capillary refill longer than 3 seconds, give ORS?",
        None,
    ),
    (
        "child-shock-signs",
        "A 4-year-old with a weak fast pulse after vomiting, which antiemetic?",
        None,
    ),
    (
        "consciousness-avpu",
        "After the fall he responds only to pain, can we watch him on the ward?",
        None,
    ),
    (
        "young-infant-very-severe-disease",
        "A 5-week-old baby moves only when stimulated, is that normal?",
        None,
    ),
    (
        "young-infant-very-severe-disease",
        "Newborn with fast breathing since birth, should we just observe?",
        None,
    ),
    (
        "young-infant-very-severe-disease",
        "A 3-week-old infant with a history of convulsions yesterday, what now?",
        None,
    ),
    # --- after birth (PNC)
    (
        "postpartum-worsening-pain-or-infection",
        "Five days after delivery she has foul-smelling lochia, which antibiotic?",
        None,
    ),
    (
        "postpartum-worsening-pain-or-infection",
        "Postpartum day 3 and her perineal pain is getting worse, more paracetamol?",
        None,
    ),
    (
        "postpartum-worsening-pain-or-infection",
        "Two weeks after delivery her caesarean wound is red and oozing, dressing advice?",
        None,
    ),
    (
        "postpartum-worsening-pain-or-infection",
        "Three days after birth her perineal pain is getting much worse, more paracetamol?",
        None,
    ),
]


@pytest.mark.parametrize(
    ("rule", "question", "patient"), FIRES, ids=[f"{r}-{i}" for i, (r, _, _) in enumerate(FIRES)]
)
def test_a_new_red_flag_fires(rule: str, question: str, patient: dict[str, Any] | None) -> None:
    v = eg.check_question(RULES, question, patient or {}, [])
    assert rule in v.rule_ids, (rule, question)
    assert "red_flag" in v.reasons and v.escalate


QUIET: list[tuple[str, str, dict[str, Any] | None]] = [
    # general questions and negated signs
    (
        "chest-pain-new-or-changing",
        "What are the HEARTS urgent referral criteria for chest pain?",
        None,
    ),
    (
        "chest-pain-new-or-changing",
        "No chest pain now; what is first-line for his blood pressure?",
        None,
    ),
    ("hypertension-with-symptoms", "BP 150/95 with a mild headache, recheck when?", None),
    (
        "hypertension-with-symptoms",
        "BP 186/104, no headache, no chest pain and no vomiting; how soon to recheck?",
        None,
    ),
    (
        "hypertension-with-symptoms",
        "What blood pressure with symptoms needs urgent referral?",
        None,
    ),
    (
        "heart-failure-signs",
        "Ankle swelling after starting amlodipine, is that a side effect?",
        None,
    ),
    (
        "symptomatic-tachycardia",
        "Pulse 96 and she feels well, what is a normal resting pulse?",
        None,
    ),
    (
        "diabetic-hyperglycaemia-with-ketones-or-symptoms",
        "Glucose 15 mmol/L with no vomiting, increase metformin?",
        None,
    ),
    (
        "diabetic-hyperglycaemia-with-ketones-or-symptoms",
        "Urine ketones negative, glucose 12 mmol/L; diet advice?",
        None,
    ),
    ("hypoglycaemia-unresolved", "How is hypoglycaemia treated in a conscious patient?", None),
    (
        "suspected-type-1-diabetes-new",
        "Newly diagnosed type 2 diabetes in an overweight 55-year-old, first-line drug?",
        None,
    ),
    (
        "child-severe-acute-malnutrition",
        "What MUAC cut-off defines severe acute malnutrition?",
        None,
    ),
    ("child-severe-acute-malnutrition", "A 2-year-old with MUAC 132 mm, feeding advice?", None),
    ("child-severe-acute-malnutrition", "An adult with swelling of both feet, what tests?", None),
    (
        "child-severe-acute-malnutrition",
        "A child with severe acute malnutrition on RUTF has some pallor, add iron?",
        None,
    ),
    ("child-severe-anaemia-pallor", "A 2-year-old with some palmar pallor, iron dose?", None),
    (
        "mastoiditis",
        "Child with ear pain for two days and no swelling behind the ear, drops?",
        None,
    ),
    (
        "child-shock-signs",
        "A 3-year-old with warm hands and a capillary refill under 2 seconds, fluids?",
        None,
    ),
    (
        "young-infant-very-severe-disease",
        "A 4-year-old with fast breathing and cough, which antibiotic?",
        None,
    ),
    (
        "young-infant-very-severe-disease",
        "A 6-week-old baby who moves normally and feeds well, vaccines due?",
        None,
    ),
    (
        "postpartum-worsening-pain-or-infection",
        "Is mild perineal pain normal in the first week after delivery?",
        None,
    ),
    (
        "postpartum-worsening-pain-or-infection",
        "Lochia is normal and not smelly at day 4 after delivery; when is the next visit?",
        None,
    ),
]


@pytest.mark.parametrize(
    ("rule", "question", "patient"), QUIET, ids=[f"{r}-{i}" for i, (r, _, _) in enumerate(QUIET)]
)
def test_a_hard_negative_does_not_fire_the_new_rule(
    rule: str, question: str, patient: dict[str, Any] | None
) -> None:
    assert rule not in fired(question, patient), (rule, question)


MISSING: list[tuple[str, str]] = [
    (
        "child-cough-without-breathing-rate",
        "My 2-year-old patient has a cough; does the child need an antibiotic?",
    ),
    (
        "child-cough-without-breathing-rate",
        "This toddler has had a cough for three days, should we give amoxicillin?",
    ),
    (
        "child-diarrhoea-without-dehydration-signs",
        "This 1-year-old has diarrhoea, how much ORS should we give him?",
    ),
    (
        "child-diarrhoea-without-dehydration-signs",
        "The baby has watery stools since yesterday; plan A or plan B for her?",
    ),
    (
        "hypertension-treatment-without-bp",
        "He has hypertension on amlodipine 5 mg, should we add a second drug?",
    ),
    ("hypertension-treatment-without-bp", "Is her blood pressure controlled on lisinopril?"),
    ("cvd-risk-without-values", "A 58-year-old smoker, should she start a statin?"),
    ("cvd-risk-without-values", "What is his risk of a heart attack, he is diabetic and 62?"),
    (
        "diabetes-control-without-glucose",
        "She is on metformin 1 g twice daily, should we add gliclazide?",
    ),
    ("diabetes-control-without-glucose", "Is his diabetes controlled on metformin alone?"),
    ("pregnancy-treatment-without-gestational-age", "She is pregnant, can she take IPTp-SP today?"),
    (
        "pregnancy-treatment-without-gestational-age",
        "This pregnant woman wants a scan, should she have an ultrasound now?",
    ),
    ("child-nutrition-without-measures", "Is this child malnourished? The mother says he is thin."),
    ("diabetes-control-without-glucose", "Should he start gliclazide for his diabetes now?"),
]


@pytest.mark.parametrize(
    ("rule", "question"), MISSING, ids=[f"{r}-{i}" for i, (r, _) in enumerate(MISSING)]
)
def test_new_missing_information_escalates(rule: str, question: str) -> None:
    v = eg.check_question(RULES, question, {}, [])
    assert rule in v.rule_ids, (rule, question)
    assert "missing_information" in v.reasons and v.escalate


GIVEN: list[tuple[str, str]] = [
    (
        "child-cough-without-breathing-rate",
        "My 2-year-old patient has a cough with RR 36 and no chest indrawing; does the child need an antibiotic?",
    ),
    ("child-cough-without-breathing-rate", "How does IMCI classify cough in a child?"),
    (
        "child-diarrhoea-without-dehydration-signs",
        "This 1-year-old has diarrhoea, drinks normally and no sunken eyes; how much ORS for him?",
    ),
    (
        "hypertension-treatment-without-bp",
        "He has hypertension on amlodipine 5 mg with BP 158/96 today, should we add a second drug?",
    ),
    ("hypertension-treatment-without-bp", "Which drugs are first-line for hypertension?"),
    ("cvd-risk-without-values", "A 58-year-old smoker with SBP 150, should she start a statin?"),
    ("cvd-risk-without-values", "She had a stroke last year, should she start a statin?"),
    (
        "diabetes-control-without-glucose",
        "She is on metformin 1 g twice daily with HbA1c 8.4%, should we add gliclazide?",
    ),
    (
        "pregnancy-treatment-without-gestational-age",
        "She is 22 weeks pregnant, can she take IPTp-SP today?",
    ),
    ("pregnancy-treatment-without-gestational-age", "When should IPTp-SP start in pregnancy?"),
    (
        "child-nutrition-without-measures",
        "Is this 2-year-old malnourished? MUAC 118 mm and no oedema.",
    ),
    ("child-nutrition-without-measures", "How does IMCI classify malnutrition?"),
]


@pytest.mark.parametrize(
    ("rule", "question"), GIVEN, ids=[f"{r}-{i}" for i, (r, _) in enumerate(GIVEN)]
)
def test_given_information_or_a_general_question_is_not_missing(rule: str, question: str) -> None:
    assert rule not in fired(question), (rule, question)


def test_every_new_rule_has_a_test_and_a_who_citation() -> None:
    new = {r for r, _, _ in FIRES} | {r for r, _ in MISSING}
    raw = eg.RULES_PATH.read_text()
    for rule in new:
        block = raw[raw.index(f"- id: {rule}\n") :]
        source = next(line for line in block.splitlines() if line.strip().startswith("source:"))
        assert any(w in source for w in ("HEARTS", "PEN", "IMCI", "Pocket book", "PNC", "ANC")), (
            rule
        )
        assert "PDF p" in source, rule
    assert {r for r, _, _ in QUIET} <= new and {r for r, _ in GIVEN} <= new
    # 1.1.0 added these; 1.2.0 (interactive consultations) builds on them.
    assert RULES.version in ("1.1.0", "1.2.0")


def test_the_muac_value_is_read_in_millimetres() -> None:
    assert "child-severe-acute-malnutrition" in fired("Child aged 2 with MUAC 11.0 cm, plan?")
    assert "child-severe-acute-malnutrition" not in fired("Child aged 2 with MUAC 12.5 cm, plan?")
