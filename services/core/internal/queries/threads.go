package queries

// Interactive consultations (docs/specs/2026-12-01-interactive-consultations-design.md
// §6; owner's decisions of 2 Dec 2026, §19): a consultation is a thread of
// turns, each a clinical_queries row run through the whole checked
// pipeline.
//
//	POST /queries/{id}/turns          a follow-up, or the answers to a clarification
//	GET  /queries/{id}/thread         the caller's own thread: turns, state and limits
//	POST /clarifications/{id}/rating  "Was this needed?"
//
// All three are 404 while CORE_INTERACTIVE_CONSULTATIONS is off. Only the
// clinician who started a consultation reads or continues it (D9): every
// read is WHERE created_by = caller under RLS, so another clinician's or
// another hospital's id is 404. The patient, urgency and specialty come
// from the root (the lineage trigger copies them); the limits are the
// hospital's current ones (mhai_interactive_settings), read after the root
// is locked, so a lowered limit applies to the next turn and never cuts one
// in flight. Nothing a clinician typed or answered is logged or audited:
// the audit carries ids, the turn's kind and number.

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/clarify"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/intel"
)

// Fixed bounds of a thread (design §4.5; not hospital settings).
const (
	minFollowUp = 3
	maxFollowUp = 1000
	// ClarificationMarker is a clarification turn's clinical_question: the
	// question being answered is the parent's (§5.5).
	ClarificationMarker = "[details added]"
)

// Positions, lowest first.
var positions = []string{"off", "shadow", "clarify", "clarify_and_follow_ups"}

func positionRank(p string) int { return slices.Index(positions, p) }

// Settings are the hospital's effective position and limits now.
type Settings struct {
	Stored, Effective string
	Cloud             bool
	FollowUps         int
	ClarifyRounds     int
	ClarifyItems      int
	OpenHours         int
	TurnsPerHour      int
}

// readSettings reads the caller's hospital's (mhai.hospital_id) position and
// effective limits.
func readSettings(ctx context.Context, tx pgx.Tx) (Settings, error) {
	var s Settings
	var fu, cr, ci, oh, tph int16
	err := tx.QueryRow(ctx, `SELECT stored, effective, cloud, follow_ups, clarify_rounds, clarify_items, open_hours, turns_per_hour
		FROM mhai_interactive_settings()`).Scan(&s.Stored, &s.Effective, &s.Cloud, &fu, &cr, &ci, &oh, &tph)
	s.FollowUps, s.ClarifyRounds, s.ClarifyItems, s.OpenHours, s.TurnsPerHour = int(fu), int(cr), int(ci), int(oh), int(tph)
	if positionRank(s.Stored) < 0 || positionRank(s.Effective) < 0 {
		return s, errors.New("queries: unknown interactive position")
	}
	return s, err
}

// TurnCreateIn is POST /queries/{id}/turns (oneOf by kind).
type TurnCreateIn struct {
	Kind            string                     `json:"kind"`
	Question        *string                    `json:"question,omitempty"`
	ClarificationID *string                    `json:"clarification_id,omitempty"`
	Answers         map[string]json.RawMessage `json:"answers,omitempty"`
	Unavailable     []string                   `json:"unavailable,omitempty"`
}

func (in TurnCreateIn) valid() bool {
	switch in.Kind {
	case "follow_up":
		return in.Question != nil && in.ClarificationID == nil && in.Answers == nil && in.Unavailable == nil &&
			text(*in.Question, minFollowUp, maxFollowUp)
	case "clarification":
		if in.Question != nil || in.ClarificationID == nil || len(in.Answers)+len(in.Unavailable) == 0 ||
			len(in.Answers) > clarify.MaxCodes || len(in.Unavailable) > clarify.MaxCodes {
			return false
		}
		id, err := uuid.Parse(*in.ClarificationID)
		return err == nil && id.String() == *in.ClarificationID
	}
	return false
}

// TurnCreated is the 202 of POST /queries/{id}/turns.
type TurnCreated struct {
	QueryID  string `json:"query_id"`
	ThreadID string `json:"thread_id"`
	TurnNo   int    `json:"turn_no"`
	Status   string `json:"status"`
}

// ClarificationOut is the details a turn asked for, in our own wording.
type ClarificationOut struct {
	ID               string         `json:"id"`
	Codes            []clarify.Item `json:"codes"`
	CatalogueVersion string         `json:"catalogue_version"`
	Answered         bool           `json:"answered"`
	Rating           *string        `json:"rating"`
}

// TurnOut is one turn of ThreadOut.
type TurnOut struct {
	QueryID       string            `json:"query_id"`
	TurnNo        int               `json:"turn_no"`
	TurnKind      string            `json:"turn_kind"`
	Status        string            `json:"status"`
	Outcome       *string           `json:"outcome"`
	Question      string            `json:"question"`
	Added         []clarify.Added   `json:"added"`
	Unavailable   []string          `json:"unavailable"`
	Decision      *string           `json:"decision"`
	TrustBand     *string           `json:"trust_band"`
	RespAvailable bool              `json:"response_available"`
	RedFlag       bool              `json:"red_flag"`
	Clarification *ClarificationOut `json:"clarification"`
	CreatedAt     string            `json:"created_at"`
	// TextPurged (1.55.0): this turn's text was deleted 24 hours after its
	// answer (00071): question "", added and unavailable empty.
	TextPurged bool `json:"text_purged"`
}

// ThreadOut is GET /queries/{id}/thread.
type ThreadOut struct {
	ThreadID           string       `json:"thread_id"`
	ClosesAt           string       `json:"closes_at"`
	State              string       `json:"state"`
	ClosedReason       *string      `json:"closed_reason"`
	FollowUpsLeft      int          `json:"follow_ups_left"`
	ClarificationsLeft int          `json:"clarifications_left"`
	Limits             ThreadLimits `json:"limits"`
	Turns              []TurnOut    `json:"turns"`
}

// ThreadLimits are the hospital's limits the thread is held to now.
type ThreadLimits struct {
	FollowUps     int `json:"follow_ups"`
	ClarifyRounds int `json:"clarify_rounds"`
	OpenHours     int `json:"open_hours"`
	MaxQuestion   int `json:"max_question"`
	// TurnsPerHour is the clinician's questions and turns an hour, first
	// questions included (added in 1.53.0): past it a turn is 429
	// rate_limited with Retry-After.
	TurnsPerHour int `json:"turns_per_hour"`
}

// turnRow is one turn as read for the thread.
type turnRow struct {
	id            uuid.UUID
	turnNo        int
	kind          string
	status        string
	outcome       *string
	question      string
	patientData   []byte
	createdAt     time.Time
	decision      *string
	band          *string
	verified      *bool
	hasResponse   bool
	reasons       []string
	clarID        *uuid.UUID
	clarCodes     []string
	clarVersion   *string
	clarAnswered  bool
	clarRating    *string
	parentCodes   []string // a clarification turn: the codes it answered
	rootCreatedBy uuid.UUID
	// patientLinked: the consultation named an MHAI patient (00069, fixed
	// at insert); patientGone: that patient has since been unlinked (00033:
	// excluded or merged away), so the consultation takes no more turns.
	patientLinked bool
	patientGone   bool
	// purged: the turn's text was deleted (00071); the consultation then
	// takes no more turns (text_deleted).
	purged bool
}

// threadOf reads the caller's own thread of turn id (any turn of it),
// oldest first; lock takes the root FOR UPDATE first. Empty: not theirs.
func threadOf(ctx context.Context, tx pgx.Tx, id, caller uuid.UUID, lock bool) ([]turnRow, error) {
	var thread uuid.UUID
	err := tx.QueryRow(ctx, `SELECT thread_id FROM clinical_queries WHERE id = $1 AND created_by = $2`, id, caller).Scan(&thread)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if lock {
		// Serialises the thread's turns (§6.4).
		var root uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM clinical_queries WHERE id = $1 AND created_by = $2 AND turn_no = 0 FOR UPDATE`,
			thread, caller).Scan(&root)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(ctx, `SELECT q.id, q.turn_no, q.turn_kind, q.status, q.outcome, q.clinical_question, q.patient_data_json,
			q.created_at, d.hga_decision, d.trust_band, d.verified, COALESCE(d.response_text, '') <> '',
			ARRAY(SELECT jsonb_array_elements_text(CASE WHEN jsonb_typeof(d.guardrail_report_json -> 'guard_reasons') = 'array'
			                                             THEN d.guardrail_report_json -> 'guard_reasons' ELSE '[]'::jsonb END)),
			c.id, c.codes, c.catalogue_version, c.answered_by IS NOT NULL, c.rating,
			pc.codes, q.patient_linked, q.patient_linked AND q.patient_id IS NULL, q.text_purged_at IS NOT NULL
		FROM clinical_queries q
		LEFT JOIN clinical_decisions d ON d.query_id = q.id AND d.hospital_id = q.hospital_id
		LEFT JOIN clinical_clarifications c ON c.query_id = q.id AND c.hospital_id = q.hospital_id
		LEFT JOIN clinical_clarifications pc ON q.turn_kind = 'clarification' AND pc.query_id = q.parent_id
		                                      AND pc.hospital_id = q.hospital_id
		WHERE q.thread_id = $1 AND q.created_by = $2
		ORDER BY q.turn_no`, thread, caller)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []turnRow
	for rows.Next() {
		var t turnRow
		if err := rows.Scan(&t.id, &t.turnNo, &t.kind, &t.status, &t.outcome, &t.question, &t.patientData, &t.createdAt,
			&t.decision, &t.band, &t.verified, &t.hasResponse, &t.reasons, &t.clarID, &t.clarCodes, &t.clarVersion,
			&t.clarAnswered, &t.clarRating, &t.parentCodes, &t.patientLinked, &t.patientGone, &t.purged); err != nil {
			return nil, err
		}
		t.rootCreatedBy = caller
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 || out[0].turnNo != 0 {
		return nil, nil
	}
	return out, nil
}

// threadState is what the thread may take now.
type threadState struct {
	state           string // open, busy, closed
	closedReason    string // "" when not closed
	followUpsLeft   int
	clarifyLeft     int
	closesAt        time.Time
	openClarify     *turnRow // the latest turn, when it asked for details and is unanswered
	canFollowUp     bool
	canAnswerClarif bool
	// clarifyPending: the open request for details must be answered (or its
	// items marked "Not available") before a follow-up: the guard would
	// only ask again (design §7.5, security review 2 Dec).
	clarifyPending bool
}

func (t turnRow) terminal() bool {
	return t.status == "completed" || t.status == "failed" || t.status == "cancelled"
}

func (t turnRow) escalatedFor(reason string) bool {
	return t.decision != nil && *t.decision == "ESCALATE" && slices.Contains(t.reasons, reason)
}

// stateOf works out the thread's state from its turns and the hospital's
// settings at now.
// catVersion is the loaded catalogue's version: a request for details made
// under another version can't be answered (its codes may have changed), so
// the thread closes with details_changed rather than refusing every answer.
func stateOf(turns []turnRow, s Settings, on bool, now time.Time, catVersion string) threadState {
	root, latest := turns[0], turns[len(turns)-1]
	st := threadState{closesAt: root.createdAt.Add(time.Duration(s.OpenHours) * time.Hour)}
	followUps, rounds := 0, 0
	redFlag, purged := false, false
	for _, t := range turns {
		if t.purged {
			purged = true
		}
		if t.kind == "follow_up" {
			followUps++
		}
		if t.outcome != nil && *t.outcome == "needs_info" {
			rounds++
		}
		if t.escalatedFor("red_flag") {
			redFlag = true
		}
	}
	st.followUpsLeft = max(0, s.FollowUps-followUps)
	st.clarifyLeft = max(0, s.ClarifyRounds-rounds)
	allowFollowUp := on && s.Effective == "clarify_and_follow_ups"
	allowClarify := on && positionRank(s.Effective) >= positionRank("clarify")
	if !allowFollowUp {
		st.followUpsLeft = 0
	}
	if !allowClarify {
		st.clarifyLeft = 0
	}
	if latest.terminal() && latest.status == "completed" && latest.outcome != nil && *latest.outcome == "needs_info" &&
		latest.clarID != nil && !latest.clarAnswered {
		l := latest
		st.openClarify = &l
	}
	closed := func(reason string) threadState {
		st.state, st.closedReason = "closed", reason
		st.canFollowUp, st.canAnswerClarif = false, false
		return st
	}
	switch {
	case !latest.terminal():
		st.state = "busy"
		return st
	case root.status != "completed":
		return closed("")
	case purged:
		// A turn's text was deleted 24 hours after its answer (00071): a
		// follow-up is never answered without the turns it builds on.
		return closed("text_deleted")
	case redFlag:
		return closed("red_flag")
	case root.patientGone:
		// The consultation's patient was excluded or merged away (§12).
		return closed("patient_unavailable")
	case !now.Before(st.closesAt):
		return closed("expired")
	case on && s.Cloud && s.Stored != "off":
		// v1 is own and local routes only, whatever the stored position.
		return closed("route_unsupported")
	case latest.escalatedFor("clarify_limit"):
		return closed("clarify_limit")
	case st.openClarify != nil && (st.openClarify.clarVersion == nil || *st.openClarify.clarVersion != catVersion):
		return closed("details_changed")
	}
	st.canAnswerClarif = st.openClarify != nil && allowClarify
	st.clarifyPending = st.canAnswerClarif
	st.canFollowUp = allowFollowUp && st.followUpsLeft > 0 && !st.clarifyPending
	if st.canAnswerClarif || st.canFollowUp {
		st.state = "open"
		return st
	}
	if !allowFollowUp {
		return closed("turned_off")
	}
	return closed("follow_up_limit")
}

// errTurn* map to the route's codes.
var (
	errThreadNotFound = errors.New("queries: no such thread")
	errThreadBusy     = errors.New("queries: a turn is in flight")
	errThreadClosed   = errors.New("queries: the thread takes no more turns")
	errRouteCloud     = errors.New("queries: cloud route")
	errClarifMismatch = errors.New("queries: clarification mismatch")
	errHourly         = errors.New("queries: too many turns this hour")
	errClarifPending  = errors.New("queries: the open request for details comes first")
)

// TurnsPerHourWindow is the per-clinician window (§4.5).
const TurnsPerHourWindow = time.Hour

// createTurn is POST /queries/{id}/turns.
func (d Deps) createTurn(w http.ResponseWriter, r *http.Request) {
	if !d.Interactive {
		httpx.Error(w, r, "not_found")
		return
	}
	p, id, ok := own(w, r)
	if !ok {
		return
	}
	var in TurnCreateIn
	if !httpx.Decode(w, r, &in) {
		return
	}
	if !in.valid() {
		httpx.Error(w, r, "validation_failed")
		return
	}
	op, ok := authz.OperationByName(RunQuery)
	if !ok || d.Intel == nil || d.Pool == nil || d.Cap < 1 {
		httpx.Error(w, r, "not_ready")
		return
	}
	cat, err := clarify.Load()
	if err != nil {
		httpx.Error(w, r, "not_ready")
		return
	}
	ctx := r.Context()
	rid := httpx.RequestIDFrom(ctx)
	newID := uuid.New()
	var (
		deadline   time.Time
		thread     uuid.UUID
		turnNo     int
		retryAfter int // seconds, set with errHourly
	)
	err = authz.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var active bool
		var status string
		err := tx.QueryRow(ctx, `SELECT u.is_active, h.status FROM users u JOIN hospitals h ON h.id = u.hospital_id
			WHERE u.id = $1 FOR SHARE OF u`, p.UserID).Scan(&active, &status)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return errUnusable
		case err != nil:
			return errInsert
		case active && status == "setup_incomplete":
			return errNotActive
		case !active || status != "active":
			return errUnusable
		}
		turns, err := threadOf(ctx, tx, id, p.UserID, true)
		if err != nil {
			return errInsert
		}
		if len(turns) == 0 {
			return errThreadNotFound
		}
		s, err := readSettings(ctx, tx)
		if err != nil {
			return errInsert
		}
		st := stateOf(turns, s, true, time.Now(), cat.Version)
		switch {
		case st.state == "busy":
			return errThreadBusy
		case st.closedReason == "route_unsupported":
			return errRouteCloud
		case st.state == "closed":
			return errThreadClosed
		}
		root, latest := turns[0], turns[len(turns)-1]
		thread, turnNo = root.id, latest.turnNo+1
		var patientData any = map[string]any{}
		question := ""
		switch in.Kind {
		case "follow_up":
			if st.clarifyPending {
				return errClarifPending
			}
			if !st.canFollowUp {
				return errThreadClosed
			}
			question = *in.Question
		case "clarification":
			if st.openClarify == nil || !st.canAnswerClarif || st.openClarify.clarID.String() != *in.ClarificationID {
				return errClarifMismatch
			}
			adds, err := cat.Answer(st.openClarify.clarCodes, in.Answers, in.Unavailable)
			if err != nil {
				return errClarifMismatch
			}
			patientData, question = adds, ClarificationMarker
		}
		// The root's patient must still be an active patient of the hospital
		// (a patient already unlinked closed the thread above; the lineage
		// trigger refuses it too).
		var pid *uuid.UUID
		var urgency string
		if err := tx.QueryRow(ctx, `SELECT patient_id, urgency FROM clinical_queries WHERE id = $1`, root.id).Scan(&pid, &urgency); err != nil {
			return errInsert
		}
		if root.patientLinked && pid == nil {
			return errThreadClosed
		}
		if pid != nil && d.Patients {
			if _, err := intel.CheckPatient(ctx, tx, intel.FromPrincipal(p, rid), *pid); err != nil {
				if errors.Is(err, intel.ErrNoPatient) {
					return errThreadClosed
				}
				return errInsert
			}
		}
		// The clinician's questions and turns this hour (§4.5: all kinds),
		// counted under a per-clinician lock so parallel turns of two threads
		// can't both pass the last slot.
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('mhai.turns_hour'), hashtext($1::text))`,
			p.UserID.String()); err != nil {
			return errInsert
		}
		var hourly int
		var freeIn float64
		if err := tx.QueryRow(ctx, `SELECT count(*),
				COALESCE(EXTRACT(EPOCH FROM min(created_at) + make_interval(secs => $2) - now()), 0)::float8
			FROM clinical_queries
			WHERE created_by = $1 AND created_at > now() - make_interval(secs => $2)`,
			p.UserID, TurnsPerHourWindow.Seconds()).Scan(&hourly, &freeIn); err != nil {
			return errInsert
		}
		if hourly >= s.TurnsPerHour {
			// When the oldest question of the window leaves it: a slot is
			// free then (Retry-After; never under a second or over the window).
			retryAfter = min(int(TurnsPerHourWindow.Seconds()), max(1, int(math.Ceil(freeIn))))
			return errHourly
		}
		if err := intel.ReserveInFlight(ctx, tx, p.HospitalID, d.Cap); err != nil {
			return err
		}
		body, err := json.Marshal(patientData)
		if err != nil {
			return errInsert
		}
		if err := tx.QueryRow(ctx, `INSERT INTO clinical_queries
			(id, hospital_id, patient_data_json, clinical_question, urgency, status, created_by, request_id, deadline_at,
			 thread_id, turn_no, parent_id, turn_kind, interactive)
			SELECT $1, $2, $3::jsonb, $4, r.urgency, 'queued', $5, $6, now() + make_interval(secs => $7),
			       $8, $9, $10, $11, 'clarify_and_follow_ups'
			FROM clinical_queries r WHERE r.id = $8
			RETURNING deadline_at`,
			newID, p.HospitalID, string(body), question, p.UserID, rid, op.Timeout.Seconds(),
			thread, turnNo, latest.id, in.Kind).Scan(&deadline); err != nil {
			var pe *pgconn.PgError
			if errors.As(err, &pe) && (pe.Code == "23505" || (pe.Code == "23514" && pe.ConstraintName == "clinical_queries_turn_root")) {
				return errThreadBusy
			}
			if errors.As(err, &pe) && pe.Code == "23514" && pe.ConstraintName == "clinical_queries_turn_patient" {
				return errThreadClosed
			}
			if patientRefused(err) {
				return errThreadClosed
			}
			return errInsert
		}
		if in.Kind == "clarification" {
			tag, err := tx.Exec(ctx, `UPDATE clinical_clarifications SET answered_by = $2 WHERE id = $1 AND answered_by IS NULL`,
				*st.openClarify.clarID, newID)
			if err != nil {
				return errInsert
			}
			if tag.RowsAffected() != 1 {
				return errClarifMismatch
			}
		}
		// The turn's urgency is the root's (the lineage trigger copies it).
		payload := map[string]any{"query_id": newID.String(), "urgency": urgency, "turn_kind": in.Kind, "turn_no": turnNo,
			"thread_id": thread.String()}
		if pid != nil {
			payload["patient"] = true
		}
		return audit.Write(ctx, tx, audit.Event{ActorID: p.UserID.String(), HospitalID: p.HospitalID.String(), RequestID: rid,
			Action: "query.submitted", Entity: "query", EntityID: newID.String(), Payload: payload})
	})
	if err != nil {
		code, _ := intel.Code(err)
		switch {
		case errors.Is(err, errUnusable):
			code = "unauthenticated"
		case errors.Is(err, errNotActive):
			code = "hospital_not_active"
		case errors.Is(err, errThreadNotFound):
			code = "not_found"
		case errors.Is(err, errThreadBusy):
			code = "thread_busy"
		case errors.Is(err, errThreadClosed):
			code = "thread_closed"
		case errors.Is(err, errRouteCloud):
			code = "route_unsupported"
		case errors.Is(err, errClarifMismatch):
			code = "clarification_mismatch"
		case errors.Is(err, errHourly):
			code = "rate_limited"
		case errors.Is(err, errClarifPending):
			code = "clarification_pending"
		case !errors.Is(err, intel.ErrAtCap):
			code = "internal_error"
			d.log().Error("queries: turn failed", "request_id", rid, "hospital_id", p.HospitalID.String())
		}
		if errors.Is(err, errHourly) {
			// The clinician's limit this hour: when a question may be sent
			// again (the limit itself is the thread's limits.turns_per_hour),
			// so the app can say so instead of waiting as if offline.
			httpx.ErrorRetryAfter(w, r, code, retryAfter)
			return
		}
		httpx.Error(w, r, code)
		return
	}
	if afterCommit != nil {
		afterCommit()
	}
	d.publish(ctx, p, rid, newID, deadline)
	httpx.JSON(w, http.StatusAccepted, TurnCreated{QueryID: newID.String(), ThreadID: thread.String(), TurnNo: turnNo, Status: "queued"})
}

// thread is GET /queries/{id}/thread.
//
// It stays readable, closed, while CORE_INTERACTIVE_CONSULTATIONS is off
// (security review, 2 Dec): a consultation that already has later turns
// must still be shown and printed whole, never as its first answer alone.
// It then takes nothing (state closed, closed_reason turned_off).
func (d Deps) thread(w http.ResponseWriter, r *http.Request) {
	p, id, ok := own(w, r)
	if !ok {
		return
	}
	cat, err := clarify.Load()
	if err != nil {
		httpx.Error(w, r, "not_ready")
		return
	}
	ctx := r.Context()
	var (
		turns []turnRow
		s     Settings
	)
	err = authz.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var err error
		if turns, err = threadOf(ctx, tx, id, p.UserID, false); err != nil || len(turns) == 0 {
			return err
		}
		s, err = readSettings(ctx, tx)
		return err
	})
	if err != nil {
		httpx.Error(w, r, "internal_error")
		return
	}
	if len(turns) == 0 {
		httpx.Error(w, r, "not_found")
		return
	}
	httpx.JSON(w, http.StatusOK, threadOut(cat, turns, s, d.Interactive, time.Now()))
}

func threadOut(cat *clarify.Catalogue, turns []turnRow, s Settings, on bool, now time.Time) ThreadOut {
	st := stateOf(turns, s, on, now, cat.Version)
	out := ThreadOut{
		ThreadID: turns[0].id.String(), ClosesAt: st.closesAt.UTC().Format(time.RFC3339), State: st.state,
		FollowUpsLeft: st.followUpsLeft, ClarificationsLeft: st.clarifyLeft,
		Limits: ThreadLimits{FollowUps: s.FollowUps, ClarifyRounds: s.ClarifyRounds, OpenHours: s.OpenHours, MaxQuestion: maxFollowUp,
			TurnsPerHour: s.TurnsPerHour},
		Turns: []TurnOut{},
	}
	if st.state == "closed" && st.closedReason != "" {
		reason := st.closedReason
		out.ClosedReason = &reason
	}
	for _, t := range turns {
		to := TurnOut{QueryID: t.id.String(), TurnNo: t.turnNo, TurnKind: t.kind, Question: t.question,
			Added: []clarify.Added{}, Unavailable: []string{}, CreatedAt: t.createdAt.UTC().Format(time.RFC3339),
			TextPurged: t.purged}
		if t.purged {
			to.Question = ""
		}
		row := statusRow{status: t.status}
		if so, ok := statusOut(t.id.String(), row); ok {
			to.Status = so.Status
		} else {
			to.Status = "failed"
		}
		if t.outcome != nil && (*t.outcome == "answer" || *t.outcome == "needs_info") && t.status == "completed" {
			o := *t.outcome
			to.Outcome = &o
		}
		if t.kind == "clarification" && !t.purged {
			to.Question = ClarificationMarker
			var stored map[string]any
			if json.Unmarshal(t.patientData, &stored) == nil && stored != nil {
				to.Added, to.Unavailable = cat.Render(t.parentCodes, stored)
			}
		}
		if t.decision != nil && decisions[*t.decision] && to.Outcome != nil && *to.Outcome == "answer" {
			dec := *t.decision
			to.Decision = &dec
			verified := t.verified != nil && *t.verified
			if t.band != nil && bands[*t.band] && verified && dec != "ESCALATE" {
				b := *t.band
				to.TrustBand = &b
			}
			to.RespAvailable = t.hasResponse
			to.RedFlag = t.escalatedFor("red_flag")
		}
		if t.clarID != nil && to.Outcome != nil && *to.Outcome == "needs_info" {
			c := &ClarificationOut{ID: t.clarID.String(), Codes: cat.Items(t.clarCodes), Answered: t.clarAnswered}
			if t.clarVersion != nil {
				c.CatalogueVersion = *t.clarVersion
			}
			if t.clarRating != nil && (*t.clarRating == "needed" || *t.clarRating == "not_needed") {
				rating := *t.clarRating
				c.Rating = &rating
			}
			to.Clarification = c
		}
		out.Turns = append(out.Turns, to)
	}
	return out
}

// ClarificationRatingIn is POST /clarifications/{id}/rating.
type ClarificationRatingIn struct {
	Rating string `json:"rating"`
}

// ClarificationRatingOut is its answer.
type ClarificationRatingOut struct {
	ClarificationID string `json:"clarification_id"`
	Rating          string `json:"rating"`
}

// rate is POST /clarifications/{id}/rating: the thread's own clinician only.
func (d Deps) rate(w http.ResponseWriter, r *http.Request) {
	if !d.Interactive {
		httpx.Error(w, r, "not_found")
		return
	}
	p, id, ok := own(w, r)
	if !ok {
		return
	}
	var in ClarificationRatingIn
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in.Rating != "needed" && in.Rating != "not_needed" {
		httpx.Error(w, r, "validation_failed")
		return
	}
	ctx := r.Context()
	rid := httpx.RequestIDFrom(ctx)
	found := false
	err := authz.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE clinical_clarifications c SET rating = $3, rated_by = $2, rated_at = now()
			FROM clinical_queries q
			WHERE c.id = $1 AND q.id = c.query_id AND q.hospital_id = c.hospital_id AND q.created_by = $2`, id, p.UserID, in.Rating)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return nil
		}
		found = true
		return audit.Write(ctx, tx, audit.Event{ActorID: p.UserID.String(), HospitalID: p.HospitalID.String(), RequestID: rid,
			Action: "query.clarification_rated", Entity: "clarification", EntityID: id.String(),
			Payload: map[string]any{"clarification_id": id.String(), "rating": in.Rating}})
	})
	if err != nil {
		d.log().Error("queries: rating failed", "request_id", rid, "hospital_id", p.HospitalID.String())
		httpx.Error(w, r, "internal_error")
		return
	}
	if !found {
		httpx.Error(w, r, "not_found")
		return
	}
	httpx.JSON(w, http.StatusOK, ClarificationRatingOut{ClarificationID: id.String(), Rating: in.Rating})
}

// turnPublishable re-checks, before a turn's job is published, that the
// deployment and the hospital still take that kind of turn (§6.4); a turn
// that isn't is left unpublished for the sweeper to cancel (turned_off).
func turnPublishable(ctx context.Context, tx pgx.Tx, on bool, kind string) (bool, error) {
	if !on {
		return false, nil
	}
	s, err := readSettings(ctx, tx)
	if err != nil {
		return false, err
	}
	if s.Cloud && kind != "question" {
		return false, nil
	}
	switch kind {
	case "follow_up":
		return s.Effective == "clarify_and_follow_ups", nil
	case "clarification":
		return positionRank(s.Effective) >= positionRank("clarify"), nil
	}
	return true, nil
}
