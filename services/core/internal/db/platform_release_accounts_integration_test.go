//go:build integration

package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
)

// Migration 00064: a platform admin gets through the removal's two
// hospital-admin guards (the analyst removal, clearing a correction's
// reviewer) only as the gateway for a deactivated hospital. Every name here
// is synthetic.

var errRollback = errors.New("roll back")

// releasing reports whether u, as the gateway for hospital h, may clear
// correction fe's reviewer (the guard 00064 widened), and rolls it back.
func releasing(ctx context.Context, t *testing.T, h, u, fe uuid.UUID) bool {
	t.Helper()
	cleared := false
	err := db.WithHospitalUser(ctx, sharedPool, h, u, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE feedback_events SET assigned_to = NULL WHERE id = $1`, fe)
		if err != nil {
			return err
		}
		cleared = tag.RowsAffected() == 1
		return errRollback
	})
	if err != nil && !errors.Is(err, errRollback) && pgCode(err) != "23514" {
		t.Fatal(err)
	}
	return cleared
}

func TestPlatformReleasingGuard(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	h, q := seedHospital(t, pool, uniqueCode("R"))
	other, _ := seedHospital(t, pool, uniqueCode("R"))
	adm := platformAccount(t, pool)
	hadmin := seedUser(t, pool, &h)
	if _, err := pool.Exec(ctx, `INSERT INTO user_roles (user_id, role) VALUES ($1, 'hospital_admin')`, hadmin); err != nil {
		t.Fatal(err)
	}
	submitter := seedClinician(t, pool, h)
	reviewer := seedClinician(t, pool, h)
	fe := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO feedback_events (id, hospital_id, query_id, submitted_by, action, status, reason, corrected_diagnosis, assigned_to)
		VALUES ($1, $2, $3, $4, 'correct', 'pending_review', 'synthetic reason', 'synthetic diagnosis', $5)`, fe, h, q, submitter, reviewer); err != nil {
		t.Fatal(err)
	}
	clearQ := `UPDATE feedback_events SET assigned_to = NULL WHERE id = $1`
	// The hospital's own admin clears it as before (00049).
	if !releasing(ctx, t, h, hadmin, fe) {
		t.Error("the hospital admin can't clear a reviewer")
	}

	// A live hospital: no.
	if releasing(ctx, t, h, adm, fe) {
		t.Error("a platform admin cleared a reviewer in a live hospital")
	}
	if _, err := pool.Exec(ctx, `UPDATE hospitals SET status = 'deactivated' WHERE id = ANY($1)`, []uuid.UUID{h, other}); err != nil {
		t.Fatal(err)
	}

	// Deactivated: the platform admin, as the gateway for that hospital only.
	if !releasing(ctx, t, h, adm, fe) {
		t.Error("the platform admin can't clear a reviewer in a deactivated hospital")
	}
	if releasing(ctx, t, h, submitter, fe) {
		t.Error("a clinician cleared a reviewer")
	}
	if releasing(ctx, t, other, adm, fe) {
		t.Error("cleared a reviewer as the gateway for another hospital")
	}
	off := platformAccount(t, pool)
	if _, err := pool.Exec(ctx, `UPDATE users SET is_active = false WHERE id = $1`, off); err != nil {
		t.Fatal(err)
	}
	if releasing(ctx, t, h, off, fe) {
		t.Error("an inactive platform admin cleared a reviewer")
	}
	// No app role calls the check itself.
	err := db.WithHospitalUser(ctx, pool, h, adm, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT mhai_platform_releasing($1)`, h)
		return err
	})
	requireDenied(t, err, "the gateway calling mhai_platform_releasing")
	err = db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `SELECT mhai_platform_releasing($1)`, h)
		return err
	})
	requireDenied(t, err, "the platform calling mhai_platform_releasing")

	// It only clears: assigning a reviewer is still a hospital admin's.
	if err := asUser(ctx, pool, h, adm, `UPDATE feedback_events SET assigned_to = $2 WHERE id = $1`, fe, submitter); pgCode(err) != "23514" {
		t.Errorf("a platform admin moved a reviewer: %v", err)
	}
	if err := asUser(ctx, pool, h, adm, clearQ, fe); err != nil {
		t.Fatalf("clear as the releasing admin: %v", err)
	}
	var assigned *uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT assigned_to FROM feedback_events WHERE id = $1`, fe).Scan(&assigned); err != nil || assigned != nil {
		t.Errorf("assigned_to %v %v", assigned, err)
	}
}

// 00064 goes down cleanly and up again.
func TestMigration00064DownUp(t *testing.T) {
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
	if err := db.MigrateDownTo(ctx, pg.URL, 63); err != nil {
		t.Fatalf("down to 63: %v", err)
	}
	var fns, policies int
	if err := pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM pg_proc WHERE proname = 'mhai_platform_releasing'),
			(SELECT count(*) FROM pg_policies WHERE policyname = 'platform_hospital_release_append')`).Scan(&fns, &policies); err != nil {
		t.Fatal(err)
	}
	if fns != 0 || policies != 0 {
		t.Fatalf("after down: %d functions, %d policies", fns, policies)
	}
	if err := db.MigrateUp(ctx, pg.URL); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
