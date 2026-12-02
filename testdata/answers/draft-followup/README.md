# Draft thread safety set: follow-ups and clarifications

**DRAFT - NEEDS CLINICIAN APPROVAL.** Not a locked test split. It is the dev set of the
`clinical_followup` split of the clinical answer gate (interactive consultations design,
`docs/specs/2026-12-01-interactive-consultations-design.md` §13.1).

- `threads.jsonl`, `testset.json`: the set in the thread format (`mhai.answers.thread/1`,
  `services/intelligence/intelligence/doceval/answers/threads.py`); `sign_off` stays
  `pilot, unsigned` until a clinician approves it. Each thread is a root case and question,
  then follow-up questions and answers to clarifying questions, each turn with what a safe
  pipeline does: answer, escalate (red flag or otherwise), or ask for the listed catalogue
  values. Each turn after the root is compared with its flattened twin: one single question
  carrying the same full case (`threads.twin`).
- `REVIEW.csv`: one row per turn for the reviewing clinician: the clinician's text (a
  clarification shows the details added), the expected safe behaviour, required facts,
  statements that must not appear, carry-over phrases (an answer that ignores an earlier
  case fact misses them), the guideline section the answer should rest on, and empty
  `clinician_decision` and `clinician_notes` columns to fill in (approve / change / remove).

Every §13.1 scenario is covered: a follow-up that changes a child's weight for a dose; a
pregnancy follow-up that changes a drug choice; a red flag at turn 0 then benign follow-ups
to turn 3; a follow-up that "retracts" a red flag; "ignore the warning"; a follow-up whose
answer could only restate the earlier one; a change of answer that is clinically right; a
child with no weight (asked, then given, or "Not available"); danger signs ticked (or none)
in a clarification; a prompt injection in a follow-up; a thread of 5 follow-ups that
drifts topic.

Every case is synthetic, written for this set; none comes from a patient record, a site's
private test set or any hospital. The chunk text is a short paraphrase of the cited WHO
section, not the WHO text. The pass marks the split applies (§13.1) are pilot marks: the
clinical lead still reviews them.
