//go:build integration

package db_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
)

// Migration 00064: mhai_platform activates a hospital in set-up (the one
// new move), and appends hospital.activated with an actor and no hospital.
// Every name here is synthetic.

func TestPlatformActivatesHospital(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	adm := platformAccount(t, pool)
	h, _ := seedHospital(t, pool, uniqueCode("V"))
	if _, err := pool.Exec(ctx, `UPDATE hospitals SET status = 'setup_incomplete' WHERE id = $1`, h); err != nil {
		t.Fatal(err)
	}
	err := db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE hospitals SET status = 'active' WHERE id = $1`, h); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{ActorID: adm.String(), Action: "hospital.activated", Entity: "hospital",
			EntityID: h.String(), Payload: map[string]any{"hospital_id": h.String(), "via": "platform", "from": "setup_incomplete"}})
	})
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	if s := hospitalStatusOf(t, pool, h); s != "active" {
		t.Errorf("status %s", s)
	}

	// Its entry needs an actor and no hospital; nothing else is appended.
	for name, ev := range map[string]audit.Event{
		"no actor":     {Action: "hospital.activated", Payload: map[string]any{"via": "platform", "from": "setup_incomplete"}},
		"the hospital": {ActorID: adm.String(), HospitalID: h.String(), Action: "hospital.activated", Payload: map[string]any{"via": "platform", "from": "setup_incomplete"}},
	} {
		err := db.WithPlatform(ctx, pool, func(tx pgx.Tx) error { return audit.Write(ctx, tx, ev) })
		requireDenied(t, err, name)
	}

	// Never back from active, nor out of deactivated without a record.
	err = db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE hospitals SET status = 'setup_incomplete' WHERE id = $1`, h)
		return err
	})
	requireDenied(t, err, "active -> setup_incomplete")
	if _, err := pool.Exec(ctx, `UPDATE hospitals SET status = 'deactivated' WHERE id = $1`, h); err != nil {
		t.Fatal(err)
	}
	err = db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE hospitals SET status = 'active' WHERE id = $1`, h)
		return err
	})
	requireDenied(t, err, "deactivated -> active without a record")

	// A clinical role still can't activate.
	h2, _ := seedHospital(t, pool, uniqueCode("W"))
	if _, err := pool.Exec(ctx, `UPDATE hospitals SET status = 'setup_incomplete' WHERE id = $1`, h2); err != nil {
		t.Fatal(err)
	}
	err = db.WithHospital(ctx, pool, h2, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE hospitals SET status = 'active' WHERE id = $1`, h2)
		return err
	})
	requireDenied(t, err, "gateway activation")
}

// 00064 goes down cleanly (setup_incomplete -> active refused again, the
// policy gone) and up again.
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
	var policies int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_policies WHERE policyname = 'platform_hospital_activate_append'`).Scan(&policies); err != nil {
		t.Fatal(err)
	}
	if policies != 0 {
		t.Fatalf("after down: %d policies", policies)
	}
	h, _ := seedHospital(t, pool, uniqueCode("X"))
	if _, err := pool.Exec(ctx, `UPDATE hospitals SET status = 'setup_incomplete' WHERE id = $1`, h); err != nil {
		t.Fatal(err)
	}
	err = db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE hospitals SET status = 'active' WHERE id = $1`, h)
		return err
	})
	requireDenied(t, err, "activation after down")
	if err := db.MigrateUp(ctx, pg.URL); err != nil {
		t.Fatalf("up again: %v", err)
	}
}
