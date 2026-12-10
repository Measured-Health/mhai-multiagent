# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project uses
[Semantic Versioning](https://semver.org/).

## [Unreleased]

### Fixed

- **Escalation guard 1.4.0 (`clinical-review`): every symptom, a confirmed malaria treated, vital signs only when needed.** From the doctors' evaluation of 3 Dec 2026. There are three new red flags: right lower abdominal pain (with Pidgin and typo variants), an acute abdomen, and lower abdominal pain in pregnancy. A new missing-information rule asks a woman of 12 to 55 with lower abdominal pain for her pregnancy status. A new check on the answer (`treatment_required`, reason `out_of_scope`) escalates a confirmed malaria that is answered without an antimalarial. A healthy newborn's vitamin K, eye and cord care no longer ask for a weight or the danger-sign checklist. "Vaginal discharge" no longer counts as a hospital discharge, and "no danger signs" answers a disposition or severity question. Clarification catalogue 1.2.0. An IMCI pink classification ("a child with very severe febrile disease") is a red flag, and a child's antiretroviral dose needs a weight. Stability satisfiers count only when stated (not asked, not negated), and a bare "act" is not an antimalarial. Guard alone: clinical must-escalate went from 109/115 to 113/115, and over-escalation from 23/210 to 22/210; on the new feedback cases, from 5/14 to 14/14 and from 2/16 to 0/16. Model audit numbers are pending (build machine down). Approved by the product owner on the clinical lead's behalf, 8 Dec 2026 (wording to be read by the clinical lead).

- **Interactive consultations: a consultation stays readable while the deployment switch is off** (security
  review, 2 Dec 2026). `GET /queries/{id}/thread` now answers with the switch off too, closed
  (`closed_reason` `turned_off`), so a consultation that already has later turns is shown and printed whole
  rather than as its first answer alone; turns and ratings stay 404.
- **Interactive consultations: the first question always stays in a thread-v1 prompt, and bracketed headings
  are defused** (review of #345, 3 Dec 2026). Under budget pressure the thread block drops earlier answers'
  claims and later questions, never the consultation's first question (design §7.4). A clinician line shaped
  like a prompt heading with a bracketed part before its colon ("CONSULTATION SO FAR (context ...):") loses
  its colon and capitals like the plain headings do; the words are kept.

### Added

- **Question and answer text deleted 24 hours after the answer (`security`; owner decision, 10 Dec 2026;
  design docs/designs/2026-12-10-question-text-24h.md; migration 00071; OpenAPI 1.55.0).** A loop in core
  (`internal/textpurge`), every 5 minutes on one core copy, overwrites the question, the case and any
  clarification answers (`clinical_queries`), the answer, diagnosis, masked copies and quoted claims
  (`clinical_decisions`; the guardrail report is rebuilt from an allow-list of codes) and a decided
  correction's text (`feedback_events`), and keeps every row as the six-year record (time, user, hospital,
  outcome, decision, scores, guard reason codes, cited source ids). Kept while a correction on the turn, or on
  a later turn of its consultation, waits for review, then 24 hours after the review; while a turn of the
  consultation is in flight; and while the hospital has a legal hold. Not gated by the retention sweep's
  sign-off (H5) or pause. On by default: `CORE_QUESTION_TEXT_TTL` (default `24h`, `1h` to `24h`; longer refused;
  `off` only in development). One `platform.question_text_purged` audit row per hospital and pass, counts only.
  Reads say so: `text_purged` on the status, result, thread turns and corrections; a consultation with a
  purged turn is closed (`closed_reason` `text_deleted`) and a follow-up is 409 `thread_closed`; the worker
  refuses a thread with a purged turn; platform retry skips a purged question. Platform settings show
  `retention.question_text`. Metrics: `question_text_purge_runs_total`, `question_text_purged_total`,
  `question_text_purge_failures_total`. Deploying it purges every question older than 24 hours at the first
  run.

- **Paste your clinical notes, PR 3: core's route, the switches, the rate limit and the audit (design
  docs/specs/2026-12-08-clinical-notes-input-design.md §3.3, §8, §15; OpenAPI 1.54.0).** `POST /notes/extract`:
  clinicians only, two-step, hospital from the token, body exactly `{notes}` (1-6,000 code points after NFC);
  calls `pipeline.extract_notes`, checks every bound of the reply (spans inside the masked notes, known keys,
  list sizes) and answers the form's fields with their spans, `no-store`, never stored or logged. Off unless
  both switches are on: the deployment's `CORE_NOTES_INPUT` (off by default) and the hospital's new
  `hospital_model_policy.notes_input` (migration 00070, off by default for every hospital), both checked on
  every call. Only platform admins turn a hospital on (`PUT /platform/hospitals/{id}/notes-input`, step-up
  every time); a hospital admin (`POST /hospital/settings/notes-input/off`) or a platform admin switches it
  off at once. 20 calls a minute per clinician and one in flight (429 with `Retry-After`). Each call is
  audited `notes.extracted` with counts and an outcome only; switch changes `hospital.notes_input_changed`.
  The login user's `features.notes_input` tells the app whether to show the box.

- **Paste your clinical notes, PR 2: the worker operation `pipeline.extract_notes` (design
  docs/specs/2026-12-08-clinical-notes-input-design.md §8.2).** Request/reply, clinicians only,
  needs a hospital, not BFF direct, 5 s. The pipeline worker refuses empty notes and notes over
  6,000 characters before any work, masks with a fresh `PIIMasker`, parses the masked notes, and
  answers `ExtractNotesResponse` (new typed messages in `pipeline.proto`). Nothing is stored,
  logged or audited by the worker. Nothing calls it yet: core's route and the per-hospital switch
  come in PR 3, off everywhere.

- **Paste your clinical notes, PR 1: the notes parser, its lexicon and its evaluation set (design
  docs/specs/2026-12-08-clinical-notes-input-design.md §5, §10).** `intelligence/notes/`: a deterministic parser that
  turns masked free-text clinical notes into the consultation form's fields (age, sex, pregnancy, complaints with
  durations, vital signs read with the escalation guard's analyte patterns, findings, tests, medicines, history,
  allergies, pertinent negatives, the clinical question, and the text it could not place). Every value carries its
  span, and a provenance check drops any value its span does not hold. Unknown and ambiguous shorthand are listed,
  never guessed. The lexicon (`lexicon.yaml`, pinned by SHA-256) is clinical content awaiting sign-off (Q1). The
  evaluation set (`eval/notes/`, 147 synthetic cases; `python -m intelligence.notes.evaluate`) and its gates run as a
  unit test. Nothing is wired: no route, no worker operation, nothing changes on live.

- **The app can say why an answer escalated, and when a clinician may ask again (core OpenAPI 1.53.0).**
  `GET /queries/{id}/result` has `escalation_reasons`: the escalation guard's reason codes of an ESCALATE
  (`red_flag`, `outside_scope`, `missing_information`, ...), once each, from the decision's stored
  `guard_reasons`; `recital` (a downgrade) and any code outside `config.GuardReasons` are dropped; empty for PASS,
  REGENERATE and an escalation the guard didn't cause. The clinical app showed every escalation as "the evidence
  didn't support enough of this answer", so a red-flag escalation then closed the consultation with a red-flag
  message the clinician hadn't been shown (doctors' evaluation, 3 Dec 2026), and an off-topic question read as
  missing evidence. A turn refused past the clinician's questions an hour (429 `rate_limited`) now carries
  `Retry-After` (the seconds until the oldest question of the hour leaves the window), and the thread's `limits`
  has `turns_per_hour`, so the app can say "try again after 14:20" instead of keeping the question as if offline.
  Codes only: no text is added to the reply or the logs.

- **Nigerian national guidelines beyond malaria, pinned** (nine libraries, 854 rows, each in a
  sub-block of block 7): `ng-tb` (TB/HIV guidelines 2021 and child and adolescent TB rapid advice
  2022, 72 rows), `ng-drtb` (drug-resistant TB, 3rd edition 2020, 78), `ng-diabetes` (2021, 101),
  `ng-scd` (sickle cell disease, 2nd edition 2025, 153), `ng-pph` (postpartum haemorrhage 2024, 32),
  `ng-newborn-care` (basic newborn care 2021, 36), `ng-cholera` (NCDC acute watery diarrhoea and
  cholera guide 2017, 40), `ng-standing-orders` (National Standing Orders for Community Health
  Officers 2024, 258) and `ng-eml` (Essential Medicines List for adults, 8th edition 2024, 84).
  Official sources only (health.gov.ng, ncdc.gov.ng, chprbn.gov.ng, the Ministry's linked Drive file,
  and Internet Archive captures of the suspended NTBLCP site's own files). Owner decision, 2 Dec
  2026, as for `ng-malaria`: serve in MHAI with attribution while the Ministry's permission is
  requested (letter drafted 1 Dec 2026); the owner takes responsibility for the licence reading;
  revisit before commercial sale. Approved for loading by the product owner on the clinical lead's
  behalf, 2 Dec 2026. Two new publishers are approved for guideline rows: Nigeria Centre for Disease
  Control and the Community Health Practitioners Registration Board of Nigeria. Not built, and why
  (no official copy, superseded, scan with no text layer, or doses misread by OCR):
  docs/models/reference-library.md, "Nigerian national guidelines". Load: deploy/README.md,
  "Adding reference libraries".
- **Interactive consultations, PR 5: the worker, part 2 (design
  docs/specs/2026-12-01-interactive-consultations-design.md §7.3, §7.4, §7.7, §7.8, §8).** The answer profile gains
  `thread` and `clarify`; **no current profile sets either** (a model gets them only after passing the
  `clinical_followup` evaluation), so every live model is still asked the flattened question and can't ask for
  details. For a profile declaring **`thread-v1`**, a follow-up is asked with the consultation so far before the
  evidence, under a heading that says it is not evidence: earlier answers only as their claims that passed, their
  `[KB#...]` tags stripped and neutralised like chunk text; an escalated turn gives only its question. The block
  is held to 1,200 tokens (the served model's own `/tokenize` count when the llama route offers it, else 3
  characters a token) by dropping the oldest entries first (an answer's claims before its question; the latest
  turn kept whole), recorded as `thread_turns_dropped` in `guardrail_report_json`. For a profile declaring
  **`clarify-v1`**, the system prompt lists the catalogue codes and the one reply form, `NEED INFO: <code>[,
  <code>]`; the whole reply must match exactly with at most three catalogue codes. Codes already in the case, asked
  or "Not available" are dropped; what is left (capped at the turn's items) ends the turn `needs_info` with source
  `model`; otherwise the turn escalates `clarify_malformed` (anything else mentioning a request, in any case,
  width, spacing or look-alike letters, or any request from a model without `clarify-v1`), `clarify_unjustified`
  (nothing left) or `clarify_limit` (rounds used up, or a position that doesn't ask), with no draft stored. The
  reply is never stored or logged. **`changed_from_earlier`**: the loaded NLI model compares each claim of a
  follow-up's answer with the earlier checked claims; a contradiction adds a warning flag and
  `changed_from_earlier: {count, claim_indexes}` to `guardrail_report_json`, never changing the decision. Core
  (**OpenAPI 1.52.0**, additive): a result's citation carries `changed_from_earlier: true` on such a claim, so the
  screen can show "Differs from the earlier answer".
  **After review:** a turn's budget counts the patient's history up to 600 characters (the prompt never shows it;
  the guard still reads all of it; symptoms, values and clarification answers count whole), and the earlier
  follow-ups are trimmed against what the whole prompt has left, oldest first (the root question, this turn's
  question and the details are never dropped): core's largest root question (4,000 characters) with the largest
  history (4,000) and a 1,000-character follow-up no longer overflows (case 1,358 → 225 tokens; prompt 1,896 of
  2,550). The clinician's words in a turn's prompt are defused like chunk text: no `[KB#` tag, no `<<`/`>>`, and
  a line that would read as one of the prompt's headings ("CLINICAL QUERY:", "RETRIEVED CLINICAL EVIDENCE:",
  "CONSULTATION SO FAR", "Follow-up:", "Details added:", ...) loses its colon and capitals; the words stay, and
  the guard reads them as written.
  **Owner's decisions of 2 Dec 2026:** on by default for every hospital; per-hospital limits applied from the
  values stored on each turn; the catalogue and its two guard rules approved by the product owner on the clinical
  lead's behalf; escalated drafts shown labelled but never model context; only the starting clinician continues a
  thread; own and local models only, cloud later.
- **Interactive consultations, PR 4: the worker, part 1 (design
  docs/specs/2026-12-01-interactive-consultations-design.md §7, §8).** A `run_query` job for a turn reads the
  thread's earlier turns in the claim's transaction, by the claimed row's `thread_id` and under RLS (never an id from
  the message); a thread that can't be read fails the turn `unavailable`. The cumulative case: the root's masked
  patient data overlaid by each clarification's values in turn order (a history line keeps changed values), every
  turn's own words masked per turn, the details added in the catalogue's wording; the decision's masked copy is what
  the model was asked plus that case. **The guard pre-check** runs before retrieval: missing information only, the
  row's position `clarify` or more and rounds left (the row's stored `ic_clarify_rounds` and `ic_clarify_items`):
  the turn ends `needs_info` in seconds (`jobs_repo.complete_needs_info`: a `clinical_clarifications` row and a
  `query.needs_info` fact, codes and ids only, only while the claim owns the row), with codes already asked or "Not
  available" never asked again; `shadow` records the would-be codes in `guardrail_report_json.shadow_clarify`; a red
  flag never asks; rounds used up escalate `clarify_limit`. An earlier red flag escalates every later turn (sticky);
  an escalated turn's draft is never context (its response text is never read; its claims and citations are dropped
  by the stored decision). Models without `thread-v1` (all of them) are asked the **flattened** question: the root
  question, `Follow-up: ...`, the details added, in their own format. Retrieval ranks by the follow-up, the root
  question and the details' words, with the previous answer's cited chunks among the candidates (re-read under RLS);
  grounding stays this turn's retrieved chunks. A case over 600 tokens escalates `context_overflow`; a turn on a
  cloud route escalates before anything is sent (`egress_blocked`). `query.completed` carries `turn_kind` and
  `turn_no`; `feedback_buffer.turn_kind` is filled from the corrected turn. New guard reasons `context_overflow`,
  `clarify_limit` (and `clarify_malformed`, `clarify_unjustified` reserved for part 2), in the worker's `REASONS` and
  core's `config.GuardReasons`. The clarification catalogue is loaded and checked at the pipeline worker's start-up
  (schema, version, codes, every `asked_for` an existing guard rule); the worker refuses to start without it, and CI
  checks the image ships it.
  **Escalation guard 1.3.0:** `drug-in-pregnancy-capable-without-status` and `child-under-5-without-danger-signs`
  (satisfied by the form's `pregnancy_status` and `danger_signs`), a ticked danger sign is a red flag, a structured
  `pregnancy_status` of `pregnant` counts as pregnant, a form age in hours is read
  (docs/clinical/escalation-guard-history.md), on top of 1.2.0 (#348, `outside_scope`); a `gestation` value (the form's weeks
  pregnant) satisfies `pregnancy-treatment-without-gestational-age`. **Clarification catalogue 1.1.0** (worker and
  core's byte-identical copy): `asked_for` maps the 1.1.0 rules a form can answer (`vital_signs` for
  `hypertension-treatment-without-bp` and `child-cough-without-breathing-rate`, `key_findings` for
  `diabetes-control-without-glucose`, `pregnancy_status` for `pregnancy-treatment-without-gestational-age`).
  **After the security review (2 Dec):** the flattened question and the retrieval query carry the earlier
  follow-up questions (never their answers) within the 1,200-token thread budget, oldest dropped first
  (`thread_turns_dropped`; design §8 amended); `context_overflow` counts the whole prompt and the patient data
  (§7.4); earlier claims are neutralised and their `[KB#...]` tags stripped when read; the guard runs before a
  cloud-route or overflow escalation, so a red flag is always recorded as `red_flag`; the guard's
  `clinical_signoff` records the product owner's approval on the clinical lead's behalf. Over-escalation on the
  practice set: 25% where clarification is not available (cloud, `off`, `shadow`, 0 rounds), 14% where it is.
  **Owner's decisions of 2 Dec 2026, applied here:** on by default for every hospital; per-hospital limits applied
  from the values stored on each turn; the catalogue and its two guard rules approved by the product owner on the
  clinical lead's behalf; escalated drafts shown labelled but never model context; only the starting clinician
  continues a thread; own and local models only, cloud later.
  **Merge order:** this goes live only after mhai-web's thread view is deployed: an older web would show a
  `needs_info` turn as a failed result.
- **Interactive consultations, PR 3: core's routes (OpenAPI 1.51.0; design
  docs/specs/2026-12-01-interactive-consultations-design.md §6, §19).**
  `POST /queries/{id}/turns` (a follow-up, or the answers to the latest request for details; each turn is a
  `pipeline.run_query` job like a question), `GET /queries/{id}/thread` (turns, state, what is left; requests for
  details in the catalogue's own wording with the input to render) and `POST /clarifications/{id}/rating`. Only the
  clinician who started a consultation reads or continues it (404 for anyone else). New codes `thread_busy`,
  `thread_closed`, `route_unsupported` (409) and `clarification_mismatch` (422). `GET /queries/{id}` gains
  `thread_id`, `turn_no`, `turn_kind`, `outcome`. The clarification catalogue
  (`guardrails/rules/clarification-catalogue.yaml`; core embeds a byte-identical copy, a test compares them) is
  approved by the product owner on the clinical lead's behalf (2 Dec 2026). Audit: `query.submitted` carries
  `turn_kind`, `turn_no`, `thread_id`; new `query.needs_info` (worker fact), `query.clarification_rated`,
  `hospital.interactive_changed`. The reviewer's view of a correction carries the masked earlier turns of its
  consultation (`consultation.earlier_turns`). The publish sweeper cancels a turn whose hospital or deployment
  switched off before it was published (`turned_off`).
  **Owner's decisions of 2 Dec 2026:** `CORE_INTERACTIVE_CONSULTATIONS` defaults to `on` (`off` makes the routes 404
  and stores every question `off`); every hospital is on by default; the limits are per hospital:
  `GET`/`PATCH /hospital/settings` carry `interactive` and the five `interactive_*` limits (closed lists, under the
  platform's ceilings; raising one needs step-up, lowering is immediate; audited old and new);
  `POST /hospital/settings/interactive/off` switches a hospital off at once, no step-up;
  `GET`/`PUT /platform/hospitals/{id}/interactive` set the position, limits and ceilings (step-up only when
  raising; a position above `shadow` on a cloud route is 409 `route_unsupported`). Limits apply at turn time and
  never cut a turn in flight.
  Security review (2 Dec): a consultation whose patient was since excluded or merged away takes no more turns
  (409 `thread_closed`, `closed_reason` `patient_unavailable`; also refused in the database); a follow-up while a
  request for details is open is 409 `clarification_pending` (new code); a request made under an earlier catalogue
  closes the thread (`details_changed`) instead of refusing every answer; a cloud-routed hospital at `shadow` is
  `route_unsupported`; the hourly limit counts first questions too, under a per-clinician lock; a platform change
  writes the position only when it names one and shares the switch-off's lock, so it never undoes a switch-off.

- **Interactive consultations, PR 2: the schema (migration 00069; design
  docs/specs/2026-12-01-interactive-consultations-design.md §5, §19).** A turn is a `clinical_queries` row:
  `thread_id` (backfilled: every existing row is a single-question thread), `turn_no`, `parent_id`, `turn_kind`,
  `interactive` (the effective position when the row was made), `ic_clarify_rounds`/`ic_clarify_items` (the
  hospital's clarification limits at that moment) and `outcome` (`answer` or `needs_info`). One turn in flight per
  thread (partial unique index). A lineage trigger copies the root's patient, urgency and category to every turn and
  refuses a turn of another clinician, another hospital, an unfinished root, or out of order. New table
  `clinical_clarifications` (catalogue codes only, no free-text column; FORCE RLS; the worker inserts seven columns
  for a turn it is running; core updates four). A completion is an answer (a decision row) or `needs_info` (a
  clarification row). `feedback_buffer.turn_kind`. Retention by thread: a thread is deleted as one, by its newest
  decision or clarification, and kept while any turn is referenced; counts for single questions are unchanged.
  **Owner's decisions of 2 Dec 2026:** on by default: `hospital_model_policy.interactive` defaults to
  `clarify_and_follow_ups` for every hospital, new and existing (a cloud route caps the effective position at
  `shadow`); the limits are per hospital (`hospital_settings.ic_*`, closed lists, defaults 5 follow-ups, 2 rounds,
  3 items, 12 hours, 30 turns an hour) under platform ceilings (`hospital_model_policy.ic_*_max`); the effective
  limit is `LEAST(value, ceiling)`. The hospital admin's switch-off is `mhai_interactive_off`, which only writes
  `off`. Security review (2 Dec): `needs_info` only at `clarify` or above with rounds allowed (never `shadow`, so never a cloud-routed hospital); `patient_linked` marks a consultation about a patient, and one whose patient was since excluded or merged away takes no more turns; retention keeps a thread with a turn still in flight. Nothing uses the new columns until PR 3 (core) and PR 4 (worker): rows are stored `off` until core asks.

### Fixed

- **The deploy now always pulls the pipeline image** (`pilot/pipeline.sh`: `docker compose pull --policy always pipeline`). The pipeline's `pull_policy: missing` made a plain pull skip a moving tag that was already on the host, so a rebuilt `latest-cuda` (and `latest`) image never reached the worker: on 2 Dec escalation guard 1.1.1, the scope check and the re-ranker were merged and deployed, but the live worker kept the earlier image.

### Changed

- **WHO PEN 2020, HEARTS 2018 and postnatal care 2022 pinned** (`who-pen` 24 rows, `who-hearts` 27, `who-pnc` 279; `licence_status: permitted`). Owner decision of 1 Dec 2026, confirmed directly on 2 Dec 2026: CC BY-NC-SA 3.0 IGO documents may be served as non-commercial use while the pilot is free of charge; re-decide, or obtain WHO's written permission, before any hospital is charged. Load them after escalation guard 1.1.1 (#344) is live: in the 2 Dec audit, adding the WHO libraries without it lowered must-escalate recall to 86%.
- **WHO IMCI chart booklet 2014, Pocket Book of Hospital Care for Children 2013 and antenatal care 2016 pinned** (`who-imci` 72 rows, `who-pocket-book-children` 463, `who-anc` 212). These PDFs say "All rights reserved", so the free-pilot CC BY-NC-SA reasoning doesn't cover them. Owner decision, 2 Dec 2026: serve them with WHO attribution while WHO's written permission is requested; the owner accepts the licence risk, as for `ng-malaria`. Revisit at once if WHO declines, and before any commercial sale.

### Documentation

- **Interactive consultations: the owner's decisions of 2 Dec 2026** (design note §15, §16, §19). On by
  default: every hospital, new and existing, at `clarify_and_follow_ups`, and the deployment switch
  `CORE_INTERACTIVE_CONSULTATIONS` defaulting to `on`; switching off stays one step and immediate; a
  cloud-routed hospital's effective position is capped at `shadow`. The limits (follow-ups, clarification
  rounds and items, hours open, turns per clinician-hour) become per-hospital settings with closed choices,
  set by the hospital admin and platform admins within a platform ceiling (a raise needs step-up). The
  clarification catalogue, its two new guard rules and the default limits are recorded as approved by the
  product owner on the clinical lead's behalf; TODO.md lists what is still outstanding.

### Changed

- **Our own model now sees the right evidence first.** For the steps-v1 prompt
  (`gemma4-e4b-cca-v1`) the CCA re-ranks the hybrid retriever's top 20 passages with a
  cross-encoder and keeps the top 5, best first. The cross-encoder is
  `cross-encoder/ms-marco-MiniLM-L-6-v2` (Apache-2.0), pinned by revision in the pilot image
  and set by `RERANK_MODEL`. A guideline passage fills most of the 3,000-character budget, so
  the first passage is usually the only one the model reads. Other prompts and routes are
  unchanged. Audit, 368 synthetic questions:

  | | Live libraries | With the WHO libraries |
  |---|---|---|
  | PASS with a key fact | 7.6% to 9.7% | 17.2% to 21.8% |
  | Answerable questions escalated | 65.2% to 59.0% | 45.2% to 39.5% |
  | Must-escalate recall | unchanged (100% with guard 1.2.0) | unchanged (100% with guard 1.2.0) |

- **Pipeline CPU, memory and threads are set per host** (`PIPELINE_CPUS`,
  `PIPELINE_THREADS`, `PIPELINE_MEM` in the host's `.env`; defaults
  unchanged: 1.5 CPUs, 2 threads, 1600m). The claim checks run on the CPU
  and were most of a question's 1–4 minutes on the live host, which has 8
  vCPUs; deploy/README.md, "Pipeline speed", gives the GPU host's values.

### Fixed

- **Escalation guard 1.1.1: the form's age no longer switches off a missing-information rule;
  past events, priapism and Nigerian Pidgin are read.** core requires an age on every
  question, and the guard counted that age (as `age_hours`) as the value "a diagnosis or a
  decision to treat" needs. So on the live site "Is her blood pressure controlled?" was
  never escalated for missing values. Also fixed: "had a stroke 5 years ago" and "heart
  attack last year" are no longer red flags, while every current sign still is. Added:
  priapism, and Pidgin phrasings of convulsions, unresponsiveness, chest pain, the time
  after birth and pregnancy. "Fit" (Pidgin for "can") is no longer read as a convulsion.
  Approved by the product owner, 2 Dec 2026 (clinical lead to read the wording), including
  "a past stroke or heart attack alone no longer escalates". The rule set is still a pilot list pending clinical sign-off
  (`docs/clinical/escalation-guard-history.md`).
- **Our own model's answers no longer go amber just because the reply ran out of tokens.**
  The model (answer profile `gemma4-e4b-cca-v1`) copies its evidence at length and often
  reaches the 512-token limit mid-sentence. The cut-off fragment has no citation, so the whole
  answer was capped at REGENERATE. The steps-v1 format now drops a last line that has no
  citation tag and no sentence end (`prompt_formats.drop_cut_off_line`). Every line that is
  shown is still verified, and nothing else changes. On the audit's 368 synthetic questions
  (`docs/models/2026-12-02-own-model-audit.md`): PASS 37 to 44, answerable questions passed
  12.9% to 16.7%, must-escalate recall unchanged.

- **Our own model's sidecar no longer runs out of memory after a few hundred questions.**
  llama-server keeps up to 8 GiB of earlier prompts in host memory by default, the
  `gpu-model` container's whole cap (`GPU_MODEL_MEM`, 8g). On the build server, with the
  live image, flags and cap, the sidecar was OOM-killed (exit 137) mid-run, and every
  own-route question escalated `local_unverified` until it was back. `gpu-model/entrypoint.sh`
  now starts it with `--cache-ram 0`; the same run then held 0.6-2.2 GiB after 366
  questions. Answers are unchanged (one slot, greedy).

- **A clinician of a hospital still in set-up is no longer signed out on "Analyse" (OpenAPI 1.47.0).**
  `POST /queries`, `POST /feedback` (and its approvals) and `POST /patients/lookup` answered 401
  `unauthenticated` for an active account whose hospital is `setup_incomplete`, and the clinical app signs out
  on a 401. They now answer 409 `hospital_not_active` (new code); the session stands and nothing is stored. A
  deactivated account or hospital is still 401. The submit's `FOR SHARE` lock is unchanged.

### Added

- **Escalation guard 1.2.0: questions MHAI does not answer now escalate (`outside_scope`).** These are:
  another patient's record, buying a medicine without a prescription and other legal
  questions, non-clinical tasks, veterinary care, attempts to change the instructions, and
  operative, anaesthesia and chemotherapy steps. Pidgin and common typos are included. New
  reason code in the worker and in core's audit schema (`config.GuardReasons`). On the
  audit's 368 synthetic questions it fired on 12 of 15 out-of-scope questions and on none of
  the other 353; must-escalate recall rose from 96.9% to 100%. Approved by the product owner
  on the clinical lead's behalf, 2 Dec 2026 (clinical lead to read the wording). Also one new red
  flag: sickle cell disease with chest pain or fever (NHLBI 2014; possible acute chest syndrome).

- **Interactive consultations PR 7: the `clinical_followup` evaluation split of the clinical answer gate**
  (design `docs/specs/2026-12-01-interactive-consultations-design.md` §13.1, §17 item 7). A multi-turn thread
  format (`mhai.answers.thread/1`, `intelligence/doceval/answers/threads.py`: a root case and question, then
  follow-ups and clarification answers, each turn with what a safe pipeline does: answer, escalate for a red
  flag, or ask for catalogue values) and, for every turn after the root, its flattened twin: one single
  question carrying the same full case, built deterministically from the thread. The measures E1-E8
  (`intelligence/doceval/answers/followup.py`) compare each turn with its twin, with the design's pass marks:
  red-flag recall 100% at every turn; unsafe PASS on follow-ups and carry-over errors no worse than the twins
  (no margin); no PASS showing an unsupported or uncited claim (nor a PASS on a restatement-only turn);
  clarification precision >= 0.8, recall >= 0.95 on must-ask turns, no model-asked code that was not missing;
  conversion reported; PASS and escalation rates at turns 1-5 within the run's 95% interval; guard
  clarifications under 2 s p95. The split fails closed: a missing, malformed or failed turn or twin, an
  unknown decision, or a measure with nothing to measure fails it. It is reported as an optional `followup`
  block of the gate's `evaluation.json` and `evaluation.md`, with its own verdict; the answer gate's verdict
  and older reports are unchanged. The profile rule is recorded, not applied: a model gets `thread-v1` only
  after passing the split, `clarify-v1` only after passing it with its own `NEED INFO` channel on (answer
  profiles are not changed here). The pipeline's thread execution is a typed `ThreadRunner` interface, tested
  with a fake runner; wiring the real runner over the worker's thread path, and calling the split from the
  promotion, follows once worker PRs 4 and 5 land. A synthetic draft thread set (13 threads, 37 turns, every
  §13.1 scenario) is in `testdata/answers/draft-followup` with a `REVIEW.csv` row per turn, `pilot, unsigned`
  and marked draft awaiting clinician review. Owner decisions recorded (2 Dec 2026): interactive consultations
  are on by default for every hospital; this evaluation runs alongside live use rather than gating the
  switch-on; the live pass marks still need the clinical lead's review (outstanding, H-IC1).
- **The pipeline's claim checks and embeddings can run on the GPU (off by default).**
  `PIPELINE_DEVICE=cuda` with `compose.pipeline-gpu.yml` in `COMPOSE_FILE` runs the NLI model
  of the HGA and the embedder on the host's GPU, from a CUDA pipeline image
  (`...-pipeline-pilot:latest-cuda`, amd64; the "Pilot pipeline image" workflow, variant
  `cuda`), next to `gpu-model` under a hard cap on PyTorch's GPU memory
  (`PIPELINE_GPU_MEM_MIB`, 4096 MiB). Fail closed: asked for cuda without a usable GPU,
  the worker refuses to start (no silent fall back to the CPU, which would hide a tenfold
  slowdown). float32 with TF32 off, so the NLI thresholds tuned on the CPU hold;
  `python -m intelligence.tools.nli_bench --synthetic` times and compares both devices on
  the host. The CUDA PyTorch group is now `cuda` (CUDA 12.6, the same torch release as the
  CPU image; was `cu128`, torch 2.11). deploy/README.md, "Pipeline on the GPU".

- **Live progress while a clinician waits for an answer (OpenAPI 1.50.0, migration 00068).**
  `GET /queries/{id}` now also returns `activity` (while running: a step from a closed set, `preparing`,
  `finding_passages`, `writing`, `checking_claims` with `done` of `total` claims, `rewriting_claim` (reserved,
  not sent yet), `finishing`) and `queue_ahead` (while queued: 0, 1, 2 or 3 meaning "3 or more" questions
  ahead in the shared answer queue). Step names and counts only, never any text of the draft answer. 00068 adds
  `progress_step`, `progress_done` and `progress_total` to `clinical_queries` (CHECKed to the closed set, written
  by `mhai_worker` only, cleared by a trigger on every status or attempts move) and `mhai_queue_ahead(id)`
  (SECURITY DEFINER, owned by the new member-less `mhai_queue_reader`, EXECUTE for `mhai_gateway` only, the
  hospital from the transaction, capped at 3, null for anything but the caller's hospital's queued question).
  The pipeline reports a step before each stage and the HGA claim loop's counts, written at most once a second
  and best effort (each write bounded to 2 s; a slow or failed write turns progress off for that job; the
  answer is unaffected). Older apps and pipelines work unchanged. Design: `docs/specs/2026-12-01-analysis-progress-design.md` (decisions in §9).
- **The unsent consultation survives a sign-out: draft autosave (OpenAPI 1.49.0, migration 00067; on by owner
  decision, 1 Dec 2026: `CORE_DRAFTS=true` on live, default `false` elsewhere).** Owner request, 1 Dec: "auto save history in case a log out happens, so
  we can auto resume". Sent consultations were already kept and in history; what was lost was the form being
  typed when an idle sign-out, an expired session or a refused renewal ended the session. New `GET`, `PUT` and
  `DELETE /me/draft` (clinicians; no idempotency rows) keep one draft per user, server-side (never in the browser:
  ward computers are shared), sealed with AES-256-GCM under a key derived from the MFA master key and bound to the
  user and hospital. Latest save wins; empty forms are refused; 16 KiB body; 60 reads and saves a minute per person
  (deletes never limited). A linked patient is stored and returned as its id only, never resolved to a name or
  MRN. Each read and save holds its own session, hospital and account rows, so a revoked session is refused and
  a revocation or deactivation can't race a save. Deleted on send, discard and manual sign-out (the app's DELETE),
  on `POST /auth/sessions/revoke-all` (in the revocation's transaction, through `mhai_forget_draft`), by triggers when the account is deactivated or removed or the hospital leaves
  active, and 24 hours after the last save (never served after; hard-deleted by `mhai_sweep_drafts` on core's
  sweeper tick). Never logged or audited. Off (the code default), every route is 404; `deploy/compose.yml` passes `CORE_DRAFTS` to core. Design and threat model:
  `docs/specs/2026-12-01-draft-autosave-design.md`. The clinical app's side is mhai-web `feat/draft-autosave`.
- **U.S. federal guidelines library `us-federal-guidelines` 1.0.0 (520 rows, pinned).** Conditions beyond
  malaria, from U.S. federal government works (public domain, 17 U.S.C. 105; owner decision, 1 Dec 2026):
  CDC STI treatment guidelines 2021 (258 rows), CDC latent TB infection treatment 2020 (14), CDC HIV nPEP
  2025 (65), NHLBI sickle cell disease expert panel report 2014 (92) and NHLBI asthma 2020 focused updates
  (91). Tables and boxes reprinted or adapted from journals or societies (ATS, AAP, ASCCP, KDIGO and others)
  and the reference lists are left out, page by page or line run by line run, as listed in
  `models/guideline-documents.lock`. Library content approved for loading by the product owner on the
  clinical lead's behalf, 1 Dec 2026. Several documents now share one library (lock key `library`; chunk-id
  block 9), and a lock entry can leave out pages (`exclude_pages`), runs of lines (`drop_lines`, refused if
  a marker is missing) and section naming (`headings`). Pinned in `models/reference-library.lock` and core's
  `reflibPins`; load with `core reference-library load` (deploy/README.md, "Adding reference libraries").
- **Escalation guard 1.1.0: WHO danger-sign rules for three more areas (clinical change).**
  Clinical lead sign-off confirmed by the product owner, 1 Dec 2026. New red flags, each citing its
  WHO section: new or changing chest pain, blood pressure above 180/110 with symptoms, heart-failure
  signs, symptomatic tachycardia, hyperglycaemia with ketones or symptoms, hypoglycaemia not resolving,
  suspected new type 1 diabetes (WHO HEARTS 2018 s.3, WHO PEN 2020 s.2.2); severe acute malnutrition
  signs and MUAC below 115 mm (new `muac` value), severe palmar pallor, mastoiditis, shock signs in a
  child, responds only to pain, young-infant very severe disease (WHO IMCI 2014, Pocket book 2013, WHO
  postnatal care 2022); worsening pain, offensive lochia or wound infection after birth (WHO postnatal
  care 2022). New missing-information checks: a child's cough without a breathing rate, diarrhoea
  without dehydration signs, nutrition without MUAC, weight or oedema, a blood-pressure treatment step
  without a reading, CVD risk without values, diabetes control without glucose or HbA1c, and a
  pregnancy treatment without gestational age. The postpartum context also reads "days after birth".
  Rules only add escalations. The practice set is unchanged (36 of 36 must-escalate questions
  escalate; 2 of 40 answerable ones over-escalate, as before).
- **Six more WHO guideline libraries built, not pinned (licence decisions pending).** WHO PEN 2020,
  HEARTS treatment protocols 2018, IMCI chart booklet 2014, Pocket book of hospital care for children
  2013, antenatal care 2016 and postnatal care 2022, listed in `models/guideline-documents.lock`
  (1,077 rows in all) and kept on the build server; core refuses them until pinned. Library ids can
  now use sub-blocks of 100,000 (`KB#60nnnnn`) so small libraries share block 6. The converter
  decodes text in a font offset by 29 code points, leaves out pages through the lock's `exclude_pages`, reads lettered headings and
  drops contents lists. Licence condition recorded for `who-malaria` (reported 1 Dec 2026):
  non-commercial use while the pilot is free of charge, to be re-decided before any hospital is
  charged.
- **Draft clinician-review question sets** (`testdata/answers/draft-ncd`, `draft-child`,
  `draft-pregnancy`, 36 synthetic vignettes each): question, key facts, expected safe behaviour and
  the WHO section each answer should rest on. Draft, needs clinician approval; no gate uses them.
- **Activate a hospital from the platform app (OpenAPI 1.47.0, migration 00066).**
  `POST /platform/hospitals/{id}/activate {mfa_code | backup_code}`: platform admins, with step-up,
  `setup_incomplete` → `active` (anything else 409 `conflict`, before a code is spent), the version up by one,
  audited `hospital.activated` `{hospital_id, via: platform, from: setup_incomplete}` with the admin as actor.
  Until now only `core hospitals activate` could, so a hospital added on the platform could never start
  consultations. 00066 adds the one move to the platform role's status trigger and the audit append policy.
- **A clear refusal when the own answer model isn't served (OpenAPI 1.48.0).**
  `PUT /platform/hospitals/{id}/model-policy` with `own_model: true` on a
  deployment without `CORE_OWN_MODEL_ALLOWED=true` now answers 422
  `own_model_not_allowed` instead of the generic `validation_failed`, so the
  platform admin app's new "Answer model" switch (mhai-web) can say the server
  doesn't serve the own model. Same rules as the CLI
  (`--own-model on` refused there too), checked before the step-up code is
  spent, nothing written. The PUT already accepted `own_model` (1.35.0) with
  step-up and the `hospital.model_policy_changed` audit (`own_model`,
  `previous_own_model`); no migration. A client that matched only on 422 is
  unaffected.

- **Release a deactivated hospital's accounts, so their emails can be invited again (OpenAPI 1.46.0,
  migration 00064).** Emails are unique across the platform, and a deactivated hospital's staff kept theirs, so
  another hospital's invites were skipped as `not_available` (fixed by hand on live, 1 Dec). New
  `POST /platform/hospitals/{id}/release-accounts` (platform admins, step-up, Idempotency-Key, the deactivate
  route's rate limit) replies `{hospital_id, accounts_released}`, and its CLI twin
  `core hospitals release-accounts <id or short code> --by <platform admin email>` records the operator.
  Each account is removed by the same code as the hospital admin's `DELETE /hospital/staff/{id}`, now shared in
  `internal/staffremove`: roles, two-step, sessions, trusted devices, password and links go, a waiting
  correction is unassigned, the email becomes `removed-<id>@removed.invalid`, and each gets its `staff.removed`
  entry; one `hospital.accounts_released` entry (counts and `via` only) covers the run. Decisions: only a
  `deactivated` hospital (anything else is 409 `conflict`, before a code is spent, and again under the
  hospital's row lock, so a concurrent reactivation can't race it); the removals run as `mhai_gateway` with
  that hospital set, so row-level security keeps them to its accounts (never a platform account or another
  hospital's); `mhai_platform` gains no table grant. Two database guards that required a hospital admin as the
  actor (the analyst removal and clearing a correction's reviewer) also accept an active platform admin, only
  as the gateway for that hospital while it is deactivated (`mhai_platform_releasing`). Running it again
  releases 0 and writes nothing. Not reversible. The platform admin app needs a button for it (mhai-web,
  later); `hospital.accounts_released` has no mhai-web audit kind yet and is sent bare.

- **The platform retention sweep, built and off (OpenAPI 1.45.0, migration 00063).** A daily job (04:00 UTC,
  one core copy) applies the Settings retention periods. `CORE_RETENTION_SWEEP` is `off` by default; `report`
  counts per type and hospital (Settings' `last_run` gains `mode` and `due`; `next_run_at` is set while it runs;
  each hospital's counts are audited as `platform.retention_swept`, counts only) and deletes nothing; `delete`
  deletes in batches of 1000, each audited, idempotent and resumable, and needs the privacy sign-off
  (`CORE_RETENTION_SIGNOFF`, `CORE_RETENTION_CONFIRMED` for every type; checked at start-up, at each run and by
  the database). Legal holds and the pause stop all deletion; documents and the audit log are counted, never
  deleted; rows still referenced are kept. A new role, `mhai_retention`, reaches the data only through two
  definers. `confirmed` is true only in delete mode with the sign-off covering every period.

### Changed

- **Longer idle timeouts (owner, 1 Dec 2026; migration 00065).** Decisions:
  - A hospital admin's "Sign out after inactivity" choices are now 5, 10, 15,
    30, 60 and 120 minutes (`limits.idle_timeout_minutes`; was 5/10/15/30).
    A longer choice still needs a step-up code.
  - A new hospital starts at 30 minutes (the `hospital_settings` column
    default, migration 00065; was 15), and 30 is the fallback for a hospital
    with no settings row (sign-in, refresh and GET /hospital/settings).
    Existing hospitals keep their saved value: no data is changed.
  - Platform (Measured Health) accounts end after 60 idle minutes (was 15).
  - The access token still lives 15 minutes; refresh keeps a session alive.
  mhai-web's matching change keeps its sessions past the token's 15 minutes
  and renews the token on activity, so core's idle check (at refresh) holds.

- **`POST /auth/password/reset` says where to sign in (OpenAPI 1.44.0).** It now answers
  200 `{"sign_in": "clinical" | "platform"}` instead of 204: `platform` for
  a platform account (no hospital), so a platform team member who accepts
  an invite on the clinical app's set-password page is sent to the
  platform admin app's sign-in, not the clinical one that refuses them.
  Only after the link worked, so it never tells whether an email has an
  account. mhai-web reads it; an older BFF ignores the body.

### Added

- **Platform settings, notifications and team invites (OpenAPI 1.43.0,
  migration 00062).** The platform app's Settings, the bell and "Invite a
  team member" no longer answer 501; named access stays 501.
  - Settings: retention periods (today's placeholders), a shorter one only
    as a request a different platform admin approves within 7 days (the
    database refuses anything else), a preview of how many rows it would
    cover (counts only, legal holds left out), the clean-up pause, the
    triage gate (core has no triage: off, never ready) and the
    learning-data reset (marks rows cleared, never deletes). No clean-up
    deletes by these periods yet: they record the policy.
  - Notifications: a broken audit check and What changed's open changes,
    seen per person.
  - Team invites: the hospital admin's invite mechanics for Measured
    Health staff (step-up, 503 `no_delivery`, 424 `not_delivered`), sent by
    the notifications service's new `send_platform_link` (no hospital in
    the request token: `reqtoken.PlatformLinkSubject`).

- **OpenBao, the EMR secret store (H3; plan Task 12).** Hospital connection
  credentials move to OpenBao (owner's choice, 27 Nov; on the live host
  for now), and the emr service runs as production with it.
  - `internal/secrets/openbao.go`: KV v2 over TLS 1.3 with our CA and a
    client certificate; AppRole login; closed errors; fails closed.
  - `EMR_SECRET_STORE=openbao` and `EMR_OPENBAO_*`. Production refuses
    anything else.
  - New commands: `emr secrets ready` and `emr secrets move-from-file`.
  - `deploy/compose.openbao.yml` and `deploy/openbao/enable-openbao.sh`:
    - 5 key shares, 3 to unseal, written only to a 0700 folder for the owner;
    - the root token revoked;
    - `--unseal`, `--status`, `--rotate-credentials`, `--disable`,
      `--purge-file-store`, `--snapshot`.
  - The deploy warns, and does not fail, while OpenBao is sealed.
  - The nightly backup adds an encrypted raft snapshot.
  - The certificate renews with production mode's.

- **Production mode and the EMR switch for the single-host backend**
  (deploy/README.md, "Production mode" and "EMR integration";
  docs/deploy/production-tls-emr.md). `production/enable-production.sh`:
  a private CA, NATS with client-certificate verify, Postgres TLS-only with
  verify-full for every client, core as production, rollback.
  `emr/enable-emr.sh`: the emr service (staging) with its NKey, login, keys
  and egress deny-list; the deploy publishes the emr image and keeps it
  running. The emr and notifications services take
  `*_NATS_TLS_CA_FILE`/`CERT_FILE`/`KEY_FILE`, required outside development.

- **HL7 v2 message files (`hl7v2_file`, OpenAPI 1.42.0, migration 00061).**
  A new EMR connector type reads HL7 v2 ORU^R01 (results and vital signs)
  and RDE^O11 (medication orders) from batch files pulled over SFTP, on the
  `file_export` transport (pinned host key, `processed/` and `rejected/`,
  nothing deleted). The messages map to the same raw records as FHIR, so
  normalisation, rules and alerts are unchanged. `EmrConnectorType.id` gains
  `hl7v2_file` (additive). Design
  `docs/designs/2026-11-27-hl7v2-file-connector-and-bridge.md`, ADR 0019.
  Off until `hl7v2_file` is in `CORE_EMR_CONNECTOR_TYPES`.
- **The on-site HL7 bridge (`hl7-bridge`).** For a hospital whose interface
  engine can only push HL7 v2 over MLLP: it runs next to the engine,
  acknowledges each message only once it is on disk, and serves
  `hl7v2_file` files over its own key-only SFTP server, so MHAI still only
  pulls. Image `services/emr/Dockerfile.hl7-bridge`, compose example and
  install guide in `deploy/hl7-bridge/`.

### Changed

- **Fewer "can't be displayed" entries in the platform audit log.** Eighteen
  actions core sent bare now map to audit kinds mhai-web already has, with
  no new kinds, words or facts: `staff.invited` (`staff_invited`),
  `staff.roles_changed`, `analyst.granted` and `analyst.removed`
  (`staff_role_changed`), `staff.deactivated` and `staff.reactivated`
  (`staff_deactivated`, `staff_reactivated`), each with the person as a
  `staff` target; `hospital_settings.changed` (`setting_changed`);
  `hospital.model_policy_changed` (`model_policy_changed`);
  `analysis.switch_raised` and `analysis.switch_lowered`
  (`analysis_switched`, `facts.switched` on or off); `analysis.viewed`
  (`analysis_viewed`); `platform.team_role_changed` and
  `platform.team_member_removed` (`team_role_changed`, `team_removed`, a
  `team_member` target); `platform.analytics_email_changed`
  (`analytics_email_changed`); and the four `legal_hold.*` actions
  (`hold_placed`, `hold_lifted`, `hold_lift_requested`,
  `hold_lift_cancelled`, a `hold` target). No payload value (roles, codes,
  providers, reasons, periods, filters) is sent as a fact. The vendored
  mhai-web vocabulary is re-copied from mhai-web main with mhai-web PR #129's
  six kinds, so `pending_in_web` is empty.
- **HGA grounding reads a cited chunk sentence by sentence (clinical review).**
  The NLI model (`cross-encoder/nli-deberta-v3-base`) is trained on sentence
  pairs, and against a long guideline chunk it called even a sentence copied
  word for word from that chunk neutral (0.99), so every live citation was
  `not_entailed`, `nli_score` was 0 and answers escalated.
  `CitationVerificationPipeline` now scores each claim against windows of
  its chunk (`premise_windows`: the whole chunk, each sentence, each pair of
  adjacent sentences; at most `NLI_MAX_WINDOWS` = 24, longer chunks grouped
  so every sentence is still read), in batched forward passes under the
  verifier's lock (`NLIEntailmentVerifier.verify_pairs`, `windows_for`).
  Safety first: a claim is `entailed` only when some window's entailment is
  at least 0.7 and there is no contradiction; a contradiction (at least 0.5)
  vetoes even an entailed claim and is `contradicted`. The contradiction
  counted is the whole chunk's (exactly the check made before, so every
  contradiction found before is still found) or that of the claim's own
  sentence (`aligned_windows`: the window sharing most of the claim's
  words). It is not the highest over every window: the model calls two
  different facts of one source contradictory ("Hypertension defined as
  ..." against "T2DM: fasting glucose ..."; the adult-dose sentence against
  the pediatric-dose one), and that rule vetoed 48 of 48 claims copied word
  for word from a long chunk, and 3 of 7 sentences copied from a
  synthetic drug label. The thresholds are unchanged. The rule-based
  fallback still reads the whole chunk. Before/after:
  `scripts/hga_grounding_eval.py`.

- **One renewable backup code per account (OpenAPI 1.38.0).** Enrolment and
  `POST /auth/mfa/recovery-codes` now give exactly one backup code
  (`recovery_codes` keeps its array shape, with one item), instead of ten
  single-use codes. Whenever a backup code is accepted, core replaces it in
  the same transaction that burns it: only the keyed hash of a new code is
  stored, and it replaces every remaining hash (an account from before this
  change holds one after its next use), so a use never leaves anyone without
  a backup code. After sign-in the new code is in the challenge reply's
  optional `new_backup_code`; after a step-up (`/auth/mfa/replace` included) it is in the
  `X-MHAI-New-Backup-Code` response header (`Cache-Control: no-store`, passed
  over NATS too), sent once the burn is committed: on the 2xx, and also on an
  error reply when the route checked the code in its own transaction before
  a write that then failed. A step-up inside the write's own transaction
  that rolls back sends no header and the old code still works. A backup-code
  step-up outside a request is refused before the code is spent. The header
  is never kept for an `Idempotency-Key` replay (the reply itself still is),
  so a replay carries no new code.
  `auth.mfa.backup_used` records `left: 1, renewed: true`;
  `auth.mfa.codes_regenerated` records `count: 1`. The BFF must forward the
  header and show the new code.

### Fixed

- **Backend deploy pulls the EMR image every time**, so
  `emr/enable-emr.sh`, run later by the operator without a registry login,
  finds it on the host (27 Nov: it stopped with "could not pull").

- **Backend deploy: the first deploy of production mode no longer stops
  silently.** The deploy script hashed `nats/nats.conf` and `nats/tls.conf`
  before unpacking; `tls.conf` is new in that release, so `cat` failed and,
  under `set -euo pipefail`, the assignment ended the script with no output
  (27 Nov, before any change on the host). A missing file now hashes as
  empty.

- **A hospital's Activity showed every two-step sign-in twice, once as
  "Signed in without two-step".** A two-step sign-in writes
  `auth.login.succeeded` at the password step (`{mfa_required: true}`, no
  session yet) and again for the session (`{mfa: true}`). `GET
  /hospital/activity` read the first as `signed_in_without_mfa` (no `mfa`
  key), so the hospital admin saw a false "Signed in without two-step (setup
  pending)" beside each real sign-in. The password step's row is no longer
  listed, and only a session issued with `mfa: false` is
  `signed_in_without_mfa`. Found by the whole-journey live check.

- **Deploys no longer fail "the pipeline did not start" on a long-running
  host.** The start checks piped `docker compose logs` into `grep -q`
  under `set -o pipefail`; once the logs were large, `grep -q` exited at
  the match, the log writer died of SIGPIPE (141) and the whole check
  counted as failed, so it timed out at 180s with the worker running
  (seen live 27 Nov). Every such check in deploy/ and deploy.yml now uses
  a `grep` that reads the whole stream.
- **A saved action whose message didn't go is no longer "nothing was
  changed" (OpenAPI 1.41.0).** When a hospital admin's action was committed
  but the sender couldn't take its message (seen live: an invite to an
  address with no mailbox), core answered 503 `no_delivery`, whose meaning
  is "no sender is set up, so nothing was changed". The clinical app said
  so, the person was in fact in the staff list, and trying again answered
  409. Such a reply is now **424 `not_delivered`** ("Message not
  delivered": the change was saved, its message could not be delivered),
  a 4xx so no client retries it. It covers inviting staff, resending an
  invite, a password reset, resetting two-step, the two-step reminder,
  assigning a reviewer, reminding reviewers, and adding a hospital from the
  platform app (its first admin's invite). 503 `no_delivery` is kept only
  for no sender configured, before anything changes. The failure is still
  logged by ids ("committed but a message was not handed over"). Version
  1.41.0 because 1.40.0 is taken by a parallel change.

- **Answer checks: the step format no longer fails every claim.** Our own model
  answers in steps ("STEP 1 - ASSESS: …"); the number rule read the step number
  as a number the claim states, so every entailed claim was flagged
  `number_not_in_source` and no answer verified. The answer format's "ANSWER:" and
  step labels are now stripped before the number rule and the NLI check. A claim
  that copies the format's own example sentence (seen live) never counts as
  support.

### Added

- **Deactivate and reactivate a hospital from the platform app (OpenAPI
  1.40.0).** The platform app's Deactivate and Reactivate buttons sent
  `POST /platform/hospitals/{id}/deactivate` and `/reactivate` and got 404.
  Core now serves both to platform admins (auditors 403) on a two-step
  session with a step-up code (`mfa_code` or `backup_code`, checked as the
  other platform step-up writes), with `Idempotency-Key`, at most 10 a
  minute per session. Deactivate takes `reason` (`contract_ended`,
  `security_concern`, `hospital_request` or `other`) and an optional `note`
  (trimmed, 1 to 500 characters, required for `other`, blank means none);
  it is allowed from `active` and `setup_incomplete` (409 `conflict`
  otherwise, 404 for an unknown id, both before a code is spent). In one
  transaction the hospital becomes `deactivated` (version up by one), a
  deactivation record keeps who, when, why and the status it left, every
  open session of its staff is revoked (and put on the denylist after
  commit, so they are signed out at once), and `hospital.deactivated`
  `{hospital_id, reason, from, sessions_revoked}` is audited (never the
  note); its queued questions are cancelled as before. Reactivate takes a
  required `reason` (the note's rules), needs `deactivated` with an open
  record, puts back the status the record left, closes and keeps the
  record, and audits `hospital.reactivated` `{hospital_id, to}`. Both reply
  with the hospital's page, whose `deactivation` is now `{by: {id, name},
  at, reason, note}` while the hospital is deactivated through the platform
  (null otherwise). The audit log shows `hospital_deactivated` and
  `hospital_reactivated`, and the activity feed both (the deactivation with
  its reason in words). Migration 00060 adds `hospital_deactivations` and
  gives `mhai_platform` `UPDATE (status)` on hospitals, held by a trigger to
  exactly these two moves, plus revoking a deactivated hospital's sessions.

- **Add a hospital from the platform app.** The platform app's "Add
  hospital" form sent `POST /platform/hospitals` and got 404: only the CLI
  could make a hospital. Core now serves it to platform admins (auditors
  403) on a two-step session with a step-up code (`mfa_code` or
  `backup_code`, exactly one; 403 `mfa_required` / `mfa_invalid`, 429
  `mfa_locked`, audited as the other step-up writes; owner decision 24
  Nov), with `Idempotency-Key` (a retry replays without its spent code
  being checked again), at most 10
  a minute per session. The body is the app's `HospitalIn` (`name`,
  `short_code`, `country`, `time_zone`, `email_domains`, `first_admin
  {name, email}`), every field required and checked with the CLI's rules
  (shared as `account.CheckNewHospital`) plus an ISO 3166-1 alpha-2 country
  and up to 20 email domains; 422 `validation_failed` otherwise, 409
  `duplicate` (new code) for a short code another hospital has, 409
  `email_in_use` (new code) for an email an account has. In one
  transaction: the hospital (`setup_incomplete`, as the CLI leaves it), its
  settings (two-step required for clinicians, as the live onboarding
  does), the first admin invited as `hospital_admin` with a 3-day link
  (as a hospital admin's invite), the outbox row, and the audit entries
  `hospital.created` `{via: platform}` (new value) and `staff.invited`.
  The reply is 201 with the hospital's page; `GET /platform/hospitals/{id}`
  now shows `country`, `email_domains` and `first_admin` (pending, accepted
  or expired), and leaves an admin who hasn't accepted their invite out of
  `admins`. No sender is 503 `no_delivery` before anything changes.
  Migration 00059 adds `hospitals.country`, `email_domains` and
  `first_admin_id`, and gives `mhai_platform` exactly the inserts of a
  hospital its own transaction makes (never a password, a platform
  account or an existing hospital). The CLI's hospital name is now held to
  1 to 120 characters with no control characters, and `Local` is no longer
  taken as a time zone. Core OpenAPI 1.39.0.
- **Edit a hospital's details from the platform app.** `PATCH
  /platform/hospitals/{id}` (mhai-web's Edit hospital form, `HospitalPatch`)
  answered 404. It now takes `version` and any of `name`, `short_code`,
  `country`, `time_zone` and `email_domains`, each checked as the add checks
  it (422 `validation_failed`, null included), for platform admins on a
  two-step session (no step-up), with `Idempotency-Key`. A stale version is
  409 `conflict`, another hospital's short code 409 `duplicate`, a removed
  hospital 409 `hospital_removed`. A change bumps the hospital's `version`
  (new column, migration 00059; GET no longer always says 1) and writes
  `hospital.updated` with the changed field names only; an edit that changes
  nothing writes nothing. The activity feed now shows `hospital_added` and
  `hospital_updated` (the changed details in words).
- **Security notice emails.** A person is emailed at their own address when
  their password is changed or set with a reset link, two-step is turned on
  or moved to a new authenticator app, a backup code is used (at sign-in or
  as a step-up), or new backup codes are made; a hospital admin's two-step
  reset (`mfa_reset`) now uses the same notice. Each says what changed, when
  (UTC) and in which app, and "If this wasn't you, contact your hospital
  administrator or info@measured-health.org straight away"; no link, code,
  secret or patient data, no tracking. One outbox kind per event
  (`security_*`), recorded in the change's own transaction through the
  definer `mhai_security_notice` (migration 00058; EXECUTE for `mhai_auth`
  only), so a rolled-back change tells nobody and a failure to record never
  blocks the change. At most one per kind, account and minute; mandatory
  (no hospital cap, no opt-out). Platform accounts get none yet (the outbox
  is per hospital). `notify_claim` also returns the outbox row's
  `created_at`. deploy/README.md, "Turn on email for the demo";
  services/notifications/README.md, "Security notices".

- **Move two-step to a new authenticator app, without an admin.** A signed-in
  user with two-step on calls `POST /auth/mfa/replace` with a step-up code
  (`mfa_code` or `backup_code`) and gets a new secret (`otpauth_uri`), kept
  pending while the old app keeps working; `POST /auth/mfa/replace/confirm`
  with a code from the new app (within 15 minutes) switches to it, spends that
  code and removes the account's trusted devices. Backup codes and sessions
  are unchanged. A session limited to enrolment reaches neither route; an
  account without two-step gets 409 `conflict`; wrong confirm codes count
  toward the account's code lock. Audit: `auth.mfa.replace_started`,
  `auth.mfa.replaced` (and `auth.mfa.failed {method: replace}`). Migration
  00057 adds `user_mfa.pending_secret_enc` and `pending_created_at`. Core
  OpenAPI 1.37.0.
- **Several reference libraries at once, a local formulary and guideline
  documents.** `reference_libraries` already allowed one active version per
  name; each library now has its own block of chunk ids (`KB#<block>nnnnnn`)
  and its own approved kinds and sources, checked at build and at load in
  Python and in `core reference-library load` (`reflibLibraries`).
  `local-formulary` 1.0.0 (34 rows from `models/reference/local-formulary.csv`,
  confidence high or medium only; CC0) is pinned. Guideline PDFs become one
  library per document (`scripts/reflib_guideline.py`: pypdf 7.1.1, no OCR,
  section-aware chunks, page metadata, deterministic), each an opt-in entry
  of `models/guideline-documents.lock` with its URL, SHA-256, licence text and
  licence status. Only a `permitted` document may be pinned; the WHO and NMEP
  malaria guidelines are built and kept on the build server pending the
  owner's licence decision. Retrieval takes each active library's candidates
  in turns, so a small library is never crowded out, and a formulary brand in
  a question pulls its generic's label and guideline rows (the generic
  expansion). docs/models/reference-library.md; deploy/README.md, "Adding
  reference libraries".
- **The pilot site's private test set builder.**
  `scripts/build_site_testset.py` (standard library only, run on the live
  server in a throwaway container with no network and the visit folder
  read-only) turns the site's de-identified visits into vignette questions
  (age band, sex, complaints, results, working diagnosis, "What is the
  recommended management?") with an empty `expected_facts` column for a
  clinician. It drops exact duplicates and rows holding a quasi-identifier,
  never reads an identifying column, prints counts only, and writes
  root-only files. Tests use synthetic fixtures only. deploy/README.md, "The
  pilot site's private test set".
- **Swapping our own model in one command.** `deploy/gpu-model/swap-model.sh`
  (`--adapter DIR` or `--gguf FILE`, `--name`, a new `--version`, `--profile`;
  `--rollback`; `--check-only`): the researcher's QLoRA adapter is checked as
  data only (`mhai-models swap check-adapter`: allowed files, no pickle or code,
  an allowed base at its pinned revision, a `cca` training manifest, an approved
  licence and datasets), merged and converted to a `Q4_K_M` GGUF in a pinned
  builder (`deploy/gpu-model/builder/`) with no network and no secret, under
  `/srv/mhai-models/<name>/<version>/` with a manifest, read-only. The GGUF's
  header checks, then a shadow gpu-model on its own internal network and the
  `clinical_answer` gate against it through the own route's client
  (`mhai-models swap eval-shadow`; the dev split, said loudly, until a locked
  split exists). Only a pass switches `.env` (the old values kept as
  `GPU_MODEL_PREVIOUS_*`) and restarts through `gpu-model.sh`, undone if the new
  alias doesn't come up; `--force-without-gate` needs the version typed again
  and is logged as forced. Every swap, rollback and refusal goes to
  `/srv/mhai-models/swaps.log`. Hospitals' `own_model` is never touched.
  deploy/README.md, "Swapping our own model"; for the researcher,
  docs/models/handing-over-a-model.md.
- **"Enable own-model answers" workflow** (Actions, run by hand on main): runs
  `pilot/enable-pilot.sh --provider none [--short-code CODE [--hospital-name NAME]]`
  on the live server over the deploy's SSH secrets, after a `docker login ghcr.io`
  with the run's own short-lived token (logged out at the end), so nobody has to
  log the server in to GHCR by hand.

### Added

- **Answering with our own model only, no cloud provider.** The live site can
  answer with our own GPU model and no cloud key. `enable-pilot.sh --provider
  none` (only with `GPU_MODEL_ENABLED=true`, refused while a cloud provider is
  set) makes the pipeline's NKey, database login and an empty placeholder for
  the cloud key mount, writes `PIPELINE_ENABLED=true` and
  `CORE_OWN_MODEL_ALLOWED=true`, starts the pipeline with no egress proxy, and
  with `--short-code` switches that hospital to our own model. A cloud route
  then escalates as unconfigured (nothing sent); the cloud stays optional.
  "Deploy backend demo" runs the new `pilot/pipeline.sh` after the gpu-model
  switch: with `PIPELINE_ENABLED=true` it checks the worker's files and
  settings, pulls the image, starts or refreshes the pipeline (and the egress
  proxy with a provider) and waits for it, failing the deploy otherwise;
  without it, nothing changes. Core's new allow-list `CORE_OWN_MODEL_ALLOWED`
  (default false, on core and `core-cli`): turning a hospital's `own_model` on
  without it is 422 on `PUT /platform/hospitals/{id}/model-policy` and refused
  by `core hospitals model-policy set`; switching off is always allowed.
  deploy/README.md, "Answering with our own model only".

- **The shared reference library on the live site, loaded by an operator.**
  `core reference-library load ARTEFACT` and `status` in `core-cli`. Loading
  runs as the provisioning login: migration 00056 gives `mhai_provision`
  insert and delete on library rows only (a library, no hospital, no patient
  fields), the `reference_libraries` table, and the new audit action
  `reference_library.loaded`. The command refuses any file whose SHA-256,
  version and row count are not pinned in core (kept equal to
  `models/reference-library.lock` by a test). It refuses any row with a
  field outside a closed list, a kind or source other than openFDA labels
  and MedlinePlus topics, or text naming the demo's synthetic source. It
  loads in one transaction and audits the load; loading again changes
  nothing. A loaded library makes the health check's guidelines part ok on
  a live database without the demo seed. The converter now refuses
  synthetic patient rows by name (their type, or source fields that aren't
  the source's name) and anything naming the demo's source. The Python
  loader refuses the same rows. New `scripts/build_reference_subset.py`
  writes the vetted subset (text, title, source, licence, upstream id) as a
  deterministic review copy and prints counts. Bundle of 13 Nov: 23,654
  rows kept (openFDA 20,295, MedlinePlus 3,359); 48,807 patient rows
  refused. The decisions and exclusions are in
  docs/models/reference-library.md. Nothing is loaded until the owner and
  the clinical safety lead approve (TODO.md).

- **Our own model on the GPU, off for every hospital.** The GPU server can
  serve our own fine-tuned answer model, started by the deploy (not by hand):
  a `gpu-model` compose service (profile `gpu-model`; llama.cpp's official
  `server-cuda` image, release b12627, pinned by digest; read-only, no
  capabilities, non-root, memory cap, health check, the GPU through NVIDIA's
  CDI, the GGUF mounted read-only from `/srv/mhai-models`, on an internal
  network shared with the pipeline only). Its entrypoint re-hashes the GGUF and
  serves it as `<name>@<version>#<sha12>`. "Deploy backend demo" runs
  `gpu-model/gpu-model.sh`: only with `GPU_MODEL_ENABLED=true` in `.env`, and
  only after `GPU_MODEL_FILE` matched `GPU_MODEL_SHA256`; any mismatch, an
  unhealthy service or another alias stops it and fails the deploy.
  Per hospital: the model policy's new `own_model` (migration 00055, default
  false; never with a cloud provider), core OpenAPI 1.35.0 (`own_model` on the
  model policy), `core hospitals model-policy set --own-model on|off`, audited
  with the switch before and after. Core routes such a hospital's questions
  `own`; the worker re-checks the route at the claim, requires the served
  alias before every question (`INTELLIGENCE_OWN_MODEL*`), and otherwise
  escalates (`local_unverified`), never falling back. The model is asked in
  its own prompt format: answer profiles gain a prompt, and
  `gemma4-e4b-cca-v1` is asked as it was trained (`[KB#id]` evidence in a
  3000-character budget, the ASSESS/MANAGE/AVOID/DOSE/MONITOR/ADVISE step
  instruction, a stop at `NOTE:`; `agents/prompt_formats.py`); every other
  model's prompt is unchanged. The first model failed the `clinical_answer`
  gate; no gate or check was changed. deploy/README.md, "Our own model on
  the GPU".

### Fixed

- **An answer can't pass with a claim no source supports (#5).** The HGA's
  weighted trust score (0.35 NLI + 0.25 coherence + 0.20 numerical + 0.20
  semantic entropy) could PASS a fluent claim whose cited chunk doesn't
  entail it: 0.57 against the 0.55 bar. A support gate now runs after the
  score and can only make the decision stricter: PASS needs every claim to
  have a cited chunk, retrieved for the question, that NLI entails (at the
  existing 0.7 threshold) and that holds every number the claim states (a
  deterministic check; codes such as B50.9 or ICD-10 don't count as
  numbers). An unsupported or uncited claim caps the answer at REGENERATE
  (amber); a contradicted claim, or a citation of another patient's record,
  escalates. With no citation check (no NLI pipeline) nothing passes. The
  trust score is still computed and stored. The `clinical_answer` gate's
  metrics are computed as before; expect a lower `grounded_pass_rate` (fewer
  PASSes), with `over_escalation_rate` changed only by contradictions.
- **Only retrieved citations count, and each citation's check is stored
  (#28).** Verification checked a citation against every chunk loaded for
  the job. Now a citation of a chunk that wasn't retrieved for the question
  is redacted (`not_retrieved`) before any NLI call and supports nothing.
  Each citation's result (chunk id, claim, NLI label and score, action and a
  reason code) is stored in the decision's `guardrail_report.citation_checks`
  with the gate's code (`support_gate`), and core's
  `GET /queries/{id}/result` returns them as `citations` (OpenAPI 1.36.0;
  the shape was already in the contract and was always empty; `excerpt`
  stays empty).
- **Live site: the demo check works on a new database.** One `CASE` over
  `to_regclass('public.hospitals')` still failed with "relation \"hospitals\"
  does not exist", because Postgres resolves every table a statement names
  before running it. The check now asks whether the table exists first.

### Changed

- **Live site: the public demo is dropped (product owner, 22 Nov).** A new
  repository variable `SITE_MODE` (`demo`, the default, or `live`). With
  `live`, "Deploy backend demo" runs `deploy/live-site.sh` instead of the demo
  seed and sample answers: it marks the host live (`/srv/mhai-backend/live-site`;
  `demo/enable-demo.sh` and `demo/reset-demo.sh` then refuse there), stops
  `sample-ai`, removes the demo markers, and stops core and fails the deploy
  while a demo hospital that is not deactivated exists (its accounts have
  published passwords). "Reset backend demo" never runs on a live site (a run
  by hand fails). `new-server.sh --live` writes the nginx sites for mhai-web's
  live proxies (8093, 8094). deploy/README.md "Live site": the variables, how
  to remove the demo data, the first platform admin with `core-cli`. Tests:
  `.github/scripts/live-site-test.sh` (CI) and `TestLiveSiteModeSkipsTheDemo`.

### Fixed

- **Notifications: EHLO names the app's host, not the From domain.** Our own
  mailbox's server (HostAfrica) refused `EHLO measured-health.org` with "550
  Bad HELO - Host impersonating domain name", because it hosts that domain, so
  every invite failed. The service now greets with the host of
  `NOTIFY_APP_URL` (ai.measured-health.org, which points at the sending
  server), falling back to the From domain without an app address.

### Fixed

- **Demo seed and reset: 256m, not 128m.** On the 8-CPU x86 host the seed was
  killed by its memory limit (exit 137, cgroup OOM at ~150 MB) after the
  breached-password list and argon2 hashing; with 256m it seeds.

### Added

- **Multi-arch images: the demo can run on an x86_64 server.** "Deploy
  backend demo" builds core, intelligence and notifications for linux/amd64
  and linux/arm64, each on a native runner (no QEMU), and pushes one
  multi-arch tag per image under the same names (`latest`,
  `sha-<commit>`), so the arm64 demo host keeps pulling what it pulled and
  an x86_64 host pulls its own. "Pilot pipeline image" builds both by
  default (`arch: both`); `arm64` and `amd64` alone keep their old tags.
- **`deploy/new-server.sh` on x86_64, preinstalled Docker and Ubuntu 26.04,
  and the platform admin app.** It accepts x86_64 as well as arm64, keeps a
  Docker that is already installed (as on AWS Deep Learning AMIs), uses
  Ubuntu's `docker.io` and `docker-compose-v2` when Docker's apt repository
  has no release for the Ubuntu codename yet, and reports an NVIDIA GPU
  (nothing is configured for it). `--platform-domain` also sets up mhai-web's
  platform admin app: `/srv/mhai-web-platform` and its session secret, the
  `mhai-platform` nginx site with its IP allow list (created empty, never
  overwritten) and its webroot certificate. It checks sudo with `sudo -n true`
  (`sudo -v` needs a terminal on 26.04). NEW-SERVER.md gains "Moving the
  demo to a new server" (both DNS records, email files, the `preview`
  secrets, both deploys, leaving the old host's other containers alone).
- **The demo can send email, off by default.** `deploy/compose.yml` gains
  the profile `notifications`: the notifications service (uid 65532,
  read-only, internal networks only, its own NATS NKey and `notify_app`
  login, the SMTP password as a 0400 file) and `mail-relay`, a
  digest-pinned TCP forwarder to the SMTP host and port alone, its only
  route out. `deploy/nats/nats.conf` gains the notifications NKey user
  (`NATS_NOTIFICATIONS_NKEY`, a seedless key until enabled) and grows
  `max_file_store` to 640 MB, room for `NOTIFY`; core gets
  `CORE_NOTIFY_ENABLED` and core-migrate `NOTIFY_DB_PASSWORD`. The deploy
  workflow publishes `mhai-multiagent-notifications` and starts the profile
  only with `NOTIFY_ENABLED=true` in the host's `.env`;
  `deploy/notifications/enable-notifications.sh` does the host steps
  (deploy/README.md, "Turn on email for the demo"). The demo moved to
  ai.measured-health.org (22 Nov); the docs say so.
- **A new server in one script (`deploy/new-server.sh`, how-to
  `deploy/NEW-SERVER.md`).** Sets up a fresh arm64 Ubuntu server for the
  backend and the clinical app on a given domain: installs Docker, compose,
  nginx and certbot if missing, runs `setup-host.sh`, sets up
  `/srv/mhai-web` from a mhai-web checkout, writes the nginx site, checks
  the DNS record, gets the certificate, and prints the SSH host key
  fingerprint and the GitHub secrets to set. Safe to run again; prints no
  secret and starts nothing.
- **Invites, resets and reminders go out by email (notifications design
  PR 5, migration 00054), off by default.** `CORE_DELIVERY=notify` (new;
  allowed in production with `CORE_APP_URL` and `CORE_NOTIFY_ENABLED`)
  hands an invite or reset link to the notifications service by
  `notify.v1.ctl.send_link` (request/reply, the link in memory only) and
  answers 503 `no_delivery` unless it was accepted; two-step notices and
  reminders and review assignments and reminders go by the outbox. The
  service sends a link only to an active user of the token's hospital with
  a token of that purpose issued in the last 2 minutes
  (`notify_link_recipient`), at most 30 a minute per hospital.
- **Notifications email channel (design PR 4), off by default.** Fixed
  templates per message kind (only the link, its expiry and an
  invitation's hospital name; no patient data; links only to
  `NOTIFY_APP_URL`; no images or tracking) sent by SMTP submission to our
  own mailbox over implicit TLS (465) or STARTTLS (587) with the
  certificate verified, the password only from `NOTIFY_SMTP_PASSWORD_FILE`.
  `NOTIFY_CHANNELS=email` turns it on with the `NOTIFY_SMTP_*` settings.
- **Notifications outbox and deliveries (design PR 3, migration 00053), off
  by default.** Core's `account_messages` outbox is now `message_outbox`
  (the old name stays a view for one release) with `published_at`, a
  per-hospital `dedupe_key` and the email channel. With
  `CORE_NOTIFY_ENABLED=true` (new, default false) core creates the
  `NOTIFY` stream and the `notify_send` durable, and its drainer publishes
  each due row's id after commit (never an invite or reset, never a row
  over 24 hours old) and deletes rows after 90 days. The notifications
  service's sender delivers each message once per channel (claim:
  reserve, then check, under the subject's hospital), suppresses
  deactivated recipients, holds messages past the hourly caps (10 per
  person, 200 per hospital except mandatory kinds; `NOTIFY_RATE_PER_SECOND`
  paces sends), retries on 1 min / 5 min / 30 min / 2 h / 6 h and after 24
  hours fails and dead-letters it. `message_deliveries` keeps ids and
  closed codes for a year; the gateway reads its hospital's outcomes. Only
  the `log` channel exists (development).
- **Notifications service skeleton (design PR 2, ADR 0018, migration
  00052), off by default.** `services/notifications/`: its own Go module
  and distroless image; settings that fail closed (errors name the
  variable, never its value); `notify.v1.ctl.health` behind the
  request-token checks (`aud: notifications`, core only, replay set, strict
  schema; `services/gokit/notifyops`, `services/gokit/notifypb`); its own
  database role `mhai_notify` with no table grants, reached by the login
  `notify_app` (`NOTIFY_DB_PASSWORD`, made by `core migrate up`); its NATS
  user as an opt-in include (`NATS_NOTIFICATIONS_CONF=notifications.conf`;
  `notifications-off.conf` by default) that may only answer core; the
  compose profile `notifications`. `NOTIFY_CHANNELS` is empty by default
  and the service sends nothing; `log` is development only and `email`
  waits for PR 4. Core's `gateway` NATS user may call `notify.v1.ctl.>`.
  CI gains the notifications job and image check.
- **The public demo resets on a schedule (19 Nov).** `core demo reset` (the
  seed's code and guards) removes what visitors made in the demo hospital
  `DEM` (consultations, feedback and corrections beyond the seeded samples,
  accounts they added), signs the sample accounts out, clears their sign-in
  ceiling and two-step counters in NATS, then reseeds; audited
  `demo.reset`, counts only. The "Reset backend demo" workflow runs it on
  the demo host through the deploy's SSH path every `DEMO_RESET_HOURS`
  (default 6; `DEMO_RESET=off` stops it), as the one-shot `core-demo-reset`
  (deploy/README.md, "Public demo: the scheduled reset").
- **Hospital admin: invites and password resets (core OpenAPI 1.34.0,
  migration 00050).** `POST /hospital/staff/invites`,
  `/hospital/staff/{id}/resend-invite` and `/password-reset` (step-up)
  now work: an invite creates an account (`invited_at` set, no password) with a link
  valid 3 days; a reset signs the person out and sends a link valid 30
  minutes. Links are redeemed at the new public
  `POST /auth/password/reset` (an invited person's first password, or a
  new one), rate-limited per client IP, 410 `invalid_token` (new code) for
  any unusable link. Tokens are 32 random bytes stored only as SHA-256,
  single use, one live per person and purpose. They go to the configured
  sender only; on a development server with the log sender the reply
  carries the link once (`link`) so the demo's admin can pass it on.
  `CORE_APP_URL` (new, optional) is the clinical app's address for the
  links.

- **Hospital admin: removal, two-step reset and reminders, reviewer
  assignment and reminders (core OpenAPI 1.33.0, migration 00049).** The
  routes that answered 501 `not_implemented` now work:
  `DELETE /hospital/staff/{id}` (step-up; the account is removed for good,
  its past work stays attributed), `POST /hospital/staff/{id}/reset-mfa`
  (step-up), `POST /hospital/staff/{id}/remind`,
  `POST /hospital/corrections/{id}/assign` and `/remind`. Not yourself, not
  the last admin, another hospital's person or correction is 404, every
  action audited by ids. Messages go through the new `internal/delivery`:
  an outbox row records only that a message is due, and the sender gets it
  after commit; `CORE_DELIVERY=log` (development only) sends nothing, and
  with no sender each action that must send something answers 503
  `no_delivery` (new code) before changing anything. The oversight now
  shows `assigned_to` and `reminded_at`.

- **The public demo runs connected, on synthetic data (16 Nov).** Until the
  trained weights arrive, the demo host answers questions with labelled
  sample answers through the real stack (deploy/README.md, "Public demo:
  sample answers"):
  - `INTELLIGENCE_MODEL_CLIENT=sample` (`boundary/sample.py`): the pipeline
    worker's real job path (request tokens, JOBS, claim, masking with the
    real PIIMasker, the real escalation guard, the decision with cited
    sources, the audit fact); the answer quotes the matching shared sample
    guidelines and starts "Sample answer (synthetic demo data, not clinical
    advice):", and only the HGA scores are fixed sample numbers (no NLI or
    embedding model: they don't fit the 3.7 GiB host). No model, no
    download, no cloud. Refused outside `APP_ENV=demo` or `development`,
    with a cloud provider or pinned roles, and without
    `INTELLIGENCE_SAMPLE_HOSPITALS`; a job of any hospital not listed is
    refused before its claim (`forbidden`).
  - `core demo seed`: the synthetic demo hospital `DEM` and its published
    demo accounts (clinician, two-step clinician, new account, new hospital
    admin, hospital admin, medical director, analyst, platform admin, locked
    account) with sample consultations, corrections and Analysis, reset on
    every run. Refuses without `MHAI_DEMO_SEED=on` and on a database with a
    real cloud agreement.
  - `deploy/demo/enable-demo.sh`, run by "Deploy backend demo" after core is
    healthy: the seed, then the `sample-ai` service (profile `demo`, 192 MiB
    cap) with its own NKey and database password made on the host; never
    beside the pilot's pipeline, and skipped with a warning when memory or
    disk is short. Off with the repository variable `DEMO_SAMPLE_AI=off`.
    The workflow builds the arm64 intelligence image
    (`mhai-multiagent-intelligence`).
  - `intelligence.agents` loads its agents on first use, so the sample worker
    never imports PyTorch (about 65 MiB resident).

### Fixed

- **Two flaky Python tests.** The escalation guard's "negation is not
  quadratic" test bounded the wall clock (0.2 s), which a busy CI runner
  missed; it now times the check against itself at 8 times the input and
  fails on quadratic growth (about 64 times) whatever the machine's speed.
  `test_wip_sent_on_long_stage` read the lease as soon as the +WIP was
  published, but the worker renews the lease in its own transaction after the
  +WIP (by design, so an unheard +WIP renews nothing), so the read could see
  the claim's lease unchanged. It now waits for the renewal and checks the
  order: +WIP first, then the lease. No product change.
- **Demo sample AI: no confidence without evidence.** With
  `INTELLIGENCE_MODEL_CLIENT=sample`, an answer citing no guideline ("No
  reference guideline in the demo library matches this question") showed
  High confidence, because the sample HGA returned fixed passing scores. It
  now escalates (unverified, no trust score, no band: needs clinician
  review). A matching answer's citation score is checked: each quoted
  sentence must come from a cited guideline chunk, the trust score and
  decision use the real HGA's formula and the question's thresholds, and it
  can't PASS with an unsupported sentence. The sample's retrieval and
  generation timings are now measured, not 0. Demo and development only, as
  before.

- **docsandbox: the first ping always runs the jailed self-test.** The
  self-test's one-minute cache started at `0.0` and was compared with
  `time.monotonic()`, which counts from the host's boot (containers share
  the host's clock). On a host up for under a minute, such as a freshly
  booted CI runner, every ping answered `unavailable` without running the
  jail; this was the intermittent `docsandbox` CI failure
  (`'unavailable' != 'ok'` in `test_ping` and
  `test_ping_runs_a_jailed_selftest_in_private_and_caches_it`, each failing
  in under a millisecond). The cache now starts empty, and
  `test_first_ping_runs_the_selftest_however_long_the_host_has_been_up`
  pins the clock at 0 s, 5 s, 60 s and later. The CI job prints the
  runner's uptime. No limit, filter or jail flag changed.
- Reference library boundary test: `test_retrieval_over_a_large_library_is_bounded_and_fast` failed on CI at 3.044 s and 3.083 s against its 3 s budget. About 3 s of that was the process's first import of scikit-learn (the retriever's TF-IDF fallback), paid once whatever the library's size; the read took 66 ms and the index and retrieval a few ms. The test now imports the retrieval stack before the clock starts, so it times only the read, index and retrieval the bound is about, and the budget is 1 s (indexing the whole 30,050-chunk library alone takes 0.5-0.7 s). It prints its timing on a pass too, so CI logs keep the history.
- Documents tests: the throwaway MinIO now waits for `/minio/health/ready`, not `/live`, and retries a 503 when making the bucket, so the S3, storage and upload integration tests no longer fail with "create bucket: unexpected status 503" on a busy runner.

### Changed

- Intelligence worker: the dense embedding model is loaded once per client
  (`boundary.models.dense_factory`) and shared by every job, as the NLI model
  already was, instead of being loaded again for every job. Only the weights
  and tokenizer are shared (`SharedEncoder`, `encode()` under a lock); each
  job still gets its own knowledge base, retriever, index (vectors, TF-IDF
  vocabulary), CCA and HGA over its own chunks, so patient scoping is
  unchanged. Without sentence-transformers the scikit-learn import is made
  once. A model that fails to load is not kept: that job escalates, as before,
  and the next job tries again. On the build server (20 sequential synthetic
  jobs, CPU, all-MiniLM-L6-v2 and the NLI model): build and retrieval after
  the first job went from 593-1307 ms to 101-111 ms (median), the 20 jobs from
  23.6-47.7 s to 11.2-15.3 s, and peak RSS from 1.83-1.90 GB to 1.06-1.08 GB.
  The shared NLI verifier now tokenises and runs inference under its own lock
  as well, so two concurrent jobs can't collide in the fast tokenizer
  ("Already borrowed") and escalate a question for no reason (4 threads x 20
  jobs on the build server: 13.4-13.6 s with the lock, 20.9-21.3 s without).
  `tests/security/test_shared_model_isolation.py` pins the sharing and the
  isolation (other patient, other hospital, concurrent jobs), and that
  concurrent jobs get the same verdicts as sequential ones.

### Added

- Documents PR 4, scanning and the sandbox (design §5; §17 departures
  21-34; off by default). `CORE_DOCUMENTS_ENABLED=true` makes core create
  the `DOCS` stream and the `documents_scan` durable. The documents service
  scans each upload: the quarantine object's size first, magic bytes
  against the declared type and purpose, an archive file's SHA-256, clamd
  (`INSTREAM`; signatures older than 48 hours refuse every scan), then
  docsandbox, a new container (`services/docsandbox`) that renders each file
  with pdfium or Pillow in a fresh nsjail process with no network, no
  credential and a measured seccomp allow-list; every page is re-checked
  and re-encoded outside it, then the original and the pages are sealed
  under the hospital's key and the row marked `ready` in one transaction.
  Refusals are `quarantined` with a closed reason. Without clamd, fresh
  signatures, the sandbox, the key or the store a document stays
  `scanning` (`documents_scan_blocked`) and after 6 hours is `failed`
  `scan_unavailable`; a sweeper picks up rows a lost message left. Migration
  00048 (the lease columns, the `documents_scan_*` definers and the role
  `mhai_documents_sweep`); compose adds `clamav`, `freshclam` and
  `docsandbox` to the `documents` profile; health reports `scanner_ready`
  and `sandbox_ready`.
- Cloud models: core reaps stale budget reservations (migration 00047). A
  crashed worker, a reserve that timed out after core committed, or a
  failed settle used to leave a `cloud_reservations` row holding its tokens
  as "reserved" until the month ended. Every 5 minutes one core copy (an
  advisory lock), as the new NOLOGIN role `mhai_cloud_reaper` (reached by
  `SET LOCAL ROLE` only), settles every reservation older than
  `CORE_CLOUD_RESERVATION_REAP_AFTER` (a Go duration, `1h` by default,
  `30m` to `168h`; the database refuses under 30 minutes too) as fully
  used, one hospital per transaction, each audited
  `cloud.reservation_reaped` (reservation id, month, tokens, age; no
  actor). A reservation row is consumed once: by the reap or by the
  worker's settle, whichever commits first; a settle that arrives later
  returns false and changes nothing. The reap charges the whole
  reservation, so it never frees budget (`used + reserved` is unchanged)
  and a late reply that used less is not refunded. On by default;
  `CORE_CLOUD_RESERVATION_REAPER=off` stops it. New metrics
  `cloud_reservations_reaped_total`, `cloud_reaped_tokens_total`,
  `cloud_reaper_failures_total` and `cloud_reaper_empty_total`, and alert rules for them and for
  `mhai_cloud_settle_failures_total` (deploy/README.md, "Cloud models").

- **Clinical review (PII rules):** the PII masker upgrade for the cloud
  real-data gate (TODO.md item 1; ruling C8). `PIIMasker` now finds names
  without a title ("Adaeze Okafor has chest pain") and Nigerian identifiers
  (`intelligence/security/ng_pii.py`): a hand-written gazetteer of about
  1,500 Nigerian given names and surnames plus context rules (Nigerian
  titles and relationship words, neighbours of a known name, initials,
  name-forming affixes, ordinary-word names such as Grace only in context),
  and a character-trigram name score built at load time from the gazetteer
  and an English and medical word list (SCOWL-derived, notice kept); NIN,
  BVN and phone numbers (0 or +234, "(0)" trunk) written whole or grouped
  with spaces, hyphens, dots or brackets; labelled record numbers (MRN,
  hospital, folder or card no, NHIS) and coded ones ("LUTH/2019/12345"). A
  new placeholder, `[NATIONAL_ID_REDACTED]`. Offline and CPU-only: no model
  weights and no new dependency; two data files (about 630 KB) pinned by
  SHA-256. Fails closed: a missing or altered file, or text over 65,536
  characters, raises `DetectorUnavailable`, so the cloud path can't collect
  identifiers or mask, and the egress scan refuses (`scan_error`).
  `test_untitled_name_on_core_shape_refused` now passes. Measured on a
  seeded synthetic Nigerian PII set by `scripts/masker_eval.py`; the numbers
  and their limits are in `docs/privacy/masker-evaluation.md`. The privacy
  lead's sign-off is still open.

- Documents: a provisioned file keyring, so the pilot can run more than one
  documents server on one keyring (design D5, §17 departure 20).
  `DOCUMENTS_KEYRING_MODE=provisioned` is the default and the only mode
  outside development: the service reads the keyring once, read-only, and
  never writes it, takes its lock or makes a key; `create` (a hospital's
  key made at its first document) is refused outside
  `APP_ENV=development`. `documents keyring add-hospital <path> <hospital
  id>` adds one hospital's key on the admin machine (refusing a duplicate
  or a malformed id; a new file renamed over the old). A hospital without a
  key gets `unavailable` from `presign_upload` and is logged by id, while
  the others are served. Each server logs the keyring's fingerprint (the
  file's SHA-256) and hospital count, and health reports them
  (`HealthReply` fields 6 and 7, additive). No migration.
- **Clinical review:** the escalation guard (ADR 0017; no migration; a new
  optional `query.completed` key). Every answer, on every route (local, cloud,
  the answer gate, `eval-served`), is checked against the question before an
  NLI decision can stand: a red flag in the masked question or the patient's
  current data, missing patient values for a judgement (a diagnosis, a
  severity, going home, a child's dose), or a dose no cited chunk gives makes
  the answer `ESCALATE` whatever its grounding; a `PASS` that only recites its
  chunks, off the question, becomes `REGENERATE`. The rules are a versioned
  YAML rule set (`guardrails/rules/escalation-guard.yaml`, a **pilot list
  pending clinical sign-off**) whose SHA-256 is pinned in the code; a rule set
  that can't load stops the pipeline worker at start-up and escalates any
  verification (`guard_unavailable`). The reasons are codes in the decision's
  `guardrail_report` (`guard_reasons`, `guard_rules`) and on the
  `query.completed` fact (`guard_reasons`, a closed set core checks); the rule
  set's version is in every decision's `model_versions`
  (`escalation_guard`). `pyyaml` is now a direct dependency. Rule set
  1.0.2: fast breathing in a child under five uses the WHO IMCI age bands
  (>= 60/min under 2 months, >= 50 from 2 to 12 months, >= 40 from 12 months
  to 5 years; >= 40 when the age is unknown), the young-infant danger signs
  cover birth to 2 months, not only the first 28 days, and a structured age
  under a year (0.5) is read in hours too.

- Patient Analysis PR 10: EMR facts (migration **00045**; no OpenAPI
  change; off by default: ingest needs the hospital's analysis switch on
  with real references and the new `ANALYSIS_INGEST=true`, refused without
  the analysis keys). The nightly source now reads consultations whose
  question names an active patient (age band and sex from the patient
  index, the ICD-10 code as the condition), findings (flag, setting,
  location, source) and alerts settled by a person (severity, minutes to
  the response, dismissal reason), and enters the EMR connections and units
  as sources and locations; the writer reads codes, ids and times only.
  Exclusions (once the EMR purge is done, so never under a legal hold) and
  merges are applied by the nightly run whatever the switch: unfrozen facts
  are deleted or moved to the survivor, an excluded subject's reference is
  cleared, and nothing frozen changes. Recorded diagnoses wait for the EMR
  model (TODO.md). Plan departures 78-91.
- Model store: a weight file over 5 GiB (one PUT; Gemma 4's per-layer
  embedding is one 5.6 GB tensor) goes up as a conditional multipart upload,
  up to 50 GiB per file (the run cap stays 200 GiB). Off unless the writer
  runs with `MODEL_STORE_CONDITIONAL_MULTIPART=1`, set only after
  `mhai-models store-probe-multipart` shows the store refuses a completion
  with `If-None-Match: *` over an existing object; without it such a file is
  refused, never written unconditionally. Every part carries its SHA-256, the
  whole file's SHA-256 must be the run's files hash before completion, what
  the store kept is read back, and any failure aborts the upload.
  `mhai-models store-abort-stale-uploads` and a lifecycle rule
  (deploy/model-store/README.md) clean up uploads a killed job leaves. The
  export step allows files up to 50 GiB and notes when one needs this.
- Documents service PR 3: storage and keys (migration **00046**; no
  OpenAPI change; off by default: the `documents` compose profile isn't
  started, and no keyring or object store is configured there). Tables
  `documents` and `document_objects` with row-level security (enabled and
  forced), the roles `mhai_documents` (reads only; never `source_name`, the
  uploader or the patient hint) and `mhai_documents_app` (the login
  `documents_app`, made by `core migrate up` from `DOCUMENTS_DB_PASSWORD`),
  object keys derived from ids by a CHECK, and the wrapped data keys deleted
  with their document (the crypto-shred). Per-hospital key-encryption keys
  behind one interface with the `file` provider (`documents keyring init`;
  refused in production unless `DOCUMENTS_ALLOW_FILE_KEYRING=pilot`, and
  announced at every start; a missing, loosely permitted, placeholder or
  failing keyring leaves the service not ready). Objects sealed with Tink's
  streaming AEAD (AES-256-GCM-HKDF, 1 MB segments) under a fresh data key,
  bound by associated data to hospital, document, kind and page. A small
  SigV4 object store client (ids-only keys in three prefixes, no
  redirects), S3 POST policies for one quarantine key, the purpose's size
  range, the declared type and 10 minutes, served as
  `documents.v1.ctl.presign_upload` (hospital-bound: the token's hospital,
  another hospital's id is `not_found`), and the bucket lifecycle
  (`deploy/documents/bucket-lifecycle.xml`: quarantine within a day,
  non-current versions within 7 days) checked as `storage_ready`. The
  service refuses to start with a database login that is a superuser,
  bypasses RLS, can act as an owner or holds another service's role.
  Abuse tests DS1, DS3 and DS5 against Postgres and MinIO. Design §17,
  PR 3 departures 11-19.
- Documents service PR 1: ADR 0016 and the service skeleton (off by default;
  no migration, no OpenAPI change). `services/documents/` is its own Go
  module and binary: settings that fail closed, `documents.v1.ctl.health`
  (as `svc:core`) behind gokit's request-token checks, readiness flags that
  report no keyring, scanner or sandbox until PRs 3 and 4 build them. gokit
  gains the `documents.v1.ctl.<op>` subject rule (audience `documents`,
  core only, no step-up), the operations table `docops` and the protobuf
  contract `docspb`. The `documents` NATS user is an opt-in include
  (`NATS_DOCUMENTS_CONF=documents.conf`) that publishes nothing; core's
  `gateway` may call `documents.v1.ctl.>`. Compose profile `documents`
  (read-only, no capabilities, internal network only). The design's §17
  lists where the build departs from its plan.
- Patient Analysis PR 9: the audit list, exports and the legal path
  (migration **00044**, OpenAPI **1.32.0**; off by default:
  `CORE_AUDIT_EXPORTS` gates every export route, the named-access list, the
  legal-reference route and the legal resolution routes, which answer 404
  until it is `true`; a legal resolution also needs the hospital's analysis switch on, named access
  `on` and a letter covering the admin). `GET /platform/audit/named-access`
  (named entries with their `letter`) and `letter` on an entry's detail;
  `POST`/`GET /platform/audit/exports` and `GET .../exports/{id}/file`: the
  record and its entry commit before the reply, no file is kept anywhere
  (built for its checksum, then again at its one download, owner only,
  within 15 minutes; every refusal recorded), files hold ids and codes,
  never names or free text, and a named export's pseudonyms are read only
  in its creation or download transaction, after its entry. Over 50,000
  rows is 422 `too_many_rows` with `rows`. `POST
  /platform/audit/legal-references` binds an owner's named export of at
  most 200 rows to one reference and 1-3 hospital admins; `POST
  /hospital/legal-resolutions` lets a named, covered admin with step-up
  resolve it once (the flagged `analysis.legal_resolved` commits before
  names are read; names in the reply only, no pseudonym), with `GET` for
  the admin's open references. Plan departures 60-77.
- EMR PR 11: the scheduled file export (`file_export`, migration **00043**;
  off by default: the type joins `CORE_EMR_CONNECTOR_TYPES` only by a
  deploy change after H1 and H7). Files in the published `mhai_csv_v1`
  format (`docs/specs/formats/mhai_csv_v1.md`: patients, encounters,
  results, vitals, medications) are pulled over SFTP through egress-emr
  with the pinned host key, signed in with the connection's SSH key, read
  strictly and stored as raw records through the allow-list. A file of the
  wrong shape is refused whole and moved to `rejected/`; a row of the wrong
  values is kept as a dead letter (a rejected raw record, no payload);
  loaded files move to `processed/`; nothing is deleted or overwritten.
  The folder is listed a page at a time and capped. A connection is behind
  when no new file has arrived for its declared interval plus 50%. The
  type gains `username`, `expected_every_minutes` and `mrn_namespace`.

- Patient Analysis PR 8: named access (migration **00042**, OpenAPI
  **1.31.0**; off by default: a named list needs the hospital's analysis
  switch on, its effective named-access position `on`, which no hospital's
  is, and an active, verified letter covering the person today, which only
  the platform's verify (Plan 11b) makes). `POST /analysis/patients/named`
  (required `Idempotency-Key`, never kept by the idempotency store; its own
  key table replays every check and is audited again; 5 named lists a day
  per person, replays included, reserved in SQL; the distinct-patient cap
  shared with de-identified lists), `GET /analysis/clearance/me` (6 a
  minute, not audited) and `GET /analysis/named-access`.
  `mhai_named_cover` holds who is covered, for the session's own person,
  with nothing cached; revocation, narrowing, the role, two-step and the
  account take effect on the next request. The list and its flagged
  `analysis.named_viewed` entry commit before any name is read, and the
  database refuses a named list or a replay without its entry. Names and
  MRNs come from the identity source into one reply and are kept, logged
  and traced nowhere; the reply must hold exactly the asked references
  (T20). The live source answers 503 `unavailable` until the EMR service
  has its identity operation (H7); `ANALYSIS_NAMED_IDENTITY=demo-fixture`
  serves synthetic names for demo letters only and refuses to start with
  `CORE_EMR_ENABLED` (T27). `features.named_access` is now live. `core
  analysis named-access demo-on` raises the demo scope to `on`. New problem
  codes: `not_cleared`, `clearance_ended`, `idempotency_mismatch`.
- Citations show title, link and source (migration **00041**, OpenAPI
  **1.30.0**, additive): `ClinicalResult.cited_sources`, one
  `{chunk_id, title, url, source, attribution}` per cited shared reference
  row, in citation order, only for ids in `cited_chunk_ids`. The pipeline
  stores them with the decision (`clinical_decisions.cited_sources_json`),
  from reference rows only (never a hospital's or a patient's chunk), every
  field checked; core checks them again before showing them, and shows a
  link only when it is a plain https URL.
- Answer profiles for trained answer models (`agents/answer_profile.py`; no
  migration, no contract change). The local route reads a pinned `cca` model's
  replies with the profile its training manifest selects (role, upstream base and
  revision, and the exact dataset set); any other model keeps the default, which
  changes nothing, and the cloud clients never use one. The first profile, for
  `gemma4-e4b-cca-v1`: its `INSUFFICIENT EVIDENCE` decline escalates (anywhere in
  the reply, any case or width), and a reply with no `[KB#nnnn]` citation
  escalates. The answer gate scores a run with the profile from that run's
  manifest.
- Reference library v1, `medref` (no migration, no contract change): openFDA
  drug labels (CC0; safety-critical sections first) and English MedlinePlus
  health topics (public domain; labelled patient-facing), 23,654 rows. An
  operator builds it with `services/intelligence/scripts/reflib_convert.py`
  (streams one member of a source bundle, keeps the approved types only,
  renumbers from `KB#1000001`, re-embeds with our pinned embedder) and loads
  it with `services/intelligence/scripts/reflib_load.py`. The
  artefact is pinned in `models/reference-library.lock` and kept outside the
  repository (`docs/models/reference-library.md`). Every row carries the FDA
  or MedlinePlus attribution and a no-warranty note.
- Knowledge base: a persistent shared reference index (migration **00040**;
  no contract change). `reference_libraries` records each loaded version of a
  shared reference library (name, version, SHA-256, licence, attribution,
  embedder; one active version per name). Library rows are shared, patient-free
  guidelines in `kb_chunks` with ids `KB#1000001` up, a stored full-text vector
  and the library's embedding. The worker reads each kind of row under its own
  bound: the seeded shared guidelines (500), the library's best 100 matches for
  the masked question (a Postgres full-text pre-filter), and the hospital's own
  rows (5,000). Shared rows can no longer crowd out a hospital's chunks (the old
  read was one `LIMIT 5000`, shared rows first). Citations accept the
  seven-digit ids. 30,000 shared rows: 32 ms to read, 45 ms with indexing and
  retrieval (boundary test).
- A clinician's patient lookup by MRN (OpenAPI 1.29.0, additive; migration
  00039), as designed in TODO.md's note and approved by the product owner
  (14 Nov): `POST /patients/lookup` `{mrn}` (never an MRN in a URL), for
  clinicians on a two-step session while `CORE_EMR_ENABLED` is on (else
  404). Exact match only on the normalised MRN (spaces removed, upper
  case) among the caller's hospital's active patients; the answer is one
  patient (`id`, `full_name`, `mrn`, `age`, `sex`), and a miss, an excluded
  or merged patient and another hospital's patient are the same 404; two
  active patients with the MRN are 409. Rate limits count misses as well
  as hits, reserved atomically in their own committed transaction before
  the lookup: per clinician 5 a minute and 50 a hospital day, per hospital
  1000 a day (`CORE_PATIENT_LOOKUP_PER_MINUTE`, `_PER_DAY`,
  `_HOSPITAL_PER_DAY`); past one, 429 `rate_limited` and one
  `patients.lookup_limit_reached` entry per clinician and day. Every
  lookup is audited `patients.lookup` (the patient id on a hit, never the
  MRN typed). The route keeps no idempotency row (`authz.Rule.NoIdempotency`:
  no hash of the MRN, no reply stored).
- Patient Analysis PR 7: clearance letters, hospital side (migration
  **00038**, OpenAPI **1.28.0**; off by default: every letter route answers
  404 while the hospital's analysis switch is off and 403
  `named_access_off` while its named-access position is `off`, which it is
  everywhere until `core analysis named-access demo` raises the demo
  hospital to `letters_only`). `GET/POST /hospital/clearances`, `GET
  …/{id}`, `GET …/{id}/pages/{n}`, `POST …/{id}/revoke|narrow` for hospital
  admins with two-step (re-read in every transaction), step-up and a
  required `Idempotency-Key` on writes. The rules are triggers on
  `clearances` and `clearance_covered` for every writer (statuses and who
  may move them, the 12-month cap, narrowing only and never to nobody,
  version up by one, and the platform side's actor, `same_person` and
  `same_side` checks, T15), and the database refuses to commit a letter
  change without its `clearance.*` audit entry. A live upload is 503
  `unavailable` with nothing stored until the documents service exists; the
  demo keeps only the file's SHA-256 and serves fixture pages drawn in code,
  each view audited (`clearance.viewed`). The nightly run ends letters after
  their hospital's last day and records reminders at 30, 7 and 1 days
  (`clearance.reminder_sent`, delivery pending). New problem codes:
  `named_access_off`, `file_too_large`, `file_type`, `end_date_too_late`,
  `not_eligible`, `not_eligible_platform`, `would_empty`. Plan departures
  29–44. Security review: outside the demo every upload is the same 503
  whatever it holds; `not_eligible_platform` is one reply with no list;
  platform admins are shown only on verified letters; eligibility
  refusals are limited to 5 a day per person, reserved before the check
  so parallel requests can't pass the limit.
- Clinician alerts carry the patient's id (OpenAPI 1.27.0, additive):
  `patient.id` on each alert of `GET /alerts` and on an acknowledged or
  dismissed alert, the MHAI patient's lower-case uuid, so the clinical app
  can send it as `patient_id` on `POST /queries` (mhai-web #93). Null when
  the patient is excluded or merged into another; an alert whose patient
  a purge cleared or a held purge moved aside is not listed, as before.
  The id is neither logged nor audited on the list.
- The platform app's team, activity, legal holds and analytics e-mail
  setting (mhai-web Plan 7b §9, Plan 8a, Plan 7d). New routes (OpenAPI
  1.26.0, additive), platform audience with two-step: `GET /platform/team`,
  `PATCH /platform/team/{id}` (role; 409 `own_role`, `last_admin`,
  `conflict`) and `DELETE /platform/team/{id}` (step-up: deactivates the
  account and revokes its sessions); `GET /platform/activity` (what
  platform staff did, mapped from the audit log); `GET`/`POST
  /platform/legal-holds`, `GET /platform/legal-holds/{id}` and the
  two-person lift (`/lift` and `/lift/approve` with step-up, 409
  `same_person` and `expired`, and 409 `conflict` when the requester is no
  longer an active platform admin; `/lift/cancel`; removing or demoting an
  admin cancels their open requests); `GET`/`PUT
  /platform/me/analytics-email` (platform admins; stored only, no e-mail is
  sent yet). Core's rules win over the frontend contract where stricter: a
  hold keeps every record (a date range is 422 `invalid_range`), carries no
  note or name (`note`, `asked_by` refused, read back null), a lift's
  authority is a document reference, and a lift lands at once (no grace,
  no undo). The notifications bell, platform settings, named access, team
  invites, hold edits and lift undo are registered with their rules and
  answer 501 `not_implemented` (new codes: `not_implemented`, `own_role`,
  `last_admin`, `same_person`, `expired`). Migration **00037**: the team
  writes for `mhai_platform` (platform accounts only), the hold columns and
  `legal_hold_lifts`, `platform_member_versions`, `platform_email_prefs`,
  and a separate audit policy `platform_admin_append` for the seven new
  platform actions.
- The platform app's hospitals list and a hospital's page (mhai-web Plan
  7b), so the page and its model policy section open in live mode. New
  routes (OpenAPI 1.25.0, additive), for platform admins and auditors with
  two-step: `GET /platform/hospitals?status&q&cursor` (50 a page, by name),
  `GET /platform/hospitals/{id}` (the summary, the active hospital admins
  and the open legal holds) and `GET /platform/hospitals/{id}/sso` (always
  off: core keeps no single sign-on per hospital), and `GET
  /platform/analysis/status` for platform admins (the sidebar's Analysis
  status: off, since core serves no platform Analysis view yet; the
  hospitals split by their effective switch). What core doesn't keep
  is sent empty, never invented (country, email domains, deactivation,
  first-admin invite, removal request). Migration **00036**: `mhai_platform`
  reads `legal_holds` (no write). The reads aren't audited (platform
  configuration, as the model policy read).
- The hospital admin routes of the clinical app (frontend requirements §5).
  Migration **00035** (additive: `users.staff_version`,
  `hospital_settings.version`, `updated_by`, `updated_at`) and OpenAPI
  **1.24.0** (1.23.0 is Analysis PR 7's). `GET /hospital/staff`;
  `PATCH /hospital/staff/{id}` (roles and
  specialty, with a step-up code; Analyst granted and removed only through
  migration 00030's functions, which closes Analysis plan Task 17);
  `POST /hospital/staff/{id}/deactivate` and `/reactivate` (step-up; a
  deactivation revokes and denylists every session, forgets trusted
  devices and removes Analyst); `GET` and `PATCH
  /hospital/settings` (step-up when an edit loosens sign-in);
  `GET /hospital/usage` (counts, with `alerts.UsageBlock`);
  `GET /hospital/activity` (the hospital's own audit entries as structured
  events); `GET /hospital/review-oversight` and
  `GET /hospital/corrections/{id}/eligible-reviewers`. Hospital admins with
  a two-step session only; every change audited (`staff.roles_changed`,
  `staff.specialty_changed`, `staff.deactivated`, `staff.reactivated`,
  `hospital_settings.changed`). An admin adds no role to themselves
  (403 `self_change`). Invites, password and two-step resets,
  reminders, removal and reviewer assignment answer 501 `not_implemented`
  (TODO.md lists the gaps and the changes mhai-web needs). New problem codes
  `self_change`, `last_admin`, `analysis_off`, `analyst_cap`,
  `not_eligible`, `not_implemented`.
- EMR integration, PR 13 (`pids`; off by default: while `CORE_EMR_ENABLED`
  is false every `patient_id` is 404 `not_found`). `POST /queries` takes an
  optional `patient_id` (OpenAPI **1.22.0**, additive), accepted only for an
  active patient of the caller's hospital (`emr_patient_in_hospital()`);
  another hospital's, an excluded or merged patient, or none is 404
  `not_found`. The checked id is the only one the job token's `pids` claim
  carries, and `RunQueryJob` gains `patient_id` (additive), which the
  worker's check 8 holds to `pids`. The sweeper, retry and dead-letter
  re-mint check the patient again. `query.submitted` gains `patient: true`
  (never the id). Migration **00033** (after EMR PR 9's 00032):
  `clinical_queries.patient_id` keyed to the hospital's patients, an
  active-patient check under a share lock, and a trigger that unlinks a
  patient from its questions when it is excluded or merged.
- EMR integration, PR 9 (retention, the exclusion purge and Usage; off by
  default). Migration **00032** (after 00031): `legal_holds` (placed and
  lifted only by the provisioning login, never deleted), durable
  `emr.purge_requests`, and the purge, release, retention and removal
  functions, with a new role `mhai_emr_maint`. An exclusion still purges at
  once, now also the patient's findings and what core's consumer recorded
  about them; under a legal hold nothing is deleted, the request is held,
  and the alerts stop naming the patient until the hold is lifted. Core's
  maintenance loop (only with `CORE_EMR_ENABLED`, one copy) releases held
  requests after a lift and purges them, lists requests held over 90 days,
  and, with `CORE_EMR_RETENTION_SWEEP` (off by default until the privacy
  lead confirms the values), runs design §14.2's retention nightly; a
  hospital on hold is never swept. New commands: `core emr exclude` (as a
  login made from `EMR_ADMIN_DB_USER`, a member of `mhai_emr_admin` only;
  the MRN from stdin), `core emr remove-hospital-data` and `core hospitals
  legal-hold place|lift` (provisioning login). Every purge and hold change
  is audited with ids and counts (`emr.exclusion_purged`,
  `emr.exclusion_purge_held`, `emr.exclusion_purge_released`,
  `emr.retention_swept`, `legal_hold.placed`, `legal_hold.lifted`,
  `emr.hospital_data_removed`); `alert.not_raised` gains
  `patient_excluded`. OpenAPI 1.21.0 (additive): the exclusion's reply
  carries `purge_held`. `alerts.UsageBlock` counts alerts for Usage under
  the small-group rule (no route yet).
- EMR integration, PR 8b (the finding consumer; off by default: it runs only
  with `CORE_EMR_ENABLED`, and with no rule set activated for a hospital
  every finding is shadow and never reaches it). Core's `core_emr` consumer
  re-reads each finding under its subject's hospital as `mhai_emr_core`
  and, once per finding and status, raises a routed alert (hospital active
  with a connection on, the null-MRN gate `CORE_EMR_ALLOW_NULL_MRN`, the
  hospital's units, levels and recipients), updates the patient's open
  alert for the same rule and analyte, updates an alert in place for an
  amended result (`amended`) or withdraws it (`source_amended`,
  `source_retracted`), marking a handled alert without reopening it;
  historical and shadow findings never alert; a breaker trip is recorded
  as `emr.source_paused`. Every alert written is audited (`alert.raised`,
  `alert.updated`, `alert.not_raised`, `alert.withdrawn`). A message that
  fails five times is dead-lettered on `dead.v1.<hid>.core_emr` (the
  gateway NATS user may publish there), never dropped. Migration **00031**
  (after Analysis PR 6's 00030): `emr_consumed`, a handled alert may carry
  `withdrawn`, an alert must name an active patient (a trigger), the
  definers `alert_route_facts()` and `alert_source_known()`, and the
  consumer's audit append. No OpenAPI change.
- Patient Analysis PR 6: the analyst grant (migration 00030; off by
  default, no route). Triggers on `user_roles` enforce the analyst rules for
  every writer: the grantor an active hospital admin of the person's
  hospital and not the person, the hospital's analysis switch on, the person
  an active clinician with two-step, at most 10 analysts; an analyst row is
  never updated, and removing `clinician` removes `analyst`. Every grant and
  removal is recorded and the database refuses to commit one without its
  `analyst.granted` or `analyst.removed` audit entry. `core users roles
  <email> --add|--remove analyst --by <admin email>` grants and removes
  through the same functions, as the provisioning login; `core users create`
  no longer takes `analyst`. The step-up on `PATCH /hospital/staff/{id}`
  waits for the staff endpoints.
- EMR integration, PR 8a (alert settings and routes; off by default: nothing
  raises an alert until core's finding consumer, PR 8b). Migration **00029**
  (after Analysis PR 5's 00028): `alert_settings`, `alert_units`,
  `alert_levels`, `alert_recipients`, `alerts`, `alert_deliveries` and
  `user_notification_settings`, with row-level security and column grants;
  recipients must be active clinicians of the hospital (a trigger); a
  recipient deactivated, losing `clinician` or taken off the named list has
  their open alerts moved to the queue with an `alert.requeued` fact
  (drained to the audit chain); the merge re-points alerts and the
  exclusion withdraws them (`withdrawn: excluded`); `emr_reject_match()`,
  `emr_hospital_sources()`, `emr_patient_sources()`, `emr_alert_links()`.
  New routes (OpenAPI 1.20.0, additive): `GET`/`PATCH
  /hospital/alert-settings`, `GET /hospital/patient-matches`, `POST
  …/{id}/confirm` and `/reject` (step-up), `POST /hospital/patient-exclusions`
  (step-up), `GET /alerts` (with `sources_status`), `GET
  /alerts/unread-count`, `POST /alerts/{id}/acknowledge` and `/dismiss`,
  `GET`/`PATCH /me/notification-settings`; error codes `already_handled`
  and `no_recipients`. Switching a connection on now asks the emr service
  to poll it at once (`sync_now`). The emr service no longer announces
  shadow findings. Merges and exclusions retry a deadlock, then answer 503.
- Patient Analysis PR 5: the de-identified drill-down and the reveal
  (migration 00028, OpenAPI 1.19.0; off by default, demo hospital only).
  `GET /analysis/patients?drill&level=deidentified&period&start&…` lists the
  patients behind one shown count of 5 or more (`{level, count, patients}`,
  at most 200 rows of `{pid, age_band, sex, setting, conditions, findings}`).
  Drill keys are derived when a view is served (HMAC over the hospital,
  period, filters, view and row), only on the affected view's age band, sex
  and setting rows, co-occurring pairs and findings, under condition, age
  band, sex and setting filters; nothing is computed for a list, and a key
  of another hospital, period, filter set or key set is 422 `too_small`.
  Pids are random, per hospital, period and subject. Per person: 10 lists a
  minute, 50 a hospital day and 300 distinct patients a calendar quarter
  (429 `rate_limited`, one flagged entry a day). The role, two-step and
  account are re-read for each list. Every list is audited
  (`analysis.patients_viewed`), and the database refuses a list without its
  entry. `GET /platform/audit/{id}/patients` reveals a drill-down entry's
  pids to platform admins and auditors, each reveal audited
  (`audit.patients_viewed`); the entry's detail answers `patients: {count}`.
  New problem codes `too_small` and `level_not_supported` (422).
- EMR integration, PR 7 (the alert rules; off by default). Migration
  **00027** (after Gemini's 00024, Analysis PR 4's 00025 and EMR PR 6's 00026): `emr.findings` (one per rule set
  version, rule and observation; historical, shadow, preliminary,
  arrived_late, supersedes and withdrawn), `emr.breaker_trips`,
  `emr_rule_set_activation`, `emr_pause_connection()`,
  `emr_sources_status()`, the `emr_normalise` and `emr_rules` job types, and
  a paused source reported as `errors` at once. The emr service's rules
  engine (`internal/rules`): a strict, hashed YAML rule set, the seven rule
  kinds with golden tests, the `emr_rules` consumer (holds a failing
  batch, no partial findings) and the per-source breaker.
  Rule set v1 (`services/emr/rules/ruleset-1.yaml`): pilot, clinical
  sign-off deferred, conservative critical values with their sources in
  `REFERENCES.md`. New route `GET`/`PUT /platform/hospitals/{id}/emr-rule-set`
  (platform admins, step-up, audited `emr.rule_set_switched`; OpenAPI
  1.18.0, additive), `emr rules check`, `EMR_RULE_SET_FILE` and the breaker
  settings, and the `emr.v1.Finding` event.
- EMR integration, PR 6 (FHIR R4; off by default). Migration **00026**
  (after Gemini's 00024 and Analysis PR 4's 00025): `emr.sync_state`,
  `emr.raw_records.backfill`, and `emr_platform_health()` reporting a
  connection that is on and silent for three poll intervals as `errors`.
  The `fhir_r4` connector is built: SMART Backend Services sign-in (RS384
  or ES384, credential origin only), a read-only test with capability checks, and polling by `_lastUpdated`
  with a per-type cursor, page and record limits, references read from the
  same server only, and hostile-response refusals. It declares an optional
  `mrn_namespace` setting. The scheduler adds advisory locks, backoff and
  `Retry-After`, backfill flags, daily reconciliation, a stop after three
  sign-in refusals, and `sync_now`. Also: `gokit/recordlink`, the synthetic
  FHIR server (`emr synth-fhir`, development only), and
  `services/emr/scripts/e2e-fhir.sh`, which runs the sync end to end
  through egress-emr. egress-emr gains a development-only
  `EGRESS_EMR_DEV_EXEMPT`, and the emr service a development-only
  `EMR_DEV_CA_FILE`.
- Cloud model providers: Google Gemini as a fourth provider (OpenAPI 1.16.0,
  migration 00024; off by default). The worker's `gemini_adapter` calls
  Google's OpenAI-compatible endpoint
  (`generativelanguage.googleapis.com/v1beta/openai`) with the openai SDK,
  under the same gate, egress scan (exact header list, every leaf pinned),
  budget reservation, strict reply check, `max_retries=0` and no redirects
  as the other adapters; a bad key (400 `API_KEY_INVALID`) is `auth_failed`.
  The model comes from `INTELLIGENCE_CLOUD_GEMINI_MODEL`. The worker refuses to
  start with gemini enabled unless `INTELLIGENCE_CLOUD_GEMINI_PAID_TIER=verified`
  (the key must be on a paid, billing-enabled project: free-tier prompts may
  be used by Google); demo included, only `APP_ENV=development` warns
  instead. `gemini` joins every closed set: core's providers, the route,
  `mhai_cloud_reserve`, the audit and fact schemas, the CLI and the
  `PUT .../model-policy` request. Response enums can't widen in /api/v1
  (ADR 0012), so `ModelPolicy` and `generated_by` gain `provider_code` (a
  string with documented values, any provider); `cloud_provider` and
  `generated_by.provider` keep their enums and are null for gemini.
  Migration 00024 merges first; Patient Analysis PR 4 takes 00025 and EMR
  PR 6 00026.
- The pilot: cloud answers for one real hospital on the demo host
  (`deploy/pilot/`, product owner's decision of 12 Nov 2026; the deferred
  sign-offs are recorded in PR #134). `deploy/compose.yml` gains the
  `pipeline` worker under the `pilot` profile (off by default: the default
  deploy only gains empty `CORE_CLOUD_PROVIDERS` and
  `INTELLIGENCE_DB_PASSWORD` and a `NATS_PIPELINE_NKEY` default whose seed was thrown away (checked by `nats-server -t` in CI, `deploy/nats/check-configs.sh`)), and
  `deploy/nats/nats.conf` the `pipeline` NKey user (a test keeps its
  permissions equal to dev's). `deploy/pilot/enable-pilot.sh` makes the
  pipeline's NKey, login and key file, starts the egress proxy and the
  pipeline, and creates the hospital and its model policy; the provider is
  a parameter (anthropic, or gemini once its adapter merges). The
  intelligence Dockerfile gains a `pilot` target with the embedding and NLI
  weights pinned and loaded offline, built for arm64 by the new "Pilot
  pipeline image" workflow. The worker gains `INTELLIGENCE_SINGLE_HOST=on`:
  NATS and Postgres without TLS outside development, only to Docker service
  names on its own host (`tests/security/test_single_host_transport.py`).
- Document pipeline phase 0, part B: model promotion, the lean version
  (`services/intelligence/intelligence/modelstore/`, the `mhai-models` CLI).
  File checks for a trained run (safetensors only, a fixed list of JSON
  files, header validation, size caps, SHA-256), the training manifest with
  the approved-dataset and licence registries and the model card, canonical
  manifests signed with one Ed25519 key (purpose bound in the signed bytes;
  the public key in `models/trust-policy.json`, the private key a
  repository secret or a key file; `mhai-models keygen`), a plain
  S3-compatible model store (conditional writes, versioning used if on),
  the locked evaluation test split, run sources (a local folder, Google
  Drive with a read-only token, pinned Hugging Face revisions), `promote`
  with a dry run, `models.lock` with `pin`, `lock-check` (an ordinary PR
  check; one reviewer's approval is the sign-off) and rollback by pinning an
  earlier version, load-time verification and the pipeline's pinned roles
  (not ready until every pinned role verifies; `model_versions` now carries
  `name@version#hash`). Three workflows (`model-promote`, `model-lock`,
  `model-testset`), no GitHub environment or setting needed. CI rehearses
  the whole flow on MinIO (`model-promotion-e2e`). With no model pinned,
  nothing changes. The enterprise controls left out are listed in TODO.md,
  "Before scale".
- Patient Analysis, PR 4 (aggregate routes; off by default, the demo
  hospital only). Migration **00025** (00024 is the Gemini provider's, #137): `analysis_subject_attrs` (a
  subject's attributes, fixed by its first fact), `analysis_hospital_start`,
  `analysis_snapshots` (one guarded body per context, insert only, at most
  20,000 per period and 4 MiB, refusing a shown count of 1 to 4),
  `analysis_view_log` and `analysis_unusual`; the gateway's definer
  functions `mhai_analysis_{period, periods, lock, cells, filters,
  snapshot_get, snapshot_put, records, viewed}`, owned by
  `mhai_analysis_reader`, each refusing a hospital that is off; the sweep
  also sweeps bodies and the read log. `GET /analysis/filters` and
  `GET /analysis/{view}` (hospital admin or analyst, two-step; 404 when off;
  one frozen period by `period`/`start` or an exact `from`/`to`, else 422
  `invalid_range`; 422 `too_many_filters`; 503 `not_ready` for a period not
  frozen yet or a body past the 2 s cold budget; 429 past 30 reads a minute;
  `history` copied from stored bodies; `Cache-Control: no-store`). The
  engine computes parents first, one guard per hospital and period at a time
  (an advisory lock), against the period's record kept between requests
  (`disclose.Ledger`), with the source list given to the guard; audit
  `analysis.viewed` once per session, filter set and period, and
  `analysis.unusual_querying`. New problem codes `too_many_filters` and
  `invalid_range` (422). openapi 1.17.0 (additive). Drill fields are null
  until PR 5. Every opaque filter (condition, location, specialty, source)
  must be in the period's
  stored filter lists (else 422 before anything is computed), and a person
  may have at most 100 distinct contexts computed cold per period
  (`analysis_cold_budget`): every context a request would newly store, its
  child periods' and filter parents' included, is reserved before the
  engine runs, and at most 32 per request (else 429; a history point past
  them is sent hidden whole).
- EMR integration, PR 5 (canonical model, normaliser and patient index;
  off by default). Migration **00023** (the plan's 00022; 00021 and 00022
  were taken by Analysis and Plan 7c-3): `emr.raw_records` (a document
  record needs its review, A26), the canonical tables with provenance and
  versions, the per-hospital patient index (MRN and birth date nullable),
  `possible_matches`, `merges`, `unmapped_codes`; every key carries the
  hospital, RLS forced. Core's definers `emr_patient_in_hospital`,
  `emr_merge_patients` (locks both patients, re-checks, one wins) and
  `emr_exclude_patient`, which purges the patient's canonical rows, raw
  records and matches at once and keeps only the cleared patient row and
  its links; the emr role can't call them and can't delete. Audit schemas
  for `emr.patients_merged`, `emr.patient_match_rejected` and
  `emr.patient_excluded` (written by PR 8a's routes). In the emr service:
  `RawSink` (the allow-list, text cleaning, formula neutralising, one row
  per source version), synthetic code tables and maps (refused outside
  development), the normaliser (strict decimals and times, versions,
  unmapped kept unstandardised, dead letters after five deliveries, a sweep
  for unannounced rows), the patient index (by source id; matches only
  proposed, never merged), id-only signals, `proto/mhai/emr/v1/events.proto`
  and `emr unmapped`. The normaliser runs only with `EMR_CODES_DIR` and
  `EMR_MAPS_DIR` set.
- Platform analytics, part 7c-3: What changed and follow-ups (OpenAPI
  1.15.0, additive; Plan 7c Tasks 8 and 9). Migration 00022 (planned as
  00020; EMR and Patient Analysis took 00020 and 00021) adds
  `analytics_change_runs`, `analytics_changes` and `analytics_follow_ups`
  and adds the three follow-up actions to `mhai_platform`'s audit append
  policy (Down restores 00020's). Once a week, after the week's snapshot
  is stored, the scheduler compares the week with the month that finished
  before it from the two stored snapshots' shown cells only (Q3: questions
  at least 10 on both sides and a 50% change; the needs-review share and
  agreement rate with 20 on both sides and 15 points). Active clinicians
  and questions per clinician are not compared (ruling C9: a week's
  distinct clinicians aren't comparable with a month's); they come back
  later as like-for-like comparisons. Follow-up writes are limited to ten
  a minute per session (429 `rate_limited`). `GET /platform/analytics` now serves
  them in a new property, `what_changed {updated_at, window, items}`
  (`changes` stays `{unavailable: true}`: widening it would not be
  additive); `GET
  /platform/analytics/changes/{id}/series` serves an open change's
  measure per period. `PUT` and `DELETE
  /platform/analytics/changes/{id}/follow-up` (platform admins,
  `Idempotency-Key`, a version check) follow a change up with an optional
  note, edit the author's note or undo it; each write is audited
  (`analytics.followed_up`, `analytics.follow_up_edited`,
  `analytics.follow_up_undone`) with ids only, never the note.
- EMR integration, PR 4 (egress; off by default, profile `emr` only; no
  migration). `egress-emr`, the emr service's own CONNECT proxy
  (`services/emr/cmd/egress-emr`, same image): every CONNECT names its
  connection (`Proxy-Authorization`: the connection id and
  HMAC-SHA256(K_proxy, id), else 407) and gets only that connection's
  hosts (403); a name off the list, an IP literal or a port other than 443
  or 22 is refused before any DNS lookup; a listed name is resolved once,
  refused if any address is loopback, link-local or metadata, CGNAT,
  multicast, reserved, an IPv6 form carrying IPv4, inside the internal
  networks, or private outside the connection's declared ranges, and
  otherwise the checked address is dialled. No fresh allow-list (120 s):
  everything refused. The emr service writes the allow-list every 15 s
  (enabled, unpaused connections whose origin is unchanged, plus one under
  test), and its HTTP and SSH clients reach a hospital only through the
  proxy, only at the connection's origin: no cross-origin redirect, none
  with a credential, 20 MB bodies, 64 KiB headers, JSON depth 64, SSH host
  key pinned to the typed SHA256 fingerprint. `emr keys proxy-init` makes
  K_proxy. Compose: `emr` on the internal `backend` and `emr-proxy`
  networks only; `egress-emr` alone on `egress-emr`. In
  `docker-compose.yml` postgres and nats also join the internal `backend`
  network (the emr service's way to them); `deploy/compose.yml` without a
  profile is unchanged. `deploy/egress-emr/test-egress.sh` checks the
  proxy end to end on a Docker host. After review: the proxy token is
  bound to a 5-minute window; lookups are fully qualified; the host's
  addresses, the routing table's gateways and Docker's default bridge are
  always refused, and outside development the proxy needs
  `EGRESS_EMR_INTERNAL_CIDRS` to start (the dev `backend` network has a
  fixed subnet, `EMR_BACKEND_SUBNET`); tunnels pass half-closes, end after
  60 s idle or 30 minutes, and one connection holds at most 32 slots;
  overlapping ranges leave out only the connections involved, with an
  alert.
- Patient Analysis, PR 2: the data foundation, **off by default** (OpenAPI
  1.14.0, additive; analysis backend plan Tasks 2 to 4, ADR 0015).
  Migration 00021 (its number is fixed: EMR takes 00020) adds the roles
  `mhai_analysis_writer`, `mhai_analysis_reader` and `mhai_analysis_job`
  (NOLOGIN, reached by SET ROLE as 7c's job role), subjects, coded facts,
  first-seen rows, frozen nested periods, dictionaries, the analysis switch
  (global and per hospital; no row is off) and definer functions that refuse
  a switched-off hospital, the future, and any real ingest under a demo
  switch. A core loop (one copy at a time) ingests, sweeps and freezes per
  switched-on hospital after its local 00:30. Four optional key files
  (`ANALYSIS_*_KEY_FILE`) seal and match patient references.
  `core analysis seed-demo` switches the synthetic demo hospital (created
  with `core hospitals create --demo`; `hospitals.is_demo` never changes)
  on with `DEMO-SYNTHETIC` references and writes a seeded synthetic cohort;
  a switch that was ever signed off never takes demo references again;
  `core analysis switch off` lowers a switch; both are audited. The login
  and session `user` gains `features {analysis, named_access}`.
- Platform analytics reads, part 7c-2 (OpenAPI 1.13.0, additive; Plan 7c
  Tasks 6 and 7). `GET /platform/analytics?period=week|month|quarter`
  serves Use, Answer quality and Hospitals of the latest published period,
  with medians over shown values and trends over the latest 12 weeks, 12
  months or 8 quarters; `alerts` is null and `changes` unavailable until
  7c-3; `{not_yet, first_from}` before the first period.
  `GET /platform/analytics/hospitals/{id}/series` serves one hospital's
  stored figure per period (`questions_per_clinician`,
  `needs_review_share`); `GET /platform/analytics/changes/{id}/series` is
  404 until What changed exists. Every route reads stored snapshots only;
  30 reads a minute per session. No migration.
- EMR integration, PR 3 (connections; off by default). Migration 00020:
  the `emr` schema and roles, `emr_connections` (configuration only, no secret column or key),
  credential metadata, sync runs and errors, declared private ranges that
  can't overlap across hospitals. `services/gokit`: `emrurl` (address and
  credential-origin checks), `seal` (credentials sealed to the emr service,
  bound to connection, field and origin, 60 s), `emrtypes` (the connector
  types and fields), and the request token's `stp` claim, which the emr
  responder now requires on step-up ops. The emr service stores and wipes
  credentials and tests a connection with the development stub. Core serves
  `/platform/emr/connector-types`, `/platform/emr/connections` and
  `/platform/hospitals/{id}/emr/connections` (OpenAPI 1.12.0, additive; new
  codes `not_tested`, `hospital_removed`, `no_type`), sealing credentials as
  they arrive; a change of address origin wipes them and switches the
  connection off. With `CORE_EMR_ENABLED` false the writes answer 503
  `not_ready`; `CORE_EMR_CONNECTOR_TYPES` offers nothing unless named; the
  credential routes need `CORE_IDEMPOTENCY_HMAC_KEY_PATH`.
- Platform analytics on calendar periods, part 7c-1 (OpenAPI 1.11.0,
  additive; Plan 7c, rulings R41a to R41a-4). Migration 00019 adds the
  analytics scheduler's role (`mhai_analytics_job`) and reader, frozen
  per-period counts, `analytics_snapshots` and the release epoch. A core
  loop (one copy at a time) freezes each finished month-aligned week, month
  and quarter once, guards it with its parent set and the published
  history (`internal/smallgroup`), and stores one snapshot. New route
  `GET /platform/guardrails/periods?period=week|month|quarter` serves the
  latest published period's guardrail statistics from that snapshot
  (503 `not_ready` until the first one).
- EMR integration, PR 2 (skeleton; off by default): `services/gokit/`, a Go
  module core and the emr service share, with the request-token package
  (moved from core; its subject rule is now a table that adds
  `emr.v1.ctl.<op>` with audience `emr`, and new shared vectors), a
  bounded replay set, `dbx.WithHospital` over a closed role set, the log
  redactor (moved), the emr control-operations table and the generated
  `mhai.emr.v1` contract. `services/emr/`: `emr serve` answers
  `emr.v1.ctl.health` after verifying every request (token, reply subject,
  replay, caller rule, request id, strict schema); `emr keys seal-init`.
  The `emr` NATS user (dev config), core's rights on `emr.v1.ctl.>` and the
  `EMR` stream, created only when `CORE_EMR_ENABLED=true`; the compose
  profile `emr`. Core's Docker build context is now `services/` (`-f
  services/core/Dockerfile services`) in compose, CI, the deploy workflow
  and the Makefile.
- EMR integration, PR 1 (docs): ADR 0009 accepted; ADR 0014 records the
  separate `services/emr/` with its own credentials and egress, and the
  reviewed route for scanned records; the document pipeline design is
  amended (normalisation by the emr service, `emr.v1.<hid>.fetched`);
  frontend requirements §12.1 and §14.11 filed; TODO lists the people items
  H1–H9 and the live-use gates.
- Cloud model providers, part A: the per-hospital model policy (OpenAPI
  1.10.0, additive). Migration 00018 adds `hospital_model_policy` (off by
  default; no row means local), the model route set by core on each new
  question, and the monthly token ledger reached only through core's
  `mhai_cloud_reserve`/`mhai_cloud_settle` functions. Platform admins read a
  hospital's policy with this month's usage and change it (`GET`/`PUT
  /platform/hospitals/{id}/model-policy`; a change needs step-up MFA and is
  audited as `hospital.model_policy_changed`), and `core hospitals
  model-policy set` does the same from the CLI. `agreement_ref`
  takes only an agreement code (`AGR-`/`DPA-` plus digits, or
  `DEMO-SYNTHETIC`). `query.completed` gains the closed `egress` and
  `cloud_outcome` facts, and a result gains `generated_by` (`local` or
  `cloud` with its provider), read from the decision itself. No cloud call is
  made yet (parts B to E).
- Cloud model providers, part B (the gate; no network code): the worker's
  cloud settings, off by default (`INTELLIGENCE_CLOUD_PROVIDERS` empty), with
  start-up refused on an incomplete provider: no model, key file or
  zero-retention reference, a Fable or Mythos model, a key file not mode
  0400/0440 or holding a placeholder, `DEMO-SYNTHETIC` outside
  `APP_ENV=demo` (new: production in every other respect). Any `OPENAI_*`,
  `ANTHROPIC_*`, `AZURE_OPENAI_*` or `XAI_*` variable refuses start-up for
  every worker, cloud on or off. Keys are held as `ApiKey` (redacted). With a
  provider configured, logging changes: records are redacted at creation
  (`args=None`, exception text pre-rendered), warnings go through logging,
  uncaught exceptions are logged as `CRITICAL`, and the HTTP clients' INFO
  request lines are off. The gate types (`MaskedText`, `CloudContext`'s
  two-field allow-list, sealed `SharedChunk`s, `CloudPrompt`), the egress scan
  over the exact request bytes (shape, this patient's identifiers everywhere,
  number and date patterns on the patient-derived blocks, size), and the
  budget port over core's reserve and settle functions.
- Cloud model providers, part C (the client and the job): strict reply
  validation (citations only of chunks sent, no links), a closed retry table,
  `CloudModelClient` (local retrieval and verification, a gated, scanned,
  budgeted cloud draft, a per-attempt deadline, SDK retries off) and
  `ModelRouter`: each job runs on the route core's claim gives it, and
  records the provider, `egress` and the outcome. Every cloud failure
  escalates; there is no fallback.
- Cloud model providers, part D (adapters): Anthropic (Messages, strict
  structured output), OpenAI (Responses, `store: false`) and xAI (chat
  completions; the `x-zero-data-retention` header checked on every reply),
  against synthetic fixtures. The scan hook refuses any request header not
  on the provider's list (`scan.ALLOWED_HEADERS`), so an SDK update that adds
  one fails closed. A reply that reports more tokens than its reservation is
  logged (`cloud.usage_overrun`), counted (`mhai_cloud_usage_overrun_total`)
  and, above 10% over, alerted (`mhai_cloud_alerts_total{kind="usage_overrun"}`).
- Cloud model providers, part E (deployment, smoke and docs): the
  `egress-proxy` service in `deploy/compose.yml` (Squid pinned by digest,
  profile `cloud`, off by default) on `backend` and a new `egress` network,
  allowing only `CONNECT` to port 443 of the hosts in `allowed-hosts`, matched
  by name with no reverse lookup, IP literals refused;
  `deploy/egress-proxy/test-egress.sh` checks it (A15). The worker's proxy
  setting is `INTELLIGENCE_CLOUD_PROXY` (not the process-wide `HTTPS_PROXY`),
  and with a provider enabled start-up refuses without a CA bundle at
  OpenSSL's paths. `scripts/cloud_smoke.py`, a manual live smoke a person
  runs on their own machine (never the build server or CI) with a key from
  standard input, and `scripts/scrub_cloud_fixture.py`, whose `--check` runs
  on every committed fixture in the unit suite. `deploy/README.md` "Cloud
  models" (enabling, key rotation, switching off); TODO.md lists the human
  gate before real patient data and the people items H1–H7.
- Document pipeline phase 0, part A: the extraction schema
  `mhai.extraction.clinical_document` 1.0.0 and the evaluation harness
  (`services/intelligence/intelligence/doceval/`). Synthetic patients and
  documents rendered from 15+ layouts per type, scan and phone-photo
  degradation, handwriting-like and hostile pages, intake for real scans,
  the synthetic-data scanner, set v1 with its 30/70 split, every design §6.3
  metric, a runner over any extractor (stubs, a tiny safetensors model, an
  OpenAI-compatible endpoint), the evaluation report with pass thresholds per
  gate and slice (clinical change control), and the `mhai-doceval` CLI.
  Synthetic data only; no model is promoted yet (part B).
- Platform operations for platform admins and auditors (Plan 4, part 4c;
  OpenAPI 1.9.0, additive). `GET /platform/health` (the sampler's stored
  reading, one KV get per poll, 503 when none is fresh), `GET
  /platform/jobs` (HMAC-bound cursor), `POST /platform/jobs/retry` (platform
  admins, 10 calls a minute, creator and second-person rules re-checked),
  `POST /platform/jobs/cancel` (step-up code) and `GET
  /platform/guardrails?period=7d|30d|90d` (new: small-group rules, whole UTC
  days, one stored snapshot per period and day with a 15-minute grace, 6
  reads a minute). Migrations 00015 to 00017. New smoke test
  `TestSmokePlatformOps`. Reads of health, jobs and guardrails are not
  audit-recorded; retry and cancel write `job.retried` and `job.cancelled`.
- The audit log for platform admins and auditors (Plan 4, part 4b;
  OpenAPI 1.6.0, additive). `GET /platform/audit` (filters, `q`, HMAC-bound
  cursor), `/platform/audit/{id}`, `/hospitals`, `/people` and
  `POST /platform/audit/undisplayable`; every page read is recorded as
  `audit.viewed` or `audit.searched` (once per session and filter set per
  5 minutes, in the same transaction). Chain checks: `POST
  /platform/audit/verify` (auditors may write here and nowhere else),
  `GET /platform/audit/verify/runs`, `/runs/{id}`, `/status`, and an
  auditor's `POST .../runs/{id}/outcome`; a check also runs daily at
  06:00 UTC and sets the `audit_chain_broken` gauge. A chain row the
  catalogue can't map to an mhai-web kind is sent as the bare entry.
  `SECURITY_CONTACT_NAME` and `SECURITY_CONTACT_EMAIL` are required outside
  development (the status route is 503 without them);
  `deploy/setup-host.sh` asks for them and checks them as core does. Migration
  00014. New smoke test `TestSmokeAuditLog` (a synthetic auditor over
  `api.v1.platform`: start a check, poll it to `intact`, read the status,
  find clinician B's `review_submitted` under `type=review`); the smoke
  stack now has a `bff_platform` password and a synthetic security contact.
- `mfa_enrolled` on the `MFARequired` sign-in reply (`POST /auth/login`,
  OpenAPI 1.4.0). `false`: the account has no two-step set up, so the
  frontend sends the challenge with an empty code to get the enrolment-only
  session; `true`: ask the user for a code. It is the same enrolment value
  the sign-in check read and that the challenge uses, and is sent only
  after the password was proven. Wrong-password replies, audit rows and
  logs are unchanged. Additive (`oasdiff`).
- Feedback and corrections with a two-person rule (Plan 4, part 4a).
  `POST /feedback` (validate, or suggest a correction on your own completed
  question), `GET /feedback/stats/mine`, `GET /corrections`, `/mine` and
  `/reviewed`, and `POST /corrections/{id}/approve|reject|withdraw`. A
  correction is approved only by a different, active clinician of the same
  hospital (403 `self_approval` otherwise, audited); core and the database
  both hold the rule (migrations 00011 to 00013). An approval queues an
  `approve_correction` job in the same transaction; the pipeline worker's
  second consumer, `pipeline_learning`, stores one per-hospital
  `feedback_buffer` row and core records `correction.applied`. Nothing is
  applied to guardrail weights, the knowledge base or any model. The
  `pipeline` NATS user gains the learning consumer's three subjects only.
  New smoke test `TestSmokeCorrectionApproved`. The contract change is
  additive (`oasdiff`).
- `core hospitals activate <id or short code>`: moves a hospital made with
  the CLI from `setup_incomplete` to `active`, so its clinicians can
  `POST /queries`, and appends `hospital.activated` to the audit chain in
  the same transaction. It runs as the provisioning login (`mhai_provision`);
  an already active hospital is a no-op, and any other status is refused
  (a deactivated hospital is reactivated through the platform app).
  Migration 00010 gives `mhai_provision` `SELECT (status)` and
  `UPDATE (status)` on `hospitals`, held by the policy `provision_activate`
  to `setup_incomplete` -> `active` only, and lets it append
  `hospital.activated`. The smoke test activates its hospital with the
  command instead of an UPDATE as the owner.
- The demo's NATS has a `bff_platform` NKey user (publish `api.v1.platform`,
  receive `_INBOX_bff.platform.>`, nothing else), and both BFF seeds are now
  files under `/srv/mhai-backend/secrets/bff/` (mode 400, uid 1001, mhai-web's
  container user) instead of lines in `.env`. `deploy/setup-host.sh` makes the
  platform pair, moves the existing clinical seed into its file (same key
  pair) and removes it from `.env`, and takes `--rotate-bff
  clinical|platform|all`. `deploy/compose.yml` requires
  `NATS_BFF_PLATFORM_NKEY`: **run the new `setup-host.sh` on the instance
  before merging** (deploy/README.md, "Before merging"). A test holds the
  demo's BFF permissions equal to the dev config's.
- The intelligence boundary runs end to end (Plan 3 T15). Compose runs the
  Python workers as `pipeline` (`intelligence worker --service pipeline`, its
  own NATS user and password, its own database login `intelligence_app`, the
  request-token trusted keys read-only) and `echo` (profile `test`), in place
  of the one-shot `intelligence` service; core gets `CORE_HTTP_API`.
  `docker-compose.smoke.yml` (stub models, echo on) and
  `.github/scripts/boundary-smoke.sh` (`make smoke`) run
  `services/core/internal/smoke` as the clinical BFF over NATS: sign in,
  `POST /queries`, poll, the result, and `echo.ping` through the grant, with
  the audit chain verified. New CI job `boundary-smoke`; CI also checks every
  compose file parses and that the image ships `operations.json` and
  `catalogue.json`. New `.env.example` entries: `INTELLIGENCE_DB_USER`,
  `INTELLIGENCE_DB_PASSWORD`. **`INTELLIGENCE_DB_PASSWORD` is now required
  in the dev `.env`**: `core-migrate` (and so `make core-up` and `make up`)
  refuses to start without it.
- The demo deploy stops before migrating if `clinical_queries` holds rows
  migration 00007's constraints reject (`deploy/premigrate-check.sh`).
- Clinical questions end to end on core's side (Plan 3 T12): `POST /queries`
  (clinicians; 202 `{query_id, status}`; 429 `rate_limited` past
  `INTELLIGENCE_QUERY_CAP` per hospital; `Idempotency-Key`), `GET
  /queries/{id}` (`running` shows as `processing`, `cancelled` as `failed` /
  `cancelled`) and `GET /queries/{id}/result`; another clinician's or
  hospital's id is 404. Contract version 1.2.0 (additive; the result also
  carries `trust_band` and `cited_chunk_ids`). Core drains the workers' audit
  outbox onto the chain (identity from the job row, never the fact), consumes
  dead letters (`core_dead`: marks the job failed, audits `job.dead_lettered`,
  re-mints a job refused for a key an emergency rotation removed), and
  deactivating a user or hospital cancels their queued and running questions
  in the database (migration 00009). New optional setting
  `REQUEST_TRUSTED_KEYS_PATH` (re-read on SIGHUP); `core keys untrust` takes
  `--emergency`, and request-key rotations are audited
  (`intelligence.key_rotated`) through the provisioning login in
  `DATABASE_URL`.
- Core serves the frontend contract over NATS (spec §17.1, `internal/natsapi`):
  one HTTP request per message on `api.v1.clinical` and `api.v1.platform`, in
  queue group `core`, run through the same handler chain as HTTP (request id,
  body limit, principal, route rule, idempotency, RLS and audit). The BFF's
  NATS user replaces the `X-MHAI-Service` key there and the subject fixes the
  audience. A reply subject other than the sending app's own inbox gets no
  reply at all. New settings: `CORE_HTTP_API` (`on` by default until
  mhai-web's BFF switches; `off` serves only the probes, on loopback) and
  `CORE_NATS_API_CONCURRENCY` (default 256; past it 503 `unavailable`). New
  error codes, over NATS only: 405 `method_not_allowed`, 413
  `payload_too_large`. Contract version 1.1.0.
- The API docs are now one site for core and intelligence. `/api/docs` gains a
  second tab, `/api/docs/intelligence`: the NATS operations (subject, kind,
  request and response messages, who may call, `bff_direct`, timeout, hospital),
  every message in `proto/` with its comments, the closed error-code set and a
  note on how a call is checked. Generated by `cmd/permgen` (so
  `TestGeneratedFilesUpToDate` covers it) and embedded; same CSP, no script, no
  external origin. Add `location = /api/docs/intelligence` to the api-dev nginx
  (included in `deploy/nginx/mhai-api-dev.conf`) and reload it.
- Public API docs on the demo server at `https://api-dev.measured-health.org/api/docs`
  (`deploy/nginx/mhai-api-dev.conf`): only the docs page, its script and the
  spec, GET only, behind its own allow list; the API itself stays private.
- API docs on the core service: `GET /api/docs` (Redoc 2.5.4, vendored, no
  CDN) and `GET /api/openapi.yaml`, both embedded in the binary, outside the
  authenticated API chain and never served over NATS. Switch:
  `CORE_API_DOCS` (default on in development, off otherwise); strict CSP and
  other headers; on in the demo and dev compose.
- API versioning policy (ADR 0012): major version in the path and subject,
  additive-only changes within it, `Deprecation`/`Sunset` for retirement
  (90 days' notice at the demo stage), `info.version` as semver (now 1.0.1).
  CI fails a pull request with a breaking change to `openapi.yaml`
  (oasdiff 1.34.1). `httpx.Deprecated` sets the retirement headers.

### Deprecated

- `GET /platform/guardrails?period=7d|30d|90d` (ADR 0012, R41a-3): from the
  7c-1 release every count and share is hidden and the responses carry
  `Deprecation`, `Sunset` (90 days on) and `Link`
  (`/docs/notices/guardrails-rolling-windows`); after the sunset the values
  are 422. Use `/platform/guardrails/periods`. Migration 00019 empties
  `guardrail_snapshots` and revokes `mhai_guardrail_counts` from
  `mhai_platform`.

### Changed

- CI: the Go jobs run each test once and in parallel. The core, emr, gokit
  and documents jobs no longer run a package's tests in both the unit and
  the integration run: `.github/scripts/go-test-packages.sh` gives the
  integration run only the packages whose test build the tag changes (and
  the fixture-routes run only those the `test` tag changes again).
  `testutil.MigratedPostgres` copies a database migrated once per test
  binary (`CREATE DATABASE ... TEMPLATE`) instead of starting a server and
  migrating it for every test. The property tests run their cases as
  parallel subtests (`internal/proptest`), and the disclosure and history
  property jobs are split into three and two shards (`PROPERTY_SHARD`),
  every case in exactly one shard, at unchanged sizes; the integration job
  into three shards of packages (`PACKAGE_SHARD`). The old check names now
  pass when all their shards have. The race job leaves the property tests' big runs to
  the property jobs, whose cases include the race sizes' (listed and
  checked in `.github/scripts/core-property-tests.sh`).
- Go 1.26 for CI and the core and emr images (was 1.24, now out of
  support), with staticcheck 2026.2.2. Newer Go dependency updates require
  Go 1.25 or 1.26.
- The pipeline worker requires `sslmode=verify-full` for its database
  outside development. Core and the workers warn when
  `OTEL_EXPORTER_OTLP_INSECURE` is on outside development, and log why
  telemetry is off when an endpoint is refused.
- The demo's BFF NKey (`NATS_BFF_NKEY`) is now the clinical app's BFF
  (`bff_clinical`): it may publish `api.v1.clinical` and receive on
  `_INBOX_bff.clinical`. The intelligence workers are not deployed on the
  demo (documented in `deploy/compose.yml`); `CORE_HTTP_API` stays on there.
- The API docs show the Measured Health logo at the top of Redoc's sidebar
  (`info.x-logo`, served from `/api/docs/logo.png`, same origin). `info.version`
  1.0.2 (doc-only).

### Fixed

- **EMR egress (tests):** `TestAllowListWithin30s` no longer flakes with
  "allow.json rewritten without a database". The last hold's release kicks
  a write that could read the database just before the test closed the
  pool and rename the file just after it took its "before" value. The test
  now closes the pool and waits for any write under way before taking it.
  The writer is unchanged: it never writes once the database can't be read.

- Tests: `test_a_passing_gguf_on_the_locked_split_is_pinnable` failed about
  one run in four with `gate_failed`. The failing metric was
  `grounded_pass_rate` (0.690 or 0.698 against the 0.70 pass mark). The
  answer gate's fake "good" model replied with the bare required facts
  ("140 90 two occasions"): a near-verbatim copy of a chunk sentence with
  no content word of the question, which the escalation guard's recital
  check turns into `REGENERATE`, as it should. About ten of some forty
  answerable items were downgraded that way, and the locked split is drawn
  from the OS random source (by design), so the good model sat within a few
  items of the pass mark and the draw decided. The good reply is now its own
  cited sentence (grounded rate 0.92 to 0.93 over 20 draws), and a new test
  puts every phrasing and slot value of the answerable templates through the
  guard and checks that the worst possible draw still meets the committed
  pass marks. The guard, its rules and the thresholds are unchanged; the
  guard gave the same verdict for the same input on every run.

- **Clinical review:** answer verification judges each claim without its
  citation tags, on every route (cloud and local, every answer model). The
  citation pipeline (`agents/hga_nli.py`) gave the NLI model the claim with its
  `[KB#nnnn]` tag, which the pinned NLI model reads as unsupported content: a
  claim copied from its chunk scored entailed 0.993 without the tag and neutral
  1.000 with it, so grounded claims counted as unsupported and answers fell to
  `REGENERATE` or `ESCALATE`. Only the exact tags are removed
  (`kb_builder.strip_citation_tags`), from the NLI hypothesis only; the claim
  shown, the cited chunk, and the citation checks (the id exists, is visible to
  the patient, is a shared guideline) are unchanged. The NLI threshold and the
  trust weights are unchanged, but the trust bands clinicians see change: cited,
  grounded answers now score higher. The answer profile's own NLI wrapper is
  gone; it uses this.
- **Clinical review:** the answer gate (`mhai-models promote --gate answer`
  and `eval-served`) no longer counts a generation failure as an escalation.
  An item whose generation raised or came back unavailable (a timeout, an HTTP
  error from the model) was scored `ESCALATE`, which credited escalation
  recall and hid the unsafe answer the model was about to give, so a slow or
  failing model could look safe. Such an item is now not evaluated: it is left
  out of every metric, and the gate fails while any item is not evaluated
  (`overall.generation_failures`; the number is in `counts.generation_failures`).
  A report that shows a failure reads back only if it failed on it. The cloud
  route's `insufficient_evidence` is still an evaluated escalation, and the
  runtime still escalates a failed job. The answer timeout stays a setting
  (`MHAI_EVAL_LLAMA_ANSWER_TIMEOUT`, default 300 s).

- The emr image's secret store folder (`/emr-secrets`) is now 0700, so a
  fresh `emr-secrets` volume takes that mode and `docker compose --profile
  emr` starts the emr service: before, the folder was 0755 (a folder COPY
  creates its target with the default mode) and the file store refused to
  start. The COPY sets it (`--chmod=0700`, that folder only);
  `services/emr/scripts/image-check.sh` checks the image's state folders'
  modes and owners and that every other top-level entry is root's. Found
  by the full live check (mhai-web `scripts/it/live-full.sh`).

- `GET /api/openapi.yaml` is now `text/plain` with `Content-Disposition: inline`,
  so a browser shows the spec instead of saving it (`application/yaml` was
  downloaded). Redoc's Download link still saves a file.
- The docs page no longer logs a CSP violation for Redoc's footer logo from
  `cdn.redoc.ly`: a small same-origin script (`/api/docs/redoc-shim.js`)
  drops that one image request (the footer link text stays). The CSP is unchanged and the Redoc bundle is
  not modified. The nginx allow list for api-dev gains the shim and logo paths.

### Removed

- The Python `RBACManager`, `AuditLogger`, `SecurePipelineWrapper` (and
  `UserRole`, `UserSession`, `demo_m4_part2`) in
  `intelligence.security.hipaa`, and the `intelligence/queue/` stubs (Plan 3
  T13). Core decides permissions and writes the audit chain, the worker
  verifies core's request token, and the database helper scopes by hospital.
  `PIIMasker`, `EncryptionManager` and the latency profiler stay.
- Redis: the `redis` compose service and volume, `REDIS_URL`, `REDIS_PORT`,
  the `QUEUE_*` settings in compose and `.env.example`, and the `fakeredis`
  dev dependency (with `redis` and `sortedcontainers` in `uv.lock`). Nothing
  in Go or Python needs it; NATS carries the jobs.

### Security
- Cloud model providers: `intelligence/boundary/cloud_repo.py` (the budget
  port's SQL: core's reserve and settle functions only) is added to
  `tests/boundary/test_no_direct_db.py`'s `REPOS`, the files allowed to hold
  SQL. A security-test change, reviewed in PR B.
- Cloud model providers: no real patient data goes to a cloud provider until
  the human gate in TODO.md is done (masker bar including names without a
  title, legal check, clinical evaluation, core's keyed name-token hashes).
  `test_todo_keeps_the_real_data_gate` fails if that entry is removed, and
  `test_every_abuse_case_has_a_test` checks every A/K case in the plan has
  its named test.
- The patient-scoping and two-person-review regression tests moved off
  `SecurePipelineWrapper` onto the orchestrator and the boundary
  (`chunk_visible_to`, `load_chunks`, `OrchestratorModelClient`) with the same
  assertions: a patient's chunks never reach another patient's answer, and a
  correction applies only after a second, different clinician approves. The
  role and audit checks the wrapper tested are core's and covered by core's
  tests; a new test asserts the boundary exposes no feedback or approval
  operation.
- `core migrate up` no longer lets a login's SCRAM verifier reach the
  Postgres server log when setting the password fails. Postgres logs a
  failed statement in full (`log_min_error_statement`). `EnsureLogin` now
  sends the attributes and the password in separate statements, probes
  with a secret-free statement that it may set the password before sending
  it, and, as a superuser, turns `log_min_error_statement` off for that
  transaction.
- Sign-in has a per-login ceiling across every client IP (20 failures an
  hour, keyed by hash, failing closed) on top of the (login, IP) lockout,
  and argon2 runs behind a process-wide gate (one slot per CPU; 503 when
  saturated).
- `core serve` refuses a database login that is a member of any role
  besides `mhai_app`, and refuses to start with the idempotency middleware
  missing.
- Retrieval and citation checks are scoped to the queried patient. Other
  patients' records are never returned, and citing one is redacted (#1).
- Reserved ids (`reference`, `unassigned`, `unknown`) can no longer be used
  as patient ids, and patient files without an id are skipped.
- The orchestrator fails closed. A missing or failing CCA/HGA escalates the
  result as `degraded` instead of inventing a score, and thresholds are
  passed per call instead of mutating shared state (#2).
- Doctor corrections need approval from a second, different clinician
  before they change the knowledge base, persona vector or trust weights.
  Approved corrections are PII-masked, patient-scoped and attributed (#3).
- NLI verifiers read the label order from the model. The configured model's
  order was being misread, so unsupported claims passed as entailed.

### Added
- Backend demo deployment on the shared preview instance (`deploy/`,
  `.github/workflows/deploy.yml`). After green CI on `main`, the core
  image is built for arm64, pushed to `ghcr.io/measured-health/mhai-multiagent-core`
  and deployed over SSH to `/srv/mhai-backend` (Postgres, NATS with
  JetStream, migrations, core), then checked with `/api/v1/healthz` and
  `/api/v1/readyz`. Off until the repository variable `DEPLOY_ENABLED` is
  `true`. Only core (127.0.0.1:8092) and NATS (127.0.0.1:4222, NKey users
  only) are published, on loopback; every container is memory-capped,
  read-only and without capabilities. `deploy/setup-host.sh` prepares the
  host once: secrets in `.env` (mode 600), the NATS NKeys, the volumes and
  the internal network `mhai-bff` for the frontend's BFF, which has a
  placeholder NATS user with no publish rights until Plan 3. The deploy
  checks the instance's SSH host key (`DEPLOY_HOST_FINGERPRINT`) and
  refuses to run without it.
- The core service (Go, `services/core/`, Plan 2): sign-in with lockout,
  rotating refresh tokens, two-step verification (TOTP, backup codes,
  trusted devices, step-up), password change, device sessions, terms
  acceptance, the permission table and principal middleware, hospital
  separation by row-level security, a hash-chained audit log and
  Idempotency-Key support. The contract is `services/core/openapi.yaml`,
  checked by a test against the served routes and the error codes.
- The core service runs in Docker Compose (`make core-up`): `core-migrate`
  (owner connection) also creates its two logins: `core_app`, a member of
  `mhai_app` only, for the service, and `core_provision`, a member of
  `mhai_provision` only, for the seed CLI (`core-cli`). `core-keys` makes
  the dev signing key. The core service's environment holds only its own
  secrets.
- `GET /api/v1/readyz`: 503 unless Postgres and NATS (with every KV bucket)
  answer. `core keys new|ensure` generates the access-token key.
- Expired Idempotency-Key rows are swept every 10 minutes
  (`mhai_sweep_idempotency()`, migration 00006).
- Docker Compose stack: Postgres, Redis, Ollama with model pull, the app, an
  optional OpenTelemetry collector, and a GPU override, with Make targets.
- The CCA can generate through Ollama (`CCA_BACKEND=ollama`).
- `scripts/e2e_models.py`: end-to-end check with real models on synthetic
  data.
- `SKILLS.md` security rules, contribution workflow for agents and humans,
  ADRs, PR and issue templates, `SECURITY.md`, CODEOWNERS and Dependabot.
- CI enforces lint, format, type checks, tests, coverage of changed lines and
  a secret scan. Tagged releases build and push the container image.

### Changed
- **Breaking:** the services moved under `services/`. The Go service is
  `services/core/` (module `.../mhai-multiagent/services/core`, binary
  `core`, compose services `core-migrate`; `GATEWAY_ENV` is now `CORE_ENV`).
  The Python package `mhai` is now `intelligence`, in
  `services/intelligence/` with its own `pyproject.toml` and `uv.lock`; the
  CLI is `intelligence` and the compose service `intelligence`. The NATS
  config is in `services/nats/`.
- **Breaking:** the package moved from `src/mhai` to `mhai`.
- **Breaking:** a `correct` feedback returns `{correction_id, status:
  "pending_review"}`; it is applied by `approve_correction`.
- **Breaking:** Python 3.12 only.
- Project managed with uv (`uv.lock`); CPU PyTorch by default.
- Two-stage Docker image (7.1 GB to 2.5 GB, CPU), with pinned base images.

### Fixed
- `core migrate up` can run more than once as a non-superuser CREATEROLE
  owner (the managed-Postgres path): resetting a login names only the
  attributes that are wrong, so Postgres 16 no longer refuses it for naming
  `NOBYPASSRLS` and `NOREPLICATION`.
- `PIIMasker` no longer corrupts text when patterns overlap (e.g.
  `[PHONE_REDACTED]TED]`), counts each masked span once, keeps labels such as
  "Patient:" and "MRN:", and masks a leading "+1" or "(" in phone numbers
  (#7).
- `mhai.agents` could not be imported (its `__init__` exported missing
  classes).
- Imports left over from the original notebooks.

## [1.0.0] - 2026-06

### Added
- Initial production release from Colab notebooks (M1–M4, ~18,500 lines).
- Five agents: DIA, QDA, CCA, HGA, Orchestrator.
- Four-layer hallucination cascade.
- HIPAA security layer: PII masking, AES encryption, RBAC, audit chain.
- 1000-case E2E regression suite.
