package notes

import (
	"math"
	"sync"
	"time"

	"github.com/google/uuid"
)

// PerMinute is the most calls one clinician may make in a minute, in this
// core copy (design §8.1). A clinician fills the form from notes a few
// times per patient; 20 bounds a runaway client or a script. The limit is
// per copy of core: the worker's per-subscription concurrency cap is the
// backstop (design §15.6).
const PerMinute = 20

const window = time.Minute

// verdict is what the limiter decided.
type verdict int

const (
	admitted verdict = iota
	overRate         // PerMinute calls already in the window
	busy             // a call of the same person is still running
)

// limiter is a sliding window and one call in flight per person. take is
// one atomic check-and-take (reserve, then check): a call admitted counts
// at once and holds the person's slot until its release runs; a refused
// call isn't counted.
type limiter struct {
	mu   sync.Mutex
	max  int
	now  func() time.Time
	hits map[uuid.UUID][]time.Time
	busy map[uuid.UUID]bool
	// refused is when the person's last audited refusal was: one
	// rate_limited entry per person and window, so a flood of refused
	// calls can't flood the audit chain.
	refused map[uuid.UUID]time.Time
}

func newLimiter(max int, now func() time.Time) *limiter {
	if now == nil {
		now = time.Now
	}
	return &limiter{max: max, now: now, hits: map[uuid.UUID][]time.Time{}, busy: map[uuid.UUID]bool{},
		refused: map[uuid.UUID]time.Time{}}
}

// take admits a call of user, or says why not. When admitted, release must
// be called exactly once when the call ends. retryAfter is the seconds to
// wait (at least 1) when refused; audit says the refusal is the first of
// its window for this person (the one that is recorded).
func (l *limiter) take(user uuid.UUID) (v verdict, release func(), retryAfter int, audit bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	keep := l.hits[user][:0]
	for _, t := range l.hits[user] {
		if now.Sub(t) < window {
			keep = append(keep, t)
		}
	}
	l.hits[user] = keep
	l.prune(now)
	refuse := func(v verdict, after time.Duration) (verdict, func(), int, bool) {
		secs := int(math.Ceil(after.Seconds()))
		if secs < 1 {
			secs = 1
		}
		last, seen := l.refused[user]
		first := !seen || now.Sub(last) >= window
		if first {
			l.refused[user] = now
		}
		return v, nil, secs, first
	}
	if l.busy[user] {
		return refuse(busy, time.Second)
	}
	if len(keep) >= l.max {
		return refuse(overRate, window-now.Sub(keep[0]))
	}
	l.hits[user] = append(keep, now)
	l.busy[user] = true
	var once sync.Once
	return admitted, func() {
		once.Do(func() {
			l.mu.Lock()
			delete(l.busy, user)
			l.mu.Unlock()
		})
	}, 0, false
}

// prune forgets people whose window emptied, so the maps don't grow.
func (l *limiter) prune(now time.Time) {
	if len(l.hits) <= 10000 && len(l.refused) <= 10000 {
		return
	}
	for k, ts := range l.hits {
		if !l.busy[k] && (len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= window) {
			delete(l.hits, k)
		}
	}
	for k, t := range l.refused {
		if now.Sub(t) >= window {
			delete(l.refused, k)
		}
	}
}
