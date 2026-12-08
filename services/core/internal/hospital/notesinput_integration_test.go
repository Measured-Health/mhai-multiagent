//go:build integration

package hospital_test

import (
	"net/http"
	"testing"
)

// "Paste your clinical notes", the hospital admin's switch-off (design
// docs/specs/2026-12-08-clinical-notes-input-design.md §3.3; §15.5 test
// 4): no code, at once, audited, only this hospital; no route turns it on.
func TestNotesInputSwitchOff(t *testing.T) {
	w := newWorld(t)
	for _, h := range []any{w.h, w.h2} {
		exec(t, `INSERT INTO hospital_model_policy (hospital_id, notes_input) VALUES ($1, 'parser')
			ON CONFLICT (hospital_id) DO UPDATE SET notes_input = 'parser'`, h)
	}
	d := w.deps
	d.NotesInput = true
	w.serve(d)
	code, out := w.adm(http.MethodGet, "/hospital/settings", "")
	if ni, _ := out["notes_input"].(map[string]any); code != 200 || ni["enabled"] != true {
		t.Fatalf("on: %d %v", code, out)
	}
	code, out = w.adm(http.MethodPost, "/hospital/settings/notes-input/off", "")
	if ni, _ := out["notes_input"].(map[string]any); code != 200 || ni["enabled"] != false {
		t.Fatalf("off %d %v", code, out)
	}
	if n := scalar(t, `SELECT count(*) FROM audit_log WHERE action = 'hospital.notes_input_changed' AND entity_id = $1
		AND hospital_id = $2 AND payload = jsonb_build_object('hospital_id', $1::text, 'old', 'parser', 'new', 'off', 'via', 'hospital_off')`,
		w.h.String(), w.h); n != 1 {
		t.Errorf("switch-off entries %d", n)
	}
	if n := scalar(t, `SELECT count(*) FROM hospital_model_policy WHERE hospital_id = $1 AND notes_input = 'parser'`, w.h2); n != 1 {
		t.Error("hospital 2 was switched off")
	}
	// Again: nothing more written.
	w.adm(http.MethodPost, "/hospital/settings/notes-input/off", "")
	if n := scalar(t, `SELECT count(*) FROM audit_log WHERE action = 'hospital.notes_input_changed' AND entity_id = $1`, w.h.String()); n != 1 {
		t.Errorf("entries after a second switch-off %d", n)
	}
	// No hospital route turns it on.
	if code, _ := w.adm(http.MethodPatch, "/hospital/settings", `{"version": 1, "notes_input": "parser"}`); code != 422 {
		t.Errorf("a hospital admin named notes_input: %d", code)
	}
	// The deployment switch off: enabled is false whatever is stored.
	exec(t, `UPDATE hospital_model_policy SET notes_input = 'parser' WHERE hospital_id = $1`, w.h)
	d.NotesInput = false
	w.serve(d)
	if _, out := w.adm(http.MethodGet, "/hospital/settings", ""); out["notes_input"].(map[string]any)["enabled"] != false {
		t.Errorf("deployment off: %v", out["notes_input"])
	}
}
