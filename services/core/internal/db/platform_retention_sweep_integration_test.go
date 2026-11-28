//go:build integration

package db_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
)

// Migration 00063: the platform retention sweep's definer. Every value is
// synthetic. The periods are 00062's placeholders: records 2190 days,
// pending corrections 365.

// signoff is a synthetic privacy sign-off reference.
const signoff = "PRV-2026-0001"

type sweepResult struct {
	Days           int  `json:"days"`
	Held           bool `json:"held"`
	Paused         bool `json:"paused"`
	Excluded       bool `json:"excluded"`
	Due            int  `json:"due"`
	KeptForHolds   int  `json:"kept_for_holds"`
	KeptReferenced int  `json:"kept_referenced"`
	Deleted        int  `json:"deleted"`
	More           bool `json:"more"`
}

// sweepAs runs one pass as mhai_retention for hospital h.
func sweepAs(t *testing.T, pool *pgxpool.Pool, h uuid.UUID, typ, mode string, limit int, so *string, days *int) (sweepResult, error) {
	t.Helper()
	ctx := context.Background()
	var res sweepResult
	err := asRoleIn(ctx, pool, "mhai_retention", h, func(tx pgx.Tx) error {
		var raw []byte
		if err := tx.QueryRow(ctx, `SELECT mhai_retention_sweep($1, $2, $3, $4, $5)`, typ, mode, limit, so, days).Scan(&raw); err != nil {
			return err
		}
		return json.Unmarshal(raw, &res)
	})
	return res, err
}

func mustSweep(t *testing.T, pool *pgxpool.Pool, h uuid.UUID, typ, mode string, limit int) sweepResult {
	t.Helper()
	so, days := signoff, map[string]int{"records": 2190, "pending_corrections": 365, "documents": 2190, "audit_log": 2190}[typ]
	res, err := sweepAs(t, pool, h, typ, mode, limit, &so, &days)
	if err != nil {
		t.Fatalf("sweep %s %s: %v", typ, mode, err)
	}
	return res
}

// oldRecord is a consultation (question, answer, a guardrail row) answered
// ago (an interval) before now.
func oldRecord(t *testing.T, pool *pgxpool.Pool, h uuid.UUID, ago string) (query, decision uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	query, decision = seedQueryIn(t, pool, h), uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO clinical_decisions (id, query_id, hospital_id, created_at)
		VALUES ($1, $2, $3, now() - $4::interval)`, decision, query, h, ago); err != nil {
		t.Fatalf("seed decision: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO hga_evaluations (hospital_id, query_id, decision) VALUES ($1, $2, 'PASS')`, h, query); err != nil {
		t.Fatalf("seed evaluation: %v", err)
	}
	return query, decision
}

// oldCorrection is a waiting correction made ago before now.
func oldCorrection(t *testing.T, pool *pgxpool.Pool, h, by uuid.UUID, ago string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO feedback_events (id, hospital_id, query_id, submitted_by, action, status, reason, corrected_diagnosis, created_at)
		 VALUES ($1, $2, $3, $4, 'correct', 'pending_review', 'synthetic reason', 'synthetic diagnosis', now() - $5::interval)`,
		id, h, seedQueryIn(t, pool, h), by, ago); err != nil {
		t.Fatalf("seed correction: %v", err)
	}
	return id
}

func exists(t *testing.T, pool *pgxpool.Pool, table string, id uuid.UUID) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE id = $1)`, id).Scan(&ok); err != nil {
		t.Fatal(err)
	}
	return ok
}

func evaluations(t *testing.T, pool *pgxpool.Pool, query uuid.UUID) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM hga_evaluations WHERE query_id = $1`, query).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// sweepFixture is one hospital's rows: three consultations past the
// period that nothing keeps, one kept by a correction on it, one still
// inside the period; two waiting corrections past theirs (one kept by a
// live approval job), one inside.
type sweepFixture struct {
	h                    uuid.UUID
	oldQ, oldD           []uuid.UUID
	keptQ, keptD         uuid.UUID
	newQ, newD           uuid.UUID
	oldCorr, jobCorr     uuid.UUID
	newCorr, keptRecCorr uuid.UUID
}

func newSweepFixture(t *testing.T, pool *pgxpool.Pool) sweepFixture {
	t.Helper()
	var f sweepFixture
	f.h, _ = seedHospital(t, pool, uniqueCode("RS"))
	u := seedClinician(t, pool, f.h)
	for i := 0; i < 3; i++ {
		q, d := oldRecord(t, pool, f.h, "2200 days")
		f.oldQ, f.oldD = append(f.oldQ, q), append(f.oldD, d)
	}
	f.keptQ, f.keptD = oldRecord(t, pool, f.h, "2200 days")
	// A recent correction on it keeps the consultation (and isn't itself
	// past its period).
	f.keptRecCorr = seedCorrection(t, pool, f.h, f.keptQ, u)
	f.newQ, f.newD = oldRecord(t, pool, f.h, "10 days")
	f.oldCorr = oldCorrection(t, pool, f.h, u, "400 days")
	f.jobCorr = oldCorrection(t, pool, f.h, u, "400 days")
	seedJobFor(t, pool, f.h, u, "queued", f.jobCorr)
	f.newCorr = oldCorrection(t, pool, f.h, u, "10 days")
	return f
}

// Report mode counts what is past its period per hospital, says what
// keeps the rest, and deletes nothing.
func TestRetentionSweepReportCounts(t *testing.T) {
	_, pool := shared(t)
	f := newSweepFixture(t, pool)
	other := newSweepFixture(t, pool)

	rec := mustSweep(t, pool, f.h, "records", "report", 100)
	// The correction fixtures' questions have no answer, so they aren't
	// consultations past the period.
	if rec.Due != 3 || rec.KeptReferenced != 1 || rec.Deleted != 0 || rec.Held || rec.Excluded || rec.Days != 2190 {
		t.Errorf("records: %+v", rec)
	}
	pc := mustSweep(t, pool, f.h, "pending_corrections", "report", 100)
	if pc.Due != 1 || pc.KeptReferenced != 1 || pc.Deleted != 0 {
		t.Errorf("pending corrections: %+v", pc)
	}
	for _, typ := range []string{"documents", "audit_log"} {
		if r := mustSweep(t, pool, f.h, typ, "report", 100); !r.Excluded || r.Deleted != 0 {
			t.Errorf("%s: %+v", typ, r)
		}
	}
	for _, d := range append(f.oldD, other.oldD...) {
		if !exists(t, pool, "clinical_decisions", d) {
			t.Fatal("report mode deleted a decision")
		}
	}
	if !exists(t, pool, "feedback_events", f.oldCorr) {
		t.Fatal("report mode deleted a correction")
	}
}

// A hospital with an open legal hold deletes nothing, in any mode: what is
// past its period is counted as kept for the hold. Lifted, it is due.
func TestRetentionSweepHoldKeepsEverything(t *testing.T) {
	_, pool := shared(t)
	f := newSweepFixture(t, pool)
	hold := placeHold(t, pool, f.h)
	for _, typ := range []string{"records", "pending_corrections"} {
		r := mustSweep(t, pool, f.h, typ, "delete", 100)
		if !r.Held || r.Due != 0 || r.Deleted != 0 || r.KeptForHolds == 0 {
			t.Errorf("%s under a hold: %+v", typ, r)
		}
	}
	for _, d := range f.oldD {
		if !exists(t, pool, "clinical_decisions", d) {
			t.Fatal("a held hospital lost a decision")
		}
	}
	if !exists(t, pool, "feedback_events", f.oldCorr) {
		t.Fatal("a held hospital lost a correction")
	}
	liftHold(t, pool, hold)
	if r := mustSweep(t, pool, f.h, "records", "report", 100); r.Held || r.Due != 3 {
		t.Errorf("after the lift: %+v", r)
	}
}

// The clean-up pause stops every deletion; resumed, the rows go.
func TestRetentionSweepPauseKeepsEverything(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	f := newSweepFixture(t, pool)
	admin := seedUser(t, pool, nil)
	if _, err := pool.Exec(ctx, `UPDATE platform_retention_pause SET paused = true, paused_by = $1, paused_at = now()`, admin); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `UPDATE platform_retention_pause SET paused = false, paused_by = NULL, paused_at = NULL`)
	})
	r := mustSweep(t, pool, f.h, "records", "delete", 100)
	if !r.Paused || r.Deleted != 0 || r.Due != 3 {
		t.Errorf("paused: %+v", r)
	}
	if !exists(t, pool, "clinical_decisions", f.oldD[0]) {
		t.Fatal("a paused sweep deleted")
	}
	if _, err := pool.Exec(ctx, `UPDATE platform_retention_pause SET paused = false, paused_by = NULL, paused_at = NULL`); err != nil {
		t.Fatal(err)
	}
	if r := mustSweep(t, pool, f.h, "records", "delete", 100); r.Paused || r.Deleted != 3 {
		t.Errorf("resumed: %+v", r)
	}
}

// Deletion is refused by the database without the privacy sign-off's
// reference and period, with a name for a reference, or once the period
// is shorter than the one signed off. Report mode needs neither.
func TestRetentionSweepDeleteNeedsSignoff(t *testing.T) {
	_, pool := shared(t)
	f := newSweepFixture(t, pool)
	good, name, long, ok := signoff, "Jane Doe", 2191, 2190
	for what, c := range map[string]struct {
		so   *string
		days *int
	}{
		"no sign-off":                {nil, &ok},
		"no period":                  {&good, nil},
		"a name":                     {&name, &ok},
		"period shorter than signed": {&good, &long},
	} {
		_, err := sweepAs(t, pool, f.h, "records", "delete", 100, c.so, c.days)
		requireDenied(t, err, what)
	}
	if _, err := sweepAs(t, pool, f.h, "records", "report", 100, nil, nil); err != nil {
		t.Fatalf("report without a sign-off: %v", err)
	}
	if !exists(t, pool, "clinical_decisions", f.oldD[0]) {
		t.Fatal("a refused deletion deleted")
	}
}

// Delete mode deletes exactly the rows due, oldest first, in batches of the
// cap, with their questions and guardrail rows; a repeat finds nothing
// (idempotent, so an interrupted run resumes). What is kept stays, and so
// does another hospital's.
func TestRetentionSweepDeletesInBatches(t *testing.T) {
	_, pool := shared(t)
	f := newSweepFixture(t, pool)
	other := newSweepFixture(t, pool)

	first := mustSweep(t, pool, f.h, "records", "delete", 2)
	if first.Due != 3 || first.Deleted != 2 || !first.More {
		t.Fatalf("first batch: %+v", first)
	}
	second := mustSweep(t, pool, f.h, "records", "delete", 2)
	if second.Due != 1 || second.Deleted != 1 || second.More {
		t.Fatalf("second batch: %+v", second)
	}
	if again := mustSweep(t, pool, f.h, "records", "delete", 2); again.Due != 0 || again.Deleted != 0 || again.KeptReferenced != 1 {
		t.Fatalf("repeat: %+v", again)
	}
	for i := range f.oldD {
		if exists(t, pool, "clinical_decisions", f.oldD[i]) || exists(t, pool, "clinical_queries", f.oldQ[i]) ||
			evaluations(t, pool, f.oldQ[i]) != 0 {
			t.Errorf("consultation %d is still there", i)
		}
	}
	for what, id := range map[string]uuid.UUID{"kept decision": f.keptD, "new decision": f.newD} {
		if !exists(t, pool, "clinical_decisions", id) {
			t.Errorf("%s deleted", what)
		}
	}
	if !exists(t, pool, "clinical_queries", f.keptQ) || !exists(t, pool, "clinical_queries", f.newQ) {
		t.Error("a kept question was deleted")
	}
	for _, d := range other.oldD {
		if !exists(t, pool, "clinical_decisions", d) {
			t.Fatal("another hospital's decision was deleted")
		}
	}

	pc := mustSweep(t, pool, f.h, "pending_corrections", "delete", 10)
	if pc.Due != 1 || pc.Deleted != 1 {
		t.Fatalf("pending corrections: %+v", pc)
	}
	if exists(t, pool, "feedback_events", f.oldCorr) {
		t.Error("the old waiting correction is still there")
	}
	for what, id := range map[string]uuid.UUID{"job's correction": f.jobCorr, "new correction": f.newCorr,
		"kept record's correction": f.keptRecCorr, "other hospital's": other.oldCorr} {
		if !exists(t, pool, "feedback_events", id) {
			t.Errorf("%s deleted", what)
		}
	}
	for _, typ := range []string{"documents", "audit_log"} {
		if r := mustSweep(t, pool, f.h, typ, "delete", 10); !r.Excluded || r.Deleted != 0 {
			t.Errorf("%s in delete mode: %+v", typ, r)
		}
	}
}

// Least privilege: mhai_retention reads no clinical table itself, and no
// other role may run the sweep or write its runs.
func TestRetentionSweepRoles(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	f := newSweepFixture(t, pool)
	for _, table := range []string{"clinical_queries", "clinical_decisions", "feedback_events", "hga_evaluations", "documents"} {
		err := asRoleIn(ctx, pool, "mhai_retention", f.h, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT 1 FROM `+table+` LIMIT 1`)
			return err
		})
		requireDenied(t, err, "mhai_retention reading "+table)
	}
	for _, role := range []string{"mhai_gateway", "mhai_platform", "mhai_emr_maint", "mhai_jobs"} {
		err := asRoleIn(ctx, pool, role, f.h, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `SELECT mhai_retention_sweep('records', 'report', 10, NULL, NULL)`)
			return err
		})
		requireDenied(t, err, role+" running the sweep")
	}
	err := db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO platform_retention_runs (type, mode, days) VALUES ('records', 'report', 2190)`)
		return err
	})
	requireDenied(t, err, "the platform writing a run")
	// The audit append: its one action, its hospital, no actor.
	err = asRoleIn(ctx, pool, "mhai_retention", f.h, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO audit_log (ts, hospital_id, action, payload, prev_hash, hash)
			VALUES (now(), $1, 'hospital.created', '{}', 'x', 'y')`, f.h)
		return err
	})
	if pgCode(err) != "42501" {
		t.Errorf("another action: %v", err)
	}
}
