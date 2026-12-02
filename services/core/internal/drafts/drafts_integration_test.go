//go:build integration

package drafts_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/drafts"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
)

// Drafts on a migrated database, through the handlers with a verified
// principal in the context. Every value is synthetic and distinctive, so a
// leak into a log, the audit chain or a clear column is found by a plain
// substring search.

var sharedSuper, sharedApp *pgxpool.Pool

func TestMain(m *testing.M) {
	code := func() int {
		ctx := context.Background()
		pg, stop, err := testutil.NewPostgres(ctx)
		if err != nil {
			panic(err)
		}
		defer stop()
		if err := db.MigrateUp(ctx, pg.URL); err != nil {
			panic(err)
		}
		super, err := db.Open(ctx, pg.URL)
		if err != nil {
			panic(err)
		}
		defer super.Close()
		app, err := testutil.AppLogin(ctx, pg, super)
		if err != nil {
			panic(err)
		}
		defer app.Close()
		sharedSuper, sharedApp = super, app
		return m.Run()
	}()
	os.Exit(code)
}

const (
	question    = "Synthetic draft question Zorvath-7731 about a cough"
	patientName = "Synthetic Quillon Marrowby"
	patientMRN  = "SYN-DRF-4K2P"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func exec(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := sharedSuper.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q[:min(len(q), 60)], err)
	}
}

func count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := sharedSuper.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func hospital(t *testing.T) uuid.UUID {
	t.Helper()
	h := uuid.New()
	exec(t, `INSERT INTO hospitals (id, name, short_code, status, time_zone) VALUES ($1, 'Synthetic Hospital', $2, 'active', 'UTC')`,
		h, "DR"+h.String()[:6])
	return h
}

func clinician(t *testing.T, h uuid.UUID) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	if err := sharedSuper.QueryRow(context.Background(), `INSERT INTO users (hospital_id, email, password_hash, display_name)
		VALUES ($1, $2, 'synthetic-hash', 'Synthetic Clinician') RETURNING id`, h, uuid.NewString()[:12]+"@example.test").Scan(&id); err != nil {
		t.Fatal(err)
	}
	exec(t, `INSERT INTO user_roles (user_id, role) VALUES ($1, 'clinician')`, id)
	return id
}

type world struct {
	t    *testing.T
	h, u uuid.UUID
	logs *syncBuf
	srv  http.Handler
}

// key builds the synthetic master key at run time.
func key() []byte { return bytes.Repeat([]byte{0x5a}, 32) }

func newWorld(t *testing.T, _ bool) *world {
	t.Helper()
	w := &world{t: t, logs: &syncBuf{}}
	w.h = hospital(t)
	w.u = clinician(t, w.h)
	w.srv = handler(drafts.Deps{Pool: sharedApp, On: true, MasterKey: key(),
		Log: slog.New(slog.NewJSONHandler(w.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	return w
}

func handler(d drafts.Deps) http.Handler { return drafts.Handler(d) }

// sessions holds one live session per user, made on first use.
var sessions sync.Map

func sessionOf(t *testing.T, u uuid.UUID) uuid.UUID {
	t.Helper()
	if v, ok := sessions.Load(u); ok {
		return v.(uuid.UUID)
	}
	var id uuid.UUID
	if err := sharedSuper.QueryRow(context.Background(), `INSERT INTO sessions (user_id) VALUES ($1) RETURNING id`, u).Scan(&id); err != nil {
		t.Fatal(err)
	}
	sessions.Store(u, id)
	return id
}

type reply struct {
	code int
	body map[string]any
	raw  string
}

func (w *world) do(h, u uuid.UUID, method, body string) reply {
	w.t.Helper()
	r := httptest.NewRequest(method, httpx.BasePath+"/me/draft", strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	ctx := authz.WithPrincipal(r.Context(), authz.Principal{UserID: u, HospitalID: h, Roles: []string{authz.RoleClinician},
		SessionID: sessionOf(w.t, u).String()})
	rec := httptest.NewRecorder()
	w.srv.ServeHTTP(rec, r.WithContext(ctx))
	out := reply{code: rec.Code, raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

func body(q string, patient string) string {
	in := map[string]any{"fields": map[string]any{"age": "54", "sex": "female", "urgency": "urgent",
		"symptoms": []string{"synthetic cough"}, "question": q, "specialty": "", "history": ""}}
	if patient != "" {
		in["patient_id"] = patient
	}
	b, _ := json.Marshal(in)
	return string(b)
}

func (w *world) draft(h, u uuid.UUID) map[string]any {
	w.t.Helper()
	r := w.do(h, u, "GET", "")
	if r.code != 200 {
		w.t.Fatalf("GET %d %s", r.code, r.raw)
	}
	d, _ := r.body["draft"].(map[string]any)
	return d
}

// noLeak: no clear column, audit row or log line holds the draft's text,
// the patient's name or MRN.
func (w *world) noLeak() {
	w.t.Helper()
	logs := w.logs.String()
	for _, s := range []string{question, "Zorvath", patientName, patientMRN} {
		if strings.Contains(logs, s) {
			w.t.Errorf("the logs hold %q", s)
		}
		if n := count(w.t, `SELECT count(*) FROM user_drafts x WHERE strpos(row_to_json(x)::text, $1) > 0
			OR strpos(encode(x.body_enc, 'escape'), $1) > 0`, s); n != 0 {
			w.t.Errorf("user_drafts holds %q in the clear", s)
		}
		if n := count(w.t, `SELECT count(*) FROM audit_log WHERE strpos(payload::text, $1) > 0`, s); n != 0 {
			w.t.Errorf("the audit chain holds %q", s)
		}
	}
}

// Save, read back, replace (latest wins), delete; the reply is no-store
// and nothing is audited.
func TestRoundTrip(t *testing.T) {
	w := newWorld(t, false)
	if d := w.draft(w.h, w.u); d != nil {
		t.Fatalf("a new clinician has a draft: %v", d)
	}
	r := w.do(w.h, w.u, "PUT", body(question, ""))
	if r.code != 200 || r.body["saved_at"] == nil || r.body["expires_at"] == nil || len(r.body) != 2 {
		t.Fatalf("PUT %d %s", r.code, r.raw)
	}
	d := w.draft(w.h, w.u)
	f, _ := d["fields"].(map[string]any)
	if f["question"] != question || f["age"] != "54" || d["patient_id"] != nil || len(d) != 4 {
		t.Fatalf("%v", d)
	}
	if r := w.do(w.h, w.u, "PUT", body("Synthetic second version of the question", "")); r.code != 200 {
		t.Fatal(r.raw)
	}
	if f := w.draft(w.h, w.u)["fields"].(map[string]any); f["question"] != "Synthetic second version of the question" {
		t.Fatalf("latest doesn't win: %v", f)
	}
	if n := count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, w.u); n != 1 {
		t.Fatalf("%d rows, want one per user", n)
	}
	if n := count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1 AND expires_at - saved_at = interval '24 hours'`, w.u); n != 1 {
		t.Fatal("the draft doesn't live 24 hours from its save")
	}
	if n := count(t, `SELECT count(*) FROM audit_log WHERE hospital_id = $1`, w.h); n != 0 {
		t.Fatalf("%d audit rows", n)
	}
	w.noLeak()
	for i := 0; i < 2; i++ {
		if r := w.do(w.h, w.u, "DELETE", ""); r.code != 204 {
			t.Fatalf("DELETE %d %s", r.code, r.raw)
		}
	}
	if d := w.draft(w.h, w.u); d != nil {
		t.Fatalf("deleted draft served: %v", d)
	}
}

// Another clinician of the same hospital, and one of another hospital,
// never see the draft; row-level security hides it from them, and from
// the gateway with no hospital or user set; mhai_platform can't read the
// table at all.
func TestOnlyTheOwner(t *testing.T) {
	w := newWorld(t, false)
	if r := w.do(w.h, w.u, "PUT", body(question, "")); r.code != 200 {
		t.Fatal(r.raw)
	}
	peer := clinician(t, w.h)
	oh := hospital(t)
	other := clinician(t, oh)
	if d := w.draft(w.h, peer); d != nil {
		t.Fatal("a colleague sees the draft")
	}
	if d := w.draft(oh, other); d != nil {
		t.Fatal("another hospital's clinician sees the draft")
	}
	// A principal naming the owner's hospital with another hospital's user
	// is refused (the account isn't in that hospital).
	if r := w.do(w.h, other, "GET", ""); r.code != 401 {
		t.Fatalf("mixed principal: %d %s", r.code, r.raw)
	}
	ctx := context.Background()
	err := db.WithHospitalUser(ctx, sharedApp, w.h, peer, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM user_drafts`).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Errorf("a colleague's transaction sees %d drafts", n)
		}
		tag, err := tx.Exec(ctx, `DELETE FROM user_drafts WHERE user_id = $1`, w.u)
		if err == nil && tag.RowsAffected() != 0 {
			t.Error("a colleague deleted the draft")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	err = db.WithPlatform(ctx, sharedApp, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT 1 FROM user_drafts`)
		return err
	})
	if err == nil {
		t.Fatal("mhai_platform reads user_drafts")
	}
	if n := count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, w.u); n != 1 {
		t.Fatal("the owner's draft was touched")
	}
}

// A body copied into another user's row doesn't open: it is dropped, and
// the other user gets no draft.
func TestCopiedBodyDoesntOpen(t *testing.T) {
	w := newWorld(t, false)
	if r := w.do(w.h, w.u, "PUT", body(question, "")); r.code != 200 {
		t.Fatal(r.raw)
	}
	peer := clinician(t, w.h)
	exec(t, `INSERT INTO user_drafts (user_id, hospital_id, body_enc, expires_at)
		SELECT $2, hospital_id, body_enc, now() + interval '1 hour' FROM user_drafts WHERE user_id = $1`, w.u, peer)
	if d := w.draft(w.h, peer); d != nil {
		t.Fatalf("a copied body opened: %v", d)
	}
	if n := count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, peer); n != 0 {
		t.Fatal("the unreadable row stayed")
	}
	w.noLeak()
}

// An expired draft is never served, and the sweep deletes it (and only
// it).
func TestExpiryAndSweep(t *testing.T) {
	w := newWorld(t, false)
	fresh := clinician(t, w.h)
	for _, u := range []uuid.UUID{w.u, fresh} {
		if r := w.do(w.h, u, "PUT", body(question, "")); r.code != 200 {
			t.Fatal(r.raw)
		}
	}
	exec(t, `UPDATE user_drafts SET saved_at = now() - interval '25 hours', expires_at = now() - interval '1 hour'
		WHERE user_id = $1`, w.u)
	if d := w.draft(w.h, w.u); d != nil {
		t.Fatal("an expired draft was served")
	}
	n, err := db.SweepDrafts(context.Background(), sharedApp)
	if err != nil || n < 1 {
		t.Fatalf("sweep %d %v", n, err)
	}
	if count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, w.u) != 0 {
		t.Fatal("the expired draft survived the sweep")
	}
	if count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, fresh) != 1 {
		t.Fatal("the sweep deleted a live draft")
	}
}

// Deactivating the account, or the hospital leaving active, deletes the
// draft in the same transaction, whatever path made the change.
func TestDeactivationForgets(t *testing.T) {
	w := newWorld(t, false)
	stay := clinician(t, w.h)
	for _, u := range []uuid.UUID{w.u, stay} {
		if r := w.do(w.h, u, "PUT", body(question, "")); r.code != 200 {
			t.Fatal(r.raw)
		}
	}
	exec(t, `UPDATE users SET is_active = false WHERE id = $1`, w.u)
	if count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, w.u) != 0 {
		t.Fatal("a deactivated account kept its draft")
	}
	if count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, stay) != 1 {
		t.Fatal("a colleague's draft went with it")
	}
	if r := w.do(w.h, w.u, "PUT", body(question, "")); r.code != 401 {
		t.Fatalf("a deactivated account saved: %d", r.code)
	}
	exec(t, `UPDATE hospitals SET status = 'deactivated' WHERE id = $1`, w.h)
	if count(t, `SELECT count(*) FROM user_drafts WHERE hospital_id = $1`, w.h) != 0 {
		t.Fatal("a deactivated hospital kept drafts")
	}
}

// A hospital still being set up is 409 hospital_not_active; DELETE always
// works.
func TestSetupIncomplete(t *testing.T) {
	w := newWorld(t, false)
	exec(t, `UPDATE hospitals SET status = 'setup_incomplete' WHERE id = $1`, w.h)
	if r := w.do(w.h, w.u, "PUT", body(question, "")); r.code != 409 || r.body["code"] != "hospital_not_active" {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if r := w.do(w.h, w.u, "DELETE", ""); r.code != 204 {
		t.Fatalf("%d %s", r.code, r.raw)
	}
}

// A linked patient comes back as the id that was saved, never resolved:
// no name or MRN in the reply, and the same answer whether the id is an
// active patient, an excluded one or another hospital's (security review
// F3: not an oracle).
func TestLinkedPatientIsAnIdOnly(t *testing.T) {
	w := newWorld(t, true)
	var pid uuid.UUID
	if err := sharedSuper.QueryRow(context.Background(), `INSERT INTO emr.patients (hospital_id, display_name, mrn, birth_date, sex)
		VALUES ($1, $2, $3, '1970-01-01', 'female') RETURNING id`, w.h, patientName, patientMRN).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	unknown := uuid.NewString()
	for _, id := range []string{pid.String(), unknown} {
		if r := w.do(w.h, w.u, "PUT", body(question, id)); r.code != 200 {
			t.Fatal(r.raw)
		}
		r := w.do(w.h, w.u, "GET", "")
		d, _ := r.body["draft"].(map[string]any)
		if d["patient_id"] != id || strings.Contains(r.raw, patientName) || strings.Contains(r.raw, patientMRN) {
			t.Fatalf("%s", r.raw)
		}
	}
	w.noLeak()
}

// A session that has been revoked can't save or read a draft (review F1).
func TestRevokedSessionRefused(t *testing.T) {
	w := newWorld(t, false)
	exec(t, `UPDATE sessions SET revoked_at = now() WHERE id = $1`, sessionOf(t, w.u))
	if r := w.do(w.h, w.u, "PUT", body(question, "")); r.code != 401 {
		t.Fatalf("PUT on a revoked session: %d %s", r.code, r.raw)
	}
	if r := w.do(w.h, w.u, "GET", ""); r.code != 401 {
		t.Fatalf("GET on a revoked session: %d", r.code)
	}
	if count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, w.u) != 0 {
		t.Fatal("a revoked session saved a draft")
	}
}

// "Sign out everywhere" racing a save (review F1): the revocation's
// transaction (as mhai_auth: revoke the sessions, then mhai_forget_draft)
// holds the session row; a save arriving meanwhile waits on it and is then
// refused, and no draft is left. A draft saved before is deleted.
func TestRevokeAllRacingASave(t *testing.T) {
	w := newWorld(t, false)
	if r := w.do(w.h, w.u, "PUT", body(question, "")); r.code != 200 {
		t.Fatal(r.raw)
	}
	ctx := context.Background()
	tx, err := sharedApp.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, q := range []string{`SET LOCAL ROLE mhai_auth`} {
		if _, err := tx.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, w.u); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT mhai_forget_draft($1)`, w.u); err != nil {
		t.Fatal(err)
	}
	done := make(chan reply, 1)
	go func() { done <- w.do(w.h, w.u, "PUT", body("Synthetic save racing the revocation", "")) }()
	select {
	case r := <-done:
		t.Fatalf("the save didn't wait for the revocation: %d %s", r.code, r.raw)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// Refused once the revocation committed, or abandoned while waiting
	// (lock_timeout, 503; review N1).
	if r := <-done; r.code != 401 && r.code != 503 {
		t.Fatalf("the racing save: %d %s", r.code, r.raw)
	}
	if count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, w.u) != 0 {
		t.Fatal("a draft survived sign out everywhere")
	}
}

// Only mhai_auth may run mhai_forget_draft; the gateway and the platform
// role may not.
func TestForgetDraftIsAuthOnly(t *testing.T) {
	ctx := context.Background()
	for _, role := range []string{"mhai_gateway", "mhai_platform"} {
		tx, err := sharedApp.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = tx.Exec(ctx, `SET LOCAL ROLE `+role)
		_, err = tx.Exec(ctx, `SELECT mhai_forget_draft($1)`, uuid.New())
		_ = tx.Rollback(ctx)
		if err == nil {
			t.Errorf("%s ran mhai_forget_draft", role)
		}
	}
}

// A hospital leaving active while a save is under way (review F2): the save
// waits for the status change and is refused, and no draft is left.
func TestHospitalChangeRacingASave(t *testing.T) {
	w := newWorld(t, false)
	ctx := context.Background()
	tx, err := sharedSuper.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `UPDATE hospitals SET status = 'deactivated' WHERE id = $1`, w.h); err != nil {
		t.Fatal(err)
	}
	done := make(chan reply, 1)
	go func() { done <- w.do(w.h, w.u, "PUT", body(question, "")) }()
	select {
	case r := <-done:
		t.Fatalf("the save didn't wait for the hospital: %d %s", r.code, r.raw)
	case <-time.After(200 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// Refused once the revocation committed, or abandoned while waiting
	// (lock_timeout, 503; review N1).
	if r := <-done; r.code != 401 && r.code != 503 {
		t.Fatalf("the racing save: %d %s", r.code, r.raw)
	}
	if count(t, `SELECT count(*) FROM user_drafts WHERE hospital_id = $1`, w.h) != 0 {
		t.Fatal("a draft survived the hospital's deactivation")
	}
}

// Past PerMinute calls a minute, 429 rate_limited with Retry-After.
func TestRateLimit(t *testing.T) {
	w := newWorld(t, false)
	for i := 0; i < drafts.PerMinute; i++ {
		if r := w.do(w.h, w.u, "GET", ""); r.code != 200 {
			t.Fatalf("call %d: %d", i, r.code)
		}
	}
	if r := w.do(w.h, w.u, "PUT", body(question, "")); r.code != 429 || r.body["code"] != "rate_limited" {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, w.u) != 0 {
		t.Fatal("a refused save was stored")
	}
	// A delete is never limited (review F4).
	if r := w.do(w.h, w.u, "DELETE", ""); r.code != 204 {
		t.Fatalf("DELETE past the limit: %d %s", r.code, r.raw)
	}
}

// adminRacesASave runs an admin action's two writes in its own transaction,
// first (the row it locks first), then second (sessions), with a draft save
// started in between, as the save takes its locks in the other order
// (review N1). The admin action must commit; the save gives way (503) or is
// refused, and no draft is left.
func adminRacesASave(t *testing.T, w *world, first string, firstArgs []any) {
	t.Helper()
	ctx := context.Background()
	tx, err := sharedSuper.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, first, firstArgs...); err != nil {
		t.Fatal(err)
	}
	done := make(chan reply, 1)
	go func() { done <- w.do(w.h, w.u, "PUT", body(question, "")) }()
	// Let the save take its session lock and start waiting on the first row.
	time.Sleep(150 * time.Millisecond)
	if _, err := tx.Exec(ctx, `UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL`, w.u); err != nil {
		t.Fatalf("the admin action lost to a draft save: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("the admin action didn't commit: %v", err)
	}
	if r := <-done; r.code != 503 && r.code != 401 {
		t.Fatalf("the racing save: %d %s", r.code, r.raw)
	}
	if count(t, `SELECT count(*) FROM user_drafts WHERE user_id = $1`, w.u) != 0 {
		t.Fatal("a draft survived the admin action")
	}
}

// Staff deactivation (and password reset or change) lock the account, then
// its sessions.
func TestStaffDeactivationBeatsASave(t *testing.T) {
	w := newWorld(t, false)
	sessionOf(t, w.u)
	adminRacesASave(t, w, `UPDATE users SET is_active = false WHERE id = $1`, []any{w.u})
}

// A hospital's deactivation locks the hospital, then its sessions.
func TestHospitalDeactivationBeatsASave(t *testing.T) {
	w := newWorld(t, false)
	sessionOf(t, w.u)
	adminRacesASave(t, w, `UPDATE hospitals SET status = 'deactivated' WHERE id = $1`, []any{w.h})
}
