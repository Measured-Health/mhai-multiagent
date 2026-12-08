//go:build integration

package notes_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/intel"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/notes"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
)

// POST /notes/extract on a migrated database: the hospital's switch read
// under RLS as the caller's hospital, and the audit entry on the chain
// (design §15.5 tests 2, 6 and 8). The worker is a fake; the guard's role
// check is the permission table's (TestRule) and the platform package's
// integration tests. Every value is synthetic.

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

// dbHospital adds a hospital (status) with a clinician; on turns its
// notes input on.
func dbHospital(t *testing.T, status string, on bool) (h, u uuid.UUID) {
	t.Helper()
	h = uuid.New()
	exec(t, `INSERT INTO hospitals (id, name, short_code, status, time_zone) VALUES ($1, 'Synthetic Hospital', $2, $3, 'UTC')`,
		h, "NI"+h.String()[:6], status)
	if err := sharedSuper.QueryRow(context.Background(), `INSERT INTO users (hospital_id, email, password_hash, display_name)
		VALUES ($1, $2, 'synthetic-hash', 'Synthetic Clinician') RETURNING id`, h, uuid.NewString()[:12]+"@example.test").Scan(&u); err != nil {
		t.Fatal(err)
	}
	exec(t, `INSERT INTO user_roles (user_id, role) VALUES ($1, 'clinician')`, u)
	if on {
		exec(t, `INSERT INTO hospital_model_policy (hospital_id, notes_input) VALUES ($1, 'parser')`, h)
	}
	return h, u
}

func dbWorld(t *testing.T) *world {
	w := newWorld(t, true)
	log := slog.New(slog.NewTextHandler(&lockedWriter{b: w.logs, mu: &w.mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w.h = notes.HandlerDB(notes.Deps{Pool: sharedApp, Log: log, On: true, Worker: w.worker})
	return w
}

// postIn posts as clinician u of hospital h.
func (w *world) postIn(h, u uuid.UUID, body string) result {
	w.t.Helper()
	r := httptest.NewRequest(http.MethodPost, httpx.BasePath+"/notes/extract", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	ctx := authz.WithPrincipal(r.Context(), authz.Principal{UserID: u, HospitalID: h,
		Roles: []string{authz.RoleClinician}, MFA: true, SessionID: "s-" + u.String()})
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r.WithContext(ctx))
	out := result{code: rec.Code, hdr: rec.Header(), raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

func entries(t *testing.T, h uuid.UUID) []string {
	t.Helper()
	rows, err := sharedSuper.Query(context.Background(), `SELECT payload::text FROM audit_log
		WHERE action = 'notes.extracted' AND hospital_id = $1 ORDER BY id`, h)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestDBSwitchAndAudit(t *testing.T) {
	ha, ua := dbHospital(t, "active", true)
	hb, ub := dbHospital(t, "active", false)
	// Another hospital having it on gives nothing (cross-hospital).
	w := dbWorld(t)
	problem(t, "hospital B off", w.postIn(hb, ub, notesBody(synthNotes)), 404, "not_found")
	// A hospital still being set up: off whatever its switch says.
	hs, us := dbHospital(t, "setup_incomplete", true)
	problem(t, "set-up hospital", dbWorld(t).postIn(hs, us, notesBody(synthNotes)), 404, "not_found")
	if w.worker.calls.Load() != 0 {
		t.Fatal("the worker was called for a switched-off hospital")
	}
	// Hospital A: on.
	w = dbWorld(t)
	r := w.postIn(ha, ua, notesBody(synthNotes))
	if r.code != 200 {
		t.Fatalf("on: %d %s", r.code, r.raw)
	}
	e := entries(t, ha)
	if len(e) != 1 || !strings.Contains(e[0], `"outcome": "ok"`) || !strings.Contains(e[0], `"fields_found": 5`) {
		t.Fatalf("entries %v", e)
	}
	if n := count(t, `SELECT count(*) FROM audit_log WHERE action = 'notes.extracted' AND actor_id = $1 AND entity = 'user'
		AND entity_id = $2`, ua, ua.String()); n != 1 {
		t.Errorf("entry actor and entity: %d", n)
	}
	// The worker fails: 503 and an unavailable entry.
	w.worker.err = intel.ErrNoResponders
	problem(t, "no worker", w.postIn(ha, ua, notesBody(synthNotes)), 503, "unavailable")
	if e := entries(t, ha); len(e) != 2 || !strings.Contains(e[1], `"outcome": "unavailable"`) {
		t.Errorf("entries %v", e)
	}
	// The hospital admin's switch-off: the next call is 404 at once.
	w.worker.err = nil
	if err := db.WithHospital(context.Background(), sharedApp, ha, func(tx pgx.Tx) error {
		var old string
		return tx.QueryRow(context.Background(), `SELECT mhai_notes_input_off($1)`, ua).Scan(&old)
	}); err != nil {
		t.Fatal(err)
	}
	problem(t, "switched off", w.postIn(ha, ua, notesBody(synthNotes)), 404, "not_found")
	// Nothing of the notes anywhere: the chain, the idempotency store.
	if n := count(t, `SELECT count(*) FROM audit_log WHERE payload::text LIKE '%' || $1 || '%'`, sentinel); n != 0 {
		t.Errorf("%d audit rows hold the notes", n)
	}
	if n := count(t, `SELECT count(*) FROM idempotency_keys WHERE hospital_id = $1`, ha); n != 0 {
		t.Errorf("%d idempotency rows", n)
	}
	w.noLeak()
}
