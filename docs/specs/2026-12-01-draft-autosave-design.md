# Draft autosave: the unsent consultation survives a sign-out

Date: 1 December 2026. Status: built behind a switch (`CORE_DRAFTS`, off by
default in code); **on for the live site by owner decision, 1 Dec 2026**. Core: this PR (migration 00067, OpenAPI 1.49.0). Web: mhai-web
`feat/draft-autosave`.

## 1. The request and the decided shape

The product owner (1 Dec 2026): "auto save history in case a log out happens,
so we can auto resume". Decided shape:

- **Sent consultations need nothing.** They are stored server-side and show
  in history already.
- **What is lost today is the unsent form**: the consultation form's fields
  (age, sex, priority, symptoms, question, specialty, history) and the linked
  patient, when the session ends without the person choosing to leave (idle
  sign-out, an expired session, a refused renewal).
- **Saved server-side against the account, never in the browser.** Ward
  computers are shared: the next person must not see it, and browser storage
  is limited to the signed-off offline outbox (mhai-web CONTRIBUTING).
- **Restored automatically at the same person's next sign-in**, on the
  consultation page, with a notice: "We kept the question you were writing
  when you were signed out" and a Discard button.
- **Deleted** when it is sent, discarded, on a manual sign-out (including
  "Sign out and delete"), on "Sign out everywhere", when the account is
  deactivated or removed, when the hospital leaves active, and 24 hours
  after its last save.
- **One draft per user**; the latest save wins.
- **Autosave**: about 5 seconds after typing stops, when the tab is hidden or
  the page is left (`visibilitychange`, `pagehide`), and once more right
  before an idle sign-out while the session is still valid. Never an empty
  form. Size-capped.
- **Return to the page they were on** after sign-in: a same-origin path from
  an allow-list only (no open redirect).

## 2. Design

### Core (this repository)

- `GET /me/draft` → `{draft: null}` or `{draft: {fields, patient_id, saved_at, expires_at}}`.
- `PUT /me/draft {fields, patient_id?}` → `{saved_at, expires_at}`; replaces
  the draft and restarts its 24 hours. Empty form: 422.
- `DELETE /me/draft` → 204, always (whatever the hospital's state).
- Clinicians only, no two-step session needed (as `POST /queries`).
  `NoIdempotency`: the idempotency store would keep a hash of clinical
  text; PUT and DELETE are idempotent by nature.
- Table `user_drafts` (00067): `user_id` (primary key: one per user),
  `hospital_id`, `body_enc`, `saved_at`, `expires_at`. The body (fields and
  patient id) is sealed with AES-256-GCM under a key derived (HKDF-SHA256,
  label `mhai-draft-seal-v1`) from the MFA master key, as TOTP secrets are
  sealed, with the hospital and user as additional data.
- The linked patient is stored as an id only, and `GET` returns that id
  only: never resolved to a name or MRN, never checked (security review
  F3: no record read and no active-or-not oracle without the lookup's
  two-step, limits and audit). `POST /queries` checks it when the question
  is sent; the app shows "a linked patient" and the existing "This patient
  isn't available" path handles a 404.
- Every GET and PUT holds, `FOR SHARE` until it commits, its own session
  row (a revoked session is 401; review F1), its hospital's row (through
  `mhai_draft_hospital_status()`, as the gateway may not lock it; review
  F2) and the account's row, so a revocation, a hospital status change or
  a deactivation either waits for the save and then deletes the draft, or
  the save waits and is refused.
  A draft always gives way (review N1): its transaction sets
  `lock_timeout = 500ms`, below Postgres's 1 s deadlock check, because
  staff deactivation, password changes and resets, staff removal and
  hospital status changes lock these rows in other orders. A save that
  waits too long is abandoned (503 `not_ready`, the app tries again later)
  and the security action always completes.
- Deletion paths: DELETE (never rate-limited, review F4);
  `POST /auth/sessions/revoke-all` (in the revocation's own transaction,
  after the sessions are revoked, as `mhai_auth` through the definer
  `mhai_forget_draft`, which only `mhai_auth` may run; review F1);
  triggers on `users.is_active` true→false and `hospitals.status` leaving
  active (covers the admin route, staff removal, the platform app, the CLI
  and manual SQL); foreign keys cascade; `mhai_sweep_drafts` hard-deletes
  expired rows on core's 10-minute sweeper tick (running whether or not the
  switch is on); `GET` never serves an expired row.
- `CORE_DRAFTS=true` turns it on. Off: all three routes 404 before anything
  else is read.

### Web (mhai-web)

- The BFF forwards exactly `GET`, `PUT` and `DELETE me/draft`, checks the PUT
  body strictly (the same field limits) and the GET reply strictly (502
  otherwise), and does not count a draft save as activity (a save on tab
  hide must not hold a ward session open).
- A draft provider debounces saves (5 s), saves on `visibilitychange` hidden
  and `pagehide` (`keepalive`), serialises every call so a late save can
  never land after a delete, and sends DELETE instead of an empty form.
- Sign-out: idle → one last save before the session ends; manual → DELETE
  before the session ends; expired → nothing (the session is gone, the last
  autosave stands).
- After sign-in the draft is fetched once and restored on the consultation
  page with the notice and Discard. The return path is remembered in memory
  only, for the same user only, and only if it matches the allow-list.
- A 404 from GET means the switch is off: no saves are tried for the rest of
  the session.

## 3. Security and threat model

### 3.1 Assets

- Clinical free text being typed (symptoms, question, history) and a patient
  reference (MHAI id; on restore, the patient's name and MRN).
- Hospital and user separation.
- The session (a save must not keep it alive, and must not outlive it).
- Availability of sign-out and "Sign out everywhere".

### 3.2 Actors and trust boundaries

- Actors: the clinician; the next person at a shared ward computer;
  another clinician of the same or another hospital; someone with a stolen
  session; a hospital admin deactivating staff; platform staff; an insider
  with a database login; a runaway or malicious client.
- Boundaries and what is checked:
  - Browser → BFF (`/api/v1/me/draft`): exact shape (method and path), same
    origin for writes, a live session cookie, the clinical area, the PUT
    body checked strictly and capped, the GET reply checked strictly.
  - BFF → core (HTTP or NATS): the bearer token; identity, hospital and roles
    from the verified principal only; clinician role; switch; no query
    string; rate limit; body limits; the account, hospital and role re-read
    in the transaction.
  - Core → Postgres: `mhai_gateway` with hospital and user set; the own-row
    policy; FORCE ROW LEVEL SECURITY; no other role has a grant.

### 3.3 Threats (STRIDE)

| Threat | Mitigation |
|---|---|
| S: a stolen or replayed token reads the draft | Same as every clinical route: signed token, denylist, guard. "Sign out everywhere" deletes the draft first. The draft lives 24 hours at most. |
| S: the next person at the computer gets the previous person's draft | Nothing in browser storage. The draft is keyed by the verified user; the return path is in memory and only applied to the same user id; sign-out clears the provider's memory. |
| T: a body names another user, hospital or draft | No id in the API; user and hospital come from the principal. Strict body (unknown keys 422). RLS `WITH CHECK` on hospital and user. |
| T: a sealed body copied into another row | AES-GCM additional data binds hospital and user; it doesn't open, and core deletes the unreadable row. |
| T: a late autosave resurrects a sent draft | The web serialises save and delete; DELETE after send runs after any save in flight. Two tabs racing remain (residual). |
| R: who saved what | Not audited by design (no content in the chain; autosave volume). The lookup or alert that linked a patient was audited when it happened; the sent question is audited as today. |
| I: draft text in logs, errors, audit, idempotency rows | Logs carry ids and fixed reasons only (tests search logs, audit and clear columns for the text). `NoIdempotency`. No audit rows. Errors are codes only; the BFF never echoes upstream text. |
| I: text readable in the database or backups | Sealed at rest; only ids and times in the clear; 24-hour hard delete. |
| I: a patient record read, or an id tested, through a draft | GET returns the saved id only, never a name or MRN, the same whatever the id; `POST /queries` checks it on send. |
| I: cached replies | `Cache-Control: no-store` from core and the BFF. |
| S: a stolen or other-device session saves during "Sign out everywhere" | The save holds its session row and refuses a revoked one; revoke-all deletes the draft in the same transaction after revoking. |
| D: flooding saves or huge bodies | 60 reads and saves a minute per person (429; deletes never limited); 16 KiB body in core, the BFF's own cap; one row per user. |
| D: a draft failure blocks sign-out | Idle and manual sign-out wait at most a few seconds for the draft call, then sign out anyway. |
| E: a non-clinician, auditor or platform account uses drafts | Clinician role on the route and re-read in the transaction; platform principals refused; `mhai_platform` holds no grant. |
| E: a deactivated account or hospital keeps or restores a draft | Triggers delete in the deactivating transaction; GET and PUT re-read the account and hospital (401, or 409 `hospital_not_active` while in set-up). |
| E: a save keeps an idle ward session alive | The BFF doesn't count a draft write as activity; core's idle clock is the refresh, which a draft call doesn't touch. |
| E: open redirect through the return path | Only paths on an allow-list (`/`, `/c/{id}`, the clinician and admin pages), no query or fragment, never an absolute URL; AuthGate still applies the person's roles. |

### 3.4 Controls (decided)

- Authentication: bearer token via the BFF; no step-up (the person's own
  unsent work).
- Authorization: clinician role; hospital and user from the principal; RLS
  own-row policy for `mhai_gateway`; definer functions for the triggers and
  the sweep with policies scoped to inactive, non-active or expired rows;
  `mhai_sweep_drafts` executable by `mhai_auth` only.
- Data handling: sealed at rest; 24 hours from the last save; deleted on
  send, discard, manual sign-out, sign out everywhere, deactivation,
  removal and the hospital leaving active; never logged or audited; never
  in browser storage, the URL or the title.
- Concurrency: one row per user (`ON CONFLICT`); the save re-reads the
  account `FOR SHARE`, so a deactivation waits and then its trigger deletes
  the row; the web serialises calls.
- Secrets: the sealing key is derived from the MFA master key; too short or
  missing, GET and PUT answer 503 `not_ready` (DELETE still works).
- Third parties: none.

### 3.5 Abuse-case tests

Core (`internal/drafts`):
- a colleague, another hospital's clinician and the gateway with another
  user set see no draft and delete nothing; `mhai_platform` is denied;
- a principal naming the owner's hospital with another hospital's user is 401;
- a body copied into another user's row doesn't open and is deleted;
- an expired draft is never served, the sweep deletes it and only it;
- deactivating the account and the hospital leaving active delete drafts;
  a deactivated account's save is 401;
- a linked patient comes back only while EMR is on and active; another
  hospital's patient id is never resolved;
- the 61st call in a minute is 429 and nothing is stored;
- empty forms, unknown keys (top-level and nested), bad patient ids, fields
  over their limits and oversize bodies are 422 before the database;
- the draft's text and the patient's name and MRN are in no log, audit row
  or clear column; the sealer never prints its key;
- `revoke-all` deletes the draft (auth integration test); a save racing the
  revocation waits and is refused, no draft left; a revoked session can't
  save or read; only `mhai_auth` runs `mhai_forget_draft`; a save racing a
  hospital deactivation waits and is refused; a delete past the limit is 204;
  a linked patient comes back as the id only, the same for any id;
- off, every route is 404.

Web: the BFF refuses other `me/*` shapes and methods, bad PUT bodies, query
strings, cross-origin writes and malformed GET replies, and doesn't touch the
session's activity; the provider never sends an empty form, serialises
delete after save, deletes on send, discard and manual sign-out, saves once
before an idle sign-out and nothing on expiry; the restore shows the notice
and Discard deletes; the return path refuses absolute URLs, `//host`,
unknown paths and another user.

### 3.6 Residual risk and sign-off

- **Two tabs of the same person** can race (latest save wins); the notice
  and Discard let the person correct it, and 24 hours bounds it.
- **The rate limit is per core copy** (as the Analysis reads); a shared
  limiter is on the "Before scale" list.
- **A save can be lost** if the network fails at the moment of an idle
  sign-out; the last 5-second autosave stands.
- **An expired-session sign-out** can't save (the session is gone); the
  last autosave stands.
- **A restored patient link shows no name or MRN**: the clinician sees
  that a patient is linked and can remove it or find the patient again by
  MRN (audited). Sending checks the link.
- **Manual sign-out ordering (web, review W2b)**: the BFF sends
  `DELETE /me/draft` and then `POST /auth/logout` as two calls. A save from
  another tab of the same person that lands between them survives until
  that person's next sign-in, where it is offered with Discard, and 24
  hours bound it; no one else can see it. After the sign-out, a save from
  that session is refused (its session is revoked). Closing it fully would
  need core's logout to delete the draft too (a flag on logout); not done
  for now.
- **Sign-off**: this stores unsent clinical free text server-side for up to
  24 hours. **On by owner decision, 1 Dec 2026** (21:12): `CORE_DRAFTS=true`
  in the live host's `.env` (deploy/compose.yml passes it to core). The
  code's default stays `false`, so any other host keeps it off until set.
  The web needs no switch: it follows core's 404.
