//go:build integration

package db_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pressly/goose/v3"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
)

// One migrated server is shared by the behaviour tests; each test seeds its
// own hospitals, so they don't see each other's rows.
var (
	sharedPG   *testutil.PG
	sharedPool *pgxpool.Pool
)

func TestMain(m *testing.M) {
	ctx := context.Background()
	pg, stop, err := testutil.NewPostgres(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start postgres:", err)
		os.Exit(1)
	}
	code := func() int {
		defer stop()
		if err := db.MigrateUp(ctx, pg.URL); err != nil {
			fmt.Fprintln(os.Stderr, "migrate up:", err)
			return 1
		}
		pool, err := db.Open(ctx, pg.URL)
		if err != nil {
			fmt.Fprintln(os.Stderr, "open:", err)
			return 1
		}
		defer pool.Close()
		sharedPG, sharedPool = pg, pool
		return m.Run()
	}()
	os.Exit(code)
}

func shared(t *testing.T) (*testutil.PG, *pgxpool.Pool) {
	t.Helper()
	return sharedPG, sharedPool
}

const permissionDenied = "42501"

func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func requireDenied(t *testing.T, err error, what string) {
	t.Helper()
	if pgCode(err) != permissionDenied {
		t.Fatalf("%s: want permission denied (42501), got %v", what, err)
	}
}

// seedHospital inserts a hospital and one clinical query for it, as superuser.
func seedHospital(t *testing.T, pool *pgxpool.Pool, code string) (hospitalID, queryID uuid.UUID) {
	t.Helper()
	ctx := context.Background()
	hospitalID, queryID = uuid.New(), uuid.New()
	if _, err := pool.Exec(ctx,
		`INSERT INTO hospitals (id, name, short_code, status, time_zone) VALUES ($1, $2, $3, 'active', 'Africa/Lagos')`,
		hospitalID, "Synthetic Hospital "+code, code); err != nil {
		t.Fatalf("seed hospital: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency) VALUES ($1, $2, 'synthetic question', 'routine')`,
		queryID, hospitalID); err != nil {
		t.Fatalf("seed query: %v", err)
	}
	return hospitalID, queryID
}

func uniqueCode(prefix string) string {
	return prefix + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
}

func TestMigrateUpFromEmpty(t *testing.T) {
	pg := testutil.StartPostgres(t)
	ctx := context.Background()
	if err := db.MigrateUp(ctx, pg.URL); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	// A second run is a no-op.
	if err := db.MigrateUp(ctx, pg.URL); err != nil {
		t.Fatalf("migrate up again: %v", err)
	}
	st, err := db.Status(ctx, pg.URL)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	want := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33, 35, 36, 37, 38, 39, 40, 41, 42, 43, 44, 45, 46, 47, 48, 49, 50, 52, 53, 54, 55, 56, 57, 58, 59, 60, 61, 62, 63, 64, 65, 66, 67, 68, 69, 70, 71}
	if len(st) != len(want) {
		t.Fatalf("want %d migrations, got %d", len(want), len(st))
	}
	for i, s := range st {
		if s.Source.Version != want[i] || s.State != goose.StateApplied {
			t.Fatalf("migration %d: version %d state %s", i, s.Source.Version, s.State)
		}
	}
	// Down to empty and back up again.
	if err := db.MigrateDownTo(ctx, pg.URL, 0); err != nil {
		t.Fatalf("migrate down: %v", err)
	}
	if err := db.MigrateUp(ctx, pg.URL); err != nil {
		t.Fatalf("migrate up after down: %v", err)
	}
}

func TestAppRolesAreNotOwnersAndCannotBypassRLS(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	rows, err := pool.Query(ctx,
		`SELECT rolname, rolsuper, rolbypassrls, rolcanlogin FROM pg_roles
		 WHERE rolname IN ('mhai_gateway','mhai_platform','mhai_auth','mhai_worker','mhai_migrate','mhai_app','mhai_provision','mhai_jobs','mhai_worker_app','mhai_audit_drain','mhai_health_reader','mhai_jobs_reader','mhai_guardrail_reader','mhai_analytics_job','mhai_analytics_reader','mhai_queue_reader')`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for rows.Next() {
		var name string
		var super, bypass, login bool
		if err := rows.Scan(&name, &super, &bypass, &login); err != nil {
			t.Fatal(err)
		}
		seen[name] = true
		if super || bypass || login {
			t.Errorf("%s: super=%v bypassrls=%v login=%v, want all false", name, super, bypass, login)
		}
	}
	if len(seen) != 16 {
		t.Fatalf("roles found: %v", seen)
	}

	// Every table and view is owned by mhai_migrate; every table with
	// hospital_id has RLS enabled and forced. (platform_users is a
	// security_invoker view, so the users policies apply through it.)
	rows, err = pool.Query(ctx, `
		SELECT c.relname, pg_get_userbyid(c.relowner), c.relrowsecurity, c.relforcerowsecurity,
		       c.relkind = 'r' AND EXISTS (SELECT 1 FROM pg_attribute a WHERE a.attrelid = c.oid AND a.attname = 'hospital_id' AND NOT a.attisdropped)
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r','v') AND c.relname <> 'goose_db_version'`)
	if err != nil {
		t.Fatal(err)
	}
	tables := 0
	for rows.Next() {
		var name, owner string
		var rls, force, hasHospital bool
		if err := rows.Scan(&name, &owner, &rls, &force, &hasHospital); err != nil {
			t.Fatal(err)
		}
		tables++
		if owner != "mhai_migrate" {
			t.Errorf("%s owned by %s, want mhai_migrate", name, owner)
		}
		if hasHospital && (!rls || !force) {
			t.Errorf("%s has hospital_id but rls=%v force=%v", name, rls, force)
		}
	}
	if tables < 18 {
		t.Fatalf("only %d tables and views found", tables)
	}
}

func TestRLSHidesOtherHospital(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	a, qa := seedHospital(t, pool, uniqueCode("A"))
	b, qb := seedHospital(t, pool, uniqueCode("B"))

	err := db.WithHospital(ctx, pool, a, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM clinical_queries`).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("hospital A sees %d queries, want 1", n)
		}
		var found int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM clinical_queries WHERE id = $1`, qb).Scan(&found); err != nil {
			return err
		}
		if found != 0 {
			t.Errorf("hospital A found hospital B's query")
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM clinical_queries WHERE id = $1`, qa).Scan(&found); err != nil {
			return err
		}
		if found != 1 {
			t.Errorf("hospital A can't find its own query")
		}
		// An update aimed at B's row touches nothing.
		tag, err := tx.Exec(ctx, `UPDATE clinical_queries SET published_at = now() WHERE id = $1`, qb)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 0 {
			t.Errorf("update of B's query affected %d rows", tag.RowsAffected())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithHospital: %v", err)
	}

	// Writing a row for another hospital is refused by the policy.
	err = db.WithHospital(ctx, pool, a, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO clinical_queries (id, hospital_id, clinical_question, urgency) VALUES ($1, $2, 'x', 'routine')`,
			uuid.New(), b)
		return err
	})
	if pgCode(err) != "42501" {
		t.Fatalf("insert for other hospital: want RLS violation (42501), got %v", err)
	}
}

func TestRLSWithoutHospitalSeesNothing(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	a, qa := seedHospital(t, pool, uniqueCode("A"))
	seedHospital(t, pool, uniqueCode("B"))
	// A feedback row, so feedback_events is checked with a row to hide.
	fb := seedClinician(t, pool, a)
	seedCorrection(t, pool, a, qa, fb)
	// A job row, so jobs is checked with a row to hide.
	seedJob(t, pool, a, fb, "queued")
	// An approved correction in the buffer, so feedback_buffer has a row to hide.
	bufferedID := seedApproved(t, pool, a)
	if _, err := pool.Exec(ctx, bufferInsertSQL, a, bufferedID); err != nil {
		t.Fatal(err)
	}
	// A finished verify run, so audit_verify_runs has a row to hide.
	if _, err := pool.Exec(ctx, `INSERT INTO audit_verify_runs (state, finished_at, error_code) VALUES ('error', now(), 'timed_out')`); err != nil {
		t.Fatal(err)
	}
	// An EMR connection with credential metadata, a sync run and an error
	// (00020), so the EMR tables have rows to hide.
	conn := seedConn(t, pool, a)
	if _, err := pool.Exec(ctx, `INSERT INTO emr.credentials (connection_id, hospital_id, field, set_at, secret_version, origin)
		VALUES ($1, $2, 'private_key', now(), 'v1', '{https://fhir.example.org:443}')`, conn, a); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO emr.sync_runs (hospital_id, connection_id, ok, records, outcome) VALUES ($1, $2, true, 1, 'ok')`, a, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO emr.connection_errors (hospital_id, connection_id, code) VALUES ($1, $2, 'unreachable')`, a, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO emr.sync_state (connection_id, hospital_id) VALUES ($1, $2)`, conn, a); err != nil {
		t.Fatal(err)
	}
	emrTables := []string{"emr_connections", "emr.credentials", "emr.sync_runs", "emr.connection_errors", "emr.sync_state",
		"emr_rule_set_activation"}
	if _, err := pool.Exec(ctx, `INSERT INTO emr_rule_set_activation (hospital_id, version, sha256) VALUES ($1, '1', $2)`,
		a, emrSHA[:]); err != nil {
		t.Fatal(err)
	}
	// The canonical model (00023): a patient with an observation, a second
	// patient and a match, so its tables have rows to hide. The gateway
	// reads the alert tables under RLS; the rest it can't read at all.
	pat := seedPatient(t, pool, a, conn, "p-rls", "MRN-RLS")
	obs := seedObservation(t, pool, a, conn, pat, "p-rls")
	seedMatch(t, pool, a, pat, seedPatient(t, pool, a, conn, "p-rls-2", "MRN-RLS"))
	// Findings and a breaker trip (00027), so they have rows to hide.
	seedFinding(t, pool, a, pat, obs, "rls")
	if _, err := pool.Exec(ctx, `INSERT INTO emr.breaker_trips (hospital_id, connection_id, severity, window_start, window_count, baseline)
		VALUES ($1, $2, 'critical', now(), 11, 0)`, a, conn); err != nil {
		t.Fatal(err)
	}
	// 00029: the gateway reads the finding and match columns an alert or a
	// match card shows, under RLS.
	emrGatewayReads := []string{"emr.patients", "emr.observations", "emr.medications", "emr.encounters", "emr.units",
		"emr.possible_matches", "emr.findings"}
	emrHidden := []string{"emr.raw_records", "emr.patient_links", "emr.merges", "emr.unmapped_codes", "emr.breaker_trips",
		"emr_consumed"}
	// What core's consumer acted on (00031), so it has a row to hide.
	if _, err := pool.Exec(ctx, `INSERT INTO emr_consumed (hospital_id, kind, ref_id, status, outcome)
		VALUES ($1, 'finding', gen_random_uuid(), 'open', 'raised')`, a); err != nil {
		t.Fatal(err)
	}
	// Alerts, their settings and deliveries (00029), so they have rows to
	// hide from the gateway with no hospital set.
	alertClin := seedClinician(t, pool, a)
	for _, q := range []string{`INSERT INTO alert_settings (hospital_id) VALUES ($1)`,
		`INSERT INTO alert_levels (hospital_id, category, level) VALUES ($1, 'blood_sugar', 'all')`} {
		if _, err := pool.Exec(ctx, q, a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `INSERT INTO alerts (hospital_id, patient_id, connection_id, rule_id, category, severity, routed_queue)
		VALUES ($1, $2, $3, 'r', 'blood_sugar', 'critical', true)`, a, pat, conn); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO alert_recipients (hospital_id, user_id) VALUES ($1, $2)`,
		`INSERT INTO user_notification_settings (hospital_id, user_id) VALUES ($1, $2)`,
		`INSERT INTO alert_deliveries (alert_id, hospital_id, user_id) SELECT id, $1, $2 FROM alerts WHERE hospital_id = $1`,
	} {
		if _, err := pool.Exec(ctx, q, a, alertClin); err != nil {
			t.Fatal(err)
		}
	}
	// A legal hold, a purge request and a held alert's columns (00032), so
	// they have rows to hide; no application role holds anything on them.
	var req uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO emr.purge_requests (hospital_id, patient_id, due_at, state, held_since)
		VALUES ($1, $2, now(), 'held', now()) RETURNING id`, a, pat).Scan(&req); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO legal_holds (hospital_id, reference) VALUES ($1, 'LH-2026-0042')`, a); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO emr.purge_held_alerts (request_id, hospital_id, alert_id, patient_id)
		SELECT $2, $1, id, patient_id FROM alerts WHERE hospital_id = $1`, a, req); err != nil {
		t.Fatal(err)
	}
	emrHidden = append(emrHidden, "legal_holds", "emr.purge_requests", "emr.purge_held_alerts")
	alertTables := []string{"alerts", "alert_deliveries", "alert_settings", "alert_units", "alert_levels", "alert_recipients",
		"user_notification_settings"}

	// A letter, its person and an event (00038), so they have rows to hide.
	letter := uuid.New()
	for _, q := range []string{
		`INSERT INTO clearances (id, hospital_id, signed_by, signer_title, letter_date, end_date, uploaded_by)
			VALUES ($2, $1, 'Synthetic Signer', 'Synthetic Title', current_date, current_date + 30, $3)`,
		`INSERT INTO clearance_covered (hospital_id, clearance_id, user_id, side) VALUES ($1, $2, $3, 'hospital')`,
		`INSERT INTO clearance_events (hospital_id, clearance_id, kind, by_user) VALUES ($1, $2, 'uploaded', $3)`,
	} {
		if _, err := pool.Exec(ctx, q, a, letter, fb); err != nil {
			t.Fatal(err)
		}
	}

	// One connection, so the second transaction reuses the session that
	// had mhai.hospital_id set by the first.
	cfg := pool.Config().Copy()
	cfg.MaxConns = 1
	one, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer one.Close()

	if err := db.WithHospital(ctx, one, a, func(pgx.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for _, table := range append([]string{"clinical_queries", "users", "hospital_settings", "audit_log", "kb_chunks", "feedback_events", "jobs", "feedback_buffer", "audit_verify_runs", "hospital_model_policy", "cloud_usage", "cloud_reservations",
		"analytics_snapshots", "analytics_period_counts", "analytics_frozen_periods", "analytics_epoch",
		"analytics_change_runs", "analytics_changes", "analytics_follow_ups",
		"analysis_switch", "analysis_sources", "analysis_locations", "analysis_conditions", "analysis_subjects", "analysis_facts",
		"analysis_first_seen", "analysis_periods", "analysis_pseudonyms", "analysis_watermarks",
		"analysis_subject_attrs", "analysis_hospital_start", "analysis_snapshots", "analysis_view_log", "analysis_unusual",
		"analysis_cold_budget", "analysis_cold_contexts", "analysis_views", "analysis_view_rows", "analysis_patient_budget",
		"analysis_patient_opens", "analysis_drill_flags", "analyst_changes",
		"clearances", "clearance_covered", "clearance_events", "named_access_switch", "clearance_check_refusals",
		"patient_lookup_counts", "patient_lookup_hospital_counts",
		"named_view_keys", "named_view_notes", "named_view_budget",
		"audit_exports", "audit_export_rows", "legal_references", "clinical_clarifications"}, slices.Concat(emrTables, emrGatewayReads, emrHidden, alertTables)...) {
		tx, err := one.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL ROLE mhai_gateway`); err != nil {
			t.Fatal(err)
		}
		var n int
		where := ` WHERE hospital_id IS NOT NULL`
		if table == "audit_verify_runs" || strings.HasPrefix(table, "analytics_") {
			where = "" // global, no hospital column: the gateway may not read it at all
		}
		err = tx.QueryRow(ctx, `SELECT count(*) FROM `+table+where).Scan(&n)
		_ = tx.Rollback(ctx)
		if table == "audit_verify_runs" {
			requireDenied(t, err, "gateway reading audit_verify_runs")
			continue
		}
		if table == "patient_lookup_counts" || table == "patient_lookup_hospital_counts" {
			// 00039: written by mhai_patient_lookup_reserve only.
			requireDenied(t, err, "gateway reading "+table)
			continue
		}
		if table == "named_access_switch" || table == "clearance_check_refusals" {
			// 00038: read through mhai_named_access_position, or written by
			// mhai_clearance_note_refusal, only.
			requireDenied(t, err, "gateway reading named_access_switch")
			continue
		}
		if table == "audit_exports" || table == "audit_export_rows" || table == "legal_references" {
			// 00044: the platform's records; rows and references through
			// the export rules' functions only.
			requireDenied(t, err, "gateway reading "+table)
			continue
		}
		if strings.HasPrefix(table, "named_view_") {
			// 00042: written and read by the reader's functions only.
			requireDenied(t, err, "gateway reading "+table)
			continue
		}
		if table == "analyst_changes" {
			// 00030: written by the analyst rules' triggers only.
			requireDenied(t, err, "gateway reading analyst_changes")
			continue
		}
		if table == "feedback_buffer" {
			// No role but the owner reads the buffer: the gateway is denied outright.
			requireDenied(t, err, "gateway reading feedback_buffer")
			continue
		}
		if strings.HasPrefix(table, "analytics_") || slices.Contains(emrTables, table) || slices.Contains(emrHidden, table) {
			// 00019: platform tables, no hospital scope; 00020: core's
			// clinical role holds nothing on the EMR tables. The gateway
			// holds no grant on any of them.
			requireDenied(t, err, "gateway reading "+table)
			continue
		}
		if strings.HasPrefix(table, "analysis_") && !analysisDictionaries[table] {
			// 00021: reached only through definer functions; the gateway
			// holds no grant (it reads its position through a function).
			requireDenied(t, err, "gateway reading "+table)
			continue
		}
		if table == "hospital_model_policy" || table == "cloud_usage" || table == "cloud_reservations" {
			// 00018: the policy is the platform's and the CLI's, the ledger
			// is reached only through definer functions: the gateway holds
			// no grant on either.
			requireDenied(t, err, "gateway reading "+table)
			continue
		}
		if err != nil {
			t.Fatalf("%s without hospital: %v", table, err)
		}
		if n != 0 {
			t.Fatalf("%s without hospital: %d rows, want 0", table, n)
		}
	}

	// The emr service's role, with no hospital set, sees no EMR row
	// (00020); emr.connection_errors it may only append to.
	emrReads := slices.Concat(emrTables[:3], emrGatewayReads, slices.DeleteFunc(slices.Clone(emrHidden), func(s string) bool {
		return s == "emr.merges" || s == "emr_consumed" || s == "legal_holds" || s == "emr.purge_requests" || s == "emr.purge_held_alerts"
	}))
	for _, table := range emrReads {
		tx, err := one.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `SET LOCAL ROLE mhai_emr`); err != nil {
			t.Fatal(err)
		}
		var n int
		err = tx.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE hospital_id IS NOT NULL`).Scan(&n)
		_ = tx.Rollback(ctx)
		if err != nil || n != 0 {
			t.Fatalf("emr reading %s without hospital: %d rows, %v", table, n, err)
		}
	}

	// And the worker, with no hospital set, is refused by the policy itself
	// (the buffer row's own check, not a missing privilege).
	if _, err := inTx(ctx, one, []string{`SET LOCAL ROLE mhai_worker`}, nil, bufferInsertSQL, a, bufferedID); pgCode(err) != rlsViolation || !strings.Contains(err.Error(), "row-level security") {
		t.Fatalf("worker insert with no hospital set: want RLS refusal, got %v", err)
	}

	if err := db.WithHospital(ctx, one, uuid.Nil, func(pgx.Tx) error { return nil }); err == nil {
		t.Fatal("WithHospital accepted the nil hospital id")
	}
}

// The gateway's login role holds no table privileges of its own: a handler
// that forgets db.With* fails instead of reading anything.
func TestLoginRoleOutsideWithFails(t *testing.T) {
	pg, pool := shared(t)
	ctx := context.Background()
	a, _ := seedHospital(t, pool, uniqueCode("A"))
	if _, err := pool.Exec(ctx, `DO $$ BEGIN
		IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'gw_login_test') THEN
			CREATE ROLE gw_login_test LOGIN PASSWORD 'test-only-login-password' IN ROLE mhai_app;
		END IF; END $$`); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(pg.URL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.User = "gw_login_test"
	cfg.ConnConfig.Password = "test-only-login-password"
	app, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	for _, table := range []string{"clinical_queries", "users", "audit_log", "hospitals", "sessions"} {
		var n int
		err := app.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n)
		requireDenied(t, err, "login role reading "+table)
	}
	err = db.WithHospital(ctx, app, a, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM clinical_queries`).Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Errorf("login role in WithHospital sees %d queries, want 1", n)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("login role WithHospital: %v", err)
	}
}

func TestSharedKBVisible(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	a, _ := seedHospital(t, pool, uniqueCode("A"))
	b, _ := seedHospital(t, pool, uniqueCode("B"))
	shared := uniqueCode("S")
	own := uniqueCode("O")
	if _, err := pool.Exec(ctx,
		`INSERT INTO kb_chunks (chunk_id, hospital_id, content, chunk_type) VALUES ($1, NULL, 'shared guideline', 'guideline'), ($2, $3, 'A only', 'guideline')`,
		shared, own, a); err != nil {
		t.Fatalf("seed kb: %v", err)
	}

	for _, h := range []uuid.UUID{a, b} {
		err := db.WithHospital(ctx, pool, h, func(tx pgx.Tx) error {
			var n int
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM kb_chunks WHERE chunk_id = $1`, shared).Scan(&n); err != nil {
				return err
			}
			if n != 1 {
				t.Errorf("hospital %s can't see the shared chunk", h)
			}
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM kb_chunks WHERE chunk_id = $1`, own).Scan(&n); err != nil {
				return err
			}
			if want := map[bool]int{true: 1, false: 0}[h == a]; n != want {
				t.Errorf("hospital %s sees %d of A's chunks, want %d", h, n, want)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("WithHospital(%s): %v", h, err)
		}
		// The gateway holds no write on the knowledge base (00013).
		for _, q := range []string{
			`UPDATE kb_chunks SET content = 'tampered' WHERE chunk_id = $1`,
			`DELETE FROM kb_chunks WHERE chunk_id = $1`,
		} {
			err := db.WithHospital(ctx, pool, h, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, q, shared)
				return err
			})
			requireDenied(t, err, q)
		}
	}

	// A hospital can't create shared content.
	err := db.WithHospital(ctx, pool, a, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `INSERT INTO kb_chunks (chunk_id, hospital_id, content, chunk_type) VALUES ($1, NULL, 'x', 'guideline')`, uniqueCode("N"))
		return err
	})
	if pgCode(err) != "42501" {
		t.Fatalf("insert of a shared chunk: want RLS violation, got %v", err)
	}

	// Shared content never holds patient data.
	_, err = pool.Exec(ctx, `INSERT INTO kb_chunks (chunk_id, hospital_id, content, chunk_type, source_patient_id) VALUES ($1, NULL, 'x', 'patient', 'P1')`, uniqueCode("P"))
	if pgCode(err) != "23514" {
		t.Fatalf("shared chunk with a patient id: want check violation, got %v", err)
	}
}

func TestAuditAppendOnly(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	a, _ := seedHospital(t, pool, uniqueCode("A"))
	err := db.WithHospital(ctx, pool, a, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx,
			`INSERT INTO audit_log (hospital_id, action, entity, payload, prev_hash, hash) VALUES ($1, 'test.event', 'test', '{}', '', 'h1')`, a)
		return err
	})
	if err != nil {
		t.Fatalf("gateway audit insert: %v", err)
	}
	for _, q := range []string{
		`UPDATE audit_log SET action = 'tampered'`,
		`DELETE FROM audit_log`,
		`TRUNCATE audit_log`,
	} {
		err := db.WithHospital(ctx, pool, a, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, q)
			return err
		})
		requireDenied(t, err, "gateway "+q)
		for _, with := range []func(context.Context, *pgxpool.Pool, func(pgx.Tx) error) error{db.WithPlatform, db.WithAuth} {
			err := with(ctx, pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, q)
				return err
			})
			requireDenied(t, err, q)
		}
		requireDenied(t, asRole(ctx, pool, "mhai_worker", q), "worker "+q)
	}
}

// The audit chain is global, but the gateway sees only its hospital's
// rows; audit_chain_head() gives it the last id and hash, nothing else.
func TestAuditChainHeadAcrossHospitals(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	a, _ := seedHospital(t, pool, uniqueCode("A"))
	b, _ := seedHospital(t, pool, uniqueCode("B"))
	var lastID int64
	if err := pool.QueryRow(ctx,
		`INSERT INTO audit_log (hospital_id, action, entity, payload, prev_hash, hash) VALUES ($1, 'test.b', 'test', '{}', '', 'head-of-b') RETURNING id`, b).
		Scan(&lastID); err != nil {
		t.Fatal(err)
	}
	err := db.WithHospital(ctx, pool, a, func(tx pgx.Tx) error {
		var id int64
		var hash string
		if err := tx.QueryRow(ctx, `SELECT id, hash FROM audit_chain_head()`).Scan(&id, &hash); err != nil {
			return err
		}
		if id != lastID || hash != "head-of-b" {
			t.Errorf("chain head = (%d, %q), want (%d, head-of-b)", id, hash, lastID)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("chain head: %v", err)
	}
}

func TestPlatformRoleNoClinical(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	a, _ := seedHospital(t, pool, uniqueCode("A"))
	b, _ := seedHospital(t, pool, uniqueCode("B"))
	for _, h := range []uuid.UUID{a, b} {
		if _, err := pool.Exec(ctx,
			`INSERT INTO users (hospital_id, email, password_hash, display_name) VALUES ($1, $2, 'synthetic-hash', 'Synthetic User')`,
			h, uniqueCode("u")+"@example.test"); err != nil {
			t.Fatal(err)
		}
	}

	for _, table := range []string{"clinical_queries", "clinical_decisions", "hga_evaluations", "feedback_events", "kb_chunks", "user_mfa", "refresh_tokens", "trusted_devices", "hospital_settings"} {
		err := db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
			var n int
			return tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n)
		})
		requireDenied(t, err, "platform reading "+table)
	}
	err := db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
		var s string
		return tx.QueryRow(ctx, `SELECT password_hash FROM users LIMIT 1`).Scan(&s)
	})
	requireDenied(t, err, "platform reading password_hash")

	err = db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM platform_users WHERE hospital_id = ANY($1)`, []uuid.UUID{a, b}).Scan(&n); err != nil {
			return err
		}
		if n != 2 {
			t.Errorf("platform_users shows %d of the 2 users", n)
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM hospitals WHERE id = ANY($1)`, []uuid.UUID{a, b}).Scan(&n); err != nil {
			return err
		}
		if n != 2 {
			t.Errorf("platform sees %d of the 2 hospitals", n)
		}
		for _, table := range []string{"user_roles", "sessions", "audit_log"} {
			if err := tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
				return fmt.Errorf("%s: %w", table, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("platform reads: %v", err)
	}
	var cols int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM information_schema.columns WHERE table_name = 'platform_users' AND column_name = 'password_hash'`).Scan(&cols); err != nil {
		t.Fatal(err)
	}
	if cols != 0 {
		t.Fatal("platform_users exposes password_hash")
	}
}

func TestAuthRoleNoClinical(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	a, _ := seedHospital(t, pool, uniqueCode("A"))
	b, _ := seedHospital(t, pool, uniqueCode("B"))
	for _, table := range []string{"clinical_queries", "clinical_decisions", "hga_evaluations", "feedback_events", "kb_chunks"} {
		err := db.WithAuth(ctx, pool, func(tx pgx.Tx) error {
			var n int
			return tx.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n)
		})
		requireDenied(t, err, "auth reading "+table)
	}
	// Sign-in looks a user up by email before any hospital is known.
	email := uniqueCode("Mixed") + "@Example.Test"
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (hospital_id, email, password_hash, display_name) VALUES ($1, $2, 'synthetic-hash', 'Synthetic User')`, b, email); err != nil {
		t.Fatal(err)
	}
	err := db.WithAuth(ctx, pool, func(tx pgx.Tx) error {
		var h uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT hospital_id FROM users WHERE email = $1`, strings.ToLower(email)).Scan(&h); err != nil {
			return err
		}
		if h != b {
			t.Errorf("auth lookup found hospital %s", h)
		}
		var n int
		return tx.QueryRow(ctx, `SELECT count(*) FROM hospitals WHERE id = ANY($1)`, []uuid.UUID{a, b}).Scan(&n)
	})
	if err != nil {
		t.Fatalf("auth sign-in reads: %v", err)
	}
	err = db.WithAuth(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE hospitals SET name = 'x' WHERE id = $1`, a)
		return err
	})
	requireDenied(t, err, "auth updating hospitals")
}

// asRole runs q in a transaction as role, with no hospital set.
func asRole(ctx context.Context, pool *pgxpool.Pool, role, q string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize()); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, q)
	return err
}
