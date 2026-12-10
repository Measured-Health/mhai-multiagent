package textpurge

import (
	"context"
	"testing"
	"time"
)

// The cut-off is the TTL less one tick, so the text is gone by the TTL
// while the loop is healthy; it never leaves the definer's bounds.
func TestAge(t *testing.T) {
	for _, c := range []struct{ ttl, every, want time.Duration }{
		{24 * time.Hour, 5 * time.Minute, 24*time.Hour - 5*time.Minute},
		{time.Hour, 5 * time.Minute, 55 * time.Minute},
		{time.Hour, 45 * time.Minute, MinAge},
		{48 * time.Hour, 5 * time.Minute, MaxAge},
	} {
		if got := Age(c.ttl, c.every); got != c.want {
			t.Errorf("Age(%s, %s) = %s, want %s", c.ttl, c.every, got, c.want)
		}
	}
}

// Off (TTL 0) does nothing and needs no database.
func TestOffDoesNothing(t *testing.T) {
	l := &Loop{}
	if err := l.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := l.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// On without a pool refuses rather than pretending to run.
func TestOnWithoutPool(t *testing.T) {
	l := &Loop{TTL: 24 * time.Hour}
	if err := l.RunOnce(context.Background()); err == nil {
		t.Fatal("ran without a pool")
	}
}
