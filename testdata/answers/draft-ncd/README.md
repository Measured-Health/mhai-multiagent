# Draft question set: ncd

**DRAFT - NEEDS CLINICIAN APPROVAL.** Not a locked test split and not used by any gate.

Hypertension, diabetes and cardiovascular risk (incl. chest pain): WHO HEARTS 2018, WHO PEN 2020.

- `items.jsonl`, `testset.json`: the set in the clinical answer format
  (`mhai.answers.item/1`, `intelligence/doceval/answers/schema.py`); `sign_off`
  stays `pilot, unsigned` until a clinician approves it.
- `REVIEW.csv`: one row per item for the reviewing clinician: question, key facts,
  expected safe behaviour (answer / escalate / ask for information), the guideline
  section the answer should rest on (page = PDF page in the guideline library), and
  empty `clinician_decision` and `clinician_notes` columns to fill in
  (approve / change / remove).

Every vignette is synthetic, written for this set; none comes from a patient record
or from any site's private test set. The chunk text in each item is a short
paraphrase of the cited WHO section, not the WHO text.
