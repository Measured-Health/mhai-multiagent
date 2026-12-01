//go:build integration

package auth_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/token"
)

// Idle limits (owner, 1 Dec 2026): a platform account's session ends after
// 60 idle minutes; a hospital account's after its hospital's choice, 30
// when the hospital has no settings row (the column default too).

// idleSession seeds a two-step session for u, last seen now on e's clock,
// and returns its refresh token (synthetic, built at run time).
func idleSession(t *testing.T, e *env, u user) string {
	t.Helper()
	ctx := context.Background()
	sid, rt := uuid.New(), "synthetic-idle-"+uniq()+uniq()
	if _, err := super.Exec(ctx, `INSERT INTO sessions (id, user_id, created_at, last_seen_at, mfa, amr)
		VALUES ($1, $2, $3, $3, true, ARRAY['pwd','otp'])`, sid, u.id, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := super.Exec(ctx, `INSERT INTO refresh_tokens (session_id, token_hash, issued_at) VALUES ($1, $2, $3)`,
		sid, token.HashRefresh(rt), e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	return rt
}

// checkIdle refreshes after just under limit (kept), then idles just past
// it (ended).
func checkIdle(t *testing.T, e *env, rt string, limit time.Duration, platform bool) {
	t.Helper()
	e.clock.Add(limit - time.Minute)
	r := e.do(t, req{method: "POST", path: "/auth/refresh", platform: platform, body: map[string]any{"refresh_token": rt}})
	if r.code != 200 {
		t.Fatalf("inside the idle limit: %d %s", r.code, r.raw)
	}
	e.clock.Add(limit + time.Minute)
	r = e.do(t, req{method: "POST", path: "/auth/refresh", platform: platform,
		body: map[string]any{"refresh_token": r.body["refresh_token"].(string)}})
	if r.code != 401 {
		t.Fatalf("past the idle limit: %d %s", r.code, r.raw)
	}
}

func TestPlatformIdleLimit(t *testing.T) {
	e := newEnv(t)
	p := seedUser(t, uuid.Nil, true, "platform_admin")
	checkIdle(t, e, idleSession(t, e, p), 60*time.Minute, true)
}

func TestHospitalIdleFallback(t *testing.T) {
	e := newEnv(t)
	h := seedHospital(t, hospitalOpts{})
	if _, err := super.Exec(context.Background(), `DELETE FROM hospital_settings WHERE hospital_id = $1`, h); err != nil {
		t.Fatal(err)
	}
	u := seedUser(t, h, true, "clinician")
	checkIdle(t, e, idleSession(t, e, u), 30*time.Minute, false)
}

// A new hospital's settings row takes the column default.
func TestHospitalIdleColumnDefault(t *testing.T) {
	ctx := context.Background()
	var id uuid.UUID
	var idle int
	if err := super.QueryRow(ctx, `INSERT INTO hospitals (name, short_code, status) VALUES ('Synthetic General', $1, 'active') RETURNING id`,
		"H"+uniq()).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := super.QueryRow(ctx, `INSERT INTO hospital_settings (hospital_id) VALUES ($1) RETURNING idle_timeout_minutes`, id).
		Scan(&idle); err != nil {
		t.Fatal(err)
	}
	if idle != 30 {
		t.Fatalf("default idle_timeout_minutes %d, want 30", idle)
	}
}
