// Package drafts keeps a clinician's unsent consultation so it survives a
// sign-out (GET, PUT and DELETE /me/draft; product owner's request of 1 Dec
// 2026; docs/specs/2026-12-01-draft-autosave-design.md). The clinical app
// saves the form a few seconds after typing stops and when the tab is
// hidden, and asks for it at the same person's next sign-in.
//
// The attacker in mind: the next person at a shared ward computer, another
// clinician or hospital probing for someone's draft, a stolen session
// reading what was being typed, an insider with a database login, a client
// flooding saves. So:
//
//   - Server-side only, never in the browser. One draft per user (the latest
//     save wins), the caller's own only: the user and hospital come from
//     the verified principal, never the request, and row-level security
//     holds every statement to that user and hospital (migration 00067).
//     Another person's draft can't be named at all: there is no id.
//   - Sealed at rest: the body (the form's fields and the linked patient's
//     id) is AES-256-GCM under a key derived from the MFA master key, bound
//     to the row's hospital and user. The database holds ids and times in
//     the clear, nothing else.
//   - 24 hours from the last save, then gone: never served once expired, and
//     hard-deleted by core's sweeper (mhai_sweep_drafts). Deleted when the
//     account is deactivated or removed, when the hospital leaves active
//     (00067's triggers), on "Sign out everywhere" (auth), and when the app
//     sends, discards or signs out on purpose (DELETE).
//   - Bounded: at most 16 KiB of body, the form's own limits per field,
//     PerMinute calls a minute per person, and an empty form is refused
//     (422), never stored.
//   - Never logged, never audited: logs carry ids and fixed reasons only.
//     The draft is the clinician's own unsent work; the lookup or alert
//     that linked a patient was audited when it happened.
//   - Off unless CORE_DRAFTS=true (on for the live site by owner decision,
//     1 Dec 2026; the code default stays off): every route is 404
//     not_found and nothing is read or written.
//   - No idempotency rows (NoIdempotency): the store would keep a hash of
//     the clinical text. PUT and DELETE are idempotent by nature.
package drafts

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
)

// The draft's limits.
const (
	// MaxBody is the largest PUT body, in bytes.
	MaxBody = 16 << 10
	// MaxText is the most characters in the question or the history. The
	// form shows 2000 as its own limit but lets a person type past it;
	// the app trims a draft to this before it saves.
	MaxText = 4000
	// MaxSymptoms and MaxSymptom are the form's own limits.
	MaxSymptoms = 20
	MaxSymptom  = 200
	// Lifetime is how long a draft lives after its last save.
	Lifetime = 24 * time.Hour
)

// Deps are what the routes need.
type Deps struct {
	Pool *pgxpool.Pool
	Log  *slog.Logger
	// On is CORE_DRAFTS. False: every route is 404 not_found and the
	// database isn't asked.
	On bool
	// MasterKey is MFA_ENCRYPTION_KEY; the sealing key is derived from it. Too
	// short or missing: GET and PUT answer 503 not_ready (DELETE works).
	MasterKey []byte
	// Now is the limiter's clock; defaults to time.Now.
	Now func() time.Time
}

type handlers struct {
	d    Deps
	seal *sealer
	lim  *limiter
}

func (h *handlers) log() *slog.Logger {
	if h.d.Log != nil {
		return h.d.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// Rules are the routes' permission rules: clinicians only (the form is
// theirs), no two-step session needed (as POST /queries), no idempotency
// rows.
var (
	ReadRule  = authz.Rule{AnyRole: []string{authz.RoleClinician}}
	WriteRule = authz.Rule{AnyRole: []string{authz.RoleClinician}, Write: true, NoIdempotency: true}
)

// Register adds the routes.
func Register(m *authz.Mux, d Deps) {
	h := newHandlers(d)
	authz.Route(m, http.MethodGet, "/me/draft", ReadRule, httpx.NoStore(http.HandlerFunc(h.get)))
	authz.Route(m, http.MethodPut, "/me/draft", WriteRule, httpx.NoStore(http.HandlerFunc(h.put)))
	authz.Route(m, http.MethodDelete, "/me/draft", WriteRule, httpx.NoStore(http.HandlerFunc(h.del)))
}

func newHandlers(d Deps) *handlers {
	s, err := newSealer(d.MasterKey)
	if err != nil {
		s = nil
	}
	return &handlers{d: d, seal: s, lim: newLimiter(PerMinute, d.Now)}
}

// Fields are the consultation form's fields, as the form holds them
// (strings while typed; an empty string is a field not filled in).
type Fields struct {
	Age       string   `json:"age"`
	Sex       string   `json:"sex"`
	Urgency   string   `json:"urgency"`
	Symptoms  []string `json:"symptoms"`
	Question  string   `json:"question"`
	Specialty string   `json:"specialty"`
	History   string   `json:"history"`
}

var (
	ageRe       = regexp.MustCompile(`^[0-9]{0,3}$`)
	specialtyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z ]{0,39}$`)
	patientRe   = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	sexes       = map[string]bool{"": true, "female": true, "male": true, "other": true, "unknown": true}
	urgencies   = map[string]bool{"": true, "routine": true, "urgent": true, "emergency": true}
)

// text reports whether s is valid UTF-8 of at most max characters with no
// control character but a line break or tab (multiline) or none at all.
func text(s string, max int, multiline bool) bool {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > max {
		return false
	}
	for _, r := range s {
		if multiline && (r == '\n' || r == '\r' || r == '\t') {
			continue
		}
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// Valid reports whether f is within the form's limits.
func (f Fields) Valid() bool {
	if !ageRe.MatchString(f.Age) || !sexes[f.Sex] || !urgencies[f.Urgency] {
		return false
	}
	if f.Specialty != "" && !specialtyRe.MatchString(f.Specialty) {
		return false
	}
	if len(f.Symptoms) > MaxSymptoms {
		return false
	}
	for _, s := range f.Symptoms {
		if strings.TrimSpace(s) == "" || !text(s, MaxSymptom, false) {
			return false
		}
	}
	return text(f.Question, MaxText, true) && text(f.History, MaxText, true)
}

// Empty reports whether nothing was typed or chosen.
func (f Fields) Empty() bool {
	return f.Age == "" && f.Sex == "" && f.Urgency == "" && len(f.Symptoms) == 0 &&
		strings.TrimSpace(f.Question) == "" && f.Specialty == "" && strings.TrimSpace(f.History) == ""
}

// draftIn is PUT's body: exactly {fields, patient_id?}.
type draftIn struct {
	Fields    *Fields `json:"fields"`
	PatientID *string `json:"patient_id"`
}

// sealedBody is what is sealed into body_enc.
type sealedBody struct {
	Fields    Fields `json:"f"`
	PatientID string `json:"p,omitempty"`
}

// DraftOut is a draft as GET serves it. The linked patient comes back as
// the id that was saved, never resolved to a name or MRN and never checked
// here (security review F3): a draft must not be a way to read a patient
// record, or to learn whether an id is an active patient, without the
// lookup's two-step, limits and audit. POST /queries checks the id when
// the question is sent (404 for one that isn't available).
type DraftOut struct {
	Fields    Fields    `json:"fields"`
	PatientID *string   `json:"patient_id"`
	SavedAt   time.Time `json:"saved_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// savedOut is PUT's reply.
type savedOut struct {
	SavedAt   time.Time `json:"saved_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// lockWait is the longest a draft read or save waits for a row lock.
const lockWait = "500ms"

// yielded reports whether err is a draft transaction giving way: a lock it
// waited for too long (55P03) or, should it still happen, a deadlock it
// lost (40P01).
func yielded(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && (pe.Code == "55P03" || pe.Code == "40P01")
}

var (
	errUnusable  = errors.New("drafts: account or hospital not usable")
	errNotActive = errors.New("drafts: the hospital is still being set up")
	errNotClin   = errors.New("drafts: not a clinician")
)

// gate is the checks every route makes first, in order: the principal;
// the switch (404, nothing asked); no query string (422); the person's
// rate (429).
func (h *handlers) gate(w http.ResponseWriter, r *http.Request) (authz.Principal, bool) {
	p, ok := authz.FromContext(r.Context())
	if !ok || p.Platform || p.HospitalID == uuid.Nil || p.UserID == uuid.Nil {
		httpx.Error(w, r, "internal_error")
		return p, false
	}
	if !h.d.On {
		httpx.Error(w, r, "not_found")
		return p, false
	}
	if r.URL.RawQuery != "" {
		httpx.Error(w, r, "validation_failed")
		return p, false
	}
	if h.d.Pool == nil {
		httpx.Error(w, r, "not_ready")
		return p, false
	}
	// A delete is never limited (review F4): a manual sign-out's delete
	// must not be refused.
	if r.Method != http.MethodDelete && !h.lim.allow(p.UserID.String()) {
		httpx.ErrorRetryAfter(w, r, "rate_limited", int(window.Seconds()))
		return p, false
	}
	return p, true
}

// fail answers a transaction's error: its closed outcomes, else 500 with a
// fixed reason in the log (never the error: a driver error can carry row
// values, R2).
func (h *handlers) fail(w http.ResponseWriter, r *http.Request, p authz.Principal, op string, err error) {
	switch {
	case errors.Is(err, errUnusable):
		httpx.Error(w, r, "unauthenticated")
	case errors.Is(err, errNotActive):
		httpx.Error(w, r, "hospital_not_active")
	case errors.Is(err, errNotClin):
		httpx.Error(w, r, "forbidden")
	case yielded(err):
		// The save gave way to a sign-out, revocation or deactivation
		// holding the same rows (review N1): try again later.
		h.log().Warn("drafts: "+op+" gave way", "request_id", httpx.RequestIDFrom(r.Context()),
			"hospital_id", p.HospitalID.String(), "user_id", p.UserID.String(), "reason", "busy")
		httpx.Error(w, r, "not_ready")
	default:
		h.log().Error("drafts: "+op+" failed", "request_id", httpx.RequestIDFrom(r.Context()),
			"hospital_id", p.HospitalID.String(), "user_id", p.UserID.String(), "reason", "unavailable")
		httpx.Error(w, r, "internal_error")
	}
}

// get is GET /me/draft: 200 {draft: null} when there is none (or it has
// expired, or no longer opens), else the draft.
func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	p, ok := h.gate(w, r)
	if !ok {
		return
	}
	if h.seal == nil {
		httpx.Error(w, r, "not_ready")
		return
	}
	ctx := r.Context()
	var out *DraftOut
	var unreadable bool
	err := authz.TxUser(ctx, h.d.Pool, func(tx pgx.Tx) error {
		if err := stillAllowed(ctx, tx, p); err != nil {
			return err
		}
		var ct []byte
		var saved, expires time.Time
		err := tx.QueryRow(ctx, `SELECT body_enc, saved_at, expires_at FROM user_drafts
			WHERE user_id = $1 AND hospital_id = $2 AND expires_at > now()`, p.UserID, p.HospitalID).Scan(&ct, &saved, &expires)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var b sealedBody
		pt, err := h.seal.open(p.HospitalID, p.UserID, ct)
		if err == nil {
			err = json.Unmarshal(pt, &b)
		}
		if err != nil || !b.Fields.Valid() {
			// A key change or a damaged row: it can never open, so it goes.
			unreadable = true
			_, err := tx.Exec(ctx, `DELETE FROM user_drafts WHERE user_id = $1`, p.UserID)
			return err
		}
		if b.Fields.Symptoms == nil {
			b.Fields.Symptoms = []string{}
		}
		out = &DraftOut{Fields: b.Fields, SavedAt: saved.UTC(), ExpiresAt: expires.UTC()}
		if b.PatientID != "" {
			out.PatientID = &b.PatientID
		}
		return nil
	})
	if err != nil {
		h.fail(w, r, p, "read", err)
		return
	}
	if unreadable {
		h.log().Warn("drafts: a draft didn't open and was deleted", "request_id", httpx.RequestIDFrom(ctx),
			"hospital_id", p.HospitalID.String(), "user_id", p.UserID.String(), "reason", "unreadable")
	}
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, http.StatusOK, map[string]any{"draft": out})
}

// put is PUT /me/draft {fields, patient_id?}: replaces the caller's draft
// and starts its 24 hours again. 200 {saved_at, expires_at}.
func (h *handlers) put(w http.ResponseWriter, r *http.Request) {
	p, ok := h.gate(w, r)
	if !ok {
		return
	}
	if r.ContentLength > MaxBody {
		httpx.Error(w, r, "validation_failed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, MaxBody)
	var in draftIn
	if !httpx.Decode(w, r, &in) {
		return
	}
	if in.Fields == nil || !in.Fields.Valid() || in.Fields.Empty() {
		httpx.Error(w, r, "validation_failed")
		return
	}
	b := sealedBody{Fields: *in.Fields}
	if in.PatientID != nil {
		if !patientRe.MatchString(*in.PatientID) || *in.PatientID == uuid.Nil.String() {
			httpx.Error(w, r, "validation_failed")
			return
		}
		b.PatientID = *in.PatientID
	}
	if h.seal == nil {
		httpx.Error(w, r, "not_ready")
		return
	}
	pt, err := json.Marshal(b)
	if err != nil {
		httpx.Error(w, r, "internal_error")
		return
	}
	ct, err := h.seal.seal(p.HospitalID, p.UserID, pt)
	if err != nil {
		httpx.Error(w, r, "not_ready")
		return
	}
	ctx := r.Context()
	var out savedOut
	err = authz.TxUser(ctx, h.d.Pool, func(tx pgx.Tx) error {
		if err := stillAllowed(ctx, tx, p); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `INSERT INTO user_drafts (user_id, hospital_id, body_enc, saved_at, expires_at)
			VALUES ($1, $2, $3, now(), now() + interval '24 hours')
			ON CONFLICT (user_id) DO UPDATE SET body_enc = EXCLUDED.body_enc, saved_at = EXCLUDED.saved_at,
				expires_at = EXCLUDED.expires_at
			RETURNING saved_at, expires_at`, p.UserID, p.HospitalID, ct).Scan(&out.SavedAt, &out.ExpiresAt)
	})
	if err != nil {
		h.fail(w, r, p, "save", err)
		return
	}
	out.SavedAt, out.ExpiresAt = out.SavedAt.UTC(), out.ExpiresAt.UTC()
	w.Header().Set("Cache-Control", "no-store")
	httpx.JSON(w, http.StatusOK, out)
}

// del is DELETE /me/draft: 204 whether or not there was one. It needs no
// sealing key, and works whatever the hospital's state: deleting is always
// allowed.
func (h *handlers) del(w http.ResponseWriter, r *http.Request) {
	p, ok := h.gate(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	err := authz.TxUser(ctx, h.d.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '`+lockWait+`'`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM user_drafts WHERE user_id = $1`, p.UserID)
		return err
	})
	if err != nil {
		h.fail(w, r, p, "delete", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// stillAllowed re-reads, in the transaction, what the guard's cache may
// hold for up to 30 seconds, holding each row FOR SHARE until the
// transaction ends, so a change to any of them waits for the save and then
// deletes the draft, or the save waits and sees the change:
//   - the session still live (review F1: "Sign out everywhere" revokes it
//     and deletes the draft in one transaction);
//   - the hospital active (review F2; mhai_draft_hospital_status, as the
//     gateway may not lock the hospital's row itself);
//   - the account active and in this hospital, and the clinician role.
func stillAllowed(ctx context.Context, tx pgx.Tx, p authz.Principal) error {
	sid, err := uuid.Parse(p.SessionID)
	if err != nil {
		return errUnusable
	}
	// A draft always gives way (review N1). Staff deactivation, password
	// changes and resets, hospital status changes and staff removal lock
	// these rows in other orders; a save that waits longer than LockWait
	// for any of them is abandoned (55P03, 503 not_ready) well before
	// Postgres's deadlock check (1 s), so the security action never loses.
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '`+lockWait+`'`); err != nil {
		return err
	}
	var live bool
	err = tx.QueryRow(ctx, `SELECT true FROM sessions s
		WHERE s.id = $1 AND s.user_id = $2 AND s.revoked_at IS NULL FOR SHARE`, sid, p.UserID).Scan(&live)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return errUnusable
	case err != nil:
		return err
	}
	var status *string
	if err := tx.QueryRow(ctx, `SELECT mhai_draft_hospital_status()`).Scan(&status); err != nil {
		return err
	}
	var active, clinician bool
	err = tx.QueryRow(ctx, `SELECT u.is_active,
		EXISTS (SELECT 1 FROM user_roles r WHERE r.user_id = u.id AND r.role = $3)
		FROM users u
		WHERE u.id = $1 AND u.hospital_id = $2 FOR SHARE OF u`, p.UserID, p.HospitalID, authz.RoleClinician).Scan(&active, &clinician)
	switch {
	case errors.Is(err, pgx.ErrNoRows), status == nil:
		return errUnusable
	case err != nil:
		return err
	case active && *status == "setup_incomplete":
		return errNotActive
	case !active || *status != "active":
		return errUnusable
	case !clinician:
		return errNotClin
	}
	return nil
}
