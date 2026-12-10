//go:build integration

package db_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migration 00071: the 24-hour question text purge
// (docs/designs/2026-12-10-question-text-24h.md). Every value is
// synthetic; purgeText is distinctive so a search of every column of a row
// for it can't hit anything else.

const (
	purgeText = "synthetic purge text 7731"
	// purgeAge is what core passes for the default TTL (24 h less a tick).
	purgeAge = 86100
)

type purgeResult struct {
	Held              bool `json:"held"`
	Past              int  `json:"past"`
	Purged            int  `json:"purged"`
	CorrectionsPurged int  `json:"corrections_purged"`
	KeptPendingReview int  `json:"kept_pending_review"`
	KeptInFlight      int  `json:"kept_in_flight"`
	KeptForHolds      int  `json:"kept_for_holds"`
	More              bool `json:"more"`
}

func purgeAs(t *testing.T, pool *pgxpool.Pool, h uuid.UUID, age, limit int) (purgeResult, error) {
	t.Helper()
	ctx := context.Background()
	var res purgeResult
	err := asRoleIn(ctx, pool, "mhai_retention", h, func(tx pgx.Tx) error {
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT mhai_question_text_purge($1, $2)`, age, limit).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal(raw, &res)
	})
	return res, err
}

func mustPurge(t *testing.T, pool *pgxpool.Pool, h uuid.UUID, limit int) purgeResult {
	t.Helper()
	res, err := purgeAs(t, pool, h, purgeAge, limit)
	if err != nil {
		t.Fatalf("purge: %v", err)
	}
	return res
}

// purgeReport is a stored report with text where text goes (a citation
// check's claim, a flag's free text, a key the allow-list doesn't know)
// and the codes the record keeps.
const purgeReport = `{"guard_reasons": ["red_flag"], "guard_rules": ["rule-1"], "support_gate": "passed",
	"failed_agents": [], "model_used": "synthetic-model",
	"flags": [["nli_unsupported", "warning"], ["nli_contradiction", "` + purgeText + `"]],
	"citation_checks": [{"chunk_id": "KB#1", "claim_index": 0, "claim_text": "` + purgeText + `",
	                     "nli_label": "ENTAILMENT", "nli_confidence": 0.9, "action": "PASS", "reason": "entailed"}],
	"draft_notes": "` + purgeText + `"}`

// textAnswer gives question q (inserted already) an answer with text,
// answered ago before now, and backdates the question to match.
func textAnswer(t *testing.T, pool *pgxpool.Pool, h, q uuid.UUID, ago string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO clinical_decisions (id, query_id, hospital_id, hga_decision, trust_score, diagnosis,
			icd10_code, response_text, masked_question, masked_patient_json, citations_json, guardrail_report_json, created_at)
		VALUES (gen_random_uuid(), $1, $2, 'PASS', 0.9, $3, 'B54', $3, $3, jsonb_build_object('age', 30, 'symptoms', jsonb_build_array($3::text)),
			'["KB#1"]', $4::jsonb, now() - $5::interval)`, q, h, purgeText, purgeReport, ago); err != nil {
		t.Fatalf("decision: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET status = 'completed', clinical_question = $2,
			patient_data_json = jsonb_build_object('age', 30, 'note', $2::text),
			created_at = now() - $3::interval - interval '2 minutes', completed_at = now() - $3::interval
		WHERE id = $1`, q, purgeText, ago); err != nil {
		t.Fatalf("complete: %v", err)
	}
}

// textThread is a consultation of n turns, each answered ago before now.
func (w ic) textThread(t *testing.T, pool *pgxpool.Pool, n int, ago string) []uuid.UUID {
	t.Helper()
	ctx := context.Background()
	root := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, created_by, interactive)
		VALUES ($1, $2, 'synthetic', 'routine', $3, $4)`, root, w.h, w.by, cafu); err != nil {
		t.Fatal(err)
	}
	textAnswer(t, pool, w.h, root, ago)
	ids := []uuid.UUID{root}
	for i := 1; i < n; i++ {
		id, err := w.turn(ctx, pool, w.h, w.by, root, ids[i-1], i, "follow_up")
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		textAnswer(t, pool, w.h, id, ago)
		ids = append(ids, id)
	}
	return ids
}

// holdsText reports whether any column of any of the rows (questions,
// their decisions, their feedback) still holds purgeText.
func holdsText(t *testing.T, pool *pgxpool.Pool, ids []uuid.UUID) bool {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT
		(SELECT count(*) FROM clinical_queries q WHERE q.id = ANY ($1) AND row_to_json(q)::text LIKE '%' || $2 || '%')
		+ (SELECT count(*) FROM clinical_decisions d WHERE d.query_id = ANY ($1) AND row_to_json(d)::text LIKE '%' || $2 || '%')
		+ (SELECT count(*) FROM feedback_events f WHERE f.query_id = ANY ($1) AND row_to_json(f)::text LIKE '%' || $2 || '%')`,
		ids, purgeText).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func purged(t *testing.T, pool *pgxpool.Pool, q uuid.UUID) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), `SELECT text_purged_at IS NOT NULL FROM clinical_queries WHERE id = $1`, q).
		Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

// correctionText is a correction with text on query q, by.
func correctionText(t *testing.T, pool *pgxpool.Pool, h, q, by uuid.UUID) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO feedback_events (id, hospital_id, query_id, submitted_by, action, status, reason, corrected_diagnosis)
		 VALUES ($1, $2, $3, $4, 'correct', 'pending_review', $5, 'synthetic diagnosis')`, id, h, q, by, purgeText); err != nil {
		t.Fatalf("correction: %v", err)
	}
	return id
}

// decideAgo approves correction id as reviewer, then moves the decision
// ago into the past.
func decideAgo(t *testing.T, pool *pgxpool.Pool, h, reviewer, id uuid.UUID, ago string) {
	t.Helper()
	if err := asUser(context.Background(), pool, h, reviewer, approveSQL, id, reviewer); err != nil {
		t.Fatalf("approve: %v", err)
	}
	backdateDecision(t, pool, id, ago)
}

// backdateDecision moves correction id's decision ago into the past: a
// test-only step, with triggers off (a decided correction is final).
func backdateDecision(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, ago string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE feedback_events SET decided_at = now() - $2::interval WHERE id = $1`, id, ago); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// Text past the age is overwritten; the record stays: the decision, its
// score, ICD-10 code, cited ids, and the report's codes. A recent answer
// and another hospital's rows are untouched, and a second pass finds
// nothing.
func TestQuestionTextPurgeOverwritesTextKeepsRecord(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w, other := newIC(t, pool), newIC(t, pool)
	old := w.textThread(t, pool, 1, "25 hours")[0]
	recent := w.textThread(t, pool, 1, "1 hour")[0]
	theirs := other.textThread(t, pool, 1, "25 hours")[0]

	res := mustPurge(t, pool, w.h, 100)
	if res.Held || res.Past != 1 || res.Purged != 1 || res.More {
		t.Fatalf("first pass: %+v", res)
	}
	if !purged(t, pool, old) || holdsText(t, pool, []uuid.UUID{old}) {
		t.Fatal("the old question still holds text")
	}
	if purged(t, pool, recent) || !holdsText(t, pool, []uuid.UUID{recent}) {
		t.Error("a recent answer lost its text")
	}
	if purged(t, pool, theirs) || !holdsText(t, pool, []uuid.UUID{theirs}) {
		t.Error("another hospital's question was purged")
	}
	// The record.
	var (
		question, decision, icd string
		patient, masked         *string
		trust                   float64
		cited, report           []byte
	)
	if err := pool.QueryRow(ctx, `SELECT q.clinical_question, q.patient_data_json::text, d.hga_decision, d.icd10_code,
			d.trust_score::float8, d.masked_question, d.citations_json, d.guardrail_report_json
		FROM clinical_queries q JOIN clinical_decisions d ON d.query_id = q.id WHERE q.id = $1`, old).
		Scan(&question, &patient, &decision, &icd, &trust, &masked, &cited, &report); err != nil {
		t.Fatal(err)
	}
	if question != "" || patient != nil || masked != nil || decision != "PASS" || icd != "B54" || trust < 0.89 ||
		string(cited) != `["KB#1"]` {
		t.Errorf("record: %q %v %q %q %v %v %s", question, patient, decision, icd, trust, masked, cited)
	}
	var r map[string]any
	if err := json.Unmarshal(report, &r); err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for k := range r {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if want := []string{"citation_checks", "failed_agents", "flags", "guard_reasons", "guard_rules", "model_used", "support_gate"}; !slices.Equal(keys, want) {
		t.Errorf("report keys %v, want %v", keys, want)
	}
	checks, _ := r["citation_checks"].([]any)
	if len(checks) != 1 {
		t.Fatalf("citation checks: %v", r["citation_checks"])
	}
	c, _ := checks[0].(map[string]any)
	if _, has := c["claim_text"]; has || c["chunk_id"] != "KB#1" || c["action"] != "PASS" || c["reason"] != "entailed" {
		t.Errorf("citation check: %v", c)
	}
	if flags, _ := r["flags"].([]any); len(flags) != 1 {
		t.Errorf("flags: %v", r["flags"])
	}
	// Idempotent.
	if res := mustPurge(t, pool, w.h, 100); res.Past != 0 || res.Purged != 0 {
		t.Errorf("second pass: %+v", res)
	}
}

// The cap bounds a pass, oldest first, and more says so.
func TestQuestionTextPurgeBatches(t *testing.T) {
	_, pool := shared(t)
	w := newIC(t, pool)
	for _, ago := range []string{"30 hours", "40 hours", "50 hours"} {
		w.textThread(t, pool, 1, ago)
	}
	if res := mustPurge(t, pool, w.h, 2); res.Purged != 2 || !res.More || res.Past != 3 {
		t.Fatalf("first: %+v", res)
	}
	if res := mustPurge(t, pool, w.h, 2); res.Purged != 1 || res.More || res.Past != 1 {
		t.Fatalf("second: %+v", res)
	}
}

// Kept turns older than every due one never fill a batch: the due ones
// behind them are purged a batch at a time (found by review: a batch
// chosen before the keep checks starved them).
func TestQuestionTextPurgeKeptDoNotStarve(t *testing.T) {
	_, pool := shared(t)
	w := newIC(t, pool)
	kept := w.textThread(t, pool, 1, "60 hours")[0]
	correctionText(t, pool, w.h, kept, w.by)
	due := []uuid.UUID{w.textThread(t, pool, 1, "30 hours")[0], w.textThread(t, pool, 1, "40 hours")[0]}
	if res := mustPurge(t, pool, w.h, 1); res.Purged != 1 || !res.More || res.KeptPendingReview != 1 {
		t.Fatalf("first: %+v", res)
	}
	if res := mustPurge(t, pool, w.h, 1); res.Purged != 1 {
		t.Fatalf("second: %+v", res)
	}
	if !purged(t, pool, due[0]) || !purged(t, pool, due[1]) || purged(t, pool, kept) {
		t.Fatal("the due turns behind a kept one were not purged")
	}
}

// A hospital with an open legal hold purges nothing.
func TestQuestionTextPurgeHold(t *testing.T) {
	_, pool := shared(t)
	w := newIC(t, pool)
	q := w.textThread(t, pool, 1, "25 hours")[0]
	if _, err := pool.Exec(context.Background(), `INSERT INTO legal_holds (hospital_id, reference) VALUES ($1, 'LH-2026-0042')`, w.h); err != nil {
		t.Fatal(err)
	}
	res := mustPurge(t, pool, w.h, 100)
	if !res.Held || res.KeptForHolds != 1 || res.Purged != 0 {
		t.Fatalf("held: %+v", res)
	}
	if purged(t, pool, q) || !holdsText(t, pool, []uuid.UUID{q}) {
		t.Fatal("a held hospital's text was purged")
	}
}

// A waiting correction keeps its turn and the turns before it (the
// reviewer sees them), not the turns after; once decided it keeps them
// for the age, then they go with the correction's own text. A withdrawn
// or recorded (agree) feedback keeps nothing.
func TestQuestionTextPurgePendingCorrection(t *testing.T) {
	_, pool := shared(t)
	w := newIC(t, pool)
	reviewer := seedClinician(t, pool, w.h)
	turns := w.textThread(t, pool, 3, "30 hours")
	corr := correctionText(t, pool, w.h, turns[1], w.by)

	res := mustPurge(t, pool, w.h, 100)
	if res.Purged != 1 || res.KeptPendingReview != 2 {
		t.Fatalf("pending: %+v", res)
	}
	if purged(t, pool, turns[0]) || purged(t, pool, turns[1]) || !purged(t, pool, turns[2]) {
		t.Fatal("pending: the wrong turns were purged")
	}
	if !holdsText(t, pool, []uuid.UUID{turns[1]}) {
		t.Fatal("pending: the correction's text was purged")
	}
	// Decided 1 hour ago: still kept.
	decideAgo(t, pool, w.h, reviewer, corr, "1 hour")
	if res := mustPurge(t, pool, w.h, 100); res.Purged != 0 || res.KeptPendingReview != 2 {
		t.Fatalf("decided recently: %+v", res)
	}
	// Decided 25 hours ago: purged, the correction's text with it.
	backdateDecision(t, pool, corr, "25 hours")
	res = mustPurge(t, pool, w.h, 100)
	if res.Purged != 2 || res.CorrectionsPurged != 1 || res.KeptPendingReview != 0 {
		t.Fatalf("decided long ago: %+v", res)
	}
	if holdsText(t, pool, turns) {
		t.Fatal("text left after the review's age")
	}
	var status string
	var reason, diagnosis *string
	if err := pool.QueryRow(context.Background(), `SELECT status, reason, corrected_diagnosis FROM feedback_events WHERE id = $1`, corr).
		Scan(&status, &reason, &diagnosis); err != nil {
		t.Fatal(err)
	}
	if status != "approved" || reason != nil || diagnosis != nil {
		t.Errorf("correction after purge: %s %v %v", status, reason, diagnosis)
	}
	// The learning buffer's row (no text) would still name it: the row stays.
	if !exists(t, pool, "feedback_events", corr) {
		t.Error("the correction row was deleted")
	}
}

// A consultation with a turn in flight keeps every turn until it ends.
func TestQuestionTextPurgeKeepsAThreadInFlight(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)
	turns := w.textThread(t, pool, 1, "30 hours")
	if _, err := w.turn(ctx, pool, w.h, w.by, turns[0], turns[0], 1, "follow_up"); err != nil {
		t.Fatal(err)
	}
	res := mustPurge(t, pool, w.h, 100)
	if res.Purged != 0 || res.KeptInFlight != 1 {
		t.Fatalf("in flight: %+v", res)
	}
	if purged(t, pool, turns[0]) {
		t.Fatal("a thread in flight lost its context")
	}
}

// The backstops: a purged question stays finished, purged and without
// text; a purged correction is final; a session that sets mhai.text_purge
// itself can't use the purge's triggers to change a correction.
func TestQuestionTextPurgeBackstops(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)
	reviewer := seedClinician(t, pool, w.h)
	q := w.textThread(t, pool, 1, "30 hours")[0]
	corr := correctionText(t, pool, w.h, q, w.by)
	decideAgo(t, pool, w.h, reviewer, corr, "25 hours")
	if res := mustPurge(t, pool, w.h, 100); res.Purged != 1 || res.CorrectionsPurged != 1 {
		t.Fatalf("purge: %+v", res)
	}
	for name, set := range map[string]string{
		"requeued":      "status = 'queued', retry_count = retry_count + 1",
		"text restored": "clinical_question = 'synthetic restored'",
		"case restored": "patient_data_json = '{}'::jsonb",
		"un-purged":     "text_purged_at = NULL",
	} {
		if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET `+set+` WHERE id = $1`, q); pgCode(err) != checkViolation {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE feedback_events SET reason = 'synthetic restored reason' WHERE id = $1`, corr); pgCode(err) != checkViolation {
		t.Errorf("a purged correction changed: %v", err)
	}
	// A waiting correction can't be purged, even with the setting forged.
	q2 := w.textThread(t, pool, 1, "30 hours")[0]
	waiting := correctionText(t, pool, w.h, q2, w.by)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT set_config('mhai.text_purge', 'on', true)`); err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, `UPDATE feedback_events SET reason = NULL, corrected_diagnosis = NULL, text_purged_at = now() WHERE id = $1`, waiting)
	if pgCode(err) != checkViolation {
		t.Errorf("a waiting correction purged: %v", err)
	}
	_ = tx.Rollback(ctx)
	// The gateway can't set text_purged_at on feedback at all.
	err = asUser(ctx, pool, w.h, w.by, `UPDATE feedback_events SET text_purged_at = now() WHERE id = $1`, waiting)
	requireDenied(t, err, "the gateway purging a correction")
}

// Bounds: the age is 30 minutes to 24 hours, the cap 1 to 10000, and a
// hospital must be set.
func TestQuestionTextPurgeArguments(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)
	for _, c := range []struct{ age, cap int }{{1799, 10}, {86401, 10}, {purgeAge, 0}, {purgeAge, 10001}} {
		if _, err := purgeAs(t, pool, w.h, c.age, c.cap); pgCode(err) != "22023" {
			t.Errorf("age %d cap %d: %v", c.age, c.cap, err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE mhai_retention`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `SELECT mhai_question_text_purge($1, 10)`, purgeAge); pgCode(err) != "P0002" {
		t.Errorf("no hospital: %v", err)
	}
}

// Roles: mhai_retention has no table grant, only the definer; nobody else
// runs the definer; its audit append admits its one action.
func TestQuestionTextPurgeRoles(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)
	q := w.textThread(t, pool, 1, "30 hours")[0]
	for _, table := range []string{"clinical_queries", "clinical_decisions", "feedback_events"} {
		err := asRoleIn(ctx, pool, "mhai_retention", w.h, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE `+table+` SET hospital_id = hospital_id WHERE false`)
			return err
		})
		requireDenied(t, err, "mhai_retention updating "+table)
	}
	for _, role := range []string{"mhai_gateway", "mhai_platform", "mhai_worker", "mhai_jobs"} {
		err := asRoleIn(ctx, pool, role, w.h, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT mhai_question_text_purge($1, 10)`, purgeAge)
			return err
		})
		requireDenied(t, err, role+" running the purge")
	}
	if purged(t, pool, q) {
		t.Fatal("a refused call purged")
	}
	err := asRoleIn(ctx, pool, "mhai_retention", w.h, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO audit_log (ts, hospital_id, action, payload, prev_hash, hash)
			VALUES (now(), $1, 'query.submitted', '{}', 'x', 'y')`, w.h)
		return err
	})
	if pgCode(err) != permissionDenied {
		t.Errorf("another action: %v", err)
	}
}
