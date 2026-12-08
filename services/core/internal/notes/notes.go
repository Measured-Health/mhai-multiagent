// Package notes is "Paste your clinical notes" in core (design
// docs/specs/2026-12-08-clinical-notes-input-design.md §8.1, §15):
//
//	POST /notes/extract {notes}  the clinician's notes, read by the pipeline
//	                             worker into the consultation form's fields
//
// The attacker in mind: a hospital admin, analyst or platform account
// trying a clinician's tool; a clinician of a hospital that has it off; a
// stale tab after a switch-off; a script flooding the worker that also
// answers questions; anyone hoping the notes land in a log, an audit
// record, the idempotency store or an error. So:
//
//   - Clinicians only, with a two-step session (the permission table: 403
//     for any other role), of an active hospital whose
//     hospital_model_policy.notes_input is on, with CORE_NOTES_INPUT on.
//     Either switch off: 404 not_found and the worker is never called.
//     Both are read on every call, so a switch-off is immediate.
//   - Hospital and user come from the verified principal only; the body is
//     exactly {notes} (any other key is 422). The worker repeats the role
//     and hospital checks from core's signed token.
//   - Notes are 1 to 6,000 code points after NFC normalisation, not only
//     white space; refused before anything is sent (422).
//   - PerMinute calls a minute and one in flight per clinician, taken
//     atomically before the body is read (429 rate_limited, Retry-After).
//   - The notes are never stored, logged or audited: no idempotency row
//     (NoIdempotency), no-store on the reply, logs carry ids and fixed
//     reasons only, and the audit entry (notes.extracted) carries counts
//     and a closed outcome only.
//   - Any worker failure, refusal, timeout or a reply outside the bounds
//     (reply.go) is 503 unavailable, never the worker's words, and nothing
//     of the reply is passed on. An extraction whose audit entry can't be
//     written is not returned (500).
package notes

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/text/unicode/norm"
	"google.golang.org/protobuf/proto"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/intel"
	intelpb "github.com/Measured-Health/mhai-multiagent/services/core/internal/intelpb"
)

// Operation is the worker operation the route calls (#361).
const Operation = "pipeline.extract_notes"

// MaxNotes is the most code points of notes, after NFC normalisation (the
// worker refuses more as well).
const MaxNotes = 6000

// Position values of hospital_model_policy.notes_input (migration 00070).
const (
	PositionOff    = "off"
	PositionParser = "parser"
)

// Worker is the intelligence client the route needs (*intel.Client).
type Worker interface {
	Request(ctx context.Context, caller intel.Caller, opName string, req, resp proto.Message) (*intelpb.ResponseMeta, error)
	AuditRefusal(ctx context.Context, tx pgx.Tx, caller intel.Caller, opName string, err error) error
}

// Deps are what the route needs.
type Deps struct {
	Pool *pgxpool.Pool
	Log  *slog.Logger
	// On is CORE_NOTES_INPUT. False: 404 not_found, nothing read or sent.
	On bool
	// Worker calls pipeline.extract_notes; nil answers 503 not_ready.
	Worker Worker
	// Now is the limiter's clock; defaults to time.Now.
	Now func() time.Time
}

// Rule is the route's permission rule: clinicians only, a two-step
// session, no idempotency row (the store would keep a hash of the notes
// and the reply), calling the one operation.
var Rule = authz.Rule{AnyRole: []string{authz.RoleClinician}, NeedsMFA: true, Write: true, NoIdempotency: true,
	Calls: []string{Operation}}

// Register adds the route.
func Register(m *authz.Mux, d Deps) {
	authz.Route(m, http.MethodPost, "/notes/extract", Rule, httpx.NoStore(http.HandlerFunc(newHandlers(d).extract)))
}

// store is the route's database side (pgStore; tests replace it).
type store interface {
	// enabled reports whether the caller's hospital is active with
	// notes_input on.
	enabled(ctx context.Context, p authz.Principal) (bool, error)
	// record appends the notes.extracted entry (and, on a failure, the
	// worker's refusal) in one transaction.
	record(ctx context.Context, caller intel.Caller, p authz.Principal, payload map[string]any, meta *intelpb.ResponseMeta,
		callErr error) error
}

type handlers struct {
	d   Deps
	st  store
	lim *limiter
}

func newHandlers(d Deps) *handlers {
	h := &handlers{d: d, lim: newLimiter(PerMinute, d.Now)}
	if d.Pool != nil {
		h.st = pgStore{pool: d.Pool, worker: d.Worker}
	}
	return h
}

func (h *handlers) log() *slog.Logger {
	if h.d.Log != nil {
		return h.d.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// logFail logs a failure by fixed reason and ids only (R1): never the
// notes, the reply or an error's text.
func (h *handlers) logFail(ctx context.Context, level slog.Level, p authz.Principal, reason string) {
	h.log().Log(ctx, level, "notes: extraction failed", "request_id", httpx.RequestIDFrom(ctx),
		"hospital_id", p.HospitalID.String(), "user_id", p.UserID.String(), "reason", reason)
}

// in is the body: exactly {notes}.
type in struct {
	Notes *string `json:"notes"`
}

// normalise returns the notes as the worker reads them (NFC), or false
// when they are not 1 to MaxNotes code points of something besides white
// space.
func normalise(s string) (string, bool) {
	if !utf8.ValidString(s) {
		return "", false
	}
	s = norm.NFC.String(s)
	if utf8.RuneCountInString(s) > MaxNotes || strings.TrimSpace(s) == "" {
		return "", false
	}
	return s, true
}

func (h *handlers) extract(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, ok := authz.FromContext(ctx)
	if !ok || p.Platform || p.HospitalID == uuid.Nil || p.UserID == uuid.Nil {
		httpx.Error(w, r, "internal_error")
		return
	}
	if !h.d.On {
		httpx.Error(w, r, "not_found")
		return
	}
	if r.URL.RawQuery != "" {
		httpx.Error(w, r, "validation_failed")
		return
	}
	if h.st == nil || isNil(h.d.Worker) {
		httpx.Error(w, r, "not_ready")
		return
	}
	on, err := h.st.enabled(ctx, p)
	if err != nil {
		// Fail closed: nothing is sent.
		h.logFail(ctx, slog.LevelError, p, "switch_unreadable")
		httpx.Error(w, r, "not_ready")
		return
	}
	if !on {
		httpx.Error(w, r, "not_found")
		return
	}
	caller := intel.FromPrincipal(p, httpx.RequestIDFrom(ctx))
	v, release, retryAfter, first := h.lim.take(p.UserID)
	if v != admitted {
		if first {
			// One entry per person and window; a failure to write it
			// doesn't admit the call.
			if err := h.st.record(ctx, caller, p, map[string]any{"chars": 0, "outcome": "rate_limited"}, nil, nil); err != nil {
				h.logFail(ctx, slog.LevelError, p, "audit_failed")
			}
		}
		httpx.ErrorRetryAfter(w, r, "rate_limited", retryAfter)
		return
	}
	defer release()
	r.Body = http.MaxBytesReader(w, r.Body, httpx.MaxBody)
	var body in
	if !httpx.Decode(w, r, &body) {
		return
	}
	if body.Notes == nil {
		httpx.Error(w, r, "validation_failed")
		return
	}
	notes, ok := normalise(*body.Notes)
	if !ok {
		httpx.Error(w, r, "validation_failed")
		return
	}
	chars := utf8.RuneCountInString(notes)
	var resp intelpb.ExtractNotesResponse
	meta, err := h.d.Worker.Request(ctx, caller, Operation, &intelpb.ExtractNotesRequest{Notes: notes}, &resp)
	notes = ""
	if err != nil {
		code, _ := intel.Code(err)
		h.logFail(ctx, slog.LevelWarn, p, "worker_"+code)
		if aerr := h.st.record(ctx, caller, p, map[string]any{"chars": chars, "outcome": "unavailable"}, nil, err); aerr != nil {
			h.logFail(ctx, slog.LevelError, p, "audit_failed")
		}
		httpx.Error(w, r, "unavailable")
		return
	}
	out, n, err := toOut(&resp)
	if err != nil {
		h.logFail(ctx, slog.LevelError, p, "notes_reply_invalid")
		if aerr := h.st.record(ctx, caller, p, map[string]any{"chars": chars, "outcome": "unavailable"}, nil, nil); aerr != nil {
			h.logFail(ctx, slog.LevelError, p, "audit_failed")
		}
		httpx.Error(w, r, "unavailable")
		return
	}
	if d := resp.GetDroppedUnproven(); d > 0 {
		// A bug in v1 (design §5.5): the count only.
		h.log().Warn("notes: the worker dropped unproven values", "request_id", caller.Rid,
			"hospital_id", caller.Hid, "dropped", int(min(d, 1000)))
	}
	payload := map[string]any{"chars": chars, "fields_found": n.found, "not_found": n.notFound, "unread": n.unread,
		"ambiguous": n.ambiguous, "outcome": "ok"}
	if err := h.st.record(ctx, caller, p, payload, meta, nil); err != nil {
		// Never an extraction without its entry (repudiation, design R1).
		h.logFail(ctx, slog.LevelError, p, "audit_failed")
		httpx.Error(w, r, "internal_error")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, http.StatusOK, out)
}

// isNil reports a nil Worker, including a typed nil *intel.Client.
func isNil(wk Worker) bool {
	if wk == nil {
		return true
	}
	c, ok := wk.(*intel.Client)
	return ok && c == nil
}

// pgStore is the store over Postgres, as the caller's hospital (RLS).
type pgStore struct {
	pool   *pgxpool.Pool
	worker Worker
}

func (s pgStore) enabled(ctx context.Context, p authz.Principal) (bool, error) {
	var pos string
	var status *string
	err := authz.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT mhai_notes_input_position($1), (SELECT h.status FROM hospitals h WHERE h.id = $1)`,
			p.HospitalID).Scan(&pos, &status)
	})
	if err != nil {
		return false, errors.New("notes: switch read failed")
	}
	return pos == PositionParser && status != nil && *status == "active", nil
}

func (s pgStore) record(ctx context.Context, caller intel.Caller, p authz.Principal, payload map[string]any,
	meta *intelpb.ResponseMeta, callErr error) error {
	return authz.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		if callErr != nil && !isNil(s.worker) {
			if err := s.worker.AuditRefusal(ctx, tx, caller, Operation, callErr); err != nil {
				return err
			}
		}
		if err := intel.AppendFacts(ctx, tx, caller, meta); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Event{ActorID: p.UserID.String(), HospitalID: p.HospitalID.String(),
			RequestID: caller.Rid, Action: "notes.extracted", Entity: "user", EntityID: p.UserID.String(), Payload: payload})
	})
}
