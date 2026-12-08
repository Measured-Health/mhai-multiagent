//go:build integration

package queries_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/auth"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/clarify"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/intel"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/password"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/server"
	"github.com/Measured-Health/mhai-multiagent/services/gokit/logx"
)

// Interactive consultations, core's routes (design §6, §19; tests T1, T4,
// T9-T15 at core). Every value is synthetic.

// newEnvIC is newEnv with the deployment switch as given.
func newEnvIC(t *testing.T, limit int, on bool) *env { return newEnvICWith(t, limit, on, false) }

// newEnvICWith also sets CORE_EMR_ENABLED (patients on questions).
func newEnvICWith(t *testing.T, limit int, on, emr bool) *env {
	t.Helper()
	e := &env{logs: &syncBuf{}}
	log := logx.New(e.logs)
	svc := &auth.Service{Pool: app, Buckets: buckets, Issuer: issuer, Keys: issuer.PublicKeys(), Log: log,
		MFAKey: []byte(testMFAKey), Argon: password.NewGate(64, time.Minute)}
	guard := &authz.Guard{Keys: issuer.PublicKeys(), Denylist: buckets.Denylist, Pool: app, Log: log,
		Idem: httpx.IdempotentLog(app, log), IdemAnon: httpx.IdempotentAnonLog(app, log)}
	m := authz.NewMux(guard)
	client := &intel.Client{NC: gwNC, JS: gwJS, Signer: signer, Log: log, Interactive: on, Patients: emr}
	server.Register(m, server.Deps{Auth: svc, Pool: app, Intel: client, QueryCap: limit, Interactive: on, EMREnabled: emr})
	e.h = m.Handler([]string{serviceKey})
	return e
}

// ask posts a first question and completes it with decision dec (and
// guard reasons), as the pipeline would.
func ask(t *testing.T, e *env, tok string, dec string, reasons ...string) string {
	t.Helper()
	r := e.do(t, "POST", "/queries", tok, question("Synthetic root question "+marker+"?"), nil)
	if r.code != http.StatusAccepted {
		t.Fatalf("ask %d %s", r.code, r.raw)
	}
	id := r.body["query_id"].(string)
	complete(t, id, dec, reasons...)
	return id
}

func complete(t *testing.T, id, dec string, reasons ...string) {
	t.Helper()
	ctx := context.Background()
	report, _ := json.Marshal(map[string]any{"guard_reasons": append([]string{}, reasons...)})
	if _, err := super.Exec(ctx, `INSERT INTO clinical_decisions (id, hospital_id, query_id, hga_decision, verified, degraded, response_text,
			trust_band, guardrail_report_json)
		SELECT $1, hospital_id, id, $2, true, false, 'Synthetic answer.', 'high', $3::jsonb FROM clinical_queries WHERE id = $4`,
		uuid.New(), dec, string(report), id); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `UPDATE clinical_queries SET status = 'completed', outcome = 'answer' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

// askedFor marks turn id completed as having asked for codes (the worker's
// needs_info), returning the clarification's id.
func askedFor(t *testing.T, id string, codes ...string) string {
	t.Helper()
	return askedForVersion(t, id, clarify.MustLoad().Version, codes...)
}

// askedForVersion is askedFor under catalogue version v.
func askedForVersion(t *testing.T, id, v string, codes ...string) string {
	t.Helper()
	ctx := context.Background()
	cid := uuid.New()
	if _, err := super.Exec(ctx, `INSERT INTO clinical_clarifications (id, hospital_id, query_id, codes, catalogue_version, source, rule_ids)
		SELECT $1, hospital_id, id, $2, $4, 'guard', '{paediatric-dose-without-weight}' FROM clinical_queries WHERE id = $3`,
		cid, codes, id, v); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `UPDATE clinical_queries SET status = 'completed', outcome = 'needs_info' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	return cid.String()
}

func followUp(text string) string {
	b, _ := json.Marshal(map[string]any{"kind": "follow_up", "question": text})
	return string(b)
}

func clarification(id string, answers map[string]any, unavailable ...string) string {
	b, _ := json.Marshal(map[string]any{"kind": "clarification", "clarification_id": id, "answers": answers, "unavailable": unavailable})
	return string(b)
}

func problemCode(r resp) string { s, _ := r.body["code"].(string); return s }

// While the deployment switch is off, turns and ratings are 404 and a
// question asks for nothing (stored off); the thread stays readable,
// closed, so a consultation that already has later turns is shown and
// printed whole (security review, 2 Dec).
func TestThreadRoutesOff(t *testing.T) {
	on := newEnvIC(t, 10, true)
	off := newEnvIC(t, 10, false)
	hid := seedHospital(t)
	u := seedUser(t, hid, authz.RoleClinician)
	tok := mint(t, u)
	// A consultation with a later turn, made while the switch was on.
	root := ask(t, on, tok, "PASS")
	r := on.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("And if she is pregnant?"), nil)
	if r.code != http.StatusAccepted {
		t.Fatalf("turn %d %s", r.code, r.raw)
	}
	complete(t, r.body["query_id"].(string), "PASS")
	th := off.do(t, "GET", "/queries/"+root+"/thread", tok, "", nil)
	turns, _ := th.body["turns"].([]any)
	if th.code != 200 || len(turns) != 2 || th.body["state"] != "closed" || th.body["closed_reason"] != "turned_off" ||
		th.body["follow_ups_left"] != float64(0) {
		t.Errorf("thread with the switch off: %d %s", th.code, th.raw)
	}
	// Another clinician still gets 404.
	if x := off.do(t, "GET", "/queries/"+root+"/thread", mint(t, seedUser(t, hid, authz.RoleClinician)), "", nil); x.code != 404 {
		t.Errorf("another clinician's thread with the switch off: %d", x.code)
	}
	id := ask(t, off, tok, "PASS")
	for _, c := range []struct{ method, path, body string }{
		{"POST", "/queries/" + id + "/turns", followUp("And if she is pregnant?")},
		{"POST", "/queries/" + root + "/turns", followUp("And the dose?")},
		{"POST", "/clarifications/" + uuid.NewString() + "/rating", `{"rating": "needed"}`},
	} {
		if r := off.do(t, c.method, c.path, tok, c.body, nil); r.code != 404 {
			t.Errorf("%s %s: %d %s", c.method, c.path, r.code, r.raw)
		}
	}
	var pos string
	if err := super.QueryRow(context.Background(), `SELECT interactive FROM clinical_queries WHERE id = $1`, id).Scan(&pos); err != nil {
		t.Fatal(err)
	}
	if pos != "off" {
		t.Errorf("stored %q with the switch off", pos)
	}
}

// A follow-up: 202, the root's patient, urgency and specialty, audited
// with kind and number, published; T1 for every route; T14 for the text.
func TestFollowUpTurn(t *testing.T) {
	e := newEnvIC(t, 10, true)
	hid := seedHospital(t)
	u := seedUser(t, hid, authz.RoleClinician)
	tok := mint(t, u)
	jobs(t, hid)
	root := ask(t, e, tok, "PASS")
	jobs(t, hid)
	r := e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("And if she is pregnant? "+marker), nil)
	if r.code != http.StatusAccepted || r.body["thread_id"] != root || r.body["turn_no"] != float64(1) {
		t.Fatalf("turn %d %s", r.code, r.raw)
	}
	turn := r.body["query_id"].(string)
	got := rowOf(t, turn)
	if got.urgency != "urgent" || got.category == nil || *got.category != "cardiology" || got.createdBy != u.id {
		t.Errorf("turn row %+v", got)
	}
	if js := jobs(t, hid); len(js) != 1 {
		t.Errorf("%d jobs published for the turn", len(js))
	}
	var n int
	if err := super.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE action = 'query.submitted' AND entity_id = $1
		AND payload->>'turn_kind' = 'follow_up' AND payload->>'turn_no' = '1' AND payload->>'thread_id' = $2`, turn, root).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("query.submitted for the turn: %d", n)
	}
	// T14: the follow-up's text is in no log or audit payload.
	if strings.Contains(e.logs.String(), marker) {
		t.Error("the marker reached the logs")
	}
	if err := super.QueryRow(context.Background(), `SELECT count(*) FROM audit_log WHERE payload::text LIKE '%' || $1 || '%'`, marker).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the marker is in %d audit payloads", n)
	}
	// The status carries the thread.
	st := e.do(t, "GET", "/queries/"+turn, tok, "", nil)
	if st.body["thread_id"] != root || st.body["turn_kind"] != "follow_up" || st.body["turn_no"] != float64(1) {
		t.Errorf("status %s", st.raw)
	}
	// The thread: busy while the turn runs.
	th := e.do(t, "GET", "/queries/"+turn+"/thread", tok, "", nil)
	if th.code != 200 || th.body["state"] != "busy" || th.body["follow_ups_left"] != float64(4) {
		t.Errorf("thread %d %s", th.code, th.raw)
	}
	// T1: another clinician of the hospital, and another hospital's, get 404
	// on every route, and nothing is written.
	other := seedUser(t, hid, authz.RoleClinician)
	far := seedUser(t, seedHospital(t), authz.RoleClinician)
	complete(t, turn, "PASS")
	before := countRows(t, hid)
	for _, x := range []user{other, far} {
		xt := mint(t, x)
		for _, c := range []struct{ method, path, body string }{
			{"POST", "/queries/" + root + "/turns", followUp("Synthetic hijack?")},
			{"GET", "/queries/" + root + "/thread", ""},
			{"GET", "/queries/" + turn + "/thread", ""},
		} {
			if r := e.do(t, c.method, c.path, xt, c.body, nil); r.code != 404 {
				t.Errorf("%s %s by another: %d %s", c.method, c.path, r.code, r.raw)
			}
		}
	}
	if countRows(t, hid) != before {
		t.Error("a refused turn wrote a row")
	}
	// T4: the body can't name a patient, urgency or hospital.
	for _, b := range []string{`{"kind": "follow_up", "question": "Synthetic?", "patient_id": "` + uuid.NewString() + `"}`,
		`{"kind": "follow_up", "question": "Synthetic?", "urgency": "emergency"}`,
		`{"kind": "follow_up", "question": "x"}`, `{"kind": "chat", "question": "Synthetic?"}`,
		`{"kind": "follow_up", "question": "` + strings.Repeat("a", 1001) + `"}`} {
		if r := e.do(t, "POST", "/queries/"+root+"/turns", tok, b, nil); r.code != 422 {
			t.Errorf("%.60s: %d", b, r.code)
		}
	}
	// A hospital admin who isn't a clinician can't add a turn (T11).
	adm := seedUser(t, hid, authz.RoleHospitalAdmin)
	if r := e.do(t, "POST", "/queries/"+root+"/turns", mint(t, adm), followUp("Synthetic?"), nil); r.code != 403 {
		t.Errorf("hospital admin: %d", r.code)
	}
}

// T10: 20 parallel follow-ups on one thread make exactly one turn.
func TestParallelFollowUpsMakeOneTurn(t *testing.T) {
	e := newEnvIC(t, 50, true)
	hid := seedHospital(t)
	u := seedUser(t, hid, authz.RoleClinician)
	tok := mint(t, u)
	root := ask(t, e, tok, "PASS")
	var wg sync.WaitGroup
	codes := make([]int, 20)
	for i := range codes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			codes[i] = e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("Synthetic follow-up?"), nil).code
		}(i)
	}
	wg.Wait()
	ok := 0
	for _, c := range codes {
		switch c {
		case 202:
			ok++
		case 409:
		default:
			t.Errorf("unexpected %d", c)
		}
	}
	var turns int
	if err := super.QueryRow(context.Background(), `SELECT count(*) FROM clinical_queries WHERE thread_id = $1 AND turn_no > 0`, root).Scan(&turns); err != nil {
		t.Fatal(err)
	}
	if ok != 1 || turns != 1 {
		t.Errorf("%d accepted, %d turns", ok, turns)
	}
	r := e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("Another?"), nil)
	if r.code != 409 || problemCode(r) != "thread_busy" {
		t.Errorf("while busy: %d %s", r.code, r.raw)
	}
}

// T11: the hospital's limits at turn time.
func TestThreadLimits(t *testing.T) {
	e := newEnvIC(t, 50, true)
	hid := seedHospital(t)
	u := seedUser(t, hid, authz.RoleClinician)
	tok := mint(t, u)
	ctx := context.Background()
	// 20 an hour, counting first questions too (§4.5: all kinds).
	if _, err := super.Exec(ctx, `UPDATE hospital_settings SET ic_follow_ups = 1, ic_turns_per_hour = 20 WHERE hospital_id = $1`, hid); err != nil {
		t.Fatal(err)
	}
	root := ask(t, e, tok, "PASS")
	r := e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("First follow-up?"), nil)
	if r.code != 202 {
		t.Fatalf("first %d %s", r.code, r.raw)
	}
	complete(t, r.body["query_id"].(string), "PASS")
	r = e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("Second follow-up?"), nil)
	if r.code != 409 || problemCode(r) != "thread_closed" {
		t.Errorf("past the limit: %d %s", r.code, r.raw)
	}
	th := e.do(t, "GET", "/queries/"+root+"/thread", tok, "", nil)
	if th.body["state"] != "closed" || th.body["closed_reason"] != "follow_up_limit" || th.body["follow_ups_left"] != float64(0) {
		t.Errorf("thread %s", th.raw)
	}
	// Raising the limit applies to the next turn.
	if _, err := super.Exec(ctx, `UPDATE hospital_settings SET ic_follow_ups = 3 WHERE hospital_id = $1`, hid); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("Second follow-up?"), nil)
	if r.code != 202 {
		t.Fatalf("after raising %d %s", r.code, r.raw)
	}
	complete(t, r.body["query_id"].(string), "PASS")
	// Past the hours open.
	if _, err := super.Exec(ctx, `UPDATE clinical_queries SET created_at = now() - interval '13 hours' WHERE id = $1`, root); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("Late follow-up?"), nil)
	if r.code != 409 || problemCode(r) != "thread_closed" {
		t.Errorf("expired: %d %s", r.code, r.raw)
	}
	// The clinician's questions and turns an hour (20 here). In the last
	// hour so far: the two follow-ups (the first question was moved back 13
	// hours). Nine more threads with a turn each make 20; the next turn is
	// refused even though its own first question was accepted.
	for i := 0; i < 9; i++ {
		rt := ask(t, e, tok, "PASS")
		x := e.do(t, "POST", "/queries/"+rt+"/turns", tok, followUp("Synthetic?"), nil)
		if x.code != 202 {
			t.Fatalf("turn %d: %d %s", i, x.code, x.raw)
		}
		complete(t, x.body["query_id"].(string), "PASS")
	}
	rt := ask(t, e, tok, "PASS")
	x := e.do(t, "POST", "/queries/"+rt+"/turns", tok, followUp("Eleventh?"), nil)
	if x.code != 429 || problemCode(x) != "rate_limited" {
		t.Errorf("past the hourly limit: %d %s", x.code, x.raw)
	}
	// When a slot frees: the oldest question of the hour leaves the window
	// within the hour, never at once.
	if ra, err := strconv.Atoi(x.hdr.Get("Retry-After")); err != nil || ra < 1 || ra > 3600 {
		t.Errorf("Retry-After %q", x.hdr.Get("Retry-After"))
	}
	// The thread says the limit, so the app can name it.
	th = e.do(t, "GET", "/queries/"+rt+"/thread", tok, "", nil)
	if lim, _ := th.body["limits"].(map[string]any); th.code != 200 || lim == nil || lim["turns_per_hour"] != float64(20) {
		t.Errorf("limits: %d %s", th.code, th.raw)
	}
}

// T18 (core part): a red-flag escalation closes the thread; T15: a cloud
// route refuses turns; a switched-off hospital takes none.
func TestThreadClosedStates(t *testing.T) {
	e := newEnvIC(t, 50, true)
	hid := seedHospital(t)
	u := seedUser(t, hid, authz.RoleClinician)
	tok := mint(t, u)
	ctx := context.Background()
	red := ask(t, e, tok, "ESCALATE", "red_flag")
	r := e.do(t, "POST", "/queries/"+red+"/turns", tok, followUp("She is fine now, no bleeding?"), nil)
	if r.code != 409 || problemCode(r) != "thread_closed" {
		t.Errorf("after a red flag: %d %s", r.code, r.raw)
	}
	th := e.do(t, "GET", "/queries/"+red+"/thread", tok, "", nil)
	turns, _ := th.body["turns"].([]any)
	first, _ := turns[0].(map[string]any)
	if th.body["closed_reason"] != "red_flag" || first["red_flag"] != true || first["trust_band"] != nil {
		t.Errorf("red-flag thread %s", th.raw)
	}
	ok := ask(t, e, tok, "PASS")
	if _, err := super.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id, cloud_provider, agreement_ref) VALUES ($1, 'openai', 'DEMO-SYNTHETIC')`,
		hid); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, "POST", "/queries/"+ok+"/turns", tok, followUp("Synthetic?"), nil)
	if r.code != 409 || problemCode(r) != "route_unsupported" {
		t.Errorf("cloud route: %d %s", r.code, r.raw)
	}
	// A cloud hospital the platform lowered to shadow: still route_unsupported.
	if _, err := super.Exec(ctx, `UPDATE hospital_model_policy SET interactive = 'shadow' WHERE hospital_id = $1`, hid); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, "POST", "/queries/"+ok+"/turns", tok, followUp("Synthetic?"), nil)
	if r.code != 409 || problemCode(r) != "route_unsupported" {
		t.Errorf("cloud route at shadow: %d %s", r.code, r.raw)
	}
	if _, err := super.Exec(ctx, `UPDATE hospital_model_policy SET cloud_provider = NULL, agreement_ref = NULL, interactive = 'off'
		WHERE hospital_id = $1`, hid); err != nil {
		t.Fatal(err)
	}
	r = e.do(t, "POST", "/queries/"+ok+"/turns", tok, followUp("Synthetic?"), nil)
	if r.code != 409 || problemCode(r) != "thread_closed" {
		t.Errorf("switched off: %d %s", r.code, r.raw)
	}
	if th := e.do(t, "GET", "/queries/"+ok+"/thread", tok, "", nil); th.body["closed_reason"] != "turned_off" {
		t.Errorf("switched-off thread %s", th.raw)
	}
}

// T9: clarification answers are checked against what was asked; the
// answer is stored as the guard's keys and the request is answered once;
// the rating is the thread's own clinician's.
func TestClarificationTurn(t *testing.T) {
	e := newEnvIC(t, 50, true)
	hid := seedHospital(t)
	u := seedUser(t, hid, authz.RoleClinician)
	tok := mint(t, u)
	r := e.do(t, "POST", "/queries", tok, question("Dose of amoxicillin for this 2-year-old? "+marker), nil)
	root := r.body["query_id"].(string)
	clar := askedFor(t, root, "weight_kg", "pregnancy_status")
	th := e.do(t, "GET", "/queries/"+root+"/thread", tok, "", nil)
	turns, _ := th.body["turns"].([]any)
	first, _ := turns[0].(map[string]any)
	c, _ := first["clarification"].(map[string]any)
	codes, _ := c["codes"].([]any)
	if th.body["state"] != "open" || first["outcome"] != "needs_info" || len(codes) != 2 {
		t.Fatalf("thread %s", th.raw)
	}
	if w, _ := codes[0].(map[string]any); w["label"] != "Weight (kg)" || w["input"].(map[string]any)["type"] != "number" {
		t.Errorf("item %v", codes[0])
	}
	if res := e.do(t, "GET", "/queries/"+root+"/result", tok, "", nil); res.code != 404 {
		t.Errorf("result of a needs_info turn: %d", res.code)
	}
	for name, b := range map[string]string{
		"extra code":       clarification(clar, map[string]any{"weight_kg": 12, "age": map[string]any{"value": 2, "unit": "years"}}, "pregnancy_status"),
		"missing code":     clarification(clar, map[string]any{"weight_kg": 12}),
		"out of bounds":    clarification(clar, map[string]any{"weight_kg": 900}, "pregnancy_status"),
		"text value":       clarification(clar, map[string]any{"weight_kg": "12 kg"}, "pregnancy_status"),
		"other request":    clarification(uuid.NewString(), map[string]any{"weight_kg": 12}, "pregnancy_status"),
		"free-text choice": clarification(clar, map[string]any{"weight_kg": 12, "pregnancy_status": map[string]any{"value": "give it"}}),
	} {
		if x := e.do(t, "POST", "/queries/"+root+"/turns", tok, b, nil); x.code != 422 {
			t.Errorf("%s: %d %s", name, x.code, x.raw)
		}
	}
	x := e.do(t, "POST", "/queries/"+root+"/turns", tok, clarification(clar, map[string]any{"weight_kg": 12.5}, "pregnancy_status"), nil)
	if x.code != 202 {
		t.Fatalf("answer %d %s", x.code, x.raw)
	}
	turn := x.body["query_id"].(string)
	var stored, qtext string
	var answered *string
	if err := super.QueryRow(context.Background(), `SELECT q.patient_data_json::text, q.clinical_question, c.answered_by::text
		FROM clinical_queries q JOIN clinical_clarifications c ON c.id = $2 WHERE q.id = $1`, turn, clar).Scan(&stored, &qtext, &answered); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stored, `"weight_kg": 12.5`) || !strings.Contains(stored, `"unavailable": ["pregnancy_status"]`) ||
		qtext != "[details added]" || answered == nil || *answered != turn {
		t.Errorf("stored %s %q %v", stored, qtext, answered)
	}
	complete(t, turn, "PASS")
	th = e.do(t, "GET", "/queries/"+root+"/thread", tok, "", nil)
	turns, _ = th.body["turns"].([]any)
	second, _ := turns[1].(map[string]any)
	added, _ := second["added"].([]any)
	if len(added) != 1 || added[0].(map[string]any)["text"] != "12.5 kg" || second["unavailable"].([]any)[0] != "pregnancy_status" {
		t.Errorf("clarification turn %v", second)
	}
	// Answered once.
	if y := e.do(t, "POST", "/queries/"+root+"/turns", tok, clarification(clar, map[string]any{"weight_kg": 13}, "pregnancy_status"), nil); y.code != 422 {
		t.Errorf("answered twice: %d %s", y.code, y.raw)
	}
	// The rating: the thread's clinician only.
	if y := e.do(t, "POST", "/clarifications/"+clar+"/rating", mint(t, seedUser(t, hid, authz.RoleClinician)), `{"rating": "needed"}`, nil); y.code != 404 {
		t.Errorf("another clinician rated: %d", y.code)
	}
	if y := e.do(t, "POST", "/clarifications/"+clar+"/rating", tok, `{"rating": "maybe"}`, nil); y.code != 422 {
		t.Errorf("bad rating: %d", y.code)
	}
	if y := e.do(t, "POST", "/clarifications/"+clar+"/rating", tok, `{"rating": "needed"}`, nil); y.code != 200 {
		t.Errorf("rating %d %s", y.code, y.raw)
	}
	if strings.Contains(e.logs.String(), marker) || strings.Contains(e.logs.String(), "12.5") {
		t.Error("the case reached the logs")
	}
}

// Security review (2 Dec): a consultation whose patient was excluded takes
// no more turns, although 00033 unlinked the patient from every turn (§12).
func TestTurnAfterPatientExcluded(t *testing.T) {
	e := newEnvICWith(t, 10, true, true)
	hid := seedHospital(t)
	tok := mint(t, seedUser(t, hid, authz.RoleClinician))
	pid := seedPatient(t, hid, "active", uuid.Nil)
	r := e.do(t, "POST", "/queries", tok, questionAbout(pid.String()), nil)
	if r.code != http.StatusAccepted {
		t.Fatalf("ask %d %s", r.code, r.raw)
	}
	root := r.body["query_id"].(string)
	complete(t, root, "PASS")
	if _, err := super.Exec(context.Background(), `UPDATE emr.patients SET status = 'excluded', excluded_at = now(),
		exclude_reason = 'objection' WHERE id = $1`, pid); err != nil {
		t.Fatal(err)
	}
	before := countRows(t, hid)
	x := e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("And the dose for her weight?"), nil)
	if x.code != 409 || problemCode(x) != "thread_closed" {
		t.Errorf("after exclusion: %d %s", x.code, x.raw)
	}
	if countRows(t, hid) != before {
		t.Error("a turn was stored after the patient was excluded")
	}
	if th := e.do(t, "GET", "/queries/"+root+"/thread", tok, "", nil); th.body["closed_reason"] != "patient_unavailable" {
		t.Errorf("thread %s", th.raw)
	}
}

// Security review (2 Dec): a follow-up waits for the open request for
// details; a request made under an older catalogue closes the thread
// cleanly instead of refusing every answer.
func TestOpenClarificationRules(t *testing.T) {
	e := newEnvIC(t, 10, true)
	hid := seedHospital(t)
	tok := mint(t, seedUser(t, hid, authz.RoleClinician))
	r := e.do(t, "POST", "/queries", tok, question("Dose for this child?"), nil)
	root := r.body["query_id"].(string)
	askedFor(t, root, "weight_kg")
	x := e.do(t, "POST", "/queries/"+root+"/turns", tok, followUp("What about paracetamol instead?"), nil)
	if x.code != 409 || problemCode(x) != "clarification_pending" {
		t.Errorf("follow-up over an open request: %d %s", x.code, x.raw)
	}
	th := e.do(t, "GET", "/queries/"+root+"/thread", tok, "", nil)
	if th.body["state"] != "open" || th.body["follow_ups_left"] != float64(5) {
		t.Errorf("thread %s", th.raw)
	}
	// An older catalogue's request.
	r = e.do(t, "POST", "/queries", tok, question("Dose for this other child?"), nil)
	old := r.body["query_id"].(string)
	clar := askedForVersion(t, old, "0.9.0", "weight_kg")
	th = e.do(t, "GET", "/queries/"+old+"/thread", tok, "", nil)
	if th.body["state"] != "closed" || th.body["closed_reason"] != "details_changed" {
		t.Errorf("older catalogue's request: %s", th.raw)
	}
	y := e.do(t, "POST", "/queries/"+old+"/turns", tok, clarification(clar, map[string]any{"weight_kg": 12}), nil)
	if y.code != 409 || problemCode(y) != "thread_closed" {
		t.Errorf("answer to an older catalogue's request: %d %s", y.code, y.raw)
	}
}
