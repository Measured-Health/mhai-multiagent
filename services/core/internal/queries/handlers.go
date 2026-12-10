// Package queries serves clinical questions (frontend contract §4, plan 3
// T12): POST /queries queues one as a pipeline.run_query job, GET
// /queries/{id} reads its status and GET /queries/{id}/result its answer.
//
// Every read and write goes through authz.Tx, so row-level security keeps
// each hospital to its own rows; a clinician sees only the questions they
// asked. Another hospital's or another clinician's id is 404 not_found,
// never 403. The question and the patient data are stored on the row only:
// they are never logged, audited or put on a NATS message (the job carries
// the query id, and the patient id when the question names one).
//
// A question may name an MHAI patient (patient_id, EMR design §10.5). Core
// accepts it only after emr_patient_in_hospital says it is an active
// patient of the caller's hospital (intel.CheckPatient); otherwise 404
// not_found, never 403, so another hospital's patient and no patient look
// the same. With EMR off (CORE_EMR_ENABLED false) no patient is accepted,
// and the database isn't asked. The checked id is the job token's pids.
package queries

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/intel"
	intelpb "github.com/Measured-Health/mhai-multiagent/services/core/internal/intelpb"
)

// RunQuery is the job behind every question.
const RunQuery = "pipeline.run_query"

// Deps are what the routes need.
type Deps struct {
	Pool  *pgxpool.Pool
	Intel *intel.Client
	// Cap is the questions in flight per hospital (INTELLIGENCE_QUERY_CAP).
	Cap int
	Log *slog.Logger
	// Patients accepts a question's patient_id (CORE_EMR_ENABLED). False:
	// any patient_id is 404 not_found.
	Patients bool
	// Interactive is CORE_INTERACTIVE_CONSULTATIONS (on by default): the
	// thread routes, and the position a new question asks for (the
	// database stores the lowest of it and the hospital's).
	Interactive bool
}

func (d Deps) log() *slog.Logger {
	if d.Log != nil {
		return d.Log
	}
	if d.Intel != nil && d.Intel.Log != nil {
		return d.Intel.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Register adds the three routes to m. Only clinicians ask questions; the
// POST publishes pipeline.run_query (authz checks that the operation allows
// every role the route admits).
func Register(m *authz.Mux, d Deps) {
	clinician := []string{authz.RoleClinician}
	authz.Route(m, http.MethodPost, "/queries",
		authz.Rule{AnyRole: clinician, Write: true, Calls: []string{RunQuery}}, http.HandlerFunc(d.create))
	authz.Route(m, http.MethodGet, "/queries/{id}", authz.Rule{AnyRole: clinician}, http.HandlerFunc(d.status))
	authz.Route(m, http.MethodGet, "/queries/{id}/result", authz.Rule{AnyRole: clinician}, http.HandlerFunc(d.result))
	// Interactive consultations (design §6.1): 404 while the deployment
	// switch is off.
	authz.Route(m, http.MethodPost, "/queries/{id}/turns",
		authz.Rule{AnyRole: clinician, Write: true, Calls: []string{RunQuery}}, http.HandlerFunc(d.createTurn))
	authz.Route(m, http.MethodGet, "/queries/{id}/thread", authz.Rule{AnyRole: clinician}, http.HandlerFunc(d.thread))
	authz.Route(m, http.MethodPost, "/clarifications/{id}/rating",
		authz.Rule{AnyRole: clinician, Write: true}, http.HandlerFunc(d.rate))
}

// create queues a question: in one request transaction it takes an
// in-flight slot (429 rate_limited at the cap), inserts the queued row with
// a deadline of run_query's timeout, and audits query.submitted (query_id
// and urgency only). After the commit it publishes the job; a failed publish is
// logged and left to the publish sweeper. 202 {query_id, status: queued}.
func (d Deps) create(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok := authz.FromContext(ctx)
	if !ok {
		httpx.Error(w, r, "internal_error")
		return
	}
	var in QueryCreateIn
	if !httpx.Decode(w, r, &in) {
		return
	}
	if !in.valid() {
		httpx.Error(w, r, "validation_failed")
		return
	}
	pid, _ := in.patient()
	if pid != uuid.Nil && !d.Patients {
		httpx.Error(w, r, "not_found")
		return
	}
	op, ok := authz.OperationByName(RunQuery)
	if !ok || d.Intel == nil || d.Pool == nil || d.Cap < 1 {
		httpx.Error(w, r, "not_ready")
		return
	}
	patientData, err := json.Marshal(in.PatientData)
	if err != nil {
		httpx.Error(w, r, "validation_failed")
		return
	}
	id := uuid.New()
	rid := httpx.RequestIDFrom(ctx)
	cat := in.category()
	var deadline time.Time
	err = authz.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		// The account and hospital as they are now, not as the principal
		// cache saw them: FOR SHARE makes a concurrent deactivation wait
		// for this insert, so its trigger (00009) then cancels the row; a
		// deactivation that committed first is seen here and refused.
		// An active account of a hospital still in set-up keeps its
		// session: that refusal is hospital_not_active, not a sign-out.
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
		var patient any
		if pid != uuid.Nil {
			// Before the in-flight slot: a refused patient takes nothing.
			if _, err := intel.CheckPatient(ctx, tx, intel.FromPrincipal(p, rid), pid); err != nil {
				if errors.Is(err, intel.ErrNoPatient) {
					return errNoPatient
				}
				return errInsert
			}
			patient = pid
			if betweenCheckAndInsert != nil {
				betweenCheckAndInsert()
			}
		}
		if err := intel.ReserveInFlight(ctx, tx, p.HospitalID, d.Cap); err != nil {
			return err
		}
		var category any
		if cat != "" {
			category = cat
		}
		// The position asked for: the deployment switch's. The database
		// stores the lowest of it and the hospital's effective position
		// (migration 00069), and the hospital's clarification limits.
		asked := "off"
		if d.Interactive {
			asked = "clarify_and_follow_ups"
		}
		if err := tx.QueryRow(ctx, `INSERT INTO clinical_queries
			(id, hospital_id, patient_data_json, clinical_question, urgency, category, status, created_by, request_id, deadline_at,
			 patient_id, interactive)
			VALUES ($1, $2, $3::jsonb, $4, $5, $6, 'queued', $7, $8, now() + make_interval(secs => $9), $10, $11)
			RETURNING deadline_at`,
			id, p.HospitalID, string(patientData), in.ClinicalQuestion, in.Urgency, category, p.UserID, rid, op.Timeout.Seconds(),
			patient, asked).Scan(&deadline); err != nil {
			// 00033's check, under a share lock on the patient row: an
			// exclusion or a merge that committed since the check above.
			if pid != uuid.Nil && patientRefused(err) {
				return errNoPatient
			}
			return errInsert
		}
		// Ids and codes only. The specialty (stored as category) is free
		// text with no closed list in the contract (each hospital sets its
		// own), so it stays out of the chain. A question about a patient
		// says so, not which: the chain is never purged, and the patient
		// id stays on the row, which an exclusion unlinks (00033).
		payload := map[string]any{"query_id": id.String(), "urgency": in.Urgency, "turn_kind": "question", "turn_no": 0,
			"thread_id": id.String()}
		if pid != uuid.Nil {
			payload["patient"] = true
		}
		return audit.Write(ctx, tx, audit.Event{ActorID: p.UserID.String(), HospitalID: p.HospitalID.String(), RequestID: rid,
			Action: "query.submitted", Entity: "query", EntityID: id.String(), Payload: payload})
	})
	if err != nil {
		code, _ := intel.Code(err)
		switch {
		case errors.Is(err, errUnusable):
			code = "unauthenticated"
		case errors.Is(err, errNotActive):
			code = "hospital_not_active"
		case errors.Is(err, errNoPatient):
			code = "not_found"
		case !errors.Is(err, intel.ErrAtCap):
			code = "internal_error"
			d.log().Error("queries: submit failed", "request_id", rid, "hospital_id", p.HospitalID.String())
		}
		httpx.Error(w, r, code)
		return
	}
	if afterCommit != nil {
		afterCommit()
	}
	d.publish(ctx, p, rid, id, deadline)
	httpx.JSON(w, http.StatusAccepted, QueryCreated{QueryID: id.String(), Status: "queued"})
}

// afterCommit is a test hook (export_test.go): nil in production.
var afterCommit func()

// betweenCheckAndInsert is a test hook (export_test.go): runs after the
// patient check and before the insert. Nil in production.
var betweenCheckAndInsert func()

var (
	errInsert    = errors.New("queries: insert failed")
	errUnusable  = errors.New("queries: the account or hospital was deactivated")
	errNotActive = errors.New("queries: the hospital is still being set up")
	errNoPatient = errors.New("queries: not an active patient of the hospital")
)

// patientRefused reports whether err is 00033's active-patient check (its
// SQLSTATE and constraint name), and no other fault of the insert.
func patientRefused(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23514" && pe.ConstraintName == "clinical_queries_patient_active"
}

// publish publishes the job after the commit, as the principal (their
// current roles), and marks the row published; first it re-checks the row
// is still queued and the hospital still active. Failures are logged by ids
// and left to the sweeper (spec §9.2), which republishes an unpublished
// row after 10 s; JetStream drops a duplicate within its window.
func (d Deps) publish(ctx context.Context, p authz.Principal, rid string, id uuid.UUID, deadline time.Time) {
	// The answer is already decided: finish even if the client went away.
	ctx = context.WithoutCancel(ctx)
	// Final review I-3: re-check after the commit that the row is still
	// queued and its hospital still active. A deactivation whose trigger
	// (00009) ran before this row committed couldn't cancel it, and the
	// submit's FOR SHARE locks the user, not the hospital. Such a row is
	// left unpublished for the sweeper, which re-checks the account and
	// hospital and cancels it (account_unusable); the worker refuses to
	// claim it if a publish slips past this check.
	//
	// A question that names a patient is checked again in the same
	// transaction, and the job carries that checked patient only.
	var live bool
	caller := intel.FromPrincipal(p, intel.JobRID(id, rid))
	job := &intelpb.RunQueryJob{QueryId: id.String()}
	if err := authz.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		var pid *uuid.UUID
		var kind string
		err := tx.QueryRow(ctx, `SELECT q.patient_id, q.turn_kind FROM clinical_queries q JOIN hospitals h ON h.id = q.hospital_id
			WHERE q.id = $1 AND q.status = 'queued' AND h.status = 'active'`, id).Scan(&pid, &kind)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// A turn of a hospital (or deployment) switched off since: left
		// unpublished; the sweeper cancels it (turned_off).
		if kind != "question" {
			ok, err := turnPublishable(ctx, tx, d.Interactive, kind)
			if err != nil || !ok {
				return err
			}
		}
		// EMR switched off since: the job goes without the patient.
		if pid != nil && d.Patients {
			if caller, err = intel.CheckPatient(ctx, tx, caller, *pid); err != nil {
				return err
			}
			job.PatientId = pid.String()
		}
		live = true
		return nil
	}); err != nil {
		d.log().Warn("queries: pre-publish check failed; the sweeper will", "query_id", id.String(), "request_id", rid)
		return
	}
	if !live {
		d.log().Info("queries: not published: cancelled or hospital deactivated", "query_id", id.String(), "request_id", rid)
		return
	}
	if err := d.Intel.PublishJob(ctx, caller, RunQuery, id, job, deadline); err != nil {
		d.log().Warn("queries: job not published; the sweeper will", "query_id", id.String(), "request_id", rid)
		return
	}
	if err := authz.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE clinical_queries SET published_at = now()
			WHERE id = $1 AND status = 'queued' AND published_at IS NULL`, id)
		return err
	}); err != nil {
		d.log().Warn("queries: published_at not set", "query_id", id.String(), "request_id", rid)
	}
}

// own reads the caller's own question id (path), or reports 404.
func own(w http.ResponseWriter, r *http.Request) (authz.Principal, uuid.UUID, bool) {
	p, ok := authz.FromContext(r.Context())
	if !ok {
		httpx.Error(w, r, "internal_error")
		return p, uuid.Nil, false
	}
	raw := r.PathValue("id")
	id, err := uuid.Parse(raw)
	if err != nil || id.String() != raw {
		httpx.Error(w, r, "not_found")
		return p, uuid.Nil, false
	}
	return p, id, true
}

// status is GET /queries/{id}: the caller's own question, in its hospital
// (RLS), or 404.
func (d Deps) status(w http.ResponseWriter, r *http.Request) {
	p, id, ok := own(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var row statusRow
	err := authz.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		// The pipeline's step and counts (00068), and for a queued question
		// the questions ahead of it, counted by mhai_queue_ahead (0 to 3, of
		// this hospital's own queued row only; never an id or a hospital).
		return tx.QueryRow(ctx, `SELECT status, progress, current_stage, error,
				progress_step, progress_done, progress_total,
				CASE WHEN status = 'queued' THEN mhai_queue_ahead(id) END,
				thread_id, turn_no, turn_kind, outcome, text_purged_at IS NOT NULL
			FROM clinical_queries
			WHERE id = $1 AND created_by = $2`, id, p.UserID).Scan(&row.status, &row.progress, &row.stage, &row.errCode,
			&row.step, &row.done, &row.total, &row.ahead, &row.thread, &row.turnNo, &row.turnKind, &row.outcome, &row.purged)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Error(w, r, "not_found")
		return
	}
	if err != nil {
		httpx.Error(w, r, "internal_error")
		return
	}
	out, ok := statusOut(id.String(), row)
	if !ok {
		httpx.Error(w, r, "internal_error")
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// result is GET /queries/{id}/result: the answer of the caller's own
// completed question, or 404 (not theirs, not completed, no decision).
func (d Deps) result(w http.ResponseWriter, r *http.Request) {
	p, id, ok := own(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	var (
		out                       ClinicalResultOut
		decision                  *string
		verified, degraded        *bool
		failed                    []string
		responseText, band        *string
		citations                 []byte
		retrievalMS, generationMS *float64
		flagPenalty               *float64
		modelVersions             []byte
		sources                   []byte
		report                    []byte
		purged                    bool
	)
	err := authz.Tx(ctx, d.Pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT d.hga_decision, d.verified, d.degraded, d.failed_agents, d.diagnosis, d.icd10_code,
			       d.response_text, d.trust_score::float8, d.trust_band, d.citations_json, d.retrieval_ms::float8, d.generation_ms::float8,
			       (SELECT e.flag_penalty::float8 FROM hga_evaluations e WHERE e.query_id = q.id ORDER BY e.id DESC LIMIT 1),
			       d.model_versions, d.cited_sources_json, d.guardrail_report_json, q.text_purged_at IS NOT NULL
			FROM clinical_queries q JOIN clinical_decisions d ON d.query_id = q.id AND d.hospital_id = q.hospital_id
			WHERE q.id = $1 AND q.created_by = $2 AND q.status = 'completed'`, id, p.UserID).
			Scan(&decision, &verified, &degraded, &failed, &out.Diagnosis, &out.ICD10Code, &responseText, &out.TrustScore,
				&band, &citations, &retrievalMS, &generationMS, &flagPenalty, &modelVersions, &sources, &report, &purged)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		httpx.Error(w, r, "not_found")
		return
	}
	if err != nil || decision == nil || !decisions[*decision] {
		// No answer is invented: a stored decision outside the set is ours.
		httpx.Error(w, r, "internal_error")
		return
	}
	out.QueryID = id.String()
	out.Decision = *decision
	out.Verified = verified != nil && *verified
	// Unknown means degraded: never show an answer as fully checked when
	// the row doesn't say so.
	out.Degraded = degraded == nil || *degraded || !out.Verified
	out.FailedAgents = []string{}
	for _, a := range failed {
		if agents[a] {
			out.FailedAgents = append(out.FailedAgents, a)
		}
	}
	if responseText != nil && !purged {
		out.ResponseText = *responseText
	}
	out.ResponseAvailable = out.ResponseText != ""
	out.TextPurged = purged
	if purged {
		// The record only (00071): never text, whatever a row still holds.
		out.Diagnosis = nil
	}
	if band != nil && bands[*band] && out.Verified {
		out.TrustBand = band
	}
	out.CitedChunkIDs = []string{}
	var ids []any
	if len(citations) > 0 && json.Unmarshal(citations, &ids) == nil {
		for _, v := range ids {
			if s, ok := v.(string); ok && len(s) <= 128 {
				out.CitedChunkIDs = append(out.CitedChunkIDs, s)
			}
		}
	}
	// Title, link and source credit of the cited reference rows, as stored
	// with the answer; only for ids in cited_chunk_ids.
	out.CitedSources = citedSources(sources, out.CitedChunkIDs)
	// How the answer was checked (#28): each citation's NLI result, as the
	// pipeline stored it with the answer; empty when there is none (an older
	// decision, or one that wasn't verified). No excerpt is stored.
	out.Citations = citationChecks(report, out.CitedSources)
	if purged {
		out.Citations = []Citation{}
	}
	// Why the guard escalated (red flag, outside MHAI's scope, ...): codes
	// only, so the app can say why instead of "the evidence fell short".
	out.EscalationReasons = escalationReasons(out.Decision, report)
	if retrievalMS != nil {
		out.RetrievalMS = *retrievalMS
	}
	if generationMS != nil {
		out.GenerationMS = *generationMS
	}
	out.GuardrailDetails.L3NLI = L3NLI{ModelLoaded: out.Verified}
	if out.TrustScore != nil && out.Verified {
		fp := 0.0
		if flagPenalty != nil {
			fp = *flagPenalty
		}
		out.GuardrailDetails.L4Trust = &L4Trust{TrustScore: *out.TrustScore, BaseTrust: *out.TrustScore + fp, FlagPenalty: fp}
	}
	out.GuardrailDetails.CascadePass = out.Verified && out.Decision == "PASS"
	// Where the answer was drafted, from this decision's model_versions
	// (never the row's inserted route or today's policy).
	out.GeneratedBy = generatedBy(stringVersions(modelVersions))
	httpx.JSON(w, http.StatusOK, out)
}
