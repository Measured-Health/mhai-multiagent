//go:build integration

package retention_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/config"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/retention"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
)

// The platform retention loop (00063). Every name and value is synthetic;
// the question text is distinctive so a search of logs and audit rows for
// it can't hit anything else.

const question = "synthetic question 4417"

var confirmed = map[string]int{"records": 2190, "documents": 2190, "pending_corrections": 365, "audit_log": 2190}

func exec(t *testing.T, pool *pgxpool.Pool, q string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func count(t *testing.T, pool *pgxpool.Pool, q string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// world: hospital a with 3 consultations past the period and 1 recent;
// hospital b (on hold) with 2 past it.
type world struct{ a, b uuid.UUID }

func hospital(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	h := uuid.New()
	exec(t, pool, `INSERT INTO hospitals (id, name, short_code, status, time_zone) VALUES ($1, 'Synthetic Hospital', $2, 'active', 'Africa/Lagos')`,
		h, "RT"+strings.ReplaceAll(uuid.NewString()[:8], "-", ""))
	return h
}

func consultation(t *testing.T, pool *pgxpool.Pool, h uuid.UUID, ago string) {
	t.Helper()
	q := uuid.New()
	exec(t, pool, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency) VALUES ($1, $2, $3, 'routine')`, q, h, question)
	exec(t, pool, `INSERT INTO clinical_decisions (id, query_id, hospital_id, created_at) VALUES (gen_random_uuid(), $1, $2, now() - $3::interval)`,
		q, h, ago)
}

func newWorld(t *testing.T, pool *pgxpool.Pool) world {
	t.Helper()
	w := world{a: hospital(t, pool), b: hospital(t, pool)}
	for i := 0; i < 3; i++ {
		consultation(t, pool, w.a, "2200 days")
	}
	consultation(t, pool, w.a, "1 day")
	consultation(t, pool, w.b, "2200 days")
	consultation(t, pool, w.b, "2200 days")
	exec(t, pool, `INSERT INTO legal_holds (hospital_id, reference) VALUES ($1, 'LH-2026-0042')`, w.b)
	return w
}

func decisions(t *testing.T, pool *pgxpool.Pool, h uuid.UUID) int {
	return count(t, pool, `SELECT count(*) FROM clinical_decisions WHERE hospital_id = $1`, h)
}

// noon is a time after the day's start.
func noon() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) }

func loop(pool *pgxpool.Pool, sweep config.RetentionSweep, log *bytes.Buffer) *retention.Loop {
	return &retention.Loop{Pool: pool, Sweep: sweep, Cap: 2, Now: noon,
		Log: slog.New(slog.NewJSONHandler(log, nil))}
}

type run struct {
	Type, Mode                                 string
	OK, Paused                                 bool
	Due, Deleted, KeptForHolds, KeptReferenced int
	Signoff                                    *string
}

func runs(t *testing.T, pool *pgxpool.Pool) map[string]run {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT type, mode, ok, paused, due, deleted, kept_for_holds, kept_referenced, signoff
		FROM platform_retention_runs WHERE finished_at IS NOT NULL ORDER BY started_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]run{}
	for rows.Next() {
		var r run
		if err := rows.Scan(&r.Type, &r.Mode, &r.OK, &r.Paused, &r.Due, &r.Deleted, &r.KeptForHolds, &r.KeptReferenced, &r.Signoff); err != nil {
			t.Fatal(err)
		}
		out[r.Type] = r
	}
	return out
}

// sweptRows are the platform.retention_swept audit rows' payloads.
func sweptRows(t *testing.T, pool *pgxpool.Pool, h uuid.UUID) []map[string]any {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT payload FROM audit_log WHERE action = 'platform.retention_swept'
		AND hospital_id = $1 AND actor_id IS NULL ORDER BY id`, h)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}

// countsOnly: an audit row holds the schema's codes and counts, and no
// question text, row id or sign-off.
func countsOnly(t *testing.T, pool *pgxpool.Pool, p map[string]any) {
	t.Helper()
	if err := audit.CheckActionPayload("platform.retention_swept", p); err != nil {
		t.Errorf("payload outside the schema: %v", err)
	}
	raw, _ := json.Marshal(p)
	for _, bad := range []string{question, "PRV-", "-4"} {
		if strings.Contains(string(raw), bad) {
			t.Errorf("payload holds %q: %s", bad, raw)
		}
	}
	keys := []string{}
	for k := range p {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"days", "deleted", "due", "excluded", "held", "kept_for_holds", "kept_referenced", "mode", "paused", "type"}
	if !slices.Equal(keys, want) {
		t.Errorf("payload keys %v, want %v", keys, want)
	}
}

// Report mode: per type and hospital counts in the run rows and audit,
// nothing deleted, the held hospital's rows kept for the hold; once a day.
func TestLoopReport(t *testing.T) {
	_, pool := testutil.MigratedPostgres(t)
	ctx := context.Background()
	w := newWorld(t, pool)
	var log bytes.Buffer
	l := loop(pool, config.RetentionSweep{Mode: retention.ModeReport}, &log)
	if err := l.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if decisions(t, pool, w.a) != 4 || decisions(t, pool, w.b) != 2 {
		t.Fatal("report mode deleted")
	}
	got := runs(t, pool)
	if len(got) != 4 {
		t.Fatalf("runs: %+v", got)
	}
	if r := got["records"]; !r.OK || r.Mode != "report" || r.Due != 3 || r.KeptForHolds != 2 || r.Deleted != 0 || r.Signoff != nil {
		t.Errorf("records run: %+v", r)
	}
	pa := sweptRows(t, pool, w.a)
	if len(pa) != 1 || pa[0]["type"] != "records" || pa[0]["due"] != 3.0 || pa[0]["mode"] != "report" {
		t.Fatalf("hospital a's audit: %v", pa)
	}
	countsOnly(t, pool, pa[0])
	pb := sweptRows(t, pool, w.b)
	if len(pb) != 1 || pb[0]["held"] != true || pb[0]["kept_for_holds"] != 2.0 || pb[0]["due"] != 0.0 {
		t.Fatalf("hospital b's audit: %v", pb)
	}
	// Once a day.
	if err := l.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM platform_retention_runs`); n != 4 {
		t.Errorf("a second tick made runs: %d", n)
	}
	if strings.Contains(log.String(), question) {
		t.Error("the log holds patient data")
	}
}

// Delete mode refuses to start without every type confirmed at least as
// long as today's period: no run row, nothing deleted.
func TestLoopDeleteRefusedWithoutConfirmation(t *testing.T) {
	_, pool := testutil.MigratedPostgres(t)
	ctx := context.Background()
	w := newWorld(t, pool)
	short := map[string]int{"records": 2191, "documents": 2190, "pending_corrections": 365, "audit_log": 2190}
	missing := map[string]int{"records": 2190, "documents": 2190, "pending_corrections": 365}
	for name, s := range map[string]config.RetentionSweep{
		"no sign-off":        {Mode: retention.ModeDelete, Confirmed: confirmed},
		"a type missing":     {Mode: retention.ModeDelete, Signoff: "PRV-2026-0001", Confirmed: missing},
		"period now shorter": {Mode: retention.ModeDelete, Signoff: "PRV-2026-0001", Confirmed: short},
	} {
		var log bytes.Buffer
		if err := loop(pool, s, &log).RunOnce(ctx); err != retention.ErrNotConfirmed {
			t.Errorf("%s: %v", name, err)
		}
		if !strings.Contains(log.String(), "retention_not_confirmed") {
			t.Errorf("%s: not logged: %s", name, log.String())
		}
	}
	if decisions(t, pool, w.a) != 4 || count(t, pool, `SELECT count(*) FROM platform_retention_runs`) != 0 {
		t.Fatal("a refused run ran")
	}
}

// Delete mode with the sign-off: exactly the rows due go, in batches of
// the cap (each audited), the held hospital keeps everything, and a rerun
// (a crash's resume) deletes nothing more.
func TestLoopDelete(t *testing.T) {
	_, pool := testutil.MigratedPostgres(t)
	ctx := context.Background()
	w := newWorld(t, pool)
	var log bytes.Buffer
	l := loop(pool, config.RetentionSweep{Mode: retention.ModeDelete, Signoff: "PRV-2026-0001", Confirmed: confirmed}, &log)
	if err := l.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if decisions(t, pool, w.a) != 1 || decisions(t, pool, w.b) != 2 {
		t.Fatalf("after delete: a %d (want 1), b %d (want 2)", decisions(t, pool, w.a), decisions(t, pool, w.b))
	}
	if n := count(t, pool, `SELECT count(*) FROM clinical_queries WHERE hospital_id = $1`, w.a); n != 1 {
		t.Errorf("questions left: %d", n)
	}
	r := runs(t, pool)["records"]
	if !r.OK || r.Due != 3 || r.Deleted != 3 || r.KeptForHolds != 2 || r.Signoff == nil || *r.Signoff != "PRV-2026-0001" {
		t.Errorf("records run: %+v", r)
	}
	// Two passes deleted (2, then 1), each audited with its own count.
	var deleted []float64
	for _, p := range sweptRows(t, pool, w.a) {
		countsOnly(t, pool, p)
		if p["type"] == "records" {
			deleted = append(deleted, p["deleted"].(float64))
		}
	}
	if !slices.Equal(deleted, []float64{2, 1}) {
		t.Errorf("audited deletions %v, want [2 1]", deleted)
	}
	// A crashed run's resume (a new day, or the open row closed): nothing
	// more is due.
	exec(t, pool, `DELETE FROM platform_retention_runs`)
	if err := l.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if decisions(t, pool, w.a) != 1 || decisions(t, pool, w.b) != 2 {
		t.Fatal("the rerun deleted more")
	}
	if r := runs(t, pool)["records"]; r.Due != 0 || r.Deleted != 0 {
		t.Errorf("rerun: %+v", r)
	}
	if strings.Contains(log.String(), question) {
		t.Error("the log holds patient data")
	}
}

// A run a crash left open is closed as not finished, and the next run goes
// ahead.
func TestLoopClosesACrashedRun(t *testing.T) {
	_, pool := testutil.MigratedPostgres(t)
	ctx := context.Background()
	newWorld(t, pool)
	exec(t, pool, `INSERT INTO platform_retention_runs (type, mode, days, started_at) VALUES ('records', 'report', 2190, now() - interval '2 days')`)
	var log bytes.Buffer
	if err := loop(pool, config.RetentionSweep{Mode: retention.ModeReport}, &log).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := count(t, pool, `SELECT count(*) FROM platform_retention_runs WHERE finished_at IS NULL`); n != 0 {
		t.Errorf("open runs: %d", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM platform_retention_runs WHERE ok = false`); n != 1 {
		t.Errorf("not-ok runs: %d", n)
	}
}
