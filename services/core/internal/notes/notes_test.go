package notes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/intel"
	intelpb "github.com/Measured-Health/mhai-multiagent/services/core/internal/intelpb"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/notes"
)

// Abuse cases of POST /notes/extract without a database (design §15.5).
// Every note is synthetic. sentinel is a marker that must never appear in
// a log line, an audit payload or an error body.

const sentinel = "SYNTH-SENTINEL-7Q4Z"

// synthNotes are clerking notes about an invented patient, with the
// sentinel in them.
var synthNotes = "33F, c/o fever x3/7, HA. T 38.6. RDT neg. " + sentinel

// fakeWorker answers pipeline.extract_notes with reply, or err; block, when
// set, holds each call until it is closed.
type fakeWorker struct {
	calls atomic.Int32
	reply *intelpb.ExtractNotesResponse
	err   error
	block chan struct{}
	mu    sync.Mutex
	got   []string
}

func (f *fakeWorker) Request(_ context.Context, c intel.Caller, op string, req, resp proto.Message) (*intelpb.ResponseMeta, error) {
	f.calls.Add(1)
	if op != notes.Operation || c.Sub == "" || c.Hid == "" {
		return nil, errors.New("bad call")
	}
	f.mu.Lock()
	f.got = append(f.got, req.(*intelpb.ExtractNotesRequest).GetNotes())
	f.mu.Unlock()
	if f.block != nil {
		<-f.block
	}
	if f.err != nil {
		return nil, f.err
	}
	proto.Merge(resp, f.reply)
	return nil, nil
}

func (f *fakeWorker) AuditRefusal(context.Context, pgx.Tx, intel.Caller, string, error) error {
	return nil
}

func nanValue() float64 { return math.NaN() }

func sp(s, e uint32) []*intelpb.NotesSpan { return []*intelpb.NotesSpan{{Start: s, End: e}} }

// goodReply is a reply for "33F, c/o fever x3/7, HA. T 38.6. RDT neg." as
// masked (the sentinel would have been placed in "Other notes": it isn't
// here, the reply is the worker's to make).
func goodReply() *intelpb.ExtractNotesResponse {
	masked := "33F, c/o fever x3/7, HA. T 38.6. RDT neg."
	three := 3.0
	return &intelpb.ExtractNotesResponse{
		LexiconVersion: "1.0.0",
		MaskedNotes:    masked,
		Fields: &intelpb.NotesFields{
			Age: &intelpb.NotesAge{Value: 33, Unit: "year", Text: "33", Spans: sp(0, 2)},
			Sex: &intelpb.NotesSex{Value: "female", Spans: sp(2, 3)},
			Complaints: []*intelpb.NotesItem{
				{Text: "Fever for 3 days (x3/7)", Spans: sp(9, 19), Duration: &intelpb.NotesDuration{Value: &three, Unit: "day", Text: "x3/7"}},
				{Text: "Headache (HA)", Spans: sp(21, 23)},
			},
			Vitals: map[string]*intelpb.NotesVital{"temperature_c": {Value: 38.6, Text: "T 38.6", Raw: "38.6", Spans: sp(25, 31)}},
			Tests:  []*intelpb.NotesTest{{Name: "Malaria RDT", Result: "negative", Text: "RDT neg", Spans: sp(33, 40)}},
		},
		NotFound: []string{"pregnancy", "findings", "medications", "history", "allergies", "negatives", "question"},
		Expanded: []*intelpb.NotesAbbreviation{{Text: "HA", Meaning: "headache", Span: &intelpb.NotesSpan{Start: 21, End: 23}}},
		Ambiguous: []*intelpb.NotesAbbreviation{{Text: "PT", Meanings: []string{"pregnancy test", "prothrombin time"},
			Span: &intelpb.NotesSpan{Start: 33, End: 35}}},
	}
}

type world struct {
	t      *testing.T
	worker *fakeWorker
	store  *notes.FakeStore
	logs   *bytes.Buffer
	h      http.Handler
	now    time.Time
	mu     sync.Mutex
}

func newWorld(t *testing.T, on bool) *world {
	w := &world{t: t, worker: &fakeWorker{reply: goodReply()}, store: &notes.FakeStore{On: true}, logs: &bytes.Buffer{},
		now: time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)}
	log := slog.New(slog.NewTextHandler(&lockedWriter{b: w.logs, mu: &w.mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	w.h = notes.HandlerWith(notes.Deps{Log: log, On: on, Worker: w.worker, Now: func() time.Time {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.now
	}}, w.store)
	return w
}

type lockedWriter struct {
	b  *bytes.Buffer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

var (
	hospitalA = uuid.MustParse("6f2d1c1e-0000-4000-8000-00000000000a")
	userA     = uuid.MustParse("6f2d1c1e-0000-4000-8000-0000000000a1")
	userB     = uuid.MustParse("6f2d1c1e-0000-4000-8000-0000000000b1")
)

type result struct {
	code int
	hdr  http.Header
	raw  string
	body map[string]any
}

func (w *world) post(user uuid.UUID, path, body string) result {
	w.t.Helper()
	r := httptest.NewRequest(http.MethodPost, httpx.BasePath+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	ctx := authz.WithPrincipal(r.Context(), authz.Principal{UserID: user, HospitalID: hospitalA,
		Roles: []string{authz.RoleClinician}, MFA: true, SessionID: "s-" + user.String()})
	rec := httptest.NewRecorder()
	w.h.ServeHTTP(rec, r.WithContext(ctx))
	out := result{code: rec.Code, hdr: rec.Header(), raw: rec.Body.String()}
	_ = json.Unmarshal(rec.Body.Bytes(), &out.body)
	return out
}

func notesBody(s string) string {
	b, _ := json.Marshal(map[string]string{"notes": s})
	return string(b)
}

func (w *world) noLeak() {
	w.t.Helper()
	w.mu.Lock()
	logs := w.logs.String()
	w.mu.Unlock()
	if strings.Contains(logs, sentinel) || strings.Contains(logs, "fever") {
		w.t.Errorf("the notes reached a log line: %s", logs)
	}
	for _, e := range w.store.Recorded() {
		b, _ := json.Marshal(e)
		if strings.Contains(string(b), sentinel) || strings.Contains(string(b), "fever") {
			w.t.Errorf("the notes reached the audit entry: %s", b)
		}
	}
}

func problem(t *testing.T, what string, r result, status int, code string) {
	t.Helper()
	if r.code != status || r.body["code"] != code {
		t.Errorf("%s: %d %s, want %d %s", what, r.code, r.raw, status, code)
	}
	if strings.Contains(r.raw, sentinel) {
		t.Errorf("%s: the reply echoes the notes", what)
	}
}

// TestRule: clinicians only (any other role is the permission table's 403
// before the handler runs), a two-step session, no idempotency row, and
// the one operation.
func TestRule(t *testing.T) {
	m := authz.NewMux(nil)
	notes.Register(m, notes.Deps{})
	tab := m.Table()
	if len(tab) != 1 || tab[0].Method != http.MethodPost || tab[0].Pattern != httpx.BasePath+"/notes/extract" {
		t.Fatalf("table %+v", tab)
	}
	r := tab[0].Rule
	if strings.Join(r.AnyRole, ",") != authz.RoleClinician || !r.NeedsMFA || !r.Write || !r.NoIdempotency || r.Platform ||
		r.Public || strings.Join(r.Calls, ",") != notes.Operation {
		t.Fatalf("rule %+v", r)
	}
}

// Switch off at either level: 404, nothing sent, nothing recorded.
func TestSwitchesOff(t *testing.T) {
	w := newWorld(t, false)
	problem(t, "deployment off", w.post(userA, "/notes/extract", notesBody(synthNotes)), 404, "not_found")
	w = newWorld(t, true)
	w.store.On = false
	problem(t, "hospital off", w.post(userA, "/notes/extract", notesBody(synthNotes)), 404, "not_found")
	w.store.On, w.store.ReadErr = true, errors.New("synthetic")
	problem(t, "switch unreadable", w.post(userA, "/notes/extract", notesBody(synthNotes)), 503, "not_ready")
	if n := w.worker.calls.Load(); n != 0 {
		t.Errorf("the worker was called %d times", n)
	}
	if len(w.store.Recorded()) != 0 {
		t.Error("a refused call was audited")
	}
	w.noLeak()
}

// The body: exactly {notes}, 1 to 6,000 code points after NFC, not only
// white space; no query string. Refused before anything is sent.
func TestBodyRefused(t *testing.T) {
	w := newWorld(t, true)
	for name, b := range map[string]string{
		"hospital_id":  `{"notes": "fever", "hospital_id": "` + uuid.NewString() + `"}`,
		"user_id":      `{"notes": "fever", "user_id": "` + uuid.NewString() + `"}`,
		"patient_id":   `{"notes": "fever", "patient_id": "` + uuid.NewString() + `"}`,
		"no notes":     `{}`,
		"null":         `{"notes": null}`,
		"not a string": `{"notes": 5}`,
		"empty":        notesBody(""),
		"white space":  notesBody(" \n\t  "),
		"6,001":        notesBody(strings.Repeat("a", 6001)),
		"6,001 runes":  notesBody(strings.Repeat("é", 6001)),
		"two bodies":   notesBody("fever") + notesBody("fever"),
	} {
		problem(t, name, w.post(userA, "/notes/extract", b), 422, "validation_failed")
		w.now = w.now.Add(time.Minute) // the refusals count against the rate; keep it clear
	}
	problem(t, "query string", w.post(userA, "/notes/extract?hospital_id="+uuid.NewString(), notesBody("fever")), 422,
		"validation_failed")
	if n := w.worker.calls.Load(); n != 0 {
		t.Errorf("the worker was called %d times", n)
	}
	// The cap is inclusive and counts code points after NFC: 6,000
	// decomposed "e + acute" pairs are 6,000 composed characters.
	if r := w.post(userA, "/notes/extract", notesBody(strings.Repeat("é", 6000))); r.code != 200 {
		t.Fatalf("6,000 after NFC: %d %s", r.code, r.raw)
	}
	if got := w.worker.got[0]; got != strings.Repeat("é", 6000) {
		t.Errorf("the worker got %d bytes, not the NFC form", len(got))
	}
}

// 20 calls a minute per clinician, then 429 with Retry-After; one entry
// per window for the refusals; another clinician is not affected.
func TestRateLimit(t *testing.T) {
	w := newWorld(t, true)
	for i := 0; i < notes.PerMinute; i++ {
		if r := w.post(userA, "/notes/extract", notesBody(synthNotes)); r.code != 200 {
			t.Fatalf("call %d: %d %s", i+1, r.code, r.raw)
		}
	}
	for i := 0; i < 3; i++ {
		r := w.post(userA, "/notes/extract", notesBody(synthNotes))
		problem(t, "21st", r, 429, "rate_limited")
		if r.hdr.Get("Retry-After") == "" {
			t.Error("no Retry-After")
		}
	}
	if n := w.worker.calls.Load(); n != notes.PerMinute {
		t.Errorf("worker calls %d", n)
	}
	limited := 0
	for _, e := range w.store.Recorded() {
		if e["outcome"] == "rate_limited" {
			limited++
		}
	}
	if limited != 1 {
		t.Errorf("%d rate_limited entries, want 1 per window", limited)
	}
	if r := w.post(userB, "/notes/extract", notesBody(synthNotes)); r.code != 200 {
		t.Errorf("another clinician: %d", r.code)
	}
	w.now = w.now.Add(61 * time.Second)
	if r := w.post(userA, "/notes/extract", notesBody(synthNotes)); r.code != 200 {
		t.Errorf("after the window: %d", r.code)
	}
	w.noLeak()
}

// One call in flight per clinician: a second while one runs is 429.
func TestOneInFlight(t *testing.T) {
	w := newWorld(t, true)
	w.worker.block = make(chan struct{})
	done := make(chan result)
	go func() { done <- w.post(userA, "/notes/extract", notesBody(synthNotes)) }()
	deadline := time.Now().Add(5 * time.Second)
	for w.worker.calls.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	problem(t, "second in flight", w.post(userA, "/notes/extract", notesBody(synthNotes)), 429, "rate_limited")
	close(w.worker.block)
	if r := <-done; r.code != 200 {
		t.Fatalf("first: %d %s", r.code, r.raw)
	}
	if r := w.post(userA, "/notes/extract", notesBody(synthNotes)); r.code != 200 {
		t.Errorf("after the first finished: %d", r.code)
	}
}

// Many parallel calls of one clinician: at most one reaches the worker at
// a time, and never more than the minute's limit.
func TestParallelCalls(t *testing.T) {
	w := newWorld(t, true)
	var wg sync.WaitGroup
	var ok atomic.Int32
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w.post(userA, "/notes/extract", notesBody(synthNotes)).code == 200 {
				ok.Add(1)
			}
		}()
	}
	wg.Wait()
	if n := ok.Load(); n < 1 || n > notes.PerMinute {
		t.Errorf("%d admitted", n)
	}
	if w.worker.calls.Load() != ok.Load() {
		t.Errorf("worker calls %d, admitted %d", w.worker.calls.Load(), ok.Load())
	}
}

// A worker that fails, refuses or times out: 503 unavailable with no
// upstream text; audited unavailable with the refusal.
func TestWorkerFailures(t *testing.T) {
	for _, err := range []error{intel.ErrTimeout, intel.ErrNoResponders, &intel.Error{Code: "forbidden"},
		&intel.Error{Code: "internal"}, intel.ErrBadReply} {
		w := newWorld(t, true)
		w.worker.err = err
		problem(t, err.Error(), w.post(userA, "/notes/extract", notesBody(synthNotes)), 503, "unavailable")
		e := w.store.Recorded()
		if len(e) != 1 || e[0]["outcome"] != "unavailable" || len(w.store.Refusals) != 1 {
			t.Errorf("%v: entries %v", err, e)
		}
		w.noLeak()
	}
}

// A reply out of bounds is refused whole: 503, nothing of it passed on.
func TestReplyOutOfBounds(t *testing.T) {
	cases := map[string]func(r *intelpb.ExtractNotesResponse){
		"span past the notes": func(r *intelpb.ExtractNotesResponse) { r.Fields.Sex.Spans = sp(2, 400) },
		"reversed span":       func(r *intelpb.ExtractNotesResponse) { r.Fields.Sex.Spans = sp(3, 2) },
		"no span":             func(r *intelpb.ExtractNotesResponse) { r.Fields.Sex.Spans = nil },
		"unknown vital":       func(r *intelpb.ExtractNotesResponse) { r.Fields.Vitals["mood"] = r.Fields.Vitals["temperature_c"] },
		"NaN vital": func(r *intelpb.ExtractNotesResponse) {
			r.Fields.Vitals["temperature_c"].Value = nanValue()
		},
		"unknown sex":         func(r *intelpb.ExtractNotesResponse) { r.Fields.Sex.Value = "unknown" },
		"age 0 years":         func(r *intelpb.ExtractNotesResponse) { r.Fields.Age.Value = 0 },
		"unknown not_found":   func(r *intelpb.ExtractNotesResponse) { r.NotFound = append(r.NotFound, "name") },
		"repeated not_found":  func(r *intelpb.ExtractNotesResponse) { r.NotFound = append(r.NotFound, "question") },
		"unknown conflict":    func(r *intelpb.ExtractNotesResponse) { r.Conflicts = []string{"name"} },
		"bad lexicon version": func(r *intelpb.ExtractNotesResponse) { r.LexiconVersion = "latest" },
		"no fields":           func(r *intelpb.ExtractNotesResponse) { r.Fields = nil },
		"empty masked notes":  func(r *intelpb.ExtractNotesResponse) { r.MaskedNotes = "" },
		"masked notes too long": func(r *intelpb.ExtractNotesResponse) {
			r.MaskedNotes = strings.Repeat("a", notes.MaxMasked+1)
		},
		"21 complaints": func(r *intelpb.ExtractNotesResponse) {
			for len(r.Fields.Complaints) < 21 {
				r.Fields.Complaints = append(r.Fields.Complaints, r.Fields.Complaints[1])
			}
		},
		"31 unread": func(r *intelpb.ExtractNotesResponse) {
			for len(r.Unread) < 31 {
				r.Unread = append(r.Unread, &intelpb.NotesAbbreviation{Text: "XQ", Reason: "unknown", Span: &intelpb.NotesSpan{Start: 0, End: 2}})
			}
		},
		"one meaning": func(r *intelpb.ExtractNotesResponse) { r.Ambiguous[0].Meanings = r.Ambiguous[0].Meanings[:1] },
		"bad reason": func(r *intelpb.ExtractNotesResponse) {
			r.Unread = []*intelpb.NotesAbbreviation{{Text: "XQ", Reason: "guess", Span: &intelpb.NotesSpan{Start: 0, End: 2}}}
		},
		"gestation without pregnancy": func(r *intelpb.ExtractNotesResponse) {
			g := uint32(32)
			r.Fields.Pregnancy = &intelpb.NotesPregnancy{Status: "not_pregnant", GestationWeeks: &g, Spans: sp(0, 3)}
		},
	}
	for name, mutate := range cases {
		rep := goodReply()
		mutate(rep)
		if _, err := notes.ToOut(rep); err == nil {
			t.Errorf("%s: accepted", name)
		}
		w := newWorld(t, true)
		w.worker.reply = rep
		r := w.post(userA, "/notes/extract", notesBody(synthNotes))
		problem(t, name, r, 503, "unavailable")
		if strings.Contains(r.raw, "Fever") {
			t.Errorf("%s: part of the reply was passed on", name)
		}
		w.noLeak()
	}
}

// The happy path: the reply's shape, no-store, and the audit entry's
// counts only.
func TestExtractOK(t *testing.T) {
	w := newWorld(t, true)
	r := w.post(userA, "/notes/extract", notesBody(synthNotes))
	if r.code != 200 {
		t.Fatalf("%d %s", r.code, r.raw)
	}
	if r.hdr.Get("Cache-Control") != "no-store" {
		t.Error("the reply may be cached")
	}
	f, _ := r.body["fields"].(map[string]any)
	age, _ := f["age"].(map[string]any)
	if age["value"] != float64(33) || age["unit"] != "year" || f["pregnancy"] != nil || f["question"] != nil {
		t.Errorf("fields %v", f)
	}
	spans, _ := age["spans"].([]any)
	if len(spans) != 1 || spans[0].([]any)[1] != float64(2) {
		t.Errorf("age spans %v", age["spans"])
	}
	for _, k := range []string{"findings", "medications", "history", "allergies", "negatives", "unplaced"} {
		if l, ok := f[k].([]any); !ok || len(l) != 0 {
			t.Errorf("%s: %v, want []", k, f[k])
		}
	}
	c := f["complaints"].([]any)[0].(map[string]any)
	if d := c["duration"].(map[string]any); d["value"] != float64(3) || d["unit"] != "day" {
		t.Errorf("duration %v", d)
	}
	if c := f["complaints"].([]any)[1].(map[string]any); c["duration"] != nil {
		t.Errorf("no duration: %v", c["duration"])
	}
	ab := r.body["abbreviations"].(map[string]any)
	if len(ab["expanded"].([]any)) != 1 || len(ab["unread"].([]any)) != 0 || len(ab["ambiguous"].([]any)) != 1 {
		t.Errorf("abbreviations %v", ab)
	}
	if r.body["masked_notes"] != goodReply().MaskedNotes || len(r.body["conflicts"].([]any)) != 0 {
		t.Errorf("reply %s", r.raw)
	}
	e := w.store.Recorded()
	if len(e) != 1 {
		t.Fatalf("entries %v", e)
	}
	want := map[string]any{"chars": len([]rune(synthNotes)), "fields_found": 5, "not_found": 7, "unread": 0, "ambiguous": 1,
		"outcome": "ok"}
	if len(e[0]) != len(want) {
		t.Errorf("entry keys %v", e[0])
	}
	for k, v := range want {
		if e[0][k] != v {
			t.Errorf("entry %s = %v, want %v", k, e[0][k], v)
		}
	}
	w.noLeak()
}

// An extraction whose audit entry can't be written is not returned.
func TestAuditFailureReturnsNothing(t *testing.T) {
	w := newWorld(t, true)
	w.store.AuditErr = errors.New("synthetic")
	r := w.post(userA, "/notes/extract", notesBody(synthNotes))
	problem(t, "audit failed", r, 500, "internal_error")
	if strings.Contains(r.raw, "masked_notes") {
		t.Error("the extraction was returned without its entry")
	}
	w.noLeak()
}
