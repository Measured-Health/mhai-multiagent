# Platform retention sweep (built off)

Date: 28 Nov 2026. Status: built, off by default; real deletion waits on the privacy lead (H5).

> **10 Dec 2026:** question and answer text no longer waits for this sweep: it is deleted 24 hours
> after the answer by its own loop, on by default and not gated by H5 or the pause
> (docs/designs/2026-12-10-question-text-24h.md). This sweep still deletes the text-less rows.

Core #307 (migration 00062) records the platform retention periods (records and documents 6 years, pending corrections 1 year, audit log 6 years), the two-person rule for shortening one and the one-admin pause. Nothing deleted by them. This adds the sweep so the policy can take effect later, switched off, and safe when switched on.

## What it does

A loop in core (`internal/retention`), on the same leader pattern as the EMR maintenance loop (`internal/emrmaint`): every 5 minutes one core copy takes a session advisory lock (`mhai.platform.retention`) and, from 04:00 UTC (after the EMR sweep's 03:00), runs the day's sweep once per type. For each type it records a run row (`platform_retention_runs`), visits every hospital in a transaction of its own as `mhai_retention` with the hospital set, calls `mhai_retention_sweep(type, mode, cap, signoff, confirmed_days)` and finishes the run row with the totals.

| Mode (`CORE_RETENTION_SWEEP`) | Behaviour |
|---|---|
| `off` (default) | The loop returns at once. `next_run_at` is null, `confirmed` false. |
| `report` | One counting pass per hospital and type. Nothing is deleted. Counts go to the run row (Settings' `last_run`) and one `platform.retention_swept` audit row per hospital and type that found anything. |
| `delete` | Passes of at most 1000 deletions (one transaction each, with its audit row) until a pass reports no more. |

### What each type covers

| Type | Rows past the period | Deleted with it | Kept (counted as `kept_referenced`) |
|---|---|---|---|
| records | `clinical_decisions.created_at` | its question (`clinical_queries`), `hga_evaluations`, its cancellation (CASCADE) | any `feedback_events` on the question (any status); `intelligence_audit_outbox` rows not yet drained |
| pending_corrections | `feedback_events` still `pending_review`, by `created_at` | (the row) | named by `feedback_buffer`, `message_outbox`, or a queued or running job |
| documents | `documents.received_at`, not `purged` | **never deleted here** | the documents service's own sweep deletes stored objects and keys (documents design §6.3, `DOCUMENTS_RETENTION_SWEEP`) |
| audit_log | this hospital's rows by `ts` | **never deleted** | the chain is verified from its first row; core has no signed checkpoints yet, so deleting old rows would make every later check fail |

The counts match `mhai_retention_preview` (00062): same columns and cut-off.

Integrity decision: the sweep never relies on a foreign key error. Everything that references a row (found from the live schema's foreign keys) is either deleted with it (owned children) or keeps it. A reference missed by the checks makes the batch fail on the RESTRICT key and roll back: it fails closed.

### Holds, pause and overrides

- **Legal holds** are whole-hospital today (no date or patient scope). A held hospital deletes nothing in any mode; its rows past the period are counted as `kept_for_holds`. The definer takes the hold lock shared (`emr_hold_check`) before reading the hold, as every deleting definer does, so a hold placed during a batch waits for it to commit and the next batch sees it.
- **The pause** (`platform_retention_pause`) stops every deletion; counting continues and the run is marked `paused`.
- **Hospital overrides:** none exist (`hospital_settings` has no retention column); the sweep uses the platform periods only.

### The deletion gate (H5)

Deletion needs the privacy lead's sign-off, checked three times:

1. **Start-up:** `CORE_RETENTION_SWEEP=delete` needs `CORE_RETENTION_SIGNOFF` (a document reference such as `PRV-2026-0001`, never a name) and `CORE_RETENTION_CONFIRMED` naming every one of the four types with its signed-off period. Otherwise core doesn't start.
2. **Each run:** if any period in Settings is shorter than the one signed off (a two-person shortening after the sign-off), the run is refused (`retention_not_confirmed`, no run rows, nothing deleted). A longer period is fine: it only keeps more.
3. **The database:** `mhai_retention_sweep` in delete mode raises `insufficient_privilege` without a well-formed reference and a signed-off period at most the current one.

Settings' `confirmed` is true only when all of this holds. Choice made: a deployment setting rather than an in-app two-admin sign-off, because the sign-off is a document held outside the product, the gate must hold even if the app's admins are wrong, and switching to `delete` already needs an operator on the host.

## Security and threat model

**Assets:** clinical questions and answers, corrections, the audit chain, legal-hold guarantees.

**Actors and boundaries:** core's loop (one copy, advisory lock) → Postgres as `mhai_retention` (SET ROLE from core's login, NOINHERIT membership) → two SECURITY DEFINER functions owned by `mhai_migrate`. Platform admins only change periods and the pause through the existing settings routes (step-up, two-person for shorter). Operators set the mode and sign-off in `.env`.

**Threats and controls:**

- *Tampering / elevation (deleting too much):* the role has no clinical table grant; the definer binds every read and delete to `mhai.hospital_id` through owner policies (`retention_read`, `retention_delete`, `feedback_events` delete only for `pending_review`), each also requiring `mhai.retention = 'sweep'`, which only the sweep definer's own SET clause sets, so no other `mhai_migrate` definer gains rows from them; the period comes from the table, not the caller; delete mode needs the sign-off at three layers; batches are capped at 1000 (database cap 10000).
- *A hold bypassed by a race:* the hold lock, shared, before the hold read; placing a hold takes it exclusive.
- *Audit chain broken:* the audit log is never deleted; each deletion batch writes its audit row in the same transaction (a failed audit write rolls the deletion back).
- *Information disclosure:* audit payloads, run rows and logs carry counts, codes, the type, the mode and hospital ids only (closed schema for `platform.retention_swept`); database errors are logged by SQLSTATE.
- *Repudiation:* every run row names the mode, the period and (delete) the sign-off reference; every deletion is audited per hospital with its count.
- *Denial of service:* one leader, daily, batches bounded; a failing hospital is logged and the others still run.

**Abuse-case tests:** `internal/db/platform_retention_sweep_integration_test.go` (report counts, holds, pause, refusal without the sign-off or with a shorter period, exact batched deletion and idempotence, other hospital untouched, roles refused) and `internal/retention/loop_integration_test.go` (report, refused delete, delete in batches with counts-only audit rows, resume, crashed run closed); config tests for the start-up gate; settings tests for `last_run`, `next_run_at` and `confirmed`.

**Residual risk and sign-off (H5, privacy lead):** the periods are placeholders; what the sweep keeps indefinitely today (a consultation with any correction or feedback; decided corrections and the learning-data buffer, which have no period; questions that never got an answer; analysis and usage rows keyed by question ids, which have their own sweeps) needs a decision; holds have no scope; the audit log's own retention needs signed checkpoints; documents follow the documents service (P5). A session could set `mhai.retention` itself before calling another owner definer; that definer would still be bound to its hospital and none issues these deletes today (Minor, accepted). Recorded in TODO.md.
