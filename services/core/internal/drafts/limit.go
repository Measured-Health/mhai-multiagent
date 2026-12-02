package drafts

import (
	"sync"
	"time"
)

// PerMinute is the most draft calls (reads, saves and deletes together)
// one person may make in a minute, in this core copy. The clinical app
// saves at most about every 5 seconds while someone types, plus once when
// the tab is hidden: 60 is far above that and still bounds a runaway
// client. A shared limiter across copies is on the "Before scale" list,
// with the Analysis reads'.
const PerMinute = 60

const window = time.Minute

// limiter is a sliding window per person. A refused call isn't counted.
type limiter struct {
	mu   sync.Mutex
	max  int
	now  func() time.Time
	hits map[string][]time.Time
}

func newLimiter(max int, now func() time.Time) *limiter {
	if now == nil {
		now = time.Now
	}
	return &limiter{max: max, now: now, hits: map[string][]time.Time{}}
}

func (l *limiter) allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	keep := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < window {
			keep = append(keep, t)
		}
	}
	if len(keep) >= l.max {
		l.hits[key] = keep
		return false
	}
	l.hits[key] = append(keep, now)
	// Forget people whose window emptied, so the map doesn't grow.
	if len(l.hits) > 10000 {
		for k, ts := range l.hits {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= window {
				delete(l.hits, k)
			}
		}
	}
	return true
}
