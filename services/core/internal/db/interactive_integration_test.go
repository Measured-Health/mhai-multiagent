//go:build integration

package db_test

import (
	"context"
	"errors"
	"slices"
	"sort"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
)

// Migration 00069: interactive consultations (design
// docs/specs/2026-12-01-interactive-consultations-design.md §5, §19; tests
// T2-T8, T20, T29-T32 at the database). Every value is synthetic.

const cafu = "clarify_and_follow_ups"

// ic is a hospital with a clinician, for thread tests.
type ic struct {
	h, by uuid.UUID
}

func newIC(t *testing.T, pool *pgxpool.Pool) ic {
	t.Helper()
	h, _ := seedHospital(t, pool, uniqueCode("IC"))
	return ic{h: h, by: seedClinician(t, pool, h)}
}

// root inserts a turn 0 as core does (as mhai_gateway in the hospital),
// asking for position asked, then marks it completed with an answer as the
// superuser.
func (w ic) root(t *testing.T, pool *pgxpool.Pool, asked string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	id := uuid.New()
	if err := asRoleIn(ctx, pool, "mhai_gateway", w.h, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, category, created_by, interactive)
			VALUES ($1, $2, 'synthetic root question', 'urgent', 'paediatrics', $3, $4)`, id, w.h, w.by, asked)
		return err
	}); err != nil {
		t.Fatalf("root: %v", err)
	}
	w.answer(t, pool, id, "1 second")
	return id
}

// answer completes query id with a decision made ago before now.
func (w ic) answer(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, ago string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO clinical_decisions (id, query_id, hospital_id, hga_decision, created_at)
		VALUES ($1, $2, $3, 'PASS', now() - $4::interval)`, uuid.New(), id, w.h, ago); err != nil {
		t.Fatalf("decision: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET status = 'completed' WHERE id = $1`, id); err != nil {
		t.Fatalf("complete: %v", err)
	}
}

// turn inserts the next turn as mhai_gateway in hospital as, created by by.
func (w ic) turn(ctx context.Context, pool *pgxpool.Pool, as, by, thread, parent uuid.UUID, no int, kind string) (uuid.UUID, error) {
	id := uuid.New()
	err := asRoleIn(ctx, pool, "mhai_gateway", as, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, category, created_by,
			thread_id, turn_no, parent_id, turn_kind, interactive, patient_id)
			VALUES ($1, $2, 'synthetic follow-up', 'routine', 'other', $3, $4, $5, $6, $7, $8, NULL)`,
			id, as, by, thread, no, parent, kind, cafu)
		return err
	})
	return id, err
}

func turnRefused(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23514" && pe.ConstraintName == "clinical_queries_turn_root"
}

// T7, and the position stored on a root: the lowest of what core asks and
// the hospital's (default clarify_and_follow_ups, owner 2 Dec), with the
// hospital's clarification limits.
func TestInteractiveRootDefaults(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	var bad int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM clinical_queries
		WHERE (turn_no = 0 AND (thread_id <> id OR parent_id IS NOT NULL OR turn_kind <> 'question'))
		   OR (status = 'completed' AND outcome IS NULL)`).Scan(&bad); err != nil {
		t.Fatal(err)
	}
	if bad != 0 {
		t.Fatalf("%d rows are not single-question threads", bad)
	}
	w := newIC(t, pool)
	for asked, want := range map[string]string{cafu: cafu, "clarify": "clarify", "shadow": "shadow", "off": "off", "": "off",
		"something": "off"} {
		var got string
		var rounds, items *int16
		id := w.root(t, pool, asked)
		if err := pool.QueryRow(ctx, `SELECT interactive, ic_clarify_rounds, ic_clarify_items FROM clinical_queries WHERE id = $1`, id).
			Scan(&got, &rounds, &items); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("asked %q: stored %q, want %q", asked, got, want)
		}
		if want == "off" && (rounds != nil || items != nil) {
			t.Errorf("asked %q: limits on an off row", asked)
		}
		if want != "off" && (rounds == nil || *rounds != 2 || items == nil || *items != 3) {
			t.Errorf("asked %q: limits %v %v, want 2 3", asked, rounds, items)
		}
	}
}

// T31 and §19.3: a cloud route caps the position at shadow; the policy's
// position caps it; the limits are LEAST(value, ceiling).
func TestInteractiveEffectivePosition(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO hospital_settings (hospital_id, ic_clarify_rounds, ic_clarify_items) VALUES ($1, 3, 2)`,
		w.h); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id, ic_clarify_rounds_max) VALUES ($1, 1)`, w.h); err != nil {
		t.Fatal(err)
	}
	check := func(want string, wantRounds, wantItems int16) {
		t.Helper()
		var got string
		var rounds, items *int16
		id := w.root(t, pool, cafu)
		if err := pool.QueryRow(ctx, `SELECT interactive, ic_clarify_rounds, ic_clarify_items FROM clinical_queries WHERE id = $1`, id).
			Scan(&got, &rounds, &items); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("stored %q, want %q", got, want)
		}
		if want != "off" && (rounds == nil || *rounds != wantRounds || items == nil || *items != wantItems) {
			t.Errorf("limits %v %v, want %d %d", rounds, items, wantRounds, wantItems)
		}
	}
	check(cafu, 1, 2)
	if _, err := pool.Exec(ctx, `UPDATE hospital_model_policy SET cloud_provider = 'openai', agreement_ref = 'DEMO-SYNTHETIC'
		WHERE hospital_id = $1`, w.h); err != nil {
		t.Fatal(err)
	}
	check("shadow", 1, 2)
	if _, err := pool.Exec(ctx, `UPDATE hospital_model_policy SET cloud_provider = NULL, agreement_ref = NULL, interactive = 'clarify'
		WHERE hospital_id = $1`, w.h); err != nil {
		t.Fatal(err)
	}
	check("clarify", 1, 2)

	// What the gateway reads for its own hospital.
	var stored, effective string
	var cloud bool
	var followUps, rounds, items, hours, perHour int16
	var roundsMax *int16
	if err := asRoleIn(ctx, pool, "mhai_gateway", w.h, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT stored, effective, cloud, follow_ups, clarify_rounds, clarify_items, open_hours, turns_per_hour,
			clarify_rounds_max FROM mhai_interactive_settings()`).
			Scan(&stored, &effective, &cloud, &followUps, &rounds, &items, &hours, &perHour, &roundsMax)
	}); err != nil {
		t.Fatal(err)
	}
	if stored != "clarify" || effective != "clarify" || cloud || followUps != 5 || rounds != 1 || items != 2 || hours != 12 ||
		perHour != 30 || roundsMax == nil || *roundsMax != 1 {
		t.Errorf("settings: %s %s %v %d %d %d %d %d %v", stored, effective, cloud, followUps, rounds, items, hours, perHour, roundsMax)
	}
	// A hospital with no rows reads the defaults.
	other := newIC(t, pool)
	if err := asRoleIn(ctx, pool, "mhai_gateway", other.h, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT stored, effective, follow_ups FROM mhai_interactive_settings()`).Scan(&stored, &effective, &followUps)
	}); err != nil {
		t.Fatal(err)
	}
	if stored != cafu || effective != cafu || followUps != 5 {
		t.Errorf("defaults: %s %s %d", stored, effective, followUps)
	}
}

// T3, T4: the lineage trigger.
func TestInteractiveTurnLineage(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)
	root := w.root(t, pool, cafu)

	// T4: the body's urgency and category are ignored; the root's are kept.
	t1, err := w.turn(ctx, pool, w.h, w.by, root, root, 1, "follow_up")
	if err != nil {
		t.Fatalf("first follow-up: %v", err)
	}
	var urgency, category, kind string
	var thread uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT urgency, category, turn_kind, thread_id FROM clinical_queries WHERE id = $1`, t1).
		Scan(&urgency, &category, &kind, &thread); err != nil {
		t.Fatal(err)
	}
	if urgency != "urgent" || category != "paediatrics" || kind != "follow_up" || thread != root {
		t.Errorf("turn copied %s %s %s %s", urgency, category, kind, thread)
	}

	// T3: a running parent; a second live turn.
	if _, err := w.turn(ctx, pool, w.h, w.by, root, t1, 2, "follow_up"); !turnRefused(err) {
		t.Errorf("a turn after a queued one: %v", err)
	}
	if _, err := w.turn(ctx, pool, w.h, w.by, root, root, 2, "follow_up"); !turnRefused(err) {
		t.Errorf("a turn on a parent that isn't the latest: %v", err)
	}
	w.answer(t, pool, t1, "1 second")

	other := seedClinician(t, pool, w.h)
	if _, err := w.turn(ctx, pool, w.h, other, root, t1, 2, "follow_up"); !turnRefused(err) {
		t.Errorf("another clinician's thread: %v", err)
	}
	if _, err := w.turn(ctx, pool, w.h, w.by, root, t1, 3, "follow_up"); !turnRefused(err) {
		t.Errorf("a skipped turn number: %v", err)
	}
	if _, err := w.turn(ctx, pool, w.h, w.by, root, t1, 2, "clarification"); !turnRefused(err) {
		t.Errorf("a clarification for a turn that didn't ask: %v", err)
	}
	// Another hospital's root, named from hospital B.
	b := newIC(t, pool)
	if _, err := w.turn(ctx, pool, b.h, b.by, root, t1, 2, "follow_up"); err == nil {
		t.Error("a turn on another hospital's thread")
	}
	// A root still queued.
	q := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, created_by, interactive)
		VALUES ($1, $2, 'synthetic', 'routine', $3, $4)`, q, w.h, w.by, cafu); err != nil {
		t.Fatal(err)
	}
	if _, err := w.turn(ctx, pool, w.h, w.by, q, q, 1, "follow_up"); !turnRefused(err) {
		t.Errorf("a turn on a root not completed: %v", err)
	}
	// A hospital lowered to clarify takes no follow-up.
	if _, err := pool.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id, interactive) VALUES ($1, 'clarify')`, w.h); err != nil {
		t.Fatal(err)
	}
	if _, err := w.turn(ctx, pool, w.h, w.by, root, t1, 2, "follow_up"); !turnRefused(err) {
		t.Errorf("a follow-up at clarify: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE hospital_model_policy SET interactive = $2 WHERE hospital_id = $1`, w.h, cafu); err != nil {
		t.Fatal(err)
	}
	t2, err := w.turn(ctx, pool, w.h, w.by, root, t1, 2, "follow_up")
	if err != nil {
		t.Fatalf("second follow-up: %v", err)
	}
	// Thread columns never change.
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET turn_no = 5 WHERE id = $1`, t2); err == nil {
		t.Error("a turn number changed")
	}
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET interactive = 'off' WHERE id = $1`, t2); err == nil {
		t.Error("a turn's position changed")
	}
}

// T2, T5, T6, T17 (database part): clarifications and completion.
func TestInteractiveClarifications(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)

	// T5: exact column grants.
	cols := func(role, priv string) []string {
		t.Helper()
		rows, err := pool.Query(ctx, `SELECT column_name FROM information_schema.column_privileges
			WHERE table_name = 'clinical_clarifications' AND grantee = $1 AND privilege_type = $2`, role, priv)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		sort.Strings(got)
		return got
	}
	if got := cols("mhai_worker", "INSERT"); !slices.Equal(got,
		[]string{"catalogue_version", "codes", "hospital_id", "id", "query_id", "rule_ids", "source"}) {
		t.Errorf("worker INSERT columns %v", got)
	}
	if got := cols("mhai_worker", "UPDATE"); len(got) != 0 {
		t.Errorf("worker UPDATE columns %v", got)
	}
	if got := cols("mhai_gateway", "UPDATE"); !slices.Equal(got, []string{"answered_by", "rated_at", "rated_by", "rating"}) {
		t.Errorf("gateway UPDATE columns %v", got)
	}
	if got := cols("mhai_gateway", "INSERT"); len(got) != 0 {
		t.Errorf("gateway INSERT columns %v", got)
	}
	for _, role := range []string{"mhai_gateway", "mhai_worker"} {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM information_schema.role_table_grants
			WHERE table_name = 'clinical_clarifications' AND grantee = $1 AND privilege_type = 'DELETE'`, role).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s may delete clarifications", role)
		}
	}

	// A queued turn, claimed (running) by the worker.
	q := uuid.New()
	if err := asRoleIn(ctx, pool, "mhai_gateway", w.h, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, created_by, interactive)
			VALUES ($1, $2, 'synthetic', 'routine', $3, $4)`, q, w.h, w.by, cafu)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	clar := uuid.New()
	insertClar := func(hospital, query uuid.UUID) error {
		return asRoleIn(ctx, pool, "mhai_worker", hospital, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO clinical_clarifications (id, hospital_id, query_id, codes, catalogue_version, source, rule_ids)
				VALUES ($1, $2, $3, '{weight_kg}', '1.0.0', 'guard', '{paediatric-dose-without-weight}')`, clar, hospital, query)
			return err
		})
	}
	complete := func(outcome string) (int64, error) {
		var n int64
		err := asRoleIn(ctx, pool, "mhai_worker", w.h, func(tx pgx.Tx) error {
			ct, err := tx.Exec(ctx, `UPDATE clinical_queries SET status = 'completed', outcome = $2 WHERE id = $1`, q, outcome)
			n = ct.RowsAffected()
			return err
		})
		return n, err
	}
	// Not running yet: no clarification (only for a turn being run).
	if err := insertClar(w.h, q); err == nil {
		t.Error("a clarification for a turn not running")
	}
	if err := asRoleIn(ctx, pool, "mhai_worker", w.h, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE clinical_queries SET status = 'running' WHERE id = $1`, q)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// needs_info needs its clarification row.
	if _, err := complete("needs_info"); err == nil {
		t.Error("needs_info without a clarification")
	}
	// An answer needs a decision.
	if _, err := complete("answer"); err == nil {
		t.Error("an answer without a decision")
	}
	// Another hospital's worker can't write it.
	b := newIC(t, pool)
	if err := insertClar(b.h, q); err == nil {
		t.Error("a clarification from another hospital")
	}
	// Free text is impossible: a code with a space is refused.
	if err := asRoleIn(ctx, pool, "mhai_worker", w.h, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO clinical_clarifications (id, hospital_id, query_id, codes, catalogue_version, source)
			VALUES ($1, $2, $3, '{"give amoxicillin now"}', '1.0.0', 'model')`, uuid.New(), w.h, q)
		return err
	}); err == nil {
		t.Error("a free-text code was stored")
	}
	if err := insertClar(w.h, q); err != nil {
		t.Fatalf("clarification: %v", err)
	}
	if n, err := complete("needs_info"); err != nil || n != 1 {
		t.Fatalf("needs_info: %d %v", n, err)
	}
	// T6: a second completion (a claim that lost the row) writes nothing.
	if n, err := complete("answer"); err != nil || n != 0 {
		t.Errorf("a completed row was written again: %d %v", n, err)
	}

	// T2: nothing without a hospital, nothing of another hospital.
	for _, h := range []*uuid.UUID{nil, &b.h} {
		for _, role := range []string{"mhai_gateway", "mhai_worker"} {
			var n int
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+role); err != nil {
				t.Fatal(err)
			}
			if h != nil {
				if _, err := tx.Exec(ctx, `SELECT set_config('mhai.hospital_id', $1, true)`, h.String()); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM clinical_clarifications WHERE id = $1`, clar).Scan(&n); err != nil {
				t.Fatal(err)
			}
			_ = tx.Rollback(ctx)
			if n != 0 {
				t.Errorf("%s (hospital %v) sees the clarification", role, h)
			}
		}
	}

	// The answer: a clarification turn, recorded once; rating by the gateway.
	ans, err := w.turn(ctx, pool, w.h, w.by, q, q, 1, "clarification")
	if err != nil {
		t.Fatalf("clarification turn: %v", err)
	}
	if err := asRoleIn(ctx, pool, "mhai_gateway", w.h, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE clinical_clarifications SET answered_by = $2, rating = 'needed', rated_by = $3, rated_at = now()
			WHERE id = $1`, clar, ans, w.by)
		return err
	}); err != nil {
		t.Fatalf("answer and rate: %v", err)
	}
	if err := asRoleIn(ctx, pool, "mhai_gateway", w.h, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE clinical_clarifications SET answered_by = $2 WHERE id = $1`, clar, q)
		return err
	}); err == nil {
		t.Error("answered_by changed")
	}

	// Only a row at clarify or above, with rounds allowed, ends needs_info:
	// never off, never shadow (every cloud-routed hospital), never 0 rounds.
	shadowH := newIC(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id, interactive) VALUES ($1, 'shadow')`, shadowH.h); err != nil {
		t.Fatal(err)
	}
	noRounds := newIC(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO hospital_settings (hospital_id, ic_clarify_rounds) VALUES ($1, 0)`, noRounds.h); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		w     ic
		asked string
	}{"off": {w, "off"}, "shadow": {shadowH, cafu}, "no rounds": {noRounds, cafu}} {
		id := uuid.New()
		if _, err := pool.Exec(ctx, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, created_by, interactive, status)
			VALUES ($1, $2, 'synthetic', 'routine', $3, $4, 'running')`, id, c.w.h, c.w.by, c.asked); err != nil {
			t.Fatal(err)
		}
		if err := asRoleIn(ctx, pool, "mhai_worker", c.w.h, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO clinical_clarifications (id, hospital_id, query_id, codes, catalogue_version, source)
				VALUES ($1, $2, $3, '{weight_kg}', '1.0.0', 'guard')`, uuid.New(), c.w.h, id)
			return err
		}); err == nil {
			t.Errorf("%s: a clarification was recorded", name)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO clinical_clarifications (id, hospital_id, query_id, codes, catalogue_version, source)
			VALUES ($1, $2, $3, '{weight_kg}', '1.0.0', 'guard')`, uuid.New(), c.w.h, id); err != nil {
			t.Fatal(err)
		}
		if err := asRoleIn(ctx, pool, "mhai_worker", c.w.h, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `UPDATE clinical_queries SET status = 'completed', outcome = 'needs_info' WHERE id = $1`, id)
			return err
		}); err == nil {
			t.Errorf("%s: the row ended needs_info", name)
		}
	}
}

// T32, T29 (database part): who can change the position and ceilings.
func TestInteractiveSwitchOffAndGrants(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w, other := newIC(t, pool), newIC(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id) VALUES ($1)`, other.h); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE hospital_model_policy SET interactive = 'clarify_and_follow_ups'`,
		`UPDATE hospital_model_policy SET ic_follow_ups_max = 10`,
		`INSERT INTO hospital_model_policy (hospital_id, interactive) VALUES ('` + w.h.String() + `', 'off')`,
	} {
		err := asRoleIn(ctx, pool, "mhai_gateway", w.h, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, q)
			return err
		})
		requireDenied(t, err, q)
	}
	// The switch-off: no row yet, then a row; returns the old position.
	for _, want := range []string{cafu, "off"} {
		var old string
		if err := asRoleIn(ctx, pool, "mhai_gateway", w.h, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT mhai_interactive_off($1)`, w.by).Scan(&old)
		}); err != nil {
			t.Fatalf("switch off: %v", err)
		}
		if old != want {
			t.Errorf("old position %q, want %q", old, want)
		}
	}
	var pos string
	if err := pool.QueryRow(ctx, `SELECT interactive FROM hospital_model_policy WHERE hospital_id = $1`, w.h).Scan(&pos); err != nil {
		t.Fatal(err)
	}
	if pos != "off" {
		t.Errorf("position %q after switch-off", pos)
	}
	if err := pool.QueryRow(ctx, `SELECT interactive FROM hospital_model_policy WHERE hospital_id = $1`, other.h).Scan(&pos); err != nil {
		t.Fatal(err)
	}
	if pos != cafu {
		t.Errorf("another hospital's position changed to %q", pos)
	}
	// A root asked for on is stored off now.
	id := w.root(t, pool, cafu)
	if err := pool.QueryRow(ctx, `SELECT interactive FROM clinical_queries WHERE id = $1`, id).Scan(&pos); err != nil {
		t.Fatal(err)
	}
	if pos != "off" {
		t.Errorf("a switched-off hospital's question stored %q", pos)
	}
	// The platform role may set the position, ceilings and limits.
	if _, err := asPlatform(ctx, pool, `UPDATE hospital_model_policy SET interactive = 'shadow', ic_follow_ups_max = 3
		WHERE hospital_id = $1`, w.h); err != nil {
		t.Errorf("platform position: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO hospital_settings (hospital_id) VALUES ($1) ON CONFLICT DO NOTHING`, w.h); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := pool.QueryRow(ctx, `SELECT version FROM hospital_settings WHERE hospital_id = $1`, w.h).Scan(&version); err != nil {
		t.Fatal(err)
	}
	var set bool
	if err := asPlatformTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT mhai_platform_set_interactive_limits($1, $2, 1::smallint, NULL, NULL, NULL, NULL, NULL)`,
			w.h, version).Scan(&set)
	}); err != nil || !set {
		t.Errorf("platform limits: %v %v", set, err)
	}
	// A stale version changes nothing.
	if err := asPlatformTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT mhai_platform_set_interactive_limits($1, $2, 3::smallint, NULL, NULL, NULL, NULL, NULL)`,
			w.h, version).Scan(&set)
	}); err != nil || set {
		t.Errorf("stale platform limits: %v %v", set, err)
	}
	// The platform role holds nothing on hospital_settings itself.
	if _, err := asPlatform(ctx, pool, `UPDATE hospital_settings SET idle_timeout_minutes = 120 WHERE hospital_id = $1`, w.h); err == nil {
		t.Error("the platform role changed a hospital's idle timeout")
	}
	// Values outside the lists are refused.
	if _, err := pool.Exec(ctx, `UPDATE hospital_settings SET ic_follow_ups = 4 WHERE hospital_id = $1`, w.h); err == nil {
		t.Error("a follow-up limit outside the list")
	}
	if _, err := pool.Exec(ctx, `UPDATE hospital_model_policy SET ic_open_hours_max = 6 WHERE hospital_id = $1`, w.h); err == nil {
		t.Error("an open-hours ceiling outside the list")
	}
}

// T8: excluding the patient unlinks every turn of the thread.
func TestInteractivePatientExclusionUnlinksTurns(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)
	pat := seedLonePatient(t, pool, w.h)
	root := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, created_by, interactive, patient_id)
		VALUES ($1, $2, 'synthetic', 'routine', $3, $4, $5)`, root, w.h, w.by, cafu, pat); err != nil {
		t.Fatal(err)
	}
	w.answer(t, pool, root, "1 second")
	t1, err := w.turn(ctx, pool, w.h, w.by, root, root, 1, "follow_up")
	if err != nil {
		t.Fatal(err)
	}
	w.answer(t, pool, t1, "1 second")
	var linkedFlag bool
	if err := pool.QueryRow(ctx, `SELECT patient_linked FROM clinical_queries WHERE id = $1`, t1).Scan(&linkedFlag); err != nil || !linkedFlag {
		t.Fatalf("turn patient_linked %v %v", linkedFlag, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET patient_linked = false WHERE id = $1`, root); err == nil {
		t.Error("patient_linked changed")
	}
	var got *uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT patient_id FROM clinical_queries WHERE id = $1`, t1).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != pat {
		t.Fatalf("turn patient %v, want the root's", got)
	}
	if _, err := pool.Exec(ctx, `UPDATE emr.patients SET status = 'excluded', excluded_at = now(), exclude_reason = 'objection'
		WHERE id = $1`, pat); err != nil {
		t.Fatal(err)
	}
	var linked int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM clinical_queries WHERE thread_id = $1 AND patient_id IS NOT NULL`, root).
		Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != 0 {
		t.Errorf("%d turns still name the excluded patient", linked)
	}
	// The consultation takes no more turns, even though no row names the
	// patient any more (design §12).
	_, err = w.turn(ctx, pool, w.h, w.by, root, t1, 2, "follow_up")
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "23514" || pe.ConstraintName != "clinical_queries_turn_patient" {
		t.Errorf("a turn after the patient was excluded: %v", err)
	}
	// A consultation that never named a patient is unaffected.
	other := w.root(t, pool, cafu)
	if _, err := w.turn(ctx, pool, w.h, w.by, other, other, 1, "follow_up"); err != nil {
		t.Errorf("a turn of a consultation with no patient: %v", err)
	}
}

// thread makes a thread of n turns (root plus follow-ups), every turn
// answered ago before now.
func (w ic) thread(t *testing.T, pool *pgxpool.Pool, n int, ago string) []uuid.UUID {
	t.Helper()
	ctx := context.Background()
	root := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, created_by, interactive)
		VALUES ($1, $2, 'synthetic', 'routine', $3, $4)`, root, w.h, w.by, cafu); err != nil {
		t.Fatal(err)
	}
	w.answer(t, pool, root, ago)
	ids := []uuid.UUID{root}
	for i := 1; i < n; i++ {
		id, err := w.turn(ctx, pool, w.h, w.by, root, ids[i-1], i, "follow_up")
		if err != nil {
			t.Fatalf("turn %d: %v", i, err)
		}
		w.answer(t, pool, id, ago)
		ids = append(ids, id)
	}
	return ids
}

// T20: retention by thread.
func TestInteractiveRetentionByThread(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)
	const old = "2200 days"
	one := w.thread(t, pool, 1, old)
	three := w.thread(t, pool, 3, old)
	seven := w.thread(t, pool, 7, old)
	// A thread with feedback on turn 2 only: kept.
	kept := w.thread(t, pool, 3, old)
	seedCorrection(t, pool, w.h, kept[1], w.by)
	// A thread whose newest turn is recent: not past.
	recent := w.thread(t, pool, 2, old)
	newest, err := w.turn(ctx, pool, w.h, w.by, recent[0], recent[1], 2, "follow_up")
	if err != nil {
		t.Fatal(err)
	}
	w.answer(t, pool, newest, "1 day")
	// A thread whose last turn asked for details (a clarification row, old).
	clar := w.thread(t, pool, 2, old)
	ask, err := w.turn(ctx, pool, w.h, w.by, clar[0], clar[1], 2, "follow_up")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO clinical_clarifications (id, hospital_id, query_id, codes, catalogue_version, source, created_at)
		VALUES ($1, $2, $3, '{weight_kg}', '1.0.0', 'guard', now() - $4::interval)`, uuid.New(), w.h, ask, old); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET status = 'completed', outcome = 'needs_info' WHERE id = $1`, ask); err != nil {
		t.Fatal(err)
	}
	// A thread whose newest answer is old but with a turn still queued: kept.
	live := w.thread(t, pool, 2, old)
	if _, err := w.turn(ctx, pool, w.h, w.by, live[0], live[1], 2, "follow_up"); err != nil {
		t.Fatal(err)
	}
	// Another hospital's old thread: untouched.
	b := newIC(t, pool)
	theirs := b.thread(t, pool, 3, old)

	var before int64
	if err := asPlatformTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT mhai_retention_preview('records', 2190)`).Scan(&before)
	}); err != nil {
		t.Fatalf("preview: %v", err)
	}

	rep := mustSweep(t, pool, w.h, "records", "report", 10000)
	if rep.Due != 4 || rep.KeptReferenced != 2 {
		t.Fatalf("report: due %d kept %d, want 4 2", rep.Due, rep.KeptReferenced)
	}
	del := mustSweep(t, pool, w.h, "records", "delete", 10000)
	if del.Deleted != 4 {
		t.Fatalf("deleted %d threads, want 4", del.Deleted)
	}
	count := func(ids []uuid.UUID) int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM clinical_queries WHERE id = ANY($1)`, ids).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for name, ids := range map[string][]uuid.UUID{"one": one, "three": three, "seven": seven, "clarified": append(clar, ask)} {
		if n := count(ids); n != 0 {
			t.Errorf("thread %s: %d turns left", name, n)
		}
	}
	if n := count(live); n != 2 {
		t.Errorf("thread with a live turn: %d answered turns left, want 2", n)
	}
	if n := count(kept); n != 3 {
		t.Errorf("kept thread: %d turns, want 3", n)
	}
	if n := count(append(recent, newest)); n != 3 {
		t.Errorf("recent thread: %d turns, want 3", n)
	}
	if n := count(theirs); n != 3 {
		t.Errorf("another hospital's thread: %d turns, want 3", n)
	}
	var orphans int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM clinical_decisions d WHERE d.hospital_id = $1
			AND NOT EXISTS (SELECT 1 FROM clinical_queries q WHERE q.id = d.query_id))
		+ (SELECT count(*) FROM hga_evaluations g WHERE g.hospital_id = $1
			AND NOT EXISTS (SELECT 1 FROM clinical_queries q WHERE q.id = g.query_id))
		+ (SELECT count(*) FROM clinical_clarifications c WHERE c.hospital_id = $1)`, w.h).Scan(&orphans); err != nil {
		t.Fatal(err)
	}
	if orphans != 0 {
		t.Errorf("%d rows outlived their thread", orphans)
	}
	var after int64
	if err := asPlatformTx(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT mhai_retention_preview('records', 2190)`).Scan(&after)
	}); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if before-after != 4 {
		t.Errorf("preview fell by %d, want 4 (one per thread)", before-after)
	}
}

// T7: 00069 backfills existing rows as single-question threads, goes down
// cleanly while no thread has a turn, and up again.
func TestMigration00069BackfillDownUp(t *testing.T) {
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
	if err := db.MigrateDownTo(ctx, pg.URL, 68); err != nil {
		t.Fatalf("down to 68: %v", err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM pg_proc WHERE proname LIKE 'mhai_interactive%' OR proname IN ('mhai_query_lineage',
			'mhai_query_lineage_fixed', 'mhai_clarification_answered', 'mhai_query_outcome_default', 'mhai_retention_threads'))
		+ (SELECT count(*) FROM information_schema.columns WHERE table_name IN ('clinical_queries', 'hospital_settings',
			'hospital_model_policy', 'feedback_buffer')
			AND (column_name IN ('thread_id', 'turn_no', 'parent_id', 'turn_kind', 'interactive', 'outcome') OR column_name LIKE 'ic\_%'))
		+ (SELECT count(*) FROM pg_tables WHERE tablename = 'clinical_clarifications')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("after down: %d objects left", left)
	}
	// Rows made before the migration.
	h := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO hospitals (id, name, short_code, status, time_zone)
		VALUES ($1, 'Synthetic Hospital', $2, 'active', 'Africa/Lagos')`, h, uniqueCode("BF")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id) VALUES ($1)`, h); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 25; i++ {
		status := "queued"
		if i%2 == 0 {
			status = "completed"
		}
		if _, err := pool.Exec(ctx, `INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency, status)
			VALUES ($1, $2, 'synthetic', 'routine', $3)`, uuid.New(), h, status); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.MigrateUp(ctx, pg.URL); err != nil {
		t.Fatalf("up again: %v", err)
	}
	var bad, completed int
	if err := pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE thread_id <> id OR turn_no <> 0 OR turn_kind <> 'question'
			OR parent_id IS NOT NULL OR (status = 'completed') <> (outcome IS NOT DISTINCT FROM 'answer')),
		count(*) FILTER (WHERE status = 'completed') FROM clinical_queries WHERE hospital_id = $1`, h).Scan(&bad, &completed); err != nil {
		t.Fatal(err)
	}
	if bad != 0 || completed != 13 {
		t.Errorf("backfill: %d bad rows, %d completed", bad, completed)
	}
	// Owner, 2 Dec: an existing policy row is on by default.
	var pos string
	if err := pool.QueryRow(ctx, `SELECT interactive FROM hospital_model_policy WHERE hospital_id = $1`, h).Scan(&pos); err != nil {
		t.Fatal(err)
	}
	if pos != cafu {
		t.Errorf("existing hospital's position %q, want %q", pos, cafu)
	}
}

// The platform's retry never re-runs a turn that a later turn followed.
func TestInteractiveRequeueOnlyLatest(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w := newIC(t, pool)
	root := w.root(t, pool, cafu)
	t1, err := w.turn(ctx, pool, w.h, w.by, root, root, 1, "follow_up")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE clinical_queries SET status = 'failed', error = 'unavailable' WHERE id = $1`, t1); err != nil {
		t.Fatal(err)
	}
	if _, err := w.turn(ctx, pool, w.h, w.by, root, t1, 2, "follow_up"); err != nil {
		t.Fatal(err)
	}
	err = db.WithJobs(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE clinical_queries SET status = 'queued', retry_count = retry_count + 1 WHERE id = $1`, t1)
		return err
	})
	if !turnRefused(err) {
		t.Errorf("an earlier turn went back to the queue: %v", err)
	}
}
