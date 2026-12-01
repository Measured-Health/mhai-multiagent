package platform

// Releasing a deactivated hospital's accounts (migration 00064):
//
//   POST /platform/hospitals/{id}/release-accounts {mfa_code | backup_code}
//   → 200 {hospital_id, accounts_released}.
//   core hospitals release-accounts <id or short code> --by <platform admin
//   email>, the CLI twin (ReleaseAccountsByRef).
//
// Email addresses are unique across the platform, so a deactivated
// hospital's staff keep theirs and another hospital can't invite them (the
// invite is skipped as not_available). Releasing removes every account of
// the hospital not yet removed, each exactly as a hospital admin removes one
// (DELETE /hospital/staff/{id}; internal/staffremove): roles (Analyst
// through 00030's function), two-step, sessions, trusted devices, password
// and live links go, a correction waiting on them as its reviewer is
// unassigned, the email becomes a tombstone ('removed-<id>@removed.invalid')
// and each gets its staff.removed entry, by the platform admin, in the
// hospital. Names stay, so the hospital's history stays attributed.
//
// Only for a deactivated hospital: any other status (a live hospital's
// staff are never touched) is 409 conflict, an unknown id 404, both before
// a code is spent, and checked again under the hospital's row lock (a
// reactivation waits for the release, or the release for it). Platform
// accounts (no hospital) and other hospitals' accounts are never reached:
// the removals run as mhai_gateway with the hospital set, whose row-level
// security shows that hospital's rows only. Platform admins only (auditors
// 403), on a two-step session, with step-up, Idempotency-Key, and the
// deactivate route's minute (HospitalStatusChangesPerMinute, shared).
// Running it again releases 0 and writes nothing. One
// hospital.accounts_released {hospital_id, accounts_released,
// sessions_revoked, via} when anything was released, with no hospital on
// the row (as hospital.deactivated). The revoked sessions go on the
// denylist after commit (the route; the CLI has no denylist, and a
// deactivated hospital's sessions were ended at deactivation).
//
// Not reversible: a released account can't sign in again; the hospital, if
// reactivated, invites its people again. Logs carry ids and counts only.

import (
	"context"
	"errors"
	"maps"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/account"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/staffremove"
)

var (
	// ErrNotDeactivated: the hospital isn't deactivated, so nothing of it
	// is released.
	ErrNotDeactivated = errors.New("platform: only a deactivated hospital's accounts are released")
	// ErrNotPlatformAdmin: the operator isn't an active platform admin.
	ErrNotPlatformAdmin = errors.New("platform: the operator must be an active platform admin")
)

// Released is the release's reply.
type Released struct {
	HospitalID       string `json:"hospital_id"`
	AccountsReleased int    `json:"accounts_released"`
}

// releaseIn is the release's body: the step-up code only.
type releaseIn struct {
	MFACode    string `json:"mfa_code"`
	BackupCode string `json:"backup_code"`
}

// ReleaseAccounts releases every account of deactivated hospital hid not
// yet removed, by platform admin by, via ViaPlatform or ViaCLI, in one
// transaction. It returns how many it released and the sessions that
// ended, for the denylist after commit. errNoHospital / ErrNoSuchHospital
// for no hospital; ErrNotDeactivated for any other status;
// ErrNotPlatformAdmin when by isn't an active platform admin.
func ReleaseAccounts(ctx context.Context, pool *pgxpool.Pool, hid, by uuid.UUID, via, requestID string) (int, map[string][]string, error) {
	var ids []uuid.UUID
	revoked := map[string][]string{}
	err := db.WithPlatformAroundHospital(ctx, pool, hid, by,
		func(tx pgx.Tx) error {
			var admin bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM users u
				WHERE u.id = $1 AND u.hospital_id IS NULL AND u.is_active
				  AND EXISTS (SELECT 1 FROM user_roles r WHERE r.user_id = u.id AND r.role = 'platform_admin'))`, by).Scan(&admin); err != nil {
				return err
			}
			if !admin {
				return ErrNotPlatformAdmin
			}
			status, err := lockHospital(ctx, tx, hid)
			switch {
			case errors.Is(err, errNoHospital):
				return ErrNoSuchHospital
			case errors.Is(err, errWrongState):
				return ErrNotDeactivated
			case err != nil:
				return err
			case status != "deactivated":
				return ErrNotDeactivated
			}
			return nil
		},
		func(tx pgx.Tx) error {
			// The hospital's staff lock, as the staff routes take it.
			if err := staffremove.LockStaff(ctx, tx, hid); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `SELECT id FROM users WHERE hospital_id = $1 AND removed_at IS NULL ORDER BY id`, hid)
			if err != nil {
				return err
			}
			if ids, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
				return err
			}
			for _, id := range ids {
				r, err := staffremove.Remove(ctx, tx, hid, id, by, requestID)
				if err != nil {
					return err
				}
				maps.Copy(revoked, r)
			}
			return nil
		},
		func(tx pgx.Tx) error {
			if len(ids) == 0 {
				return nil
			}
			return audit.Write(ctx, tx, audit.Event{ActorID: by.String(), RequestID: requestID,
				Action: "hospital.accounts_released", Entity: "hospital", EntityID: hid.String(),
				Payload: map[string]any{"hospital_id": hid.String(), "accounts_released": len(ids),
					"sessions_revoked": len(revoked), "via": via}})
		})
	if err != nil {
		return 0, nil, err
	}
	return len(ids), revoked, nil
}

// ReleaseAccountsByRef is the CLI's release: the hospital named by ref
// (its id or short code) and the operator by their platform account's
// email, looked up as mhai_platform, then ReleaseAccounts via ViaCLI.
func ReleaseAccountsByRef(ctx context.Context, pool *pgxpool.Pool, ref, byEmail string) (uuid.UUID, int, error) {
	cond, arg, err := account.HospitalWhere(ref)
	if err != nil {
		return uuid.Nil, 0, err
	}
	var hid, by uuid.UUID
	err = db.WithPlatform(ctx, pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT id FROM hospitals WHERE `+cond, arg).Scan(&hid); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNoSuchHospital
			}
			return err
		}
		err := tx.QueryRow(ctx, `SELECT u.id FROM users u WHERE u.email = $1 AND u.hospital_id IS NULL AND u.is_active
			AND EXISTS (SELECT 1 FROM user_roles r WHERE r.user_id = u.id AND r.role = 'platform_admin')`,
			account.NormaliseEmail(byEmail)).Scan(&by)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotPlatformAdmin
		}
		return err
	})
	if err != nil {
		return uuid.Nil, 0, err
	}
	n, _, err := ReleaseAccounts(ctx, pool, hid, by, ViaCLI, "")
	return hid, n, err
}

// hospitalReleaseAccounts is POST /platform/hospitals/{id}/release-accounts.
func (d Deps) hospitalReleaseAccounts(w http.ResponseWriter, r *http.Request) {
	p, ok := caller(w, r)
	if !ok {
		return
	}
	hid, ok := pagePath(w, r)
	if !ok {
		return
	}
	var in releaseIn
	if !httpx.Decode(w, r, &in) {
		return
	}
	d.statusChange(w, r, p, hid, "release accounts",
		func(status string, _ *string) bool { return status == "deactivated" }, in.MFACode, in.BackupCode,
		func(ctx context.Context) (any, map[string][]string, error) {
			n, revoked, err := ReleaseAccounts(ctx, d.Pool, hid, p.UserID, ViaPlatform, httpx.RequestIDFrom(ctx))
			switch {
			case errors.Is(err, ErrNoSuchHospital):
				err = errNoHospital
			case errors.Is(err, ErrNotDeactivated):
				err = errWrongState
			}
			return Released{HospitalID: hid.String(), AccountsReleased: n}, revoked, err
		})
}
