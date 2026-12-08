package notes

import (
	"context"
	"net/http"
	"sync"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/intel"
	intelpb "github.com/Measured-Health/mhai-multiagent/services/core/internal/intelpb"
)

// FakeStore is the route's database side in memory, for unit tests.
type FakeStore struct {
	mu       sync.Mutex
	On       bool
	ReadErr  error
	AuditErr error
	// Entries are the notes.extracted payloads recorded; Refusals the
	// worker errors passed along with them.
	Entries  []map[string]any
	Refusals []error
}

func (f *FakeStore) enabled(context.Context, authz.Principal) (bool, error) { return f.On, f.ReadErr }

func (f *FakeStore) record(_ context.Context, _ intel.Caller, _ authz.Principal, payload map[string]any,
	_ *intelpb.ResponseMeta, callErr error) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.AuditErr != nil {
		return f.AuditErr
	}
	f.Entries = append(f.Entries, payload)
	if callErr != nil {
		f.Refusals = append(f.Refusals, callErr)
	}
	return nil
}

// HandlerWith serves POST /notes/extract from d with st as its store (nil:
// none), for tests that put a principal of their own in the context (the
// guard's role checks are authz's, pinned by TestRule).
func HandlerWith(d Deps, st *FakeStore) http.Handler {
	h := newHandlers(d)
	if st != nil {
		h.st = st
	}
	return http.HandlerFunc(h.extract)
}

// ToOut exposes the reply check.
func ToOut(resp *intelpb.ExtractNotesResponse) (ExtractOut, error) {
	out, _, err := toOut(resp)
	return out, err
}

// Recorded is a copy of the entries recorded so far.
func (f *FakeStore) Recorded() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.Entries...)
}

// HandlerDB serves POST /notes/extract from d with its own database store
// (d.Pool), for the integration tests.
func HandlerDB(d Deps) http.Handler { return http.HandlerFunc(newHandlers(d).extract) }
