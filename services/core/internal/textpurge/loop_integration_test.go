//go:build integration

package textpurge_test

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
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/textpurge"
)

// The 24-hour question text purge loop (00071). Every value is synthetic;
// the text is distinctive so a search of logs and audit rows for it can't
// hit anything else.

const text = "synthetic question 5521"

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

func hospital(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	h := uuid.New()
	exec(t, pool, `INSERT INTO hospitals (id, name, short_code, status, time_zone) VALUES ($1, 'Synthetic Hospital', $2, 'active', 'Africa/Lagos')`,
		h, "TP"+strings.ReplaceAll(uuid.NewString()[:8], "-", ""))
	return h
}

// answered is a question with text answered ago before now.
func answered(t *testing.T, pool *pgxpool.Pool, h uuid.UUID, ago string) uuid.UUID {
	t.Helper()
	q := uuid.New()
	exec(t, pool, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, patient_data_json, urgency)
		VALUES ($1, $2, $3, jsonb_build_object('note', $3::text), 'routine')`, q, h, text)
	exec(t, pool, `INSERT INTO clinical_decisions (id, query_id, hospital_id, hga_decision, response_text, created_at)
		VALUES (gen_random_uuid(), $1, $2, 'PASS', $3, now() - $4::interval)`, q, h, text, ago)
	exec(t, pool, `UPDATE clinical_queries SET status = 'completed', created_at = now() - $2::interval - interval '1 minute',
		completed_at = now() - $2::interval WHERE id = $1`, q, ago)
	return q
}

func withText(t *testing.T, pool *pgxpool.Pool, h uuid.UUID) int {
	return count(t, pool, `SELECT count(*) FROM clinical_queries q LEFT JOIN clinical_decisions d ON d.query_id = q.id
		WHERE q.hospital_id = $1 AND (q.clinical_question = $2 OR d.response_text = $2)`, h, text)
}

func purgedRows(t *testing.T, pool *pgxpool.Pool, h uuid.UUID) []map[string]any {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT payload FROM audit_log WHERE action = 'platform.question_text_purged'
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

// The loop purges every hospital's text past the TTL, in passes of the cap
// each audited with counts only, keeps a held hospital's and recent text,
// and writes nothing of the text to its log or the audit chain.
func TestLoopPurges(t *testing.T) {
	_, pool := testutil.MigratedPostgres(t)
	ctx := context.Background()
	a, b, held := hospital(t, pool), hospital(t, pool), hospital(t, pool)
	for i := 0; i < 3; i++ {
		answered(t, pool, a, "25 hours")
	}
	recent := answered(t, pool, a, "2 hours")
	answered(t, pool, b, "30 hours")
	answered(t, pool, held, "30 hours")
	exec(t, pool, `INSERT INTO legal_holds (hospital_id, reference) VALUES ($1, 'LH-2026-0042')`, held)

	var log bytes.Buffer
	l := &textpurge.Loop{Pool: pool, TTL: 24 * time.Hour, Cap: 2, Log: slog.New(slog.NewJSONHandler(&log, nil)),
		Metrics: &textpurge.Metrics{}}
	if err := l.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := withText(t, pool, a); n != 1 {
		t.Errorf("hospital a: %d questions with text, want 1 (the recent one)", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM clinical_queries WHERE id = $1 AND text_purged_at IS NULL`, recent); n != 1 {
		t.Error("the recent answer was purged")
	}
	if withText(t, pool, b) != 0 {
		t.Error("hospital b kept text")
	}
	if withText(t, pool, held) != 1 {
		t.Error("the held hospital lost text")
	}
	if n := count(t, pool, `SELECT count(*) FROM clinical_queries WHERE hospital_id = ANY ($1)`, []uuid.UUID{a, b, held}); n != 6 {
		t.Errorf("rows deleted: %d left, want 6", n)
	}
	if got := l.Metrics.Purged.Load(); got != 4 {
		t.Errorf("purged metric %d, want 4", got)
	}
	// Two passes for a (2, then 1), one for b, none for the held hospital.
	var purged []float64
	for _, p := range purgedRows(t, pool, a) {
		if err := audit.CheckActionPayload("platform.question_text_purged", p); err != nil {
			t.Errorf("payload outside the schema: %v", err)
		}
		keys := []string{}
		for k := range p {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		if want := []string{"corrections_purged", "kept_in_flight", "kept_pending_review", "purged", "ttl_hours"}; !slices.Equal(keys, want) {
			t.Errorf("payload keys %v", keys)
		}
		if p["ttl_hours"] != 24.0 {
			t.Errorf("ttl_hours %v", p["ttl_hours"])
		}
		purged = append(purged, p["purged"].(float64))
	}
	if !slices.Equal(purged, []float64{2, 1}) {
		t.Errorf("audited purges %v, want [2 1]", purged)
	}
	if n := len(purgedRows(t, pool, b)); n != 1 {
		t.Errorf("hospital b's audit rows: %d", n)
	}
	if n := len(purgedRows(t, pool, held)); n != 0 {
		t.Errorf("the held hospital's audit rows: %d", n)
	}
	if n := count(t, pool, `SELECT count(*) FROM audit_log WHERE payload::text LIKE '%' || $1 || '%'`, text); n != 0 {
		t.Error("the audit chain holds the text")
	}
	if strings.Contains(log.String(), text) {
		t.Error("the log holds the text")
	}
	// A second run finds nothing and audits nothing.
	if err := l.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(purgedRows(t, pool, a)); n != 2 {
		t.Errorf("a second run audited: %d rows", n)
	}
}

// Off (TTL 0, development only) does nothing.
func TestLoopOff(t *testing.T) {
	_, pool := testutil.MigratedPostgres(t)
	h := hospital(t, pool)
	answered(t, pool, h, "30 hours")
	l := &textpurge.Loop{Pool: pool}
	if err := l.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if withText(t, pool, h) != 1 {
		t.Fatal("off purged")
	}
}

// A leader tick needs one pooled connection, the lock's own: on a pool of
// one it finishes (a tick that held the lock's connection and waited for a
// second one starved core's pool at start, and readyz never answered).
func TestTickUsesOneConnection(t *testing.T) {
	_, pool := testutil.MigratedPostgres(t)
	h := hospital(t, pool)
	answered(t, pool, h, "30 hours")
	cfg := pool.Config().Copy()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	l := &textpurge.Loop{Pool: one, TTL: 24 * time.Hour, Metrics: &textpurge.Metrics{}}
	led, err := l.Tick(ctx)
	if err != nil || !led {
		t.Fatalf("tick on one connection: led %v, %v", led, err)
	}
	if withText(t, pool, h) != 0 {
		t.Fatal("the tick purged nothing")
	}
}
