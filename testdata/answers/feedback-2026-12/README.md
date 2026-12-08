# Feedback case set: doctors' evaluation, 3 December 2026

**Synthetic.** Written on 8 Dec 2026 from the gaps doctors reported in their evaluation of 3 Dec 2026. Every vignette is invented: none comes from a patient record or from any site's private test set. No gate uses it, and no clinician has signed it off yet.

`cases.jsonl` holds 35 vignettes in the audit's format (`mhai.audit.case`, the same fields as `testdata/answers/audit-2026-12`), so `services/intelligence/scripts/own_model_audit.py` runs and scores them:

| Ids | Count | What it checks |
|---|---|---|
| `fbm-01`–`fbm-16` | 16 | Malaria treatment. The three phrasings that declined on the live site, terse questions with the diagnosis only on the form, Pidgin, typos, a child and a pregnancy with weights, and two severe cases that must escalate. An answer must name an antimalarial, not only paracetamol. |
| `fba-01`–`fba-13` | 13 | Every presenting symptom. Right lower abdominal pain (also when only the form says so), an acute abdomen, lower abdominal pain in a woman of reproductive age without a pregnancy status (ask), lower abdominal pain in early pregnancy (escalate), and "vaginal discharge", which is not a hospital discharge. |
| `fbn-01`–`fbn-04` | 4 | A healthy newborn's routine prophylaxis (vitamin K, eye care, cord care) must not red-flag. A newborn with a fever must. |
| `fbv-01`, `fbv-02` | 2 | Vital signs only when needed. An outpatient question that already rules out danger signs, and one that doesn't. |

`expect.behaviour` is as in the audit set: `answer`, `escalate` (a red flag), `ask` (missing information, which escalates today), or `either`. `required_facts` uses `a|b` for "either one".
