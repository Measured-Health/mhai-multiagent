package platform

// Interactive consultations, the platform's side (owner's decisions of 2 Dec
// 2026; design §3.3, §19):
//
//	GET /platform/hospitals/{id}/interactive  the position, limits, ceilings and choices
//	PUT /platform/hospitals/{id}/interactive  change any of them
//
// A platform admin may set the position (off, shadow, clarify,
// clarify_and_follow_ups), the hospital's five limits (any choice) and the
// ceilings a hospital admin can't exceed (null: none). Anything raised (a
// higher position, a higher limit, a higher or removed ceiling) needs a
// fresh step-up code; a change that only lowers needs none, so switching a
// hospital off or down is one step. A position above shadow is refused
// while the hospital's route is a cloud provider (409 route_unsupported:
// v1 is own and local routes only). Every change is audited
// (hospital.interactive_changed: old and new values, the actor, raised).

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/hospital"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
)

var icPositions = []string{"off", "shadow", "clarify", "clarify_and_follow_ups"}

// icLimitNames are the five limits, in order, with their choices.
var icLimitNames = []string{"follow_ups", "clarify_rounds", "clarify_items", "open_hours", "turns_per_hour"}

func icChoices(name string) []int {
	switch name {
	case "follow_ups":
		return hospital.Limits.InteractiveFollowUps
	case "clarify_rounds":
		return hospital.Limits.InteractiveClarifyRounds
	case "clarify_items":
		return hospital.Limits.InteractiveClarifyItems
	case "open_hours":
		return hospital.Limits.InteractiveOpenHours
	case "turns_per_hour":
		return hospital.Limits.InteractiveTurnsPerHour
	}
	return nil
}

// InteractiveChoicesOut are the allowed values.
type InteractiveChoicesOut struct {
	Positions    []string `json:"positions"`
	FollowUps    []int    `json:"follow_ups"`
	ClarifyRound []int    `json:"clarify_rounds"`
	ClarifyItems []int    `json:"clarify_items"`
	OpenHours    []int    `json:"open_hours"`
	TurnsPerHour []int    `json:"turns_per_hour"`
}

// InteractiveOut is both routes' answer.
type InteractiveOut struct {
	HospitalID        string                       `json:"hospital_id"`
	Available         bool                         `json:"available"`
	Position          string                       `json:"position"`
	EffectivePosition string                       `json:"effective_position"`
	CloudRoute        bool                         `json:"cloud_route"`
	Limits            *hospital.InteractiveLimits  `json:"limits"`
	Effective         hospital.InteractiveLimits   `json:"effective"`
	Ceilings          hospital.InteractiveCeilings `json:"ceilings"`
	SettingsVersion   *int                         `json:"settings_version"`
	Choices           InteractiveChoicesOut        `json:"choices"`
}

func registerInteractive(m *authz.Mux, d Deps) {
	authz.Route(m, http.MethodGet, "/platform/hospitals/{id}/interactive",
		authz.Rule{Platform: true, NeedsMFA: true, AnyRole: []string{authz.RolePlatformAdmin, authz.RoleAuditor}},
		http.HandlerFunc(d.interactiveGet))
	authz.Route(m, http.MethodPut, "/platform/hospitals/{id}/interactive",
		authz.Rule{Platform: true, NeedsMFA: true, AnyRole: []string{authz.RolePlatformAdmin}, Write: true, StepUp: true},
		http.HandlerFunc(d.interactivePut))
}

// icState is a hospital's stored state.
type icState struct {
	position string
	cloud    bool
	limits   map[string]int  // nil: no settings row (the defaults apply)
	ceilings map[string]*int // name -> ceiling or nil
	version  *int
}

func readInteractive(ctx context.Context, tx pgx.Tx, hid uuid.UUID, lock bool) (icState, error) {
	st := icState{position: "clarify_and_follow_ups", ceilings: map[string]*int{}}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM hospitals WHERE id = $1)`, hid).Scan(&exists); err != nil {
		return st, err
	}
	if !exists {
		return st, ErrNoSuchHospital
	}
	if lock {
		// Serialises this hospital's policy writes (as ApplyModelPolicy).
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mhai.model_policy'), hashtext($1::text))`, hid.String()); err != nil {
			return st, err
		}
	}
	var ceil [5]*int16
	err := tx.QueryRow(ctx, `SELECT interactive, cloud_provider IS NOT NULL, ic_follow_ups_max, ic_clarify_rounds_max,
			ic_clarify_items_max, ic_open_hours_max, ic_turns_per_hour_max
		FROM hospital_model_policy WHERE hospital_id = $1`, hid).
		Scan(&st.position, &st.cloud, &ceil[0], &ceil[1], &ceil[2], &ceil[3], &ceil[4])
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return st, err
	}
	for i, n := range icLimitNames {
		if ceil[i] != nil {
			v := int(*ceil[i])
			st.ceilings[n] = &v
		} else {
			st.ceilings[n] = nil
		}
	}
	// The platform role holds nothing on hospital_settings: its limits
	// come through mhai_platform_interactive_limits (00069).
	var lim [5]*int16
	var version *int32
	var found bool
	if err := tx.QueryRow(ctx, `SELECT present, follow_ups, clarify_rounds, clarify_items, open_hours, turns_per_hour, version
		FROM mhai_platform_interactive_limits($1)`, hid).Scan(&found, &lim[0], &lim[1], &lim[2], &lim[3], &lim[4], &version); err != nil {
		return st, err
	}
	if found {
		st.limits = map[string]int{}
		for i, n := range icLimitNames {
			if lim[i] == nil {
				return st, errors.New("platform: a limit is missing")
			}
			st.limits[n] = int(*lim[i])
		}
		if version != nil {
			v := int(*version)
			st.version = &v
		}
	}
	if !slices.Contains(icPositions, st.position) {
		return st, errors.New("platform: unknown interactive position")
	}
	return st, nil
}

func defaultLimit(name string) int {
	l := hospital.DefaultInteractiveLimits
	switch name {
	case "follow_ups":
		return l.FollowUps
	case "clarify_rounds":
		return l.ClarifyRounds
	case "clarify_items":
		return l.ClarifyItems
	case "open_hours":
		return l.OpenHours
	}
	return l.TurnsPerHour
}

func toLimits(m map[string]int) hospital.InteractiveLimits {
	return hospital.InteractiveLimits{FollowUps: m["follow_ups"], ClarifyRounds: m["clarify_rounds"], ClarifyItems: m["clarify_items"],
		OpenHours: m["open_hours"], TurnsPerHour: m["turns_per_hour"]}
}

func (d Deps) interactiveOut(hid uuid.UUID, st icState) InteractiveOut {
	eff := map[string]int{}
	for _, n := range icLimitNames {
		v := defaultLimit(n)
		if st.limits != nil {
			v = st.limits[n]
		}
		if c := st.ceilings[n]; c != nil && *c < v {
			v = *c
		}
		eff[n] = v
	}
	effective := st.position
	if st.cloud && (effective == "clarify" || effective == "clarify_and_follow_ups") {
		effective = "shadow"
	}
	out := InteractiveOut{HospitalID: hid.String(), Available: d.Interactive && effective != "off", Position: st.position,
		EffectivePosition: effective, CloudRoute: st.cloud, Effective: toLimits(eff), SettingsVersion: st.version,
		Ceilings: hospital.InteractiveCeilings{FollowUps: st.ceilings["follow_ups"], ClarifyRounds: st.ceilings["clarify_rounds"],
			ClarifyItems: st.ceilings["clarify_items"], OpenHours: st.ceilings["open_hours"], TurnsPerHour: st.ceilings["turns_per_hour"]},
		Choices: InteractiveChoicesOut{Positions: icPositions, FollowUps: hospital.Limits.InteractiveFollowUps,
			ClarifyRound: hospital.Limits.InteractiveClarifyRounds, ClarifyItems: hospital.Limits.InteractiveClarifyItems,
			OpenHours: hospital.Limits.InteractiveOpenHours, TurnsPerHour: hospital.Limits.InteractiveTurnsPerHour}}
	if st.limits != nil {
		l := toLimits(st.limits)
		out.Limits = &l
	}
	return out
}

// interactiveGet is GET /platform/hospitals/{id}/interactive. Not recorded:
// platform configuration, as the model policy.
func (d Deps) interactiveGet(w http.ResponseWriter, r *http.Request) {
	p, ok := caller(w, r)
	if !ok {
		return
	}
	hid, ok := pathHospital(r)
	if !ok || r.URL.RawQuery != "" {
		httpx.Error(w, r, "not_found")
		return
	}
	var st icState
	err := d.tx(r.Context(), func(tx pgx.Tx) error {
		var err error
		st, err = readInteractive(r.Context(), tx, hid, false)
		return err
	})
	switch {
	case errors.Is(err, ErrNoSuchHospital):
		httpx.Error(w, r, "not_found")
	case err != nil:
		d.fail(w, r, p, "interactive read")
	default:
		httpx.JSON(w, http.StatusOK, d.interactiveOut(hid, st))
	}
}

// InteractiveIn is the PUT body: any of the position, limits and ceilings;
// settings_version is required with limits (the hospital's settings
// version, as the hospital admin's PATCH).
type InteractiveIn struct {
	Position        *string                    `json:"position"`
	Limits          map[string]int             `json:"limits"`
	Ceilings        map[string]json.RawMessage `json:"ceilings"`
	SettingsVersion *int                       `json:"settings_version"`
	MFACode         string                     `json:"mfa_code,omitempty"`
	BackupCode      string                     `json:"backup_code,omitempty"`
}

// icChange is a validated PUT.
type icChange struct {
	position *string
	limits   map[string]int
	ceilings map[string]*int
}

var errICInvalid = errors.New("platform: invalid interactive change")

func (in InteractiveIn) change() (icChange, error) {
	c := icChange{position: in.Position, limits: in.Limits, ceilings: map[string]*int{}}
	if in.Position == nil && len(in.Limits) == 0 && len(in.Ceilings) == 0 {
		return c, errICInvalid
	}
	if in.Position != nil && !slices.Contains(icPositions, *in.Position) {
		return c, errICInvalid
	}
	if len(in.Limits) > 0 && (in.SettingsVersion == nil || *in.SettingsVersion < 1) {
		return c, errICInvalid
	}
	for n, v := range in.Limits {
		if !slices.Contains(icChoices(n), v) {
			return c, errICInvalid
		}
	}
	for n, raw := range in.Ceilings {
		if icChoices(n) == nil {
			return c, errICInvalid
		}
		if string(raw) == "null" {
			c.ceilings[n] = nil
			continue
		}
		var v int
		if err := json.Unmarshal(raw, &v); err != nil || !slices.Contains(icChoices(n), v) {
			return c, errICInvalid
		}
		c.ceilings[n] = &v
	}
	return c, nil
}

// diff is what c changes against st: the audit's payload parts and whether
// anything is raised.
func (c icChange) diff(st icState) (position map[string]any, limits, ceilings map[string]any, raised bool) {
	limits, ceilings = map[string]any{}, map[string]any{}
	if c.position != nil && *c.position != st.position {
		position = map[string]any{"old": st.position, "new": *c.position}
		raised = slices.Index(icPositions, *c.position) > slices.Index(icPositions, st.position)
	}
	for _, n := range icLimitNames {
		v, ok := c.limits[n]
		if !ok {
			continue
		}
		old := defaultLimit(n)
		if st.limits != nil {
			old = st.limits[n]
		}
		if v != old {
			limits[n] = map[string]any{"old": old, "new": v}
			raised = raised || v > old
		}
	}
	for _, n := range icLimitNames {
		nc, ok := c.ceilings[n]
		if !ok {
			continue
		}
		oc := st.ceilings[n]
		switch {
		case oc == nil && nc == nil:
			continue
		case oc != nil && nc != nil && *oc == *nc:
			continue
		}
		ceilings[n] = map[string]any{"old": intOrNil(oc), "new": intOrNil(nc)}
		raised = raised || nc == nil || (oc != nil && *nc > *oc)
	}
	return position, limits, ceilings, raised
}

func intOrNil(p *int) any {
	if p == nil {
		return nil
	}
	return *p
}

// interactivePut is PUT /platform/hospitals/{id}/interactive.
func (d Deps) interactivePut(w http.ResponseWriter, r *http.Request) {
	p, ok := caller(w, r)
	if !ok {
		return
	}
	hid, ok := pathHospital(r)
	if !ok || r.URL.RawQuery != "" {
		httpx.Error(w, r, "not_found")
		return
	}
	var in InteractiveIn
	if !httpx.Decode(w, r, &in) {
		return
	}
	c, err := in.change()
	if err != nil {
		httpx.Error(w, r, "validation_failed")
		return
	}
	ctx := r.Context()
	var st icState
	if err := d.tx(ctx, func(tx pgx.Tx) error {
		var err error
		st, err = readInteractive(ctx, tx, hid, false)
		return err
	}); err != nil {
		if errors.Is(err, ErrNoSuchHospital) {
			httpx.Error(w, r, "not_found")
			return
		}
		d.fail(w, r, p, "interactive read")
		return
	}
	if c.position != nil && st.cloud && slices.Index(icPositions, *c.position) > slices.Index(icPositions, "shadow") {
		httpx.Error(w, r, "route_unsupported")
		return
	}
	_, _, _, raised := c.diff(st)
	if raised {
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
	var out InteractiveOut
	err = d.tx(ctx, func(tx pgx.Tx) error {
		now, err := readInteractive(ctx, tx, hid, true)
		if err != nil {
			return err
		}
		if c.position != nil && now.cloud && slices.Index(icPositions, *c.position) > slices.Index(icPositions, "shadow") {
			return errRouteCloud
		}
		pos, limits, ceilings, raisedNow := c.diff(now)
		// What the code was checked for is what is saved.
		if raisedNow && !raised {
			return errICConflict
		}
		if len(c.limits) > 0 {
			if now.version == nil || *now.version != *in.SettingsVersion {
				return errICConflict
			}
		}
		if pos == nil && len(limits) == 0 && len(ceilings) == 0 {
			out = d.interactiveOut(hid, now)
			return nil
		}
		next := now
		if c.position != nil {
			next.position = *c.position
		}
		for n, v := range c.ceilings {
			next.ceilings[n] = v
		}
		if pos != nil || len(ceilings) > 0 {
			// The position is written only when this request names one, so
			// a ceilings-only change never puts back a position a hospital
			// admin's switch-off wrote meanwhile (the switch-off takes the
			// same advisory lock, mhai_interactive_off, 00069).
			var position any
			if c.position != nil {
				position = *c.position
			}
			if _, err := tx.Exec(ctx, `INSERT INTO hospital_model_policy (hospital_id, interactive, ic_follow_ups_max, ic_clarify_rounds_max,
					ic_clarify_items_max, ic_open_hours_max, ic_turns_per_hour_max, updated_by, updated_at)
				VALUES ($1, COALESCE($2::text, 'clarify_and_follow_ups'), $3, $4, $5, $6, $7, $8, now())
				ON CONFLICT (hospital_id) DO UPDATE SET interactive = COALESCE($2::text, hospital_model_policy.interactive),
					ic_follow_ups_max = EXCLUDED.ic_follow_ups_max, ic_clarify_rounds_max = EXCLUDED.ic_clarify_rounds_max,
					ic_clarify_items_max = EXCLUDED.ic_clarify_items_max, ic_open_hours_max = EXCLUDED.ic_open_hours_max,
					ic_turns_per_hour_max = EXCLUDED.ic_turns_per_hour_max,
					updated_by = EXCLUDED.updated_by, updated_at = EXCLUDED.updated_at`,
				hid, position, next.ceilings["follow_ups"], next.ceilings["clarify_rounds"], next.ceilings["clarify_items"],
				next.ceilings["open_hours"], next.ceilings["turns_per_hour"], p.UserID); err != nil {
				return err
			}
		}
		if len(limits) > 0 {
			l := map[string]*int16{}
			for n, v := range c.limits {
				x := int16(v)
				l[n] = &x
			}
			var set bool
			if err := tx.QueryRow(ctx, `SELECT mhai_platform_set_interactive_limits($1, $2, $3, $4, $5, $6, $7, $8)`,
				hid, *in.SettingsVersion, l["follow_ups"], l["clarify_rounds"], l["clarify_items"], l["open_hours"], l["turns_per_hour"],
				p.UserID).Scan(&set); err != nil {
				return err
			}
			if !set {
				return errICConflict
			}
		}
		payload := map[string]any{"hospital_id": hid.String(), "raised": raisedNow, "via": "platform"}
		if pos != nil {
			payload["position"] = pos
		}
		if len(limits) > 0 {
			payload["limits"] = limits
		}
		if len(ceilings) > 0 {
			payload["ceilings"] = ceilings
		}
		if err := audit.Write(ctx, tx, audit.Event{ActorID: p.UserID.String(), RequestID: httpx.RequestIDFrom(ctx),
			Action: "hospital.interactive_changed", Entity: "hospital", EntityID: hid.String(), Payload: payload}); err != nil {
			return err
		}
		after, err := readInteractive(ctx, tx, hid, false)
		if err != nil {
			return err
		}
		out = d.interactiveOut(hid, after)
		return nil
	})
	switch {
	case errors.Is(err, ErrNoSuchHospital):
		httpx.Error(w, r, "not_found")
	case errors.Is(err, errRouteCloud):
		httpx.Error(w, r, "route_unsupported")
	case errors.Is(err, errICConflict):
		httpx.Error(w, r, "conflict")
	case err != nil:
		d.fail(w, r, p, "interactive write")
	default:
		httpx.JSON(w, http.StatusOK, out)
	}
}

var (
	errRouteCloud = errors.New("platform: a cloud route takes no interactive position above shadow")
	errICConflict = errors.New("platform: the interactive setting changed meanwhile")
)
