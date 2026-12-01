//go:build integration

package db_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
)

// Migration 00068: the pipeline's progress columns (a closed set of steps
// and claim counts, written by the worker only) and mhai_queue_ahead (0 to
// 3 questions ahead of the caller's own queued question, across every
// hospital's queue, never an id). Every row here is synthetic. A database
// of its own, so other tests' queued rows don't move the counts.

func queueAhead(t *testing.T, pool *pgxpool.Pool, hospital, query uuid.UUID) *int {
	t.Helper()
	ctx := context.Background()
	var n *int
	err := asRoleIn(ctx, pool, "mhai_gateway", hospital, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT mhai_queue_ahead($1)`, query).Scan(&n)
	})
	if err != nil {
		t.Fatalf("mhai_queue_ahead: %v", err)
	}
	return n
}

func queryAt(t *testing.T, pool *pgxpool.Pool, hospital uuid.UUID, status string, created time.Time) uuid.UUID {
	t.Helper()
	q := uuid.New()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, status, created_at, deadline_at)
		 VALUES ($1, $2, 'synthetic question', 'routine', $3, $4::timestamptz, $4::timestamptz + interval '10 minutes')`,
		q, hospital, status, created); err != nil {
		t.Fatalf("seed query: %v", err)
	}
	return q
}

func TestQueueAhead(t *testing.T) {
	pg := testutil.StartPostgres(t)
	ctx := context.Background()
	if err := db.MigrateUp(ctx, pg.URL); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, pg.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	// seedHospital's own query is queued now: park it.
	a, qa0 := seedHospital(t, pool, uniqueCode("QA"))
	b, qb0 := seedHospital(t, pool, uniqueCode("QB"))
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET status = 'completed' WHERE id IN ($1, $2)`, qa0, qb0); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	mine := queryAt(t, pool, a, "queued", now.Add(-time.Minute))
	if n := queueAhead(t, pool, a, mine); n == nil || *n != 0 {
		t.Fatalf("alone: %v", n)
	}
	// Another hospital's running question and an earlier queued one count;
	// a later one, a finished one and one past its deadline don't.
	queryAt(t, pool, b, "running", now.Add(-30*time.Second))
	queryAt(t, pool, b, "queued", now.Add(-2*time.Minute))
	later := queryAt(t, pool, b, "queued", now)
	queryAt(t, pool, b, "completed", now.Add(-3*time.Minute))
	stale := queryAt(t, pool, b, "queued", now.Add(-3*time.Minute))
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET deadline_at = now() - interval '1 second' WHERE id = $1`, stale); err != nil {
		t.Fatal(err)
	}
	if n := queueAhead(t, pool, a, mine); n == nil || *n != 2 {
		t.Fatalf("two ahead: %v", n)
	}
	// It stops at 3.
	for i := 0; i < 5; i++ {
		queryAt(t, pool, a, "queued", now.Add(-time.Duration(10+i)*time.Minute/2))
	}
	if n := queueAhead(t, pool, a, mine); n == nil || *n != 3 {
		t.Fatalf("capped: %v", n)
	}
	// Another hospital's id, an unknown id, and a question not queued: null.
	if n := queueAhead(t, pool, a, later); n != nil {
		t.Errorf("another hospital's question: %v", *n)
	}
	if n := queueAhead(t, pool, a, uuid.New()); n != nil {
		t.Errorf("unknown id: %v", *n)
	}
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET status = 'running' WHERE id = $1`, mine); err != nil {
		t.Fatal(err)
	}
	if n := queueAhead(t, pool, a, mine); n != nil {
		t.Errorf("running: %v", *n)
	}
	// No hospital set: null.
	err = asRoleTx(ctx, pool, "mhai_gateway", func(tx pgx.Tx) error {
		var n *int
		if err := tx.QueryRow(ctx, `SELECT mhai_queue_ahead($1)`, later).Scan(&n); err != nil {
			return err
		}
		if n != nil {
			t.Errorf("no hospital: %v", *n)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Only the gateway may call it; nobody may act as its owner.
	for _, role := range []string{"mhai_worker", "mhai_platform", "mhai_jobs", "mhai_auth"} {
		requireDenied(t, asRole(ctx, pool, role, `SELECT mhai_queue_ahead('`+mine.String()+`')`), role)
	}
	var members int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_auth_members m JOIN pg_roles r ON r.oid = m.roleid
		WHERE r.rolname = 'mhai_queue_reader'`).Scan(&members); err != nil || members != 0 {
		t.Fatalf("mhai_queue_reader members: %d %v", members, err)
	}
	// The reader role sees no question text.
	requireDenied(t, asRole(ctx, pool, "mhai_queue_reader", `SELECT clinical_question FROM clinical_queries`), "reader question")
}

// The worker writes the progress columns, only from the closed set, and
// the gateway can't; a status or attempts move clears them.
func TestQueryProgressColumns(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	h, q := seedHospital(t, pool, uniqueCode("QP"))
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET status = 'running', attempts = 1 WHERE id = $1`, q); err != nil {
		t.Fatal(err)
	}
	write := func(role, set string) error {
		return asRoleIn(ctx, pool, role, h, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE clinical_queries SET `+set+` WHERE id = $1`, q)
			return err
		})
	}
	if err := write("mhai_worker", `progress_step = 'checking_claims', progress_done = 2, progress_total = 7`); err != nil {
		t.Fatalf("worker write: %v", err)
	}
	requireDenied(t, write("mhai_gateway", `progress_step = 'writing'`), "gateway write")
	for _, bad := range []string{
		`progress_step = 'Synthetic draft sentence.'`,
		`progress_step = 'finishing', progress_done = 0, progress_total = 1`,
		`progress_done = 8`,
	} {
		if err := write("mhai_worker", bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	var step *string
	read := func() {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT progress_step FROM clinical_queries WHERE id = $1`, q).Scan(&step); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if step == nil || *step != "checking_claims" {
		t.Fatalf("step %v", step)
	}
	// A re-claim (attempts up) clears it.
	if err := write("mhai_worker", `attempts = attempts + 1`); err != nil {
		t.Fatal(err)
	}
	read()
	if step != nil {
		t.Fatalf("after re-claim: %s", *step)
	}
	// Another hospital's worker transaction sees and changes nothing.
	other, _ := seedHospital(t, pool, uniqueCode("QO"))
	var n int64
	err := asRoleIn(ctx, pool, "mhai_worker", other, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE clinical_queries SET progress_step = 'writing' WHERE id = $1`, q)
		n = tag.RowsAffected()
		return err
	})
	if err != nil || n != 0 {
		t.Fatalf("other hospital's worker: %d %v", n, err)
	}
}

// 00068 goes down cleanly and up again.
func TestMigration00068DownUp(t *testing.T) {
	pg := testutil.StartPostgres(t)
	ctx := context.Background()
	if err := db.MigrateUp(ctx, pg.URL); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Open(ctx, pg.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.MigrateDownTo(ctx, pg.URL, 66); err != nil {
		t.Fatalf("down to 66: %v", err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM pg_proc WHERE proname IN ('mhai_queue_ahead', 'mhai_query_progress_reset'))
		+ (SELECT count(*) FROM information_schema.columns WHERE table_name = 'clinical_queries' AND column_name LIKE 'progress\_%')
		+ (SELECT count(*) FROM pg_policies WHERE policyname = 'queue_read')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("after down: %d objects left", left)
	}
	if err := db.MigrateUp(ctx, pg.URL); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
