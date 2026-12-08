//go:build integration

package hospital_test

import (
	"net/http"
	"testing"
)

// Interactive consultations, the hospital admin's side (owner's decisions
// of 2 Dec 2026; design §19; T29, T32).
func TestInteractiveLimits(t *testing.T) {
	w := newWorld(t)
	code, out := w.adm(http.MethodGet, "/hospital/settings", "")
	if code != 200 {
		t.Fatalf("get %d %v", code, out)
	}
	ic, _ := out["interactive"].(map[string]any)
	lim, _ := ic["limits"].(map[string]any)
	if ic["position"] != "clarify_and_follow_ups" || lim["follow_ups"] != float64(5) || lim["clarify_rounds"] != float64(2) ||
		lim["open_hours"] != float64(12) || lim["turns_per_hour"] != float64(30) || lim["clarify_items"] != float64(3) {
		t.Fatalf("defaults %v", ic)
	}
	if l, _ := out["limits"].(map[string]any); len(l["interactive_follow_ups"].([]any)) != 5 {
		t.Errorf("choices %v", out["limits"])
	}
	// Outside the lists: 422, nothing saved.
	for _, b := range []string{`{"version": 1, "interactive_follow_ups": 4}`, `{"version": 1, "interactive_open_hours": 48}`,
		`{"version": 1, "interactive_clarify_items": 0}`} {
		if code, _ := w.adm(http.MethodPatch, "/hospital/settings", b); code != 422 {
			t.Errorf("%s: %d", b, code)
		}
	}
	// Lowering: no code, immediate, audited old and new.
	code, out = w.adm(http.MethodPatch, "/hospital/settings", `{"version": 1, "interactive_follow_ups": 1, "interactive_open_hours": 4}`)
	if code != 200 {
		t.Fatalf("lower %d %v", code, out)
	}
	if n := scalar(t, `SELECT count(*) FROM audit_log WHERE hospital_id = $1 AND action = 'hospital_settings.changed'
		AND payload->'interactive_limits'->'follow_ups' = '{"old": 5, "new": 1}'::jsonb
		AND payload->'interactive_limits'->'open_hours' = '{"old": 12, "new": 4}'::jsonb
		AND payload->>'loosened' = 'false' AND actor_id = $2`, w.h, w.admin); n != 1 {
		t.Errorf("lowering entries %d", n)
	}
	// Raising: the code first.
	if code, out := w.adm(http.MethodPatch, "/hospital/settings", `{"version": 2, "interactive_follow_ups": 10}`); code != 403 || out["code"] != "mfa_required" {
		t.Fatalf("raise without code %d %v", code, out)
	}
	if n := scalar(t, `SELECT ic_follow_ups FROM hospital_settings WHERE hospital_id = $1`, w.h); n != 1 {
		t.Fatalf("raised without a code: %d", n)
	}
	// A platform ceiling: above it is 422 even with a code.
	exec(t, `INSERT INTO hospital_model_policy (hospital_id, ic_follow_ups_max) VALUES ($1, 3)`, w.h)
	if code, _ := w.adm(http.MethodPatch, "/hospital/settings", `{"version": 2, "interactive_follow_ups": 5, "mfa_code": "`+goodCode+`"}`); code != 422 {
		t.Errorf("above the ceiling: %d", code)
	}
	code, out = w.adm(http.MethodPatch, "/hospital/settings", `{"version": 2, "interactive_follow_ups": 3, "mfa_code": "`+goodCode+`"}`)
	if code != 200 {
		t.Fatalf("raise to the ceiling %d %v", code, out)
	}
	ic, _ = out["interactive"].(map[string]any)
	if eff, _ := ic["effective"].(map[string]any); eff["follow_ups"] != float64(3) {
		t.Errorf("effective %v", ic)
	}
	if n := scalar(t, `SELECT count(*) FROM audit_log WHERE hospital_id = $1 AND action = 'hospital_settings.changed'
		AND payload->>'loosened' = 'true' AND payload->'interactive_limits'->'follow_ups' = '{"old": 1, "new": 3}'::jsonb`, w.h); n != 1 {
		t.Errorf("raising entries %d", n)
	}
	// A ceiling lowered under the choice caps it without rewriting it.
	exec(t, `UPDATE hospital_model_policy SET ic_follow_ups_max = 1 WHERE hospital_id = $1`, w.h)
	_, out = w.adm(http.MethodGet, "/hospital/settings", "")
	ic, _ = out["interactive"].(map[string]any)
	if eff, _ := ic["effective"].(map[string]any); eff["follow_ups"] != float64(1) {
		t.Errorf("capped effective %v", ic)
	}

	// The switch-off: no code, at once, audited, only this hospital.
	code, out = w.adm(http.MethodPost, "/hospital/settings/interactive/off", "")
	ic, _ = out["interactive"].(map[string]any)
	if code != 200 || ic["position"] != "off" || ic["available"] != false {
		t.Fatalf("off %d %v", code, out)
	}
	if n := scalar(t, `SELECT count(*) FROM audit_log WHERE action = 'hospital.interactive_changed' AND entity_id = $1
		AND payload->'position' = '{"old": "clarify_and_follow_ups", "new": "off"}'::jsonb AND payload->>'via' = 'hospital_off'`,
		w.h.String()); n != 1 {
		t.Errorf("switch-off entries %d", n)
	}
	if n := scalar(t, `SELECT count(*) FROM hospital_model_policy WHERE hospital_id = $1 AND interactive <> 'clarify_and_follow_ups'`, w.h2); n != 0 {
		t.Error("hospital 2 was switched off")
	}
	// Again: nothing more written.
	w.adm(http.MethodPost, "/hospital/settings/interactive/off", "")
	if n := scalar(t, `SELECT count(*) FROM audit_log WHERE action = 'hospital.interactive_changed' AND entity_id = $1`, w.h.String()); n != 1 {
		t.Errorf("entries after a second switch-off %d", n)
	}
	// No route switches it on: a PATCH naming a position is 422.
	if code, _ := w.adm(http.MethodPatch, "/hospital/settings", `{"version": 3, "interactive": "clarify_and_follow_ups"}`); code != 422 {
		t.Errorf("a hospital admin named a position: %d", code)
	}
}
