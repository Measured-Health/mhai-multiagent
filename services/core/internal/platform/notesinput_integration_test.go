//go:build integration

package platform_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
)

// "Paste your clinical notes", the platform's switch (owner's decision Q6
// of 8 Dec 2026: platform admins only, step-up to turn on; design §15.5
// tests 3 and 14). Synthetic hospitals only.

func niPath(h uuid.UUID) string { return "/platform/hospitals/" + h.String() + "/notes-input" }

func niAudits(t *testing.T, h uuid.UUID) int {
	t.Helper()
	var n int
	if err := super.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'hospital.notes_input_changed'
		AND entity_id = $1`, h.String()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPlatformNotesInput(t *testing.T) {
	h := seedHospital(t, "active")
	admin := platformAdmin(t)
	tok := mint(t, admin)
	// Off by default.
	r := get(t, niPath(h), tok)
	ok(t, "GET", r)
	if r.body["enabled"] != false || r.body["available"] != false || r.body["hospital_id"] != h.String() {
		t.Fatalf("defaults %s", r.raw)
	}
	// Roles: clinicians and hospital admins are not platform; auditors read only.
	for _, roles := range [][]string{{authz.RoleClinician}, {authz.RoleHospitalAdmin}} {
		ct := mint(t, seedUser(t, h, "", roles...))
		problem(t, "clinical GET", get(t, niPath(h), ct), 403, "not_platform")
		problem(t, "clinical PUT", send(t, handler, http.MethodPut, niPath(h), ct, `{"enabled": true}`), 403, "not_platform")
	}
	aud := auditor(t)
	ok(t, "auditor GET", get(t, niPath(h), mint(t, aud)))
	problem(t, "auditor PUT", send(t, handler, http.MethodPut, niPath(h), mint(t, aud), `{"enabled": false}`), 403, "forbidden")
	// Turning on without a code: refused, nothing written.
	problem(t, "on without code", send(t, handler, http.MethodPut, niPath(h), tok, `{"enabled": true}`), 403, "mfa_required")
	problem(t, "on with a wrong code", send(t, handler, http.MethodPut, niPath(h), tok, `{"enabled": true, "backup_code": "synthwrong"}`),
		403, "mfa_invalid")
	if niAudits(t, h) != 0 {
		t.Fatal("a refused turn-on was audited")
	}
	// Bad bodies.
	for _, b := range []string{`{}`, `{"enabled": "yes"}`, `{"enabled": true, "hospital_id": "` + uuid.NewString() + `"}`} {
		if r := send(t, handler, http.MethodPut, niPath(h), tok, b); r.code != 422 {
			t.Errorf("%s: %d %s", b, r.code, r.raw)
		}
	}
	// With a code.
	r = send(t, handler, http.MethodPut, niPath(h), tok, `{"enabled": true, "backup_code": "`+backupCode(t, admin)+`"}`)
	ok(t, "on", r)
	if r.body["enabled"] != true || r.body["available"] != true {
		t.Fatalf("on %s", r.raw)
	}
	var n int
	if err := super.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'hospital.notes_input_changed'
		AND entity_id = $1 AND actor_id = $2 AND hospital_id IS NULL
		AND payload = jsonb_build_object('hospital_id', $1::text, 'old', 'off', 'new', 'parser', 'via', 'platform')`,
		h.String(), admin.id).Scan(&n); err != nil || n != 1 {
		t.Fatalf("turn-on entry: %d %v", n, err)
	}
	// The same value again writes nothing; off needs no code.
	ok(t, "on again", send(t, handler, http.MethodPut, niPath(h), tok, `{"enabled": true, "backup_code": "`+backupCode(t, admin)+`"}`))
	if niAudits(t, h) != 1 {
		t.Error("an unchanged value was audited")
	}
	r = send(t, handler, http.MethodPut, niPath(h), tok, `{"enabled": false}`)
	ok(t, "off", r)
	if r.body["enabled"] != false || niAudits(t, h) != 2 {
		t.Errorf("off %s", r.raw)
	}
	problem(t, "unknown hospital", get(t, niPath(uuid.New()), tok), 404, "not_found")
	problem(t, "unknown hospital PUT", send(t, handler, http.MethodPut, niPath(uuid.New()), tok, `{"enabled": false}`), 404, "not_found")
}
