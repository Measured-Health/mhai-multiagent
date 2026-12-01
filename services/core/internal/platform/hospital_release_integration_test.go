//go:build integration

package platform_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
)

// POST /platform/hospitals/{id}/release-accounts (migration 00064): a
// deactivated hospital's accounts are removed as a hospital admin removes
// one, so their emails are free. Every name and address here is synthetic.

var releaseKeys = []string{"hospital_id", "accounts_released"}

func release(t *testing.T, tok, hid, body string) resp {
	return statusKeyed(t, tok, hid, "release-accounts", body, "")
}

func superExec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := super.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

// A deactivated hospital's staff (an admin, an analyst with a correction
// waiting on them as its reviewer, a plain clinician, an account already
// deactivated) are released: tombstoned emails, no roles, two-step,
// sessions or devices, the correction unassigned, one staff.removed each
// by the platform admin, analyst.removed for the analyst, and one
// hospital.accounts_released. Platform accounts, another hospital's staff
// and an account removed before are untouched. Again: 0, nothing written.
func TestHospitalReleaseAccounts(t *testing.T) {
	ctx := context.Background()
	adm := platformAdmin(t)
	tok := mint(t, adm)
	hid := seedHospital(t, "active")
	h := hid.String()
	admin := seedUser(t, hid, "", authz.RoleHospitalAdmin)
	analyst := seedUser(t, hid, "", authz.RoleClinician, authz.RoleAnalyst)
	clin := seedUser(t, hid, "", authz.RoleClinician)
	inactive := seedUser(t, hid, "", authz.RoleClinician)
	superExec(t, `UPDATE users SET is_active = false WHERE id = $1`, inactive.id)
	gone := seedUser(t, hid, "", authz.RoleClinician)
	superExec(t, `UPDATE users SET is_active = false, removed_at = now(), email = 'removed-' || id::text || '@removed.invalid' WHERE id = $1`, gone.id)
	other := seedHospital(t, "deactivated")
	otherStaff := seedUser(t, other, "", authz.RoleClinician)
	aud := auditor(t)

	// Sessions while the hospital is live; a correction by clin waiting on
	// the analyst as its reviewer.
	mint(t, clin)
	mint(t, analyst)
	q, fe := uuid.New(), uuid.New()
	superExec(t, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency) VALUES ($1, $2, 'synthetic question', 'routine')`, q, hid)
	superExec(t, `INSERT INTO feedback_events (id, hospital_id, query_id, submitted_by, action, status, reason, corrected_diagnosis, assigned_to)
		VALUES ($1, $2, $3, $4, 'correct', 'pending_review', 'synthetic reason', 'synthetic diagnosis', $5)`, fe, hid, q, clin.id, analyst.id)

	// A live hospital: 409, before the code is spent.
	code := backupCode(t, adm)
	body := jsonBody(t, map[string]any{"backup_code": code})
	problem(t, "active", release(t, tok, h, body), 409, "conflict")
	superExec(t, `UPDATE hospitals SET status = 'deactivated' WHERE id = $1`, hid)
	open := count(t, `SELECT count(*) FROM sessions s JOIN users u ON u.id = s.user_id WHERE u.hospital_id = $1 AND s.revoked_at IS NULL`, hid)

	r := release(t, tok, h, body) // the same code: it was never spent
	ok(t, "release", r)
	sameKeys(t, "release", r.body, releaseKeys...)
	if r.body["hospital_id"] != h || r.body["accounts_released"] != float64(4) {
		t.Errorf("release %s", r.raw)
	}
	for _, u := range []user{admin, analyst, clin, inactive} {
		var email string
		var active, removed bool
		if err := super.QueryRow(ctx, `SELECT email, is_active, removed_at IS NOT NULL FROM users WHERE id = $1`, u.id).
			Scan(&email, &active, &removed); err != nil {
			t.Fatal(err)
		}
		if email != "removed-"+u.id.String()+"@removed.invalid" || active || !removed {
			t.Errorf("%s: %s active %v removed %v", u.id, email, active, removed)
		}
		if n := count(t, `SELECT count(*) FROM users WHERE email = $1`, u.email); n != 0 {
			t.Errorf("%s: the address is still taken", u.id)
		}
		for _, tbl := range []string{"user_roles", "user_mfa", "trusted_devices"} {
			if n := count(t, `SELECT count(*) FROM `+tbl+` WHERE user_id = $1`, u.id); n != 0 {
				t.Errorf("%s: %d %s rows left", u.id, n, tbl)
			}
		}
		if n := count(t, `SELECT count(*) FROM sessions WHERE user_id = $1 AND revoked_at IS NULL`, u.id); n != 0 {
			t.Errorf("%s: %d open sessions", u.id, n)
		}
		if n := count(t, `SELECT count(*) FROM audit_log WHERE action = 'staff.removed' AND entity_id = $1`, u.id.String()); n != 1 {
			t.Errorf("%s: %d staff.removed rows", u.id, n)
		}
		if n := count(t, `SELECT count(*) FROM audit_log WHERE action = 'staff.removed' AND entity = 'user' AND entity_id = $1
			AND actor_id = $2 AND hospital_id = $3`, u.id.String(), adm.id, hid); n != 1 {
			t.Errorf("%s: staff.removed not by the platform admin in the hospital", u.id)
		}
	}
	if n := count(t, `SELECT count(*) FROM feedback_events WHERE id = $1 AND assigned_to IS NULL AND status = 'pending_review'`, fe); n != 1 {
		t.Error("the waiting correction kept its released reviewer")
	}
	if n := count(t, `SELECT count(*) FROM audit_log WHERE action = 'analyst.removed' AND entity_id = $1 AND actor_id = $2 AND hospital_id = $3`,
		analyst.id.String(), adm.id, hid); n != 1 {
		t.Errorf("%d analyst.removed rows", n)
	}
	rows := statusAudits(t, "hospital.accounts_released", h)
	if len(rows) != 1 || rows[0].actor != adm.id.String() || rows[0].entity != "hospital" || rows[0].entityID != h || rows[0].hospital != nil ||
		jsonOf(rows[0].payload) != jsonOf(map[string]any{"accounts_released": 4, "hospital_id": h, "sessions_revoked": open, "via": "platform"}) {
		t.Errorf("hospital.accounts_released %+v", rows)
	}

	// Untouched: the account removed before, another hospital's staff, the
	// platform's accounts.
	for _, u := range []user{otherStaff, adm, aud} {
		if n := count(t, `SELECT count(*) FROM users WHERE id = $1 AND email = $2 AND removed_at IS NULL`, u.id, u.email); n != 1 {
			t.Errorf("%s was touched", u.id)
		}
	}
	if n := count(t, `SELECT count(*) FROM audit_log WHERE action = 'staff.removed' AND entity_id = $1`, gone.id.String()); n != 0 {
		t.Error("the account removed before was removed again")
	}

	// Again: nothing left, nothing written.
	r = release(t, tok, h, statusBody(t, adm, map[string]any{}))
	ok(t, "again", r)
	if r.body["accounts_released"] != float64(0) {
		t.Errorf("again %s", r.raw)
	}
	if n := len(statusAudits(t, "hospital.accounts_released", h)); n != 1 {
		t.Errorf("%d hospital.accounts_released rows after a second run", n)
	}
}

// Wrong state is 409 and an unknown id 404, before a code is spent; a bad
// body is 422; no code 403 mfa_required. Nothing changes.
func TestHospitalReleaseRefusals(t *testing.T) {
	adm := platformAdmin(t)
	tok := mint(t, adm)
	code := backupCode(t, adm)
	body := jsonBody(t, map[string]any{"backup_code": code})
	for _, st := range []string{"active", "setup_incomplete", "removal_pending", "removal_scheduled", "removed"} {
		hid := seedHospital(t, st)
		u := seedUser(t, hid, "", authz.RoleClinician)
		problem(t, st, release(t, tok, hid.String(), body), 409, "conflict")
		if n := count(t, `SELECT count(*) FROM users WHERE id = $1 AND email = $2 AND removed_at IS NULL`, u.id, u.email); n != 1 {
			t.Errorf("%s: the account was touched", st)
		}
	}
	problem(t, "unknown", release(t, tok, uuid.NewString(), body), 404, "not_found")
	problem(t, "not a uuid", release(t, tok, "not-a-uuid", body), 404, "not_found")
	hid := seedHospital(t, "deactivated")
	u := seedUser(t, hid, "", authz.RoleClinician)
	h := hid.String()
	problem(t, "unknown field", release(t, tok, h, jsonBody(t, map[string]any{"backup_code": code, "reason": "x"})), 422, "validation_failed")
	problem(t, "query", statusKeyed(t, tok, h, "release-accounts?x=1", body, ""), 422, "validation_failed")
	problem(t, "no code", release(t, tok, h, `{}`), 403, "mfa_required")
	problem(t, "wrong code", release(t, tok, h, jsonBody(t, map[string]any{"backup_code": "synthwrong0"})), 403, "mfa_invalid")
	if n := count(t, `SELECT count(*) FROM users WHERE id = $1 AND removed_at IS NULL`, u.id); n != 1 {
		t.Error("an account was released by a refused call")
	}
	// The code was never spent.
	ok(t, "the same code works", release(t, tok, h, body))
}

// Platform admins only: auditors 403 forbidden, hospital staff 403
// not_platform, a session without two-step 403 mfa_required, no token 401.
func TestHospitalReleaseRoles(t *testing.T) {
	hid := seedHospital(t, "deactivated")
	h := hid.String()
	u := seedUser(t, hid, "", authz.RoleClinician)
	body := jsonBody(t, map[string]any{"backup_code": "synthunused"})
	problem(t, "auditor", release(t, mint(t, auditor(t)), h, body), 403, "forbidden")
	other := seedHospital(t, "active")
	for _, roles := range [][]string{{authz.RoleHospitalAdmin}, {authz.RoleClinician}} {
		problem(t, roles[0], release(t, mint(t, seedUser(t, other, "", roles...)), h, body), 403, "not_platform")
	}
	problem(t, "no two-step", release(t, signIn(t, platformAdmin(t), false).tok, h, body), 403, "mfa_required")
	problem(t, "no token", release(t, "", h, body), 401, "unauthenticated")
	if n := count(t, `SELECT count(*) FROM users WHERE id = $1 AND removed_at IS NULL`, u.id); n != 1 {
		t.Error("an account was released by a refused caller")
	}
}

// A retry with the same Idempotency-Key replays the reply: one release,
// one audit entry, the code not checked again.
func TestHospitalReleaseIdempotent(t *testing.T) {
	adm := platformAdmin(t)
	tok := mint(t, adm)
	hid := seedHospital(t, "deactivated")
	h := hid.String()
	seedUser(t, hid, "", authz.RoleClinician)
	body, key := statusBody(t, adm, map[string]any{}), "k-"+uniq()
	first := statusKeyed(t, tok, h, "release-accounts", body, key)
	ok(t, "first", first)
	again := statusKeyed(t, tok, h, "release-accounts", body, key)
	if again.code != 200 || again.raw != first.raw || first.body["accounts_released"] != float64(1) {
		t.Errorf("first %s, retry %d %s", first.raw, again.code, again.raw)
	}
	if n := len(statusAudits(t, "hospital.accounts_released", h)); n != 1 {
		t.Errorf("%d audit rows", n)
	}
}
