# Question and answer text deleted after 24 hours

Date: 10 Dec 2026. Status: built (core migration 00071, OpenAPI 1.55.0), **on by default** (`CORE_QUESTION_TEXT_TTL=24h`). Owner decision of 10 Dec 2026, now promised in the partner hospital's privacy framework.

## 1. The decision

The product owner (10 Dec 2026):

- The **text** of clinical questions and answers is deleted **24 hours after the answer**.
- **Except** while a suggested correction on that question is still awaiting review: then it is deleted 24 hours after the review.
- A **record that the question was asked** is kept for six years for audit: time, user, hospital, outcome and decision, scores, guard reason codes and cited source ids, **without** question, answer or patient text.
- **Approved corrections** (`feedback_buffer`) are kept as de-identified training records.
- This replaces the six-year retention of question text. It is separate from, and does not wait for, the platform retention sweep's deletion gate (H5, `docs/designs/2026-11-28-platform-retention-sweep.md`): that sweep still deletes the remaining metadata rows after six years, once signed off.

## 2. What is purged and what is kept

The purge **overwrites** text in place (NULL, or `''` for the one NOT NULL column) and keeps every row, so the six-year record, the audit chain's references, feedback and the learning buffer stay whole.

| Table | Purged (set to NULL unless noted) | Kept |
|---|---|---|
| `clinical_queries` (every turn) | `clinical_question` (to `''`, the column is NOT NULL), `patient_data_json` (the case, a clarification turn's answers, any patient fields typed) | ids, hospital, `created_by`, times, urgency, specialty code (`category`), status, outcome, error and cancel codes, thread columns, `patient_id` (unlinked by exclusions as before), model route; `text_purged_at` (new) says when |
| `clinical_decisions` | `diagnosis`, `response_text`, `masked_question`, `masked_patient_json`; from `guardrail_report_json`, every key but the allow-list, and each citation check's `claim_text` (the quoted claim) | decision, trust score and band, verified, degraded, failed agents, `icd10_code`, `citations_json` (cited chunk ids), `cited_sources_json` (reference titles and links, no patient text), timings, model versions; the report's codes: `guard_reasons`, `guard_rules`, `failed_agents`, `flags` (code pairs only), `support_gate`, `shadow_clarify`, `changed_from_earlier` (counts), `thread_turns_dropped`, `model_used`, cloud outcome and token counts, and each citation check's chunk id, claim index, NLI label and score, action and reason code |
| `feedback_events` (`correct`) | `reason`, `corrected_diagnosis`, `rejection_note` (all clinician free text), once the review is 24 hours old; `text_purged_at` (new) | ids, query, submitter, decider, status, rejection code, times |
| `hga_evaluations`, `clinical_clarifications`, `feedback_buffer`, `intelligence_audit_outbox`, `jobs`, `audit_log` | nothing: they hold no text (scores, codes and ids only; checked in §5) | everything |

### 2.1 The clock

A turn is due when it is finished (`completed`, `failed` or `cancelled`) and the latest of its `created_at`, `completed_at`, `failed_at` and its decision's `created_at` is older than the TTL. The loop runs every 5 minutes and uses TTL minus 5 minutes as the cut-off, so while it is healthy no text is kept longer than the TTL.

### 2.2 Pending corrections

A turn is **kept** (`kept_pending_review`) while a correction on it, or on a later turn of the same consultation, is `pending_review`, or was approved or rejected less than the TTL ago. Later turns count because the reviewer judges a follow-up answer with the earlier turns in view (interactive consultations design §9.1): purging turn 0 while turn 2's correction waits would leave the reviewer judging a follow-up with no context. A withdrawn correction holds nothing. Once due, the correction's own free text is purged with its turn.

**Decision for owner review:** "the question" is read as the turn and the earlier turns of its consultation. The strict reading (that turn only) is a one-line change in the definer.

### 2.3 Turns in flight

A consultation with a turn `queued` or `running` is skipped (`kept_in_flight`): a follow-up being answered keeps the context it was given until it finishes. The purge locks each consultation's first turn (`FOR UPDATE SKIP LOCKED`) before purging any of its turns, the lock core's `POST /queries/{id}/turns` takes, so a follow-up can't be added between the check and the purge.

### 2.4 Consultations after the purge (threads)

**Decision: a consultation with any purged turn is closed.** `GET /queries/{id}/thread` returns `state: closed`, `closed_reason: text_deleted`, and `POST /queries/{id}/turns` is 409 `thread_closed`. The web says "The text of this consultation was deleted 24 hours after the answer. Start a new consultation to ask more." A follow-up must never be answered without the case and questions it builds on, and a model must never see half a thread. The worker refuses too: a turn whose thread has a purged turn fails (`ThreadUnreadable`), never answered.

With the default 12-hour window (and the 24-hour maximum, `ic_open_hours`), a consultation has closed (`expired`) before its first turn's text is due, so this mostly matters for a shorter TTL. The thread view stays readable: turns, decisions and codes, with `text_purged: true` and empty text.

### 2.5 Reads after the purge

- `GET /queries/{id}/result`: 200 with `text_purged: true`, `response_text: ""`, `response_available: false`, `diagnosis: null`, `citations: []` (no claim text), and the decision, band, codes, cited ids and sources as before.
- `GET /queries/{id}` and each thread turn: `text_purged`; the turn's `question` is `""`, `added` and `unavailable` empty.
- Corrections (`/corrections*`): `text_purged: true`, empty `reason` and `corrected_diagnosis`, the original answer's text empty, the consultation's masked question empty.
- `POST /feedback` with `action: correct` on a purged question is 409 `conflict` (the existing rule: no masked copy, nothing to review). Agreeing (`validate`) still works.
- Platform job retry (`/platform/jobs/retry`) skips a purged failed question: it has nothing to answer. A CHECK keeps a purged row finished.

### 2.6 Other copies

| Copy | Today | After this change |
|---|---|---|
| Draft autosave (`user_drafts`, `CORE_DRAFTS`) | Unsent form, sealed (AES-GCM), hard-deleted 24 h after its last save, on send, discard and sign-out | Unchanged: an unsent draft is never a question asked, and it already lives at most 24 hours from the last keystroke saved. |
| NATS job messages (`jobs.v1`, `dead.v1`) | `RunQueryJob` carries the query id and patient id only | Unchanged; no text on any stream or KV bucket (the health bucket holds status only). `api.v1` (BFF ingress) is request-reply, never stored. |
| Audit log and outboxes | ids and codes only (closed schemas) | Unchanged; the purge's own audit row holds counts only. |
| Idempotency store | Response bodies of these routes hold ids only; the request hash is SHA-256 over method, path and body, 72 h | Residual (§6): the hash is not text but can confirm an exact guess. |
| Pasted notes (`POST /notes/extract`) | never stored | Unchanged. |
| Web | History is in memory for the session; the result and thread are fetched from core | Shows "Text deleted 24 hours after the answer" for a purged item (mhai-web PR). The encrypted offline outbox keeps an unsent or failed item on the device for at most 72 h (residual, §6). |
| Backups | nightly `pg_dump`, encrypted (age), 7 daily + 4 weekly | Residual (§4.6, decided). A restore brings text back; core's purge pass at start removes it again. |

## 3. Running it

- A loop in core (`internal/textpurge`), on the retention loop's pattern: every 5 minutes one core copy takes a session advisory lock (`mhai.question_text.purge`) and visits every hospital in transactions of its own as `mhai_retention` with the hospital set, calling `mhai_question_text_purge(age_seconds, cap)`; passes of at most 1,000 turns until a pass reports no more.
- **Audit:** one `platform.question_text_purged` row per hospital and pass that purged anything, in the same transaction as the purge (a failed audit write rolls it back): `ttl_hours`, `purged`, `corrections_purged`, `kept_pending_review`, `kept_in_flight`. Counts only. With 1,000 a pass, a normal run is one row per hospital; the first run after deploy (the backlog) writes one per 1,000 turns.
- **Legal holds** (whole hospital): a held hospital purges nothing; the definer takes the hold lock shared before reading the hold, as every deleting definer does.
- **The platform clean-up pause does not apply.** It is the six-year sweep's emergency stop (one admin). This purge is a promise to the hospital; the way to keep a hospital's text is a legal hold, which is audited and needs its reference.
- **Setting:** `CORE_QUESTION_TEXT_TTL`:
  - unset: `24h` (on);
  - a Go duration from `1h` to `24h`: that TTL (shorter is allowed: it only deletes sooner);
  - longer than `24h`: core doesn't start (the promise is 24 hours);
  - `off`: only with `CORE_ENV=development`; anywhere else core doesn't start;
  - anything else: core doesn't start.
- Platform Settings (`GET /platform/settings`) shows it: `retention.question_text {on, ttl_hours}`.

## 4. Security and threat model

### 4.1 Assets

Clinical free text (questions, follow-ups, clarification answers, typed patient fields, masked copies, answers, quoted claims, correction text); the six-year audit record; legal-hold guarantees; the review of pending corrections; clinical safety of follow-ups (no answer without its thread); the hospital's privacy promise.

### 4.2 Actors and boundaries

- **Actors:** core's purge loop (one copy); platform admins (read the setting); clinicians and reviewers (read results, threads and corrections); the pipeline worker; operators (set the TTL in `.env`); an insider with a database login; a compromised gateway session.
- **Boundaries:** core loop → Postgres as `mhai_retention` (SET ROLE from core's login, NOINHERIT) → the SECURITY DEFINER `mhai_question_text_purge`, owned by `mhai_migrate`, bound to `mhai.hospital_id` and to its own `mhai.text_purge` setting → `clinical_queries`, `clinical_decisions`, `feedback_events`. Browser → BFF → core for reads (unchanged authorisation: own question, RLS). Worker → Postgres (RLS) for the thread read.

### 4.3 Threats (STRIDE) and controls

| Threat | Control |
|---|---|
| T/E: the purge used to erase more than text (decisions, audit, another hospital's rows) | `mhai_retention` has no table grant; the definer updates only the text columns listed, only for `mhai.hospital_id`, through owner policies that also require `mhai.text_purge = 'on'`, which only the definer's SET clause sets; rows are never deleted. |
| T: a session sets `mhai.text_purge` itself and updates feedback text | The feedback trigger for a purge-shaped update accepts only: text to NULL, `text_purged_at` set once, nothing else changed, a non-pending row. A gateway can't update `reason` or `corrected_diagnosis` at all (column grants). So a forged setting can at most erase text early. |
| T: purged text written back, or a purged row un-purged | CHECK: a purged row has no question text or patient data; a trigger refuses clearing `text_purged_at`; a purged feedback row is final (transition check). |
| E: a purged question requeued and answered with empty text | CHECK: a purged row stays finished (`completed`, `failed` or `cancelled`); retry skips purged rows. |
| Clinical safety: a follow-up answered without its earlier turns | Purge skips consultations with a turn in flight; it locks the first turn as adding a turn does; core closes a purged consultation (`text_deleted`); the worker refuses a thread with a purged turn. |
| Clinical safety: a pending correction loses its context | Held while pending and 24 h after the review, with the earlier turns of its consultation. |
| T: a legal hold bypassed by a race | Hold lock shared before the hold read (`emr_hold_check`); placing a hold takes it exclusive. |
| R: no record of what was purged | One audit row per hospital and pass, counts only, in the purge's transaction. `text_purged_at` on each row. |
| I: text in logs, audit or errors | The loop logs ids, codes, counts and SQLSTATE only; the audit schema is closed (counts and `ttl_hours`). Tests search logs and audit for the synthetic text. |
| I: text left in the report JSON | An allow-list rebuild of `guardrail_report_json` (unknown keys dropped, citation checks keep six code fields), not a deny-list. |
| D: the purge starves the database | One leader; passes of 1,000 turns, one short transaction each; at most 100 passes a hospital a tick; a failing hospital is logged and the others still run. |
| D/E: the TTL configured longer, or off in production | Start-up refuses anything over 24 h, and `off` outside development. The definer refuses ages over 24 hours or under 30 minutes. |
| Availability of the promise: loop down | `question_text_purge_failures_total` and `question_text_purge_runs_total` metrics; the loop's last success is logged. A missed tick is caught at the next (everything past the cut-off is due). |

### 4.4 Controls (decided)

- **Authentication and step-up:** none new; the loop is internal. Reads keep their rules.
- **Authorisation:** `mhai_retention` EXECUTE on the definer only; owner policies bound to the hospital and the definer's setting; the audit append policy admits only `platform.question_text_purged`, its hospital, no actor; `mhai_jobs` gains SELECT on `text_purged_at` only.
- **Data handling:** overwrite in place; never logged; backups residual (§6).
- **Concurrency:** root row lock (SKIP LOCKED) shared with adding a turn; hold lock; each pass one transaction with its audit row; idempotent (a repeat finds only what is left).
- **Secrets:** none.
- **Third parties:** none new. A question sent to a cloud model (masked) is subject to that provider's agreement (ADR 0013); the purge can't reach it.

### 4.5 Abuse-case tests

- `internal/db/question_text_purge_integration_test.go`: text past the TTL purged and metadata kept (decision, codes, cited ids, `guard_reasons`); report rebuilt from the allow-list (unknown key and `claim_text` gone); a recent answer kept; another hospital untouched; a held hospital purges nothing; a pending correction keeps its turn and earlier turns, and after the review 24 h old they go with the correction's text; a consultation with a turn in flight kept; a purged row can't be requeued, un-purged or given text back; ages outside 30 min to 24 h refused; `mhai_retention` can't update the tables directly; a forged `mhai.text_purge` in a gateway session can't change feedback beyond erasing it.
- `internal/textpurge/loop_integration_test.go`: the loop purges in batches with one audit row per pass (counts only), nothing of the synthetic text in logs or audit; off does nothing.
- `internal/queries`: result and thread of a purged consultation (`text_purged`, empty text, `closed_reason: text_deleted`), a new turn 409 `thread_closed`.
- `internal/config`: default 24 h; 1 h to 24 h accepted; 25 h, 0, garbage refused; `off` only in development.
- Worker: a thread with a purged earlier turn is `ThreadUnreadable`.

### 4.6 Residual risk and sign-off

- **Backups** keep text for their life (7 daily and 4 weekly, at most 5 weeks), encrypted with a key held off the host. **Decided 10 Dec 2026:** the schedule stays; the privacy framework says encrypted backups may hold text until they expire and that a restore is followed at once by a purge pass. Core runs its first pass as it starts, and deploy/README.md ("Restoring for real") has the check.
- **Idempotency request hashes** (unkeyed SHA-256 over the request, up to 72 h) can confirm an exactly guessed question; keying them (HMAC under the deployment key, as EMR credential routes) is in TODO.md.
- **The offline outbox** (mhai-web) keeps a question not yet sent, or refused, on the device, encrypted. **Decided 10 Dec 2026:** at most 24 h (was 72 h; mhai-web #167).
- **Disk:** an overwritten value stays in Postgres's old row versions until vacuum reuses the space, and in WAL archives if any are kept. No WAL archiving is configured.
- **Training records hold no text:** `feedback_buffer` has scores, decisions, model versions and the turn kind; the correction's own text is purged 24 h after approval with its question. If a training run needs the corrected text, a de-identified export inside the 24 hours is a separate, change-controlled design. **Decided 10 Dec 2026:** purge as built; no text is kept for training.
- **Consultation hold scope** (§2.2) and **closing threads** (§2.4): clinical review of the wording and the choice.
- **Deploying purges the backlog:** on the first run every question older than 24 hours on the live site loses its text. Irreversible, and intended (accepted 10 Dec 2026).
