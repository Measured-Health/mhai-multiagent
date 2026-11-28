package retention

import (
	"context"
	"testing"
	"time"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/config"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestDayStart(t *testing.T) {
	for now, want := range map[string]string{
		"2026-11-28T04:00:00Z": "2026-11-28T04:00:00Z",
		"2026-11-28T23:59:00Z": "2026-11-28T04:00:00Z",
		"2026-11-28T03:59:59Z": "2026-11-27T04:00:00Z",
	} {
		if got := DayStart(at(now)); !got.Equal(at(want)) {
			t.Errorf("%s: %s, want %s", now, got, want)
		}
	}
}

// next_run_at is honest: none while off; tomorrow's 04:00 once today's
// run started; due now when today's hasn't.
func TestNextRun(t *testing.T) {
	now := at("2026-11-28T10:00:00Z")
	if NextRun(ModeOff, now, nil) != nil || NextRun("", now, nil) != nil {
		t.Error("off has a next run")
	}
	today := at("2026-11-28T04:01:00Z")
	if got := NextRun(ModeReport, now, &today); got == nil || !got.Equal(at("2026-11-29T04:00:00Z")) {
		t.Errorf("ran today: %v", got)
	}
	yesterday := at("2026-11-27T04:01:00Z")
	if got := NextRun(ModeDelete, now, &yesterday); got == nil || !got.Equal(now) {
		t.Errorf("not yet today: %v", got)
	}
	early := at("2026-11-28T02:00:00Z")
	if got := NextRun(ModeReport, early, &yesterday); got == nil || !got.Equal(at("2026-11-28T04:00:00Z")) {
		t.Errorf("before 04:00, ran yesterday: %v", got)
	}
}

// Off, nothing runs: Run and RunOnce return at once without a database
// (a nil pool would fail any query).
func TestOffDoesNothing(t *testing.T) {
	for _, mode := range []string{ModeOff, "", "Delete"} {
		l := &Loop{Sweep: config.RetentionSweep{Mode: mode}}
		if err := l.Run(context.Background()); err != nil {
			t.Errorf("%q: Run: %v", mode, err)
		}
		if err := l.RunOnce(context.Background()); err != nil {
			t.Errorf("%q: RunOnce: %v", mode, err)
		}
	}
}
