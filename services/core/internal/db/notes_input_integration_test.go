//go:build integration

package db_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migration 00070: "Paste your clinical notes", the per-hospital switch
// (design docs/specs/2026-12-08-clinical-notes-input-design.md §3.3,
// §15.5 tests 2 and 14). Every value is synthetic.

func notesPosition(t *testing.T, pool *pgxpool.Pool, role string, set *uuid.UUID, of uuid.UUID) string {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL ROLE `+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatal(err)
	}
	if set != nil {
		if _, err := tx.Exec(ctx, `SELECT set_config('mhai.hospital_id', $1, true)`, set.String()); err != nil {
			t.Fatal(err)
		}
	}
	var pos string
	if err := tx.QueryRow(ctx, `SELECT mhai_notes_input_position($1)`, of).Scan(&pos); err != nil {
		t.Fatalf("%s: %v", role, err)
	}
	return pos
}

func storedNotesInput(t *testing.T, pool *pgxpool.Pool, h uuid.UUID) string {
	t.Helper()
	pos := "none"
	if err := pool.QueryRow(context.Background(), `SELECT notes_input FROM hospital_model_policy WHERE hospital_id = $1`, h).
		Scan(&pos); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return pos
}

// Off by default: an existing row, a new row and no row.
func TestNotesInputOffByDefault(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w, none := newIC(t, pool), newIC(t, pool)
	if _, err := pool.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id) VALUES ($1)`, w.h); err != nil {
		t.Fatal(err)
	}
	if got := storedNotesInput(t, pool, w.h); got != "off" {
		t.Errorf("a new row: %q", got)
	}
	for _, h := range []uuid.UUID{w.h, none.h} {
		if got := notesPosition(t, pool, "mhai_auth", nil, h); got != "off" {
			t.Errorf("position %q", got)
		}
	}
	// Only off and parser; phase 2's value isn't one yet.
	for _, v := range []string{"on", "parser_and_model", ""} {
		if _, err := pool.Exec(ctx, `UPDATE hospital_model_policy SET notes_input = $2 WHERE hospital_id = $1`, w.h, v); err == nil {
			t.Errorf("notes_input %q accepted", v)
		}
	}
}

// The position: each caller with a hospital set learns its own only.
func TestNotesInputPositionScope(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	a, b := newIC(t, pool), newIC(t, pool)
	for _, h := range []uuid.UUID{a.h, b.h} {
		if _, err := pool.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id, notes_input) VALUES ($1, 'parser')`, h); err != nil {
			t.Fatal(err)
		}
	}
	if got := notesPosition(t, pool, "mhai_auth", nil, a.h); got != "parser" {
		t.Errorf("auth, no hospital set: %q", got)
	}
	if got := notesPosition(t, pool, "mhai_gateway", &a.h, a.h); got != "parser" {
		t.Errorf("gateway, own hospital: %q", got)
	}
	if got := notesPosition(t, pool, "mhai_gateway", &a.h, b.h); got != "off" {
		t.Errorf("gateway, another hospital: %q", got)
	}
	if got := notesPosition(t, pool, "mhai_gateway", nil, a.h); got != "off" {
		t.Errorf("gateway, no hospital set: %q", got)
	}
	// Who may run it: gateway and auth only.
	var who []string
	if err := pool.QueryRow(ctx, `SELECT COALESCE(array_agg(r ORDER BY r), '{}') FROM unnest($1::text[]) r
		WHERE has_function_privilege(r, 'mhai_notes_input_position(uuid)', 'EXECUTE')`, appRoles).Scan(&who); err != nil {
		t.Fatal(err)
	}
	if strings.Join(who, ",") != "mhai_auth,mhai_gateway" {
		t.Errorf("mhai_notes_input_position runs for %v", who)
	}
	if err := pool.QueryRow(ctx, `SELECT COALESCE(array_agg(r ORDER BY r), '{}') FROM unnest($1::text[]) r
		WHERE has_function_privilege(r, 'mhai_notes_input_off(uuid)', 'EXECUTE')`, appRoles).Scan(&who); err != nil {
		t.Fatal(err)
	}
	if strings.Join(who, ",") != "mhai_gateway" {
		t.Errorf("mhai_notes_input_off runs for %v", who)
	}
}

// The gateway can't turn it on or write the table; the switch-off writes
// off for the caller's hospital only; the platform role may set it.
func TestNotesInputSwitchOffAndGrants(t *testing.T) {
	_, pool := shared(t)
	ctx := context.Background()
	w, other := newIC(t, pool), newIC(t, pool)
	for _, h := range []uuid.UUID{w.h, other.h} {
		if _, err := pool.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id, notes_input) VALUES ($1, 'parser')`, h); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`UPDATE hospital_model_policy SET notes_input = 'parser'`,
		`UPDATE hospital_model_policy SET notes_input = 'off'`,
		`INSERT INTO hospital_model_policy (hospital_id, notes_input) VALUES ('` + w.h.String() + `', 'parser')`,
		`SELECT notes_input FROM hospital_model_policy`,
	} {
		err := asRoleIn(ctx, pool, "mhai_gateway", w.h, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, q)
			return err
		})
		requireDenied(t, err, q)
	}
	for _, want := range []string{"parser", "off"} {
		var old string
		if err := asRoleIn(ctx, pool, "mhai_gateway", w.h, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT mhai_notes_input_off($1)`, w.by).Scan(&old)
		}); err != nil {
			t.Fatalf("switch off: %v", err)
		}
		if old != want {
			t.Errorf("old %q, want %q", old, want)
		}
	}
	if got := storedNotesInput(t, pool, w.h); got != "off" {
		t.Errorf("after the switch-off: %q", got)
	}
	if got := storedNotesInput(t, pool, other.h); got != "parser" {
		t.Errorf("another hospital's switch changed to %q", got)
	}
	// No row: nothing to do, nothing inserted.
	none := newIC(t, pool)
	var old string
	if err := asRoleIn(ctx, pool, "mhai_gateway", none.h, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT mhai_notes_input_off($1)`, none.by).Scan(&old)
	}); err != nil || old != "off" {
		t.Errorf("no row: %q %v", old, err)
	}
	if got := storedNotesInput(t, pool, none.h); got != "none" {
		t.Errorf("a switch-off inserted a row: %q", got)
	}
	// The platform role sets it, and appends its own entry only.
	if _, err := asPlatform(ctx, pool, `UPDATE hospital_model_policy SET notes_input = 'parser' WHERE hospital_id = $1`, w.h); err != nil {
		t.Errorf("platform on: %v", err)
	}
	var check string
	if err := pool.QueryRow(ctx, `SELECT with_check FROM pg_policies WHERE tablename = 'audit_log'
		AND policyname = 'platform_notes_input_append'`).Scan(&check); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(check, "hospital.notes_input_changed") || !strings.Contains(check, "hospital_id IS NULL") {
		t.Errorf("platform_notes_input_append: %s", check)
	}
	// mhai_provision can't change it (it may only insert a policy row).
	err := asRoleIn(ctx, pool, "mhai_provision", w.h, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE hospital_model_policy SET notes_input = 'off' WHERE hospital_id = $1`, w.h)
		return err
	})
	requireDenied(t, err, "provision updating notes_input")
}
