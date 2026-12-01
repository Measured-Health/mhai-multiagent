package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/account"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/platform"
)

const releaseUsage = `usage:
  core hospitals release-accounts <hospital id or short code> --by <platform admin email>

Releases a deactivated hospital's accounts, as POST
/platform/hospitals/{id}/release-accounts does: every account of the
hospital not yet removed is removed the way a hospital admin removes one
(roles, two-step, sessions, trusted devices, password and live links go;
a correction waiting on them is unassigned; the email becomes a tombstone,
so the address can be invited by another hospital). Names and history stay.
It is not reversible.

Only a deactivated hospital (deactivate it in the platform app first); any
other status is refused and nothing changes. Platform accounts and other
hospitals' accounts are never touched. --by is the operator: an active
platform admin's email; each account's staff.removed and the one
hospital.accounts_released (via cli) are theirs. Running it again releases
0 and writes nothing.

Connects with DATABASE_URL as a login that can act as mhai_platform and
mhai_gateway (the core service's own login), as the route runs; the
provisioning login can't. Prints the hospital id and the count only.`

var (
	errReleaseArgs  = fmt.Errorf("%s", releaseUsage)
	errReleaseWrite = errors.New("could not release the accounts; nothing was changed (DATABASE_URL must be the core service's login)")
)

// hospitalsReleaseAccounts is "hospitals release-accounts <id or short
// code> --by <platform admin email>" (platform.ReleaseAccountsByRef).
// Everything is checked before connecting. Errors and output never hold an
// email.
func hospitalsReleaseAccounts(ctx context.Context, args []string, url string, out io.Writer) error {
	if len(args) != 3 || strings.HasPrefix(args[0], "-") || args[1] != "--by" || strings.HasPrefix(args[2], "-") {
		return errReleaseArgs
	}
	ref, by := args[0], account.NormaliseEmail(args[2])
	if err := account.ValidateHospitalRef(ref); err != nil {
		return err
	}
	if !account.ValidEmail(by) {
		return errReleaseArgs
	}
	pool, err := openOwner(ctx, url)
	if err != nil {
		return err
	}
	defer pool.Close()
	hid, n, err := platform.ReleaseAccountsByRef(ctx, pool, ref, by)
	switch {
	case errors.Is(err, platform.ErrNoSuchHospital):
		return account.ErrNoSuchHospital
	case errors.Is(err, platform.ErrNotDeactivated), errors.Is(err, platform.ErrNotPlatformAdmin):
		return err
	case err != nil:
		return errReleaseWrite
	}
	fmt.Fprintf(out, "hospital %s: %d accounts released\n", hid, n)
	return nil
}
