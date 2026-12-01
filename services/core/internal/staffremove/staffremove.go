// Package staffremove removes a hospital account for good, the one way:
// the hospital admin's DELETE /hospital/staff/{id} (internal/hospital) and
// the platform's release of a deactivated hospital's accounts (POST
// /platform/hospitals/{id}/release-accounts and core hospitals
// release-accounts, internal/platform) both run Remove.
//
// Remove runs in the caller's transaction, as mhai_gateway with the
// account's hospital set (row-level security keeps every statement to that
// hospital) and mhai.user_id the actor. The account is deactivated and
// marked removed; its roles (Analyst through 00030's function), two-step,
// sessions, trusted devices, sign-in password and any live invite or reset
// link go; a correction waiting on it as its reviewer is unassigned; its
// email is replaced by a tombstone, so the address can be used again. Its
// names stay, so past consultations, feedback and audit entries stay
// attributed. One staff.removed entry, by the actor, in the account's
// hospital.
package staffremove

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/analysis"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
)

// Remove removes account id of hospital hid in tx, by actor, and appends
// its staff.removed entry. It returns the sessions it revoked with their
// access token ids, for the denylist after commit.
func Remove(ctx context.Context, tx pgx.Tx, hid, id, actor uuid.UUID, requestID string) (map[string][]string, error) {
	revoked, err := RevokeSessions(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if err := RevokeTokens(ctx, tx, id); err != nil {
		return nil, err
	}
	if _, err := analysis.RemoveAnalyst(ctx, tx, id, requestID); err != nil {
		return nil, err
	}
	for _, q := range []string{
		`DELETE FROM trusted_devices WHERE user_id = $1`,
		`DELETE FROM user_mfa WHERE user_id = $1`,
		`DELETE FROM user_roles WHERE user_id = $1 AND role IN ('hospital_admin', 'clinician')`,
		`UPDATE feedback_events SET assigned_to = NULL WHERE assigned_to = $1 AND status = 'pending_review'`,
		// The tombstone: a reserved domain that can't receive mail,
		// unique by the account's id.
		`UPDATE users SET is_active = false, removed_at = now(), password_hash = NULL, must_change_password = false,
			email = 'removed-' || id::text || '@removed.invalid', staff_version = staff_version + 1 WHERE id = $1`,
	} {
		if _, err := tx.Exec(ctx, q, id); err != nil {
			return nil, err
		}
	}
	if _, err := analysis.AuditAnalystChanges(ctx, tx, requestID); err != nil {
		return nil, err
	}
	err = audit.Write(ctx, tx, audit.Event{ActorID: actor.String(), HospitalID: hid.String(), RequestID: requestID,
		Action: "staff.removed", Entity: "user", EntityID: id.String(),
		Payload: map[string]any{"sessions_revoked": len(revoked)}})
	if err != nil {
		return nil, err
	}
	return revoked, nil
}

// LockStaff takes hospital hid's staff lock for the rest of tx: the staff
// routes' changes (and a release) of one hospital, one at a time.
func LockStaff(ctx context.Context, tx pgx.Tx, hid uuid.UUID) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('mhai_staff:' || $1::text, 0))`, hid)
	return err
}

// RevokeSessions revokes every live session of person id in tx and
// returns them with their access token ids, for the denylist after commit.
func RevokeSessions(ctx context.Context, tx pgx.Tx, id uuid.UUID) (map[string][]string, error) {
	revoked := map[string][]string{}
	rows, err := tx.Query(ctx, `UPDATE sessions SET revoked_at = now() WHERE user_id = $1 AND revoked_at IS NULL
		RETURNING id, access_jti`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sid uuid.UUID
		var jti *uuid.UUID
		if err := rows.Scan(&sid, &jti); err != nil {
			return nil, err
		}
		var js []string
		if jti != nil {
			js = append(js, jti.String())
		}
		revoked[sid.String()] = js
	}
	return revoked, rows.Err()
}

// RevokeTokens ends every live token of person id (removal, deactivation).
func RevokeTokens(ctx context.Context, tx pgx.Tx, id uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE account_tokens SET revoked_at = now() WHERE user_id = $1 AND used_at IS NULL AND revoked_at IS NULL`, id)
	return err
}
