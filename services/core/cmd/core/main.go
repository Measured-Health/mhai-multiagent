// Command core is the core service: the only service the BFFs talk to.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/config"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
)

const usage = "usage: core serve | core migrate up|status | core keys new|ensure|untrust ... | core hospitals create|activate|model-policy|release-accounts ... | core users create|roles ... | core emr exclude|remove-hospital-data ... | core analysis seed-demo|switch off|named-access ... | core demo seed|reset | core reference-library load|status"

func main() {
	var err error
	switch {
	case len(os.Args) == 2 && os.Args[1] == "serve":
		err = serve()
	case len(os.Args) >= 2 && os.Args[1] == "migrate":
		err = migrateWithLogins(context.Background(), os.Args[2:], os.Getenv("DATABASE_URL"), os.Getenv, os.Stdout)
	case len(os.Args) >= 2 && os.Args[1] == "keys":
		err = keys(os.Args[2:], os.Stdout)
	case len(os.Args) >= 2 && os.Args[1] == "emr":
		err = emrCmd(context.Background(), os.Args[2:], os.Getenv("DATABASE_URL"), os.Stdin, os.Stdout)
	case len(os.Args) >= 2 && os.Args[1] == "analysis":
		err = analysisCmd(context.Background(), os.Args[2:], os.Getenv("DATABASE_URL"), os.Stdout, nil)
	case len(os.Args) >= 2 && os.Args[1] == "demo":
		err = demoCmd(context.Background(), os.Args[2:], os.Getenv("DATABASE_URL"), os.Getenv, os.Stdout)
	case len(os.Args) >= 2 && os.Args[1] == "reference-library":
		err = reflibCmd(context.Background(), os.Args[2:], os.Getenv("DATABASE_URL"), os.Stdout)
	case len(os.Args) >= 2 && (os.Args[1] == "hospitals" || os.Args[1] == "users"):
		err = seed(context.Background(), os.Args[1:], os.Getenv("DATABASE_URL"), os.Stdin, os.Stdout)
	default:
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "core:", err)
		os.Exit(1)
	}
}

// migrate runs "migrate up" or "migrate status". It needs only DATABASE_URL,
// so the one-shot migrate container carries no core service secrets.
func migrate(ctx context.Context, args []string, url string, out io.Writer) error {
	if len(args) != 1 || (args[0] != "up" && args[0] != "status") {
		return fmt.Errorf("%s", usage)
	}
	if url == "" {
		return errors.New("DATABASE_URL is required")
	}
	if args[0] == "up" {
		if err := db.MigrateUp(ctx, url); err != nil {
			return err
		}
	}
	st, err := db.Status(ctx, url)
	if err != nil {
		return err
	}
	for _, s := range st {
		fmt.Fprintf(out, "%05d %-8s %s\n", s.Source.Version, s.State, s.Source.Path)
	}
	return nil
}

// loginRequest is a deployment login that migrate up creates or resets.
type loginRequest struct {
	userVar, pwVar string
	user, password string
	role           string
	defaultUser    string // used when only the password is set; "" = none
}

// loginRequests reads the logins to ensure from the environment:
//   - CORE_DB_USER / CORE_DB_PASSWORD: the core service's login, a member
//     of mhai_app only;
//   - PROVISION_DB_USER / PROVISION_DB_PASSWORD: the seed CLI's login, a
//     member of mhai_provision only;
//   - INTELLIGENCE_DB_USER / INTELLIGENCE_DB_PASSWORD: the pipeline's
//     login (spec §8.2), a member of mhai_worker_app only. The user
//     defaults to intelligence_app when only the password is set;
//   - EMR_DB_USER / EMR_DB_PASSWORD: the emr service's login (EMR design
//     §3.3), a member of mhai_emr_app only (00020), emr_app by default;
//   - EMR_ADMIN_DB_USER / EMR_ADMIN_DB_PASSWORD: the operator's login for
//     core emr exclude (EMR design §10.6), a member of mhai_emr_admin only
//     (00032). No default user: an operator names it;
//   - DOCUMENTS_DB_USER / DOCUMENTS_DB_PASSWORD: the documents service's
//     login (documents design §7.2), a member of mhai_documents_app only
//     (00046), documents_app by default;
//   - NOTIFY_DB_USER / NOTIFY_DB_PASSWORD: the notifications service's login
//     (notifications design §6), a member of mhai_notify_app only (00052),
//     notify_app by default.
//
// Each pair is both set or both unset. Passwords must not be placeholders.
// Errors name variables, never values.
func loginRequests(getenv func(string) string) ([]loginRequest, error) {
	var out []loginRequest
	var errs []error
	for _, l := range []loginRequest{
		{userVar: "CORE_DB_USER", pwVar: "CORE_DB_PASSWORD", role: "mhai_app"},
		{userVar: "PROVISION_DB_USER", pwVar: "PROVISION_DB_PASSWORD", role: "mhai_provision"},
		{userVar: "INTELLIGENCE_DB_USER", pwVar: "INTELLIGENCE_DB_PASSWORD", role: "mhai_worker_app", defaultUser: "intelligence_app"},
		{userVar: "EMR_DB_USER", pwVar: "EMR_DB_PASSWORD", role: "mhai_emr_app", defaultUser: "emr_app"},
		{userVar: "EMR_ADMIN_DB_USER", pwVar: "EMR_ADMIN_DB_PASSWORD", role: "mhai_emr_admin"},
		{userVar: "DOCUMENTS_DB_USER", pwVar: "DOCUMENTS_DB_PASSWORD", role: "mhai_documents_app", defaultUser: "documents_app"},
		{userVar: "NOTIFY_DB_USER", pwVar: "NOTIFY_DB_PASSWORD", role: "mhai_notify_app", defaultUser: "notify_app"},
	} {
		l.user, l.password = getenv(l.userVar), getenv(l.pwVar)
		if l.user == "" && l.password != "" {
			l.user = l.defaultUser
		}
		switch {
		case l.user == "" && l.password == "":
			continue
		case l.user == "":
			errs = append(errs, fmt.Errorf("%s is required with %s", l.userVar, l.pwVar))
			continue
		}
		if err := config.CheckPassword(l.pwVar, l.password); err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, l)
	}
	// One login per role: two variables naming the same user would make
	// the second EnsureLogin take the first one's membership away.
	byUser := map[string]string{}
	for _, l := range out {
		if prev, ok := byUser[l.user]; ok {
			errs = append(errs, fmt.Errorf("%s and %s name the same database login", prev, l.userVar))
			continue
		}
		byUser[l.user] = l.userVar
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return out, nil
}

// migrateWithLogins is "core migrate": the migrations, then, after "up",
// the deployment logins named in the environment (loginRequests). The
// passwords are checked before the database is touched.
func migrateWithLogins(ctx context.Context, args []string, url string, getenv func(string) string, out io.Writer) error {
	reqs, err := loginRequests(getenv)
	if err != nil {
		return err
	}
	if err := migrate(ctx, args, url, out); err != nil {
		return err
	}
	if len(reqs) == 0 || args[0] != "up" {
		return nil
	}
	pool, err := db.Open(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	for _, l := range reqs {
		if err := db.EnsureLogin(ctx, pool, l.user, l.password, l.role); err != nil {
			return err
		}
		fmt.Fprintf(out, "login %s ready (member of %s only)\n", l.user, l.role)
	}
	return nil
}

// openDB connects and refuses to go on unless the login user is held by
// row-level security (see db.CheckLoginRole).
func openDB(ctx context.Context, url string) (*pgxpool.Pool, error) {
	if url == "" {
		return nil, errors.New("DATABASE_URL is required")
	}
	pool, err := db.Open(ctx, url)
	if err != nil {
		return nil, err
	}
	if err := db.CheckLoginRole(ctx, pool); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}
