package drafts

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
)

// master builds a synthetic 32-byte master key at run time (no
// secret-looking literal in the repository).
func master(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func ok() Fields {
	return Fields{Age: "54", Sex: "female", Urgency: "urgent", Symptoms: []string{"synthetic cough"},
		Question: "Synthetic question\nwith a second line", Specialty: "Diagnosis", History: ""}
}

func TestFieldsValid(t *testing.T) {
	if !ok().Valid() {
		t.Fatal("a typical draft is refused")
	}
	if !(Fields{}).Valid() || !(Fields{}).Empty() {
		t.Fatal("the empty form must be valid and empty")
	}
	bad := map[string]func(*Fields){
		"age letters":      func(f *Fields) { f.Age = "4O" },
		"age 4 digits":     func(f *Fields) { f.Age = "1000" },
		"sex":              func(f *Fields) { f.Sex = "x" },
		"urgency":          func(f *Fields) { f.Urgency = "now" },
		"specialty":        func(f *Fields) { f.Specialty = "<script>" },
		"21 symptoms":      func(f *Fields) { f.Symptoms = make([]string, 21) },
		"blank symptom":    func(f *Fields) { f.Symptoms = []string{"  "} },
		"long symptom":     func(f *Fields) { f.Symptoms = []string{strings.Repeat("a", MaxSymptom+1)} },
		"newline symptom":  func(f *Fields) { f.Symptoms = []string{"a\nb"} },
		"long question":    func(f *Fields) { f.Question = strings.Repeat("é", MaxText+1) },
		"control question": func(f *Fields) { f.Question = "a\x00b" },
		"bad utf8":         func(f *Fields) { f.History = "a\xffb" },
		"line separator":   func(f *Fields) { f.History = "a\u2028b" },
	}
	for name, mut := range bad {
		f := ok()
		mut(&f)
		if f.Valid() {
			t.Errorf("%s: accepted", name)
		}
	}
	f := ok()
	f.Question = strings.Repeat("é", MaxText)
	if !f.Valid() {
		t.Error("MaxText characters (not bytes) must be accepted")
	}
	if (Fields{Question: "   "}).Empty() != true {
		t.Error("whitespace only is empty")
	}
	if (Fields{Sex: "male"}).Empty() {
		t.Error("a chosen field is not empty")
	}
}

// A sealed draft opens only for its own hospital and user, under its own
// key; a tampered body doesn't open.
func TestSealBindsRowAndKey(t *testing.T) {
	s, err := newSealer(master(7))
	if err != nil {
		t.Fatal(err)
	}
	h, u := uuid.New(), uuid.New()
	ct, err := s.seal(h, u, []byte("synthetic draft"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("synthetic draft")) {
		t.Fatal("the plain text is in the sealed body")
	}
	if pt, err := s.open(h, u, ct); err != nil || string(pt) != "synthetic draft" {
		t.Fatalf("open: %q %v", pt, err)
	}
	if _, err := s.open(h, uuid.New(), ct); err == nil {
		t.Error("another user's row opened it")
	}
	if _, err := s.open(uuid.New(), u, ct); err == nil {
		t.Error("another hospital's row opened it")
	}
	other, _ := newSealer(master(8))
	if _, err := other.open(h, u, ct); err == nil {
		t.Error("another key opened it")
	}
	ct[len(ct)-1] ^= 1
	if _, err := s.open(h, u, ct); err == nil {
		t.Error("a tampered body opened")
	}
	if _, err := s.open(h, u, ct[:5]); err == nil {
		t.Error("a short body opened")
	}
	if _, err := newSealer(master(1)[:31]); err == nil {
		t.Error("a short master key was accepted")
	}
	for _, v := range []string{fmt.Sprint(s), fmt.Sprintf("%#v", *s), fmt.Sprintf("%x", *s)} {
		if !strings.Contains(v, "redacted") {
			t.Errorf("the sealer prints %q", v)
		}
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := newLimiter(3, func() time.Time { return now })
	for i := 0; i < 3; i++ {
		if !l.allow("a") {
			t.Fatalf("call %d refused", i)
		}
	}
	if l.allow("a") {
		t.Fatal("the 4th call in a minute was allowed")
	}
	if !l.allow("b") {
		t.Fatal("another person shares the limit")
	}
	now = now.Add(window)
	if !l.allow("a") {
		t.Fatal("the window never reopens")
	}
}

// The routes' rules: clinicians only; writes skip the idempotency store
// (it would keep a hash of the clinical text).
func TestRouteRules(t *testing.T) {
	m := authz.NewMux(nil)
	Register(m, Deps{})
	got := map[string]authz.Rule{}
	for _, rr := range m.Table() {
		got[rr.Method+" "+rr.Pattern] = rr.Rule
	}
	if len(got) != 3 {
		t.Fatalf("%v", got)
	}
	for _, k := range []string{"GET", "PUT", "DELETE"} {
		r, ok := got[k+" "+httpx.BasePath+"/me/draft"]
		if !ok {
			t.Fatalf("%s /me/draft not served", k)
		}
		if len(r.AnyRole) != 1 || r.AnyRole[0] != authz.RoleClinician || r.Platform || r.Public || r.SelfService {
			t.Errorf("%s: %+v", k, r)
		}
		if k != "GET" && (!r.Write || !r.NoIdempotency) {
			t.Errorf("%s: %+v", k, r)
		}
	}
}

func serve(h *handlers, method, target, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	ctx := authz.WithPrincipal(r.Context(), authz.Principal{UserID: uuid.New(), HospitalID: uuid.New(),
		Roles: []string{authz.RoleClinician}, SessionID: "s"})
	rec := httptest.NewRecorder()
	fn := map[string]http.HandlerFunc{"GET": h.get, "PUT": h.put, "DELETE": h.del}[method]
	fn(rec, r.WithContext(ctx))
	return rec
}

// Off, every route is 404 and nothing else is checked (no pool needed).
func TestOffIs404(t *testing.T) {
	h := newHandlers(Deps{MasterKey: master(3)})
	for _, m := range []string{"GET", "PUT", "DELETE"} {
		if rec := serve(h, m, "/api/v1/me/draft", `{"fields":{"question":"synthetic"}}`); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", m, rec.Code)
		}
	}
}

// A query string is refused; a missing pool is 503, never a panic.
func TestQueryAndNoPool(t *testing.T) {
	h := newHandlers(Deps{On: true, MasterKey: master(3)})
	if rec := serve(h, "GET", "/api/v1/me/draft?user=x", ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("query string: %d", rec.Code)
	}
	if rec := serve(h, "GET", "/api/v1/me/draft", ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no pool: %d", rec.Code)
	}
}

// PUT body checks run before the database: an empty form, an unknown key,
// a bad patient id, a field over its limit and a body over MaxBody are all
// 422, and the text never reaches the log.
func TestPutRefusals(t *testing.T) {
	var logs bytes.Buffer
	h := newHandlers(Deps{On: true, MasterKey: master(3), Log: slog.New(slog.NewJSONHandler(&logs, nil))})
	for name, body := range map[string]string{
		"empty":       `{"fields":{}}`,
		"no fields":   `{}`,
		"unknown key": `{"fields":{"question":"synthetic question"},"user_id":"x"}`,
		"nested key":  `{"fields":{"question":"synthetic question","name":"x"}}`,
		"patient":     `{"fields":{"question":"synthetic question"},"patient_id":"not-a-uuid"}`,
		"nil patient": `{"fields":{"question":"synthetic question"},"patient_id":"00000000-0000-0000-0000-000000000000"}`,
		"upper id":    `{"fields":{"question":"synthetic question"},"patient_id":"6F1C2B01-5E1D-4C3B-9A7E-000000000101"}`,
		"age":         `{"fields":{"age":"abc"}}`,
		"too big":     `{"fields":{"question":"` + strings.Repeat("a", MaxBody) + `"}}`,
	} {
		rec := putWithoutDB(h, body)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
	}
	if strings.Contains(logs.String(), "synthetic question") {
		t.Error("the draft's text reached the log")
	}
}

// putWithoutDB runs PUT's checks with a pool that is never reached: every
// case above is refused before the transaction.
func putWithoutDB(h *handlers, body string) *httptest.ResponseRecorder {
	cp := *h
	cp.d.Pool = poolNeverUsed
	return serve(&cp, "PUT", "/api/v1/me/draft", body)
}

// poolNeverUsed is a pool that never connects (pgxpool connects lazily):
// a test that reached the database would fail on it.
var poolNeverUsed = func() *pgxpool.Pool {
	p, err := pgxpool.New(context.Background(), "postgres://nobody@127.0.0.1:1/none?connect_timeout=1")
	if err != nil {
		panic(err)
	}
	return p
}()

// A lock wait abandoned (55P03) or a deadlock lost (40P01) is the draft
// giving way (review N1); nothing else is.
func TestYielded(t *testing.T) {
	for code, want := range map[string]bool{"55P03": true, "40P01": true, "23505": false} {
		if got := yielded(fmt.Errorf("db: %w", &pgconn.PgError{Code: code})); got != want {
			t.Errorf("%s: %v", code, got)
		}
	}
	if yielded(errUnusable) {
		t.Error("a refusal is not giving way")
	}
}
