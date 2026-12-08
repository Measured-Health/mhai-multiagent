package platform

// Paste your clinical notes, the platform's side (design
// docs/specs/2026-12-08-clinical-notes-input-design.md §3.3, §8.4; owner,
// 8 Dec 2026, §14 Q6):
//
//	GET /platform/hospitals/{id}/notes-input  whether the hospital has it on
//	PUT /platform/hospitals/{id}/notes-input  {enabled, mfa_code | backup_code}
//
// Only a platform admin turns it on, and always with a fresh step-up code
// (a loosening); turning it off needs none, so it is one step. Every change
// is audited (hospital.notes_input_changed: old and new values, via
// platform). The write takes the policy's advisory lock, as the hospital
// admin's switch-off (mhai_notes_input_off, migration 00070), so the two
// never interleave.

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
)

// NotesInputOut is both routes' answer. enabled is the hospital's own
// switch; available is enabled with CORE_NOTES_INPUT on (what clinicians
// get).
type NotesInputOut struct {
	HospitalID string `json:"hospital_id"`
	Enabled    bool   `json:"enabled"`
	Available  bool   `json:"available"`
}

// NotesInputIn is the PUT body.
type NotesInputIn struct {
	Enabled    *bool  `json:"enabled"`
	MFACode    string `json:"mfa_code,omitempty"`
	BackupCode string `json:"backup_code,omitempty"`
}

func registerNotesInput(m *authz.Mux, d Deps) {
	authz.Route(m, http.MethodGet, "/platform/hospitals/{id}/notes-input",
		authz.Rule{Platform: true, NeedsMFA: true, AnyRole: []string{authz.RolePlatformAdmin, authz.RoleAuditor}},
		http.HandlerFunc(d.notesInputGet))
	authz.Route(m, http.MethodPut, "/platform/hospitals/{id}/notes-input",
		authz.Rule{Platform: true, NeedsMFA: true, AnyRole: []string{authz.RolePlatformAdmin}, Write: true, StepUp: true},
		http.HandlerFunc(d.notesInputPut))
}

// readNotesInput is hospital hid's stored value (off with no policy row),
// optionally under the policy's advisory lock.
func readNotesInput(ctx context.Context, tx pgx.Tx, hid uuid.UUID, lock bool) (string, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM hospitals WHERE id = $1)`, hid).Scan(&exists); err != nil {
		return "", err
	}
	if !exists {
		return "", ErrNoSuchHospital
	}
	if lock {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mhai.model_policy'), hashtext($1::text))`, hid.String()); err != nil {
			return "", err
		}
	}
	pos := "off"
	err := tx.QueryRow(ctx, `SELECT notes_input FROM hospital_model_policy WHERE hospital_id = $1`, hid).Scan(&pos)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	if pos != "off" && pos != "parser" {
		return "", errors.New("platform: unknown notes input position")
	}
	return pos, nil
}

func (d Deps) notesInputOut(hid uuid.UUID, pos string) NotesInputOut {
	return NotesInputOut{HospitalID: hid.String(), Enabled: pos == "parser", Available: d.NotesInput && pos == "parser"}
}

// notesInputGet is GET /platform/hospitals/{id}/notes-input. Not recorded:
// platform configuration, as the model policy.
func (d Deps) notesInputGet(w http.ResponseWriter, r *http.Request) {
	p, ok := caller(w, r)
	if !ok {
		return
	}
	hid, ok := pathHospital(r)
	if !ok || r.URL.RawQuery != "" {
		httpx.Error(w, r, "not_found")
		return
	}
	var pos string
	err := d.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		pos, err = readNotesInput(r.Context(), tx, hid, false)
		return err
	})
	switch {
	case errors.Is(err, ErrNoSuchHospital):
		httpx.Error(w, r, "not_found")
	case err != nil:
		d.fail(w, r, p, "notes input read")
	default:
		httpx.JSON(w, http.StatusOK, d.notesInputOut(hid, pos))
	}
}

// notesInputPut is PUT /platform/hospitals/{id}/notes-input. Turning on
// always takes a fresh code, whatever the stored value; the same value
// again writes nothing.
func (d Deps) notesInputPut(w http.ResponseWriter, r *http.Request) {
	p, ok := caller(w, r)
	if !ok {
		return
	}
	hid, ok := pathHospital(r)
	if !ok || r.URL.RawQuery != "" {
		httpx.Error(w, r, "not_found")
		return
	}
	var in NotesInputIn
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in.Enabled == nil {
		httpx.Error(w, r, "validation_failed")
		return
	}
	ctx := r.Context()
	next := "off"
	if *in.Enabled {
		next = "parser"
		// The hospital must exist before a code is spent on it.
		if err := d.tx(ctx, func(tx pgx.Tx) error {
			_, err := readNotesInput(ctx, tx, hid, false)
			return err
		}); err != nil {
			if errors.Is(err, ErrNoSuchHospital) {
				httpx.Error(w, r, "not_found")
				return
			}
			d.fail(w, r, p, "notes input read")
			return
		}
		if d.Auth == nil {
			httpx.Error(w, r, "not_ready")
			return
		}
		if in.MFACode == "" && in.BackupCode == "" {
			httpx.Error(w, r, "mfa_required")
			return
		}
		if err := d.Auth.StepUpAudited(r, in.MFACode, in.BackupCode); err != nil {
			d.Auth.WriteStepUpError(w, r, err)
			return
		}
	}
	var out NotesInputOut
	err := d.tx(ctx, func(tx pgx.Tx) error {
		old, err := readNotesInput(ctx, tx, hid, true)
		if err != nil {
			return err
		}
		if old != next {
			if _, err := tx.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id, notes_input, updated_by, updated_at)
				VALUES ($1, $2, $3, now())
				ON CONFLICT (hospital_id) DO UPDATE SET notes_input = EXCLUDED.notes_input,
					updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`, hid, next, p.UserID); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, audit.Event{ActorID: p.UserID.String(), RequestID: httpx.RequestIDFrom(ctx),
				Action: "hospital.notes_input_changed", Entity: "hospital", EntityID: hid.String(),
				Payload: map[string]any{"hospital_id": hid.String(), "old": old, "new": next, "via": "platform"}}); err != nil {
				return err
			}
		}
		out = d.notesInputOut(hid, next)
		return nil
	})
	switch {
	case errors.Is(err, ErrNoSuchHospital):
		httpx.Error(w, r, "not_found")
	case err != nil:
		d.fail(w, r, p, "notes input write")
	default:
		httpx.JSON(w, http.StatusOK, out)
	}
}
