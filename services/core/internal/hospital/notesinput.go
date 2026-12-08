package hospital

// Paste your clinical notes, the hospital admin's side (owner's decision
// of 8 Dec 2026, design §14 Q6): a hospital admin can't turn it on (only a
// platform admin, with step-up), but any hospital admin can turn it off for
// their own hospital at once, with no code (POST
// /hospital/settings/notes-input/off), through mhai_notes_input_off, which
// writes only off and only for the caller's hospital (migration 00070).

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
)

// NotesInputOut is the settings reply's notes_input: enabled is true only
// when the deployment switch is on and the hospital's is on.
type NotesInputOut struct {
	Enabled bool `json:"enabled"`
	// stored is the hospital's own value (off or parser).
	stored string
}

// loadNotesInput reads the caller's hospital's notes_input.
func loadNotesInput(ctx context.Context, tx pgx.Tx, hid uuid.UUID, out *NotesInputOut) error {
	if err := tx.QueryRow(ctx, `SELECT mhai_notes_input_position($1)`, hid).Scan(&out.stored); err != nil {
		return err
	}
	if out.stored != "off" && out.stored != "parser" {
		return errors.New("hospital: unknown notes input position")
	}
	return nil
}

// finish sets the reply's availability from the deployment switches.
func (d Deps) finish(out *SettingsOut) {
	out.Interactive.Available = d.Interactive && out.Interactive.EffectivePosition != "off"
	out.NotesInput.Enabled = d.NotesInput && out.NotesInput.stored == "parser"
}

// notesInputOff is POST /hospital/settings/notes-input/off: the caller's
// hospital to off, at once, audited (hospital.notes_input_changed, via
// hospital_off). Already off: 200 with nothing written. Works whatever
// CORE_NOTES_INPUT says: switching off is always allowed.
func (d Deps) notesInputOff(w http.ResponseWriter, r *http.Request) {
	p, ok := caller(w, r)
	if !ok {
		return
	}
	if r.URL.RawQuery != "" {
		httpx.Error(w, r, "validation_failed")
		return
	}
	ctx := r.Context()
	var out SettingsOut
	err := d.tx(ctx, func(tx pgx.Tx) error {
		var old string
		if err := tx.QueryRow(ctx, `SELECT mhai_notes_input_off($1)`, p.UserID).Scan(&old); err != nil {
			return err
		}
		if old != "off" {
			if old != "parser" {
				return errors.New("hospital: unknown notes input position")
			}
			if err := audit.Write(ctx, tx, audit.Event{ActorID: p.UserID.String(), HospitalID: p.HospitalID.String(),
				RequestID: httpx.RequestIDFrom(ctx), Action: "hospital.notes_input_changed", Entity: "hospital",
				EntityID: p.HospitalID.String(), Payload: map[string]any{"hospital_id": p.HospitalID.String(),
					"old": old, "new": "off", "via": "hospital_off"}}); err != nil {
				return err
			}
		}
		var err error
		out, err = loadSettings(ctx, tx, p.HospitalID, false)
		return err
	})
	if err != nil {
		d.fail(w, r, p, "notes input off", err)
		return
	}
	d.finish(&out)
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, http.StatusOK, out)
}
