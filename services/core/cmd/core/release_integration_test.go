//go:build integration

package main

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/platform"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/testutil"
)

// core hospitals release-accounts: the route's release on the core
// service's login, the operator a platform admin named by --by. Every name
// and address here is synthetic.
func TestHospitalsReleaseAccountsCommand(t *testing.T) {
	pg, pool := testutil.MigratedPostgres(t)
	ctx := context.Background()
	// A login like the core service's own (a member of mhai_app); its
	// password is made here, at run time.
	name, pw := "rel_login_"+strings.ReplaceAll(uuid.NewString(), "-", "")[:12], uuid.NewString()
	if _, err := pool.Exec(ctx, `CREATE ROLE `+name+` LOGIN PASSWORD '`+pw+`' IN ROLE mhai_app`); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(pg.URL)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(name, pw)
	appURL := u.String()
	_, provURL, err := testutil.ProvisionLogin(ctx, pg, pool)
	if err != nil {
		t.Fatal(err)
	}
	run := func(dbURL string, args ...string) (string, error) {
		var out bytes.Buffer
		err := seed(ctx, append([]string{"hospitals", "release-accounts"}, args...), dbURL, strings.NewReader(""), &out)
		return out.String(), err
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var hid, adm, staff, hadm uuid.UUID
	if err := pool.QueryRow(ctx, `INSERT INTO hospitals (name, short_code, status) VALUES ('Synthetic Release General', 'REL', 'active') RETURNING id`).Scan(&hid); err != nil {
		t.Fatal(err)
	}
	user := func(h any, email, role string) uuid.UUID {
		t.Helper()
		var id uuid.UUID
		if err := pool.QueryRow(ctx, `INSERT INTO users (hospital_id, email, password_hash, display_name) VALUES ($1, $2, 'synthetic-hash', 'Synthetic User') RETURNING id`,
			h, email).Scan(&id); err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO user_roles (user_id, role) VALUES ($1, $2)`, id, role)
		return id
	}
	adm = user(nil, "platform.admin@synthetic.example", "platform_admin")
	staff = user(hid, "staff.member@synthetic.example", "clinician")
	hadm = user(hid, "hospital.admin@synthetic.example", "hospital_admin")
	user(nil, "auditor@synthetic.example", "auditor")

	if _, err := run(appURL, "REL", "--by", "platform.admin@synthetic.example"); !errors.Is(err, platform.ErrNotDeactivated) {
		t.Fatalf("active: %v", err)
	}
	exec(`UPDATE hospitals SET status = 'deactivated' WHERE id = $1`, hid)
	for _, by := range []string{"hospital.admin@synthetic.example", "auditor@synthetic.example", "nobody@synthetic.example"} {
		if _, err := run(appURL, "REL", "--by", by); !errors.Is(err, platform.ErrNotPlatformAdmin) {
			t.Errorf("--by %s: %v", by, err)
		}
	}
	if _, err := run(provURL, "REL", "--by", "platform.admin@synthetic.example"); !errors.Is(err, errReleaseWrite) {
		t.Errorf("provisioning login: %v", err)
	}
	if _, err := run(appURL, "NOPE", "--by", "platform.admin@synthetic.example"); err == nil {
		t.Error("unknown hospital accepted")
	}

	out, err := run(appURL, "rel", "--by", " Platform.Admin@synthetic.example ")
	if err != nil {
		t.Fatal(err)
	}
	if out != "hospital "+hid.String()+": 2 accounts released\n" {
		t.Errorf("output %q", out)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE id = ANY($1) AND removed_at IS NOT NULL
		AND email = 'removed-' || id::text || '@removed.invalid'`, []uuid.UUID{staff, hadm}).Scan(&n); err != nil || n != 2 {
		t.Errorf("released %d (%v)", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'hospital.accounts_released' AND actor_id = $1
		AND hospital_id IS NULL AND payload = jsonb_build_object('hospital_id', $2::text, 'accounts_released', 2, 'sessions_revoked', 0, 'via', 'cli')`,
		adm, hid.String()).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d hospital.accounts_released rows (%v)", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'staff.removed' AND actor_id = $1 AND hospital_id = $2`,
		adm, hid).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d staff.removed rows (%v)", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE id = $1 AND removed_at IS NULL`, adm).Scan(&n); err != nil || n != 1 {
		t.Error("the platform admin was touched")
	}

	out, err = run(appURL, "REL", "--by", "platform.admin@synthetic.example")
	if err != nil || out != "hospital "+hid.String()+": 0 accounts released\n" {
		t.Errorf("again: %q %v", out, err)
	}
}
