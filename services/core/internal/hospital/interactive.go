package hospital

// Interactive consultations, the hospital admin's side (owner's decisions
// of 2 Dec 2026; design §19): the five limits, chosen in Settings from the
// closed lists in Limits and under the platform's ceilings, and the
// switch-off. Raising a limit is a loosening (a fresh step-up code, as a
// longer idle timeout); lowering is immediate. The position itself is the
// platform's: a hospital admin can only switch it off
// (POST /hospital/settings/interactive/off, no step-up: switching off must
// be fast), through mhai_interactive_off, which writes only off and only for
// the caller's hospital.

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
)

// DefaultInteractiveLimits are the design's limits (§4.5) and 00069's
// column defaults.
var DefaultInteractiveLimits = InteractiveLimits{FollowUps: 5, ClarifyRounds: 2, ClarifyItems: 3, OpenHours: 12, TurnsPerHour: 30}

var interactivePositions = []string{"off", "shadow", "clarify", "clarify_and_follow_ups"}

// loadInteractive reads the caller's hospital's position, effective limits
// and ceilings (mhai_interactive_settings: the caller's hospital only).
func loadInteractive(ctx context.Context, tx pgx.Tx, out *InteractiveOut) error {
	var fu, cr, ci, oh, tph int16
	var fuMax, crMax, ciMax, ohMax, tphMax *int16
	if err := tx.QueryRow(ctx, `SELECT stored, effective, cloud, follow_ups, clarify_rounds, clarify_items, open_hours,
			turns_per_hour, follow_ups_max, clarify_rounds_max, clarify_items_max, open_hours_max, turns_per_hour_max
		FROM mhai_interactive_settings()`).Scan(&out.Position, &out.EffectivePosition, &out.CloudRoute, &fu, &cr, &ci, &oh, &tph,
		&fuMax, &crMax, &ciMax, &ohMax, &tphMax); err != nil {
		return err
	}
	if !slices.Contains(interactivePositions, out.Position) || !slices.Contains(interactivePositions, out.EffectivePosition) {
		return errors.New("hospital: unknown interactive position")
	}
	out.Effective = InteractiveLimits{FollowUps: int(fu), ClarifyRounds: int(cr), ClarifyItems: int(ci), OpenHours: int(oh),
		TurnsPerHour: int(tph)}
	ptr := func(v *int16) *int {
		if v == nil {
			return nil
		}
		n := int(*v)
		return &n
	}
	out.Ceilings = InteractiveCeilings{FollowUps: ptr(fuMax), ClarifyRounds: ptr(crMax), ClarifyItems: ptr(ciMax),
		OpenHours: ptr(ohMax), TurnsPerHour: ptr(tphMax)}
	return nil
}

// interactiveField is one limit as the PATCH names it.
type interactiveField struct {
	name, key string // the PATCH field and the audit's limit name
	choices   []int
	in        func(settingsIn) *int
	cur       func(InteractiveLimits) int
	ceiling   func(InteractiveCeilings) *int
}

var interactiveFields = []interactiveField{
	{"interactive_follow_ups", "follow_ups", Limits.InteractiveFollowUps,
		func(s settingsIn) *int { return s.InteractiveFollowUps }, func(l InteractiveLimits) int { return l.FollowUps },
		func(c InteractiveCeilings) *int { return c.FollowUps }},
	{"interactive_clarify_rounds", "clarify_rounds", Limits.InteractiveClarifyRounds,
		func(s settingsIn) *int { return s.InteractiveClarifyRounds }, func(l InteractiveLimits) int { return l.ClarifyRounds },
		func(c InteractiveCeilings) *int { return c.ClarifyRounds }},
	{"interactive_clarify_items", "clarify_items", Limits.InteractiveClarifyItems,
		func(s settingsIn) *int { return s.InteractiveClarifyItems }, func(l InteractiveLimits) int { return l.ClarifyItems },
		func(c InteractiveCeilings) *int { return c.ClarifyItems }},
	{"interactive_open_hours", "open_hours", Limits.InteractiveOpenHours,
		func(s settingsIn) *int { return s.InteractiveOpenHours }, func(l InteractiveLimits) int { return l.OpenHours },
		func(c InteractiveCeilings) *int { return c.OpenHours }},
	{"interactive_turns_per_hour", "turns_per_hour", Limits.InteractiveTurnsPerHour,
		func(s settingsIn) *int { return s.InteractiveTurnsPerHour }, func(l InteractiveLimits) int { return l.TurnsPerHour },
		func(c InteractiveCeilings) *int { return c.TurnsPerHour }},
}

// validInteractive: each given limit is one of its choices.
func validInteractive(in settingsIn) bool {
	for _, f := range interactiveFields {
		if v := f.in(in); v != nil && !slices.Contains(f.choices, *v) {
			return false
		}
	}
	return true
}

// aboveCeiling: a given limit is over the platform's ceiling for it.
func aboveCeiling(in settingsIn, c InteractiveCeilings) bool {
	for _, f := range interactiveFields {
		if v, max := f.in(in), f.ceiling(c); v != nil && max != nil && *v > *max {
			return true
		}
	}
	return false
}

// interactiveChange is what a PATCH changes of the limits against cur: the
// field names, each limit's old and new value, and whether any is raised.
func interactiveChange(in settingsIn, cur InteractiveLimits) (fields []string, limits map[string]any, raised bool) {
	limits = map[string]any{}
	for _, f := range interactiveFields {
		v := f.in(in)
		if v == nil || *v == f.cur(cur) {
			continue
		}
		fields = append(fields, f.name)
		limits[f.key] = map[string]any{"old": f.cur(cur), "new": *v}
		raised = raised || *v > f.cur(cur)
	}
	return fields, limits, raised
}

// interactiveOff is POST /hospital/settings/interactive/off: the caller's
// hospital to off, at once, audited (hospital.interactive_changed, via
// hospital_off). Already off: 200 with nothing written.
func (d Deps) interactiveOff(w http.ResponseWriter, r *http.Request) {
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
		if err := tx.QueryRow(ctx, `SELECT mhai_interactive_off($1)`, p.UserID).Scan(&old); err != nil {
			return err
		}
		if old != "off" {
			if !slices.Contains(interactivePositions, old) {
				return errors.New("hospital: unknown interactive position")
			}
			if err := audit.Write(ctx, tx, audit.Event{ActorID: p.UserID.String(), HospitalID: p.HospitalID.String(),
				RequestID: httpx.RequestIDFrom(ctx), Action: "hospital.interactive_changed", Entity: "hospital",
				EntityID: p.HospitalID.String(), Payload: map[string]any{"hospital_id": p.HospitalID.String(),
					"position": map[string]any{"old": old, "new": "off"}, "raised": false, "via": "hospital_off"}}); err != nil {
				return err
			}
		}
		var err error
		out, err = loadSettings(ctx, tx, p.HospitalID, false)
		return err
	})
	if err != nil {
		d.fail(w, r, p, "interactive off", err)
		return
	}
	d.finish(&out)
	out.Interactive.Available = false
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, http.StatusOK, out)
}
