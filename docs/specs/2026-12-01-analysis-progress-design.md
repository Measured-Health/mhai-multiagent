# Live progress while a clinician waits for an answer: design

- **Status:** Built with this design (core and pipeline in this repository, the screen in mhai-web). Decisions in §9 were made by the agent under the standing "decide and proceed" rule, safer option first; the product owner can change any of them in review.
- **Date:** 2026-12-01
- **Ask:** after "Analyse", show live progress instead of a static "Analysing your question" screen ("Finding guideline passages…", "Writing the answer…", "Checking 4 of 9 claims against the guidelines…", "Rewriting a claim that didn't check out…"), and the queue ("Your question is next", "1 question ahead of yours"). The pipeline answers one question at a time, so a question can wait 1 to 4 minutes today. **Never show any draft answer text before the checks finish.**
- **Versions:** OpenAPI 1.50.0 (additive), migration 00068. Open PR #318 takes 1.49.0 and 00067; whichever merges second renumbers.
- **Names.** No hospital is named. Every example is synthetic.

## 1. What exists today

- `GET /queries/{id}` returns `status`, `progress` (0 to 1) and `current_stage`. The worker writes `progress` and `current_stage` at three checkpoints only (`generation` at 0.25, `hga_verification` at 0.6, `decision` at 0.9), so the screen's six-step list jumps and then sits still for minutes.
- The clinical app polls every 2 s for the first 30 s, then every 5 s, then every 10 s, and calls a question "stalled" after 120 s without a change in `progress`.
- While a question is queued nothing changes at all, so a clinician behind three other questions sees a frozen screen (and, after 2 minutes, "Couldn't complete").

## 2. Goals and anti-goals

**Goals**
- G1. While a question runs: the step in plain words, and while claims are checked, "Checking 4 of 9 claims".
- G2. While a question is queued: how many questions are ahead (0, 1, 2, "3 or more").
- G3. Old and new parts work together in every order of deployment (§7).

**Anti-goals: failure even if it works**
- A1. Any text of a draft answer (or of the question, the patient data, a passage) reaches the browser before the checks finish.
- A2. A clinician learns anything about another hospital beyond "some questions are ahead of mine".
- A3. Progress reporting fails, slows or retries an answer.

## 3. Shape

```
pipeline worker (run_query)                    core (GET /queries/{id})            clinical app
  step before each stage ─┐                    SELECT status, progress, ...,
  HGA claim loop:          ├─ Progress ─▶ UPDATE progress_step,      ─▶   progress_step/done/total  ─▶ poll 2 s while running,
   report(checking_claims, │   (≤ 1/s,    progress_done, progress_total   (checked against the set)      5 s while queued;
   done, total)            ┘   guarded)   (00068 CHECKs; mhai_worker only)  mhai_queue_ahead(id) 0..3   one plain sentence,
                                                                            for its own queued row      aria-live on step changes
```

### 3.1 Where progress lives (decided: columns on clinical_queries)

Three columns on `clinical_queries` (migration 00068):

| Column | Type | Rule (database CHECK) |
|---|---|---|
| `progress_step` | text | null, or one of `preparing`, `finding_passages`, `writing`, `checking_claims`, `rewriting_claim`, `finishing` |
| `progress_done` | smallint | both counts null, or step `checking_claims` with `1 ≤ total ≤ 200` and `0 ≤ done ≤ total` |
| `progress_total` | smallint | (as above) |

- **No free text can be stored.** A closed enum and two bounded integers. The pipeline cleans what it sends (`intelligence/utils/progress.py`), the database refuses anything else, and core checks again on the way out (`queries.activityOut`). Three walls, each enough alone.
- **Only the worker writes them.** `mhai_worker`'s column-level UPDATE grant gains the three columns; the gateway, the platform and the jobs roles can't. The worker's write is guarded like its checkpoint (`status = 'running' AND attempts = <its claim>`), inside `with_hospital` (RLS as the verified token's hospital).
- **A trigger clears them** whenever `status` or `attempts` changes (claim, re-claim, completion, failure, cancel, platform retry), so the step of an earlier attempt is never shown for a new one, and a finished row carries nothing.
- Why not a table of its own: the row already has RLS, the worker's guarded updates and the right lifetime (retention deletes it with the question). A table would need its own policies, grants, retention and a join for one small value.
- The old `progress` and `current_stage` are unchanged, so an older app sees exactly what it saw before.

### 3.2 What the pipeline reports

| Step | When | Shown as |
|---|---|---|
| `preparing` | after the claim, while names and identifiers are masked | Getting your question ready… |
| `finding_passages` | loading the guideline passages for the question | Finding guideline passages… |
| `writing` | the generation stage (own, local or cloud model) | Writing the answer… |
| `checking_claims` | the verify stage; the HGA claim loop reports `done` of `total` claims | Checking 4 of 9 claims against the guidelines… (without counts: Checking the answer against the guidelines…) |
| `rewriting_claim` | reserved: a regenerate loop that rewrites a failed claim. The pipeline has none today (a REGENERATE decision is shown as "Needs review"), so nothing sends it yet; the step and its wording exist so that loop can report without a contract change. | Rewriting a claim that didn't check out… |
| `finishing` | after the checks, while the decision is stored | Finishing up… |

How a report travels inside the worker: the job runs each stage on a worker thread inside `progress.reporting(job.progress)`; code deep in a stage (the HGA claim loop) calls `progress.report(...)`, which finds the job's `Progress` through a context variable and is a no-op outside a job. The job's event loop, which already wakes every second to send heartbeats, writes a change at most once a second (`JobSettings.progress_every`). Model clients keep their signatures; no thread touches the database.

Writing progress is **best effort** (A3): each write is bounded to 2 s (`JobSettings.progress_timeout`), and a timeout or a database error (for example an older database without 00068) turns progress off for that job, logs `run_query progress off` with the error type only, and the job goes on. A report never raises.

### 3.3 Queue position (decided: computed by core, capped at 3)

`mhai_queue_ahead(query_id) → smallint` (00068), called by `GET /queries/{id}` only when the caller's own question is queued:

- **SECURITY DEFINER**, owned by a role of its own, `mhai_queue_reader` (NOLOGIN, NOINHERIT, no BYPASSRLS, no members; the 00015 pattern). It holds SELECT on five columns of `clinical_queries` (`id`, `hospital_id`, `status`, `created_at`, `deadline_at`: no question, no patient data), and one policy shows it rows in flight only. EXECUTE is granted to `mhai_gateway` only.
- It takes the hospital from the transaction (`mhai.hospital_id`, set by `authz.Tx` from the verified token), never from an argument. A question that isn't this hospital's, isn't queued, or doesn't exist gives null. Core's handler has already checked that the question is the caller's own (`created_by`), so the function is only ever asked about it.
- It counts running questions plus queued ones made before this one and not past their deadline, **across every hospital** (the pipeline queue is shared, so a per-hospital count would be wrong), and **stops at 3**: the answer is 0, 1, 2 or 3 ("3 or more"). Never an id, a hospital, a user or a time.
- It is an estimate: JetStream redelivery and several worker copies can change the order a little. The wording says "ahead of yours", not a time.

### 3.4 The API (OpenAPI 1.50.0, additive)

`QueryStatus` gains two fields, always sent by 1.50.0 (null when empty), absent from older cores:

```json
{ "query_id": "…", "status": "processing", "progress": 0.6, "current_stage": "hga_verification",
  "activity": { "step": "checking_claims", "done": 4, "total": 9 }, "queue_ahead": null }
{ "query_id": "…", "status": "queued", "progress": 0, "current_stage": null,
  "activity": null, "queue_ahead": 1 }
```

`activity` only while `processing` and only from the closed set (an unknown step is null; counts outside the bounds are dropped). `queue_ahead` only while `queued`, 0 to 3.

## 4. The screen (mhai-web)

- One plain sentence under "Analysing your question", from `activity` or `queue_ahead`:
  "Your question is next." / "1 question ahead of yours." / "2 questions ahead of yours." / "3 or more questions ahead of yours." / the step sentences of §3.2. The six-step list follows the step (`preparing` → privacy, `finding_passages` → guidelines, `writing` → assessment, `checking_claims` → verifying, `rewriting_claim` → safety checks, `finishing` → finalising).
- **Accessibility:** the visible sentence is not a live region. The existing polite status region announces the step only when the step (or the queue count) changes, never each claim count, so a screen reader hears "Checking the answer against the guidelines" once, not nine times.
- **Polling:** every 2 s while `activity` is set and every 5 s while queued with a count (5 s on a slow or data-saving connection); otherwise the existing schedule. A change of step, count or queue position counts as progress for the 120 s stall rule, so a question moving up the queue is no longer called stalled.
- **Fail closed to today's screen:** the reader accepts `activity` and `queue_ahead` only in their exact shapes (known step, integers in range, `done ≤ total`); anything else, or their absence, shows today's screen. No draft text exists in the reply to show.

## 5. Load

- Pipeline: at most one extra guarded `UPDATE` per second per running job (one job at a time today), only when the report changed.
- Core: one more function call per poll of a queued question, a `LIMIT 3` scan of the new partial index `clinical_queries_in_flight_idx` (rows queued or running only).
- Web: polls at 2 s while running instead of 5 to 10 s; about 120 status calls for a 4-minute answer, each a single-row read.

## 6. Failure modes

| Failure | Result |
|---|---|
| Pipeline older than this design | No `progress_step` written; `activity` null; today's screen. |
| Database without 00068 under a new pipeline | The first progress write fails; progress is off for that job; the answer is unaffected. |
| Core older than 1.50.0 under a new app | No `activity` or `queue_ahead`; today's screen. |
| Progress write fails mid-job | Off for that job; the last step stays until the next status change clears it. |
| A worker copy loses its claim | Its guarded write changes nothing; the new claim's attempts move clears the old step. |
| Step stuck (slow model) | The step stays; the stall rule and core's deadline sweep are unchanged. |

## 7. Old and new together (deployment order)

Core and its migrations ship together (`core-migrate` runs before core). Every other order is covered by §6: the app works against an older core, core works with a pipeline that doesn't report, and a new pipeline works against a database without 00068.

## 8. Tests

- Core unit (`queries/progress_test.go`): the closed set, counts' bounds, `queue_ahead` cap and status gating, both fields always present.
- Core integration (`queries` and `db`): queued shows 0 to 3 and running shows the activity; another hospital's id is 404 with nothing of its progress; the database refuses free text and out-of-range counts; a re-claim clears the step; only the worker writes the columns, the gateway is refused; `mhai_queue_ahead` counts running and earlier queued questions of every hospital, skips later, finished and expired ones, stops at 3, gives null for another hospital's id, an unknown id, a running question or no hospital; only the gateway may execute it; the reader role has no members and can't read the question; 00068 down and up.
- Pipeline unit (`tests/unit/test_live_progress.py`): `clean` keeps the closed set only; reports go to their own thread's job; the HGA claim loop reports 0..n of n and never text; the SQL is guarded; writes are throttled and changes-only; a failing write turns progress off and never raises.
- Pipeline boundary (`test_run_query.py`): a real job writes `writing`, then `checking_claims` 4 of 9, and the completion clears them.
- Web: the reader's exact-shape checks, the wording, the polling cadence, the stall reset, and the polite announcements (mhai-web PR).

## 9. Decisions (safer option first)

| # | Decision | Chosen | Why |
|---|---|---|---|
| D1 | Where progress lives | Three columns on `clinical_queries`, closed enum plus integers, CHECKs, worker-only grant | Inherits RLS, the claim guard and retention; no free text possible. |
| D2 | Who validates | Pipeline, database and core, each alone enough | Defence in depth for A1. |
| D3 | Queue position | Core computes it, shared queue, capped at 3, own queued question only | A per-hospital count would mislead; the cap limits what is learned about others. |
| D4 | `rewriting_claim` | In the contract, reserved, never sent today | No regenerate loop exists; adding it later needs no contract change. |
| D5 | Polling | 2 s while running, 5 s while queued | Live enough for claim counts; queues move in minutes. |
| D6 | Announcements | Step changes only, polite | No screen-reader spam from counts. |
| D7 | Compatibility | Every field optional to readers; progress writes best effort | Any deployment order works. |

## 10. Security and threat model

### 10.1 Assets
- **Clinical safety:** an unchecked answer, or any part of it, must never be shown (A1).
- **Hospital separation:** nothing of another hospital's questions beyond a capped count (A2).
- **Patient data:** the question and patient data never leave the row.
- **Availability:** answers must not fail or slow because of progress (A3); the status route must stay cheap.

### 10.2 Actors and trust boundaries
- **Actors:** the clinician (browser), the clinical BFF, core (as `mhai_gateway` inside `authz.Tx`), the pipeline worker (as `mhai_worker` inside `with_hospital`), Postgres, `mhai_queue_reader` (function owner, no members).
- **Boundaries and checks:**
  - browser → BFF → core: the BFF's exact path shapes (`queries/{id}` GET only), core's access token, the route's clinician rule, RLS as the token's hospital, and `created_by` = the caller.
  - worker → Postgres: the core-signed job token is verified before any work; RLS as its hospital; the claim guard; the CHECKs.
  - core → `mhai_queue_ahead`: EXECUTE for the gateway only; the hospital comes from the transaction, not the argument.
  - core → browser: core re-checks the enum and bounds before replying.

### 10.3 Threats (STRIDE)
- **Spoofing.** A forged or replayed job writes progress for another question: the worker verifies the token (signature, audience, expiry, replay) before the claim, and RLS plus the claim guard limit writes to the claimed row of the token's hospital. A clinician asks for another clinician's or hospital's question: 404 `not_found` as before, decided before any progress is read.
- **Tampering.** A compromised or buggy worker writes text into the step: the database CHECK refuses it; core drops an unknown step; the web drops an unknown step. A worker writes progress to another hospital's row: RLS shows it none. A stale worker overwrites a new attempt's progress: the `attempts` guard, and the trigger clears on every attempts move. Gateway or platform roles writing progress: no grant (tested).
- **Repudiation.** Progress is transient display state, not a clinical record: not audited (the question's submit, completion and failure stay audited as before). Logs carry the query id and error type only.
- **Information disclosure.** Draft text before checks (A1): impossible by construction (no text column, three walls). The claim count reveals the length of the draft (how many sentences): accepted, it is the asker's own question and says nothing of content. Cross-hospital (A2): `mhai_queue_ahead` returns at most 3, only for the caller's own queued question, never ids or times; the reader role sees five non-clinical columns of rows in flight only and has no members. Small-group and subtraction leaks: one capped count, not a pair of totals; no subtraction is possible. Logs: no step text, no counts beyond ids.
- **Denial of service.** Polling at 2 s: one indexed single-row read per call, under the BFF's and core's existing limits; the client backs off when slow or offline and stops at a final status. The queue count is `LIMIT 3` on a partial index. Progress writes are at most one per second per job, only on change, and turned off on error.
- **Elevation of privilege.** `mhai_queue_reader` could open every hospital's in-flight rows if someone could act as it: the migration refuses to run if it has members, it is NOLOGIN, NOINHERIT and without BYPASSRLS, the function has a fixed `search_path`, and the migration runner's temporary membership is removed in the same migration (tested). The worker's grant gains three columns only.

### 10.4 Controls (decided)
- **Authentication and step-up:** unchanged; reading status is a plain clinician read.
- **Authorization:** route rule (clinicians), `created_by` = caller, RLS (`hospital_rows`), worker-only column grant, gateway-only EXECUTE, reader policy limited to rows in flight.
- **Data handling:** no PHI or answer text in the new columns, the reply, the logs or the browser; the trigger empties the columns at every status move, so nothing outlives the run.
- **Concurrency:** writes guarded by `status = 'running' AND attempts = n`; the trigger clears on re-claim; the queue count is a read-only estimate.
- **Secrets:** none added.
- **Third parties and hosting:** nothing new leaves our network.

### 10.5 Abuse-case tests
- A step of free text ("The synthetic dose is 5 mg") is refused by the database and dropped by core and by the pipeline.
- Counts on another step, `done > total`, `total = 0` or `total > 200` are refused by the database and dropped by core.
- Another hospital's clinician gets 404 for a running question, with nothing of its progress in the body.
- The gateway can't write the columns; another hospital's worker transaction changes nothing.
- `mhai_queue_ahead` for another hospital's id, an unknown id, a running question or a transaction without a hospital is null; it never exceeds 3; only the gateway may execute it; its owner has no members and can't read the question.
- A failing progress write never fails or raises in the job.
- A re-claim clears the previous attempt's step.

### 10.6 Residual risk and sign-off
- **Residual:** a clinician can tell that other questions (possibly another hospital's) are being answered, capped at "3 or more". The claim count reveals the draft's length. Both accepted as operational, not clinical or personal, data.
- **Residual:** the queue position is an estimate (redelivery, several worker copies).
- **Sign-off:** no clinical, privacy or legal sign-off needed: no new data leaves the hospital's own question, and nothing of the answer is shown before its checks. The product owner reviews the wording in the web PR.
