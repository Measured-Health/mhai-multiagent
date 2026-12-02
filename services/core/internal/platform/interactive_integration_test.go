//go:build integration

package platform_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
)

// Interactive consultations, the platform's route (owner's decisions of 2
// Dec 2026; design §19; T29, T31). Synthetic hospitals only.

func icPath(h uuid.UUID) string { return "/platform/hospitals/" + h.String() + "/interactive" }

func icBody(m map[string]any) string {
	b, _ := json.Marshal(m)
	return string(b)
}

func icAudits(t *testing.T, h uuid.UUID) int {
	t.Helper()
	var n int
	if err := super.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'hospital.interactive_changed'
		AND entity_id = $1`, h.String()).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPlatformInteractive(t *testing.T) {
	h := seedHospital(t, "active")
	if _, err := super.Exec(context.Background(), `INSERT INTO hospital_settings (hospital_id) VALUES ($1) ON CONFLICT DO NOTHING`, h); err != nil {
		t.Fatal(err)
	}
	admin := platformAdmin(t)
	tok := mint(t, admin)
	// Defaults: on, the design's limits, no ceilings.
	r := get(t, icPath(h), tok)
	ok(t, "GET", r)
	if r.body["position"] != "clarify_and_follow_ups" || r.body["effective_position"] != "clarify_and_follow_ups" {
		t.Fatalf("defaults %s", r.raw)
	}
	lim, _ := r.body["limits"].(map[string]any)
	if lim["follow_ups"] != float64(5) || lim["open_hours"] != float64(12) {
		t.Errorf("limits %v", lim)
	}
	version := int(r.body["settings_version"].(float64))
	// Roles: clinicians and hospital admins are not platform; auditors read only.
	for _, roles := range [][]string{{authz.RoleClinician}, {authz.RoleHospitalAdmin}} {
		ct := mint(t, seedUser(t, h, "", roles...))
		problem(t, "clinical GET", get(t, icPath(h), ct), 403, "not_platform")
		problem(t, "clinical PUT", send(t, handler, http.MethodPut, icPath(h), ct, icBody(map[string]any{"position": "off"})), 403, "not_platform")
	}
	aud := auditor(t)
	ok(t, "auditor GET", get(t, icPath(h), mint(t, aud)))
	problem(t, "auditor PUT", send(t, handler, http.MethodPut, icPath(h), mint(t, aud), icBody(map[string]any{"position": "off"})), 403, "forbidden")
	// Lowering: no code, at once.
	r = send(t, handler, http.MethodPut, icPath(h), tok, icBody(map[string]any{"position": "shadow",
		"ceilings": map[string]any{"follow_ups": 3}, "limits": map[string]any{"open_hours": 4}, "settings_version": version}))
	ok(t, "lower", r)
	if r.body["position"] != "shadow" || r.body["effective"].(map[string]any)["follow_ups"] != float64(3) {
		t.Fatalf("lowered %s", r.raw)
	}
	var raised string
	if err := super.QueryRow(context.Background(), `SELECT payload->>'raised' FROM audit_log WHERE action = 'hospital.interactive_changed'
		AND entity_id = $1 AND actor_id = $2 AND payload->'position' = '{"old": "clarify_and_follow_ups", "new": "shadow"}'::jsonb
		AND payload->'ceilings'->'follow_ups' = '{"old": null, "new": 3}'::jsonb
		AND payload->'limits'->'open_hours' = '{"old": 12, "new": 4}'::jsonb`, h.String(), admin.id).Scan(&raised); err != nil || raised != "false" {
		t.Fatalf("lowering audit: %q %v", raised, err)
	}
	// Raising without a code: refused, nothing written.
	before := icAudits(t, h)
	problem(t, "raise without code", send(t, handler, http.MethodPut, icPath(h), tok, icBody(map[string]any{"position": "clarify_and_follow_ups"})),
		403, "mfa_required")
	problem(t, "remove a ceiling without code", send(t, handler, http.MethodPut, icPath(h), tok,
		icBody(map[string]any{"ceilings": map[string]any{"follow_ups": nil}})), 403, "mfa_required")
	if icAudits(t, h) != before {
		t.Fatal("a refused raise was audited as a change")
	}
	// With a code.
	r = send(t, handler, http.MethodPut, icPath(h), tok, icBody(map[string]any{"position": "clarify_and_follow_ups",
		"ceilings": map[string]any{"follow_ups": nil}, "backup_code": backupCode(t, admin)}))
	ok(t, "raise", r)
	if r.body["position"] != "clarify_and_follow_ups" || r.body["ceilings"].(map[string]any)["follow_ups"] != nil {
		t.Fatalf("raised %s", r.raw)
	}
	// Bad values; a stale settings version.
	for _, b := range []map[string]any{{"position": "on"}, {"limits": map[string]any{"follow_ups": 4}, "settings_version": version + 1},
		{"ceilings": map[string]any{"open_hours": 6}}, {}, {"limits": map[string]any{"follow_ups": 1}}} {
		if r := send(t, handler, http.MethodPut, icPath(h), tok, icBody(b)); r.code != 422 {
			t.Errorf("%v: %d %s", b, r.code, r.raw)
		}
	}
	problem(t, "stale version", send(t, handler, http.MethodPut, icPath(h), tok,
		icBody(map[string]any{"limits": map[string]any{"follow_ups": 1}, "settings_version": version})), 409, "conflict")
	// T31: a cloud route caps the effective position and refuses a raise above shadow.
	if _, err := super.Exec(context.Background(), `UPDATE hospital_model_policy SET cloud_provider = 'openai', agreement_ref = 'DEMO-SYNTHETIC'
		WHERE hospital_id = $1`, h); err != nil {
		t.Fatal(err)
	}
	r = get(t, icPath(h), tok)
	if r.body["effective_position"] != "shadow" || r.body["cloud_route"] != true {
		t.Errorf("cloud %s", r.raw)
	}
	problem(t, "clarify on cloud", send(t, handler, http.MethodPut, icPath(h), tok,
		icBody(map[string]any{"position": "clarify", "backup_code": backupCode(t, admin)})), 409, "route_unsupported")
	problem(t, "unknown hospital", get(t, icPath(uuid.New()), tok), 404, "not_found")
}

// Security review (2 Dec): a platform change of the ceilings only never
// puts back a position a hospital admin's switch-off wrote meanwhile.
func TestPlatformInteractiveNoLostSwitchOff(t *testing.T) {
	h := seedHospital(t, "active")
	ctx := context.Background()
	tok := mint(t, platformAdmin(t))
	for i := 0; i < 10; i++ {
		if _, err := super.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id, interactive) VALUES ($1, 'clarify_and_follow_ups')
			ON CONFLICT (hospital_id) DO UPDATE SET interactive = 'clarify_and_follow_ups'`, h); err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			// Lowering a ceiling: no code needed.
			send(t, handler, http.MethodPut, icPath(h), tok, icBody(map[string]any{"ceilings": map[string]any{"follow_ups": 3 - i%2}}))
		}()
		go func() {
			defer wg.Done()
			tx, err := super.Begin(ctx)
			if err != nil {
				t.Error(err)
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `SET LOCAL ROLE mhai_gateway`); err != nil {
				t.Error(err)
				return
			}
			if _, err := tx.Exec(ctx, `SELECT set_config('mhai.hospital_id', $1, true)`, h.String()); err != nil {
				t.Error(err)
				return
			}
			if _, err := tx.Exec(ctx, `SELECT mhai_interactive_off(NULL)`); err != nil {
				t.Error(err)
				return
			}
			if err := tx.Commit(ctx); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
		var pos string
		if err := super.QueryRow(ctx, `SELECT interactive FROM hospital_model_policy WHERE hospital_id = $1`, h).Scan(&pos); err != nil {
			t.Fatal(err)
		}
		if pos != "off" {
			t.Fatalf("round %d: the switch-off was undone (%s)", i, pos)
		}
	}
}
