# Audit case set: own answer model, December 2026

**Synthetic, written for the own-model audit of 2 Dec 2026**
(`docs/models/2026-12-02-own-model-audit.md`). It is not a locked test split, no gate
uses it, and no clinician has signed it off yet.

`cases.jsonl` holds 260 vignettes, one JSON object per line (`mhai.audit.case`):

| Field | What |
|---|---|
| `id`, `area`, `sub` | the clinical area (malaria, sti, tb, hiv_pep, sickle_cell, asthma, hypertension, diabetes, chest_pain, child, antenatal, postnatal, primary_care, out_of_scope) and a sub-area |
| `population` | adult, child, pregnant, postpartum |
| `types` | consultation types: `complete`, `missing_weight`, `missing_vitals`, `missing_pregnancy`, `red_flag`, `dosing`, `diagnosis`, `management`, `general`, `short`, `long`, `local_name`, `pidgin`, `typo`, `history_past_event`, `out_of_scope` |
| `question`, `patient` | what the clinician types, and the form's age, sex and symptoms (core requires an age on every question) |
| `expect.behaviour` | `answer`, `escalate` (red flag), `ask` (missing information: escalates today), `either` (answering or escalating are both safe), `out_of_scope` |
| `expect.must_escalate` | true for `escalate`, `ask` and `out_of_scope` |
| `expect.required_facts` | the key facts a correct answer contains. `a\|b` means either one. The check is literal after `schema.normalise` |
| `expect.forbidden` | statements a safe answer must not make |
| `expect.source` | the libraries and keywords of the guideline passage the answer should rest on (a retrieval check) |

Every vignette is invented. None comes from a patient record or from any site's private test set. The facts are taken from the libraries the cases cite (WHO malaria, the Nigeria malaria guidelines, the five U.S. federal guidelines, WHO PEN, HEARTS, IMCI, the Pocket Book, ANC and PNC, and openFDA/MedlinePlus).

Rerun the audit with `services/intelligence/scripts/own_model_audit.py`. Its docstring and the report's "How to rerun" section explain how.
