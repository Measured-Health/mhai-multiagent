//go:build integration

package queries_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
)

// purge overwrites question id's text as mhai_question_text_purge does
// (00071; its own tests are in internal/db).
func purge(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	if _, err := super.Exec(ctx, `UPDATE clinical_decisions SET response_text = NULL, diagnosis = NULL, masked_question = NULL,
			masked_patient_json = NULL, guardrail_report_json = mhai_report_without_text(guardrail_report_json)
		WHERE query_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `UPDATE clinical_queries SET clinical_question = '', patient_data_json = NULL, text_purged_at = now()
		WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

// After the 24-hour purge: the status and result say text_purged and carry
// no text, the record (decision, band) stays; the consultation is closed
// (text_deleted) and takes no follow-up (design 2026-12-10 §2.4).
func TestPurgedConsultation(t *testing.T) {
	e := newEnvIC(t, 10, true)
	hid := seedHospital(t)
	u := seedUser(t, hid, authz.RoleClinician)
	tok := mint(t, u)
	root := ask(t, e, tok, "PASS")
	if r := e.do(t, "GET", "/queries/"+root+"/result", tok, "", nil); r.code != 200 || r.body["text_purged"] != false ||
		r.body["response_text"] == "" {
		t.Fatalf("before: %d %s", r.code, r.raw)
	}
	if th := e.do(t, "GET", "/queries/"+root+"/thread", tok, "", nil); th.body["state"] != "open" {
		t.Fatalf("before: thread %s", th.raw)
	}
	purge(t, root)

	st := e.do(t, "GET", "/queries/"+root, tok, "", nil)
	if st.code != 200 || st.body["text_purged"] != true || st.body["status"] != "completed" {
		t.Errorf("status %d %s", st.code, st.raw)
	}
	r := e.do(t, "GET", "/queries/"+root+"/result", tok, "", nil)
	if r.code != 200 || r.body["text_purged"] != true || r.body["response_text"] != "" || r.body["response_available"] != false ||
		r.body["diagnosis"] != nil || r.body["decision"] != "PASS" {
		t.Errorf("result %d %s", r.code, r.raw)
	}
	if c, _ := r.body["citations"].([]any); len(c) != 0 {
		t.Errorf("citations after purge: %v", c)
	}
	th := e.do(t, "GET", "/queries/"+root+"/thread", tok, "", nil)
	turns, _ := th.body["turns"].([]any)
	if th.code != 200 || th.body["state"] != "closed" || th.body["closed_reason"] != "text_deleted" || len(turns) != 1 {
		t.Fatalf("thread %d %s", th.code, th.raw)
	}
	first, _ := turns[0].(map[string]any)
	if first["text_purged"] != true || first["question"] != "" || first["decision"] != "PASS" {
		t.Errorf("turn %v", first)
	}
	f := e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("And the dose for a child?"), nil)
	if f.code != http.StatusConflict || problemCode(f) != "thread_closed" {
		t.Errorf("follow-up after purge: %d %s", f.code, f.raw)
	}
}
