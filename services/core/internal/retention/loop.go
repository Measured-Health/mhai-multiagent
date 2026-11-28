// Package retention runs the platform retention sweep (platform operations
// design §9; migrations 00062, 00063; docs/designs/
// 2026-11-28-platform-retention-sweep.md). It is off by default
// (CORE_RETENTION_SWEEP=off). Every 5 minutes one core copy (the holder of
// a session advisory lock) checks whether today's run is due (from 04:00
// UTC, once a day, after the EMR sweep's 03:00) and, if so, for each
// retention type in turn:
//
//  1. records a run row (platform_retention_runs: type, mode, period and,
//     in delete mode, the privacy sign-off reference);
//  2. visits every hospital in transactions of its own, as mhai_retention
//     with the hospital set, calling mhai_retention_sweep: report mode
//     counts once; delete mode deletes at most Cap rows a pass until a pass
//     reports no more. Each pass that found anything writes one
//     platform.retention_swept audit row (counts and codes only) in the
//     same transaction as its deletions;
//  3. finishes the run row with the totals (ok false if any hospital
//     failed). A run left unfinished by a crash is closed as not ok at the
//     next start, and the deletions are idempotent, so the next run
//     resumes where it stopped.
//
// Delete mode refuses to start unless the deployment names the privacy
// sign-off and every type's signed-off period (config.RetentionSweep), and
// every period now is at least that long; the database checks the
// sign-off and period again before it deletes. The database decides every
// legal hold and the pause. documents and audit_log are counted, never
// deleted, by this sweep. Logs carry ids, codes and counts only; database
// errors by SQLSTATE.
package retention

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/config"
)

const (
	// Every is how often the leader checks.
	Every = 5 * time.Minute
	// HourUTC is the hour from which the day's run starts.
	HourUTC = 4
	// Cap is the most rows one pass deletes (one transaction).
	Cap = 1000
	// maxPasses bounds one day's deletions for one hospital and type.
	maxPasses = 1000
	// role is the database role the loop works as.
	role = "mhai_retention"
	// lockName keeps the loop to one core copy.
	lockName = "mhai.platform.retention"
)

// Modes.
const (
	ModeOff    = "off"
	ModeReport = "report"
	ModeDelete = "delete"
)

// ErrNotConfirmed is a delete run refused: a period is shorter than the
// one the privacy lead signed off, or the sign-off is incomplete.
var ErrNotConfirmed = errors.New("retention: deletion not confirmed")

var errNoPool = errors.New("retention: no pool")

// Metrics are the loop's in-process counts.
type Metrics struct {
	Runs     atomic.Int64 // type runs finished
	Deleted  atomic.Int64 // rows deleted
	Refused  atomic.Int64 // delete runs refused (not confirmed)
	Failures atomic.Int64 // failed steps (page when it rises)
}

// Loop is the sweep. Run runs it as the leader.
type Loop struct {
	Pool *pgxpool.Pool
	Log  *slog.Logger
	// Sweep is the deployment setting (mode, sign-off, signed-off periods).
	Sweep config.RetentionSweep
	// Every is the period (Every when 0); Cap the pass size (Cap when 0).
	Every time.Duration
	Cap   int
	// Now is the clock (time.Now when nil).
	Now func() time.Time
	// Lock replaces the advisory lock (tests). nil: pg_try_advisory_lock.
	Lock    func(ctx context.Context) (unlock func(), ok bool, err error)
	Metrics *Metrics

	refusedOn string // the UTC day a refusal was last logged
}

func (l *Loop) log() *slog.Logger {
	if l.Log != nil {
		return l.Log
	}
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func (l *Loop) metrics() *Metrics {
	if l.Metrics == nil {
		l.Metrics = &Metrics{}
	}
	return l.Metrics
}

func (l *Loop) now() time.Time {
	if l.Now != nil {
		return l.Now().UTC()
	}
	return time.Now().UTC()
}

func (l *Loop) cap() int {
	if l.Cap > 0 {
		return l.Cap
	}
	return Cap
}

// DayStart is the start of the run day that now falls in: today's 04:00
// UTC, or yesterday's before it.
func DayStart(now time.Time) time.Time {
	now = now.UTC()
	d := time.Date(now.Year(), now.Month(), now.Day(), HourUTC, 0, 0, 0, time.UTC)
	if now.Before(d) {
		d = d.AddDate(0, 0, -1)
	}
	return d
}

// NextRun is when the next run is due for mode: nil when off; else the
// next 04:00 UTC after the run day's start if lastStart is in the current
// run day, otherwise now (due at the next tick).
func NextRun(mode string, now time.Time, lastStart *time.Time) *time.Time {
	if mode != ModeReport && mode != ModeDelete {
		return nil
	}
	start := DayStart(now)
	if lastStart != nil && !lastStart.Before(start) {
		next := start.AddDate(0, 0, 1)
		return &next
	}
	n := now.UTC()
	return &n
}

// Run ticks until ctx ends. Off, it returns at once.
func (l *Loop) Run(ctx context.Context) error {
	if l.Sweep.Mode != ModeReport && l.Sweep.Mode != ModeDelete {
		return nil
	}
	if l.Pool == nil {
		return errNoPool
	}
	every := l.Every
	if every <= 0 {
		every = Every
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if _, err := l.Tick(ctx); err != nil && ctx.Err() == nil && !errors.Is(err, ErrNotConfirmed) {
			l.metrics().Failures.Add(1)
			l.log().Error("retention: run failed", "reason", "internal_error")
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// Tick runs once if this copy takes the lock; false when another leads.
func (l *Loop) Tick(ctx context.Context) (bool, error) {
	unlock, ok, err := l.lock(ctx)
	if err != nil || !ok {
		return false, err
	}
	defer unlock()
	return true, l.RunOnce(ctx)
}

func (l *Loop) lock(ctx context.Context) (func(), bool, error) {
	if l.Lock != nil {
		return l.Lock(ctx)
	}
	conn, err := l.Pool.Acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, lockName).Scan(&locked); err != nil || !locked {
		conn.Release()
		return nil, false, err
	}
	return func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(hashtext($1))`, lockName); err != nil {
			_ = conn.Conn().Close(uctx)
		}
		conn.Release()
	}, true, nil
}

// RunOnce runs today's sweep if it is due, without the leader lock (Tick
// holds it). Off, it does nothing.
func (l *Loop) RunOnce(ctx context.Context) error {
	mode := l.Sweep.Mode
	if mode != ModeReport && mode != ModeDelete {
		return nil
	}
	if l.Pool == nil {
		return errNoPool
	}
	now := l.now()
	if now.Hour() < HourUTC {
		return nil
	}
	start := DayStart(now)
	done := map[string]bool{}
	var periods map[string]int
	if err := l.in(ctx, uuid.Nil, func(tx pgx.Tx) error {
		// A run a crash left open didn't finish.
		if _, err := tx.Exec(ctx, `UPDATE platform_retention_runs SET finished_at = now(), ok = false
			WHERE finished_at IS NULL`); err != nil {
			return err
		}
		// The types today's run already finished (a crash's too: they
		// resume tomorrow, deleting only what is still due).
		rows, err := tx.Query(ctx, `SELECT DISTINCT type FROM platform_retention_runs
			WHERE started_at >= $1 AND finished_at IS NOT NULL AND mode = $2`, start, mode)
		if err != nil {
			return err
		}
		types, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, t := range types {
			done[t] = true
		}
		periods, err = readPeriods(ctx, tx)
		return err
	}); err != nil {
		l.fail("start", uuid.Nil, err)
		return err
	}
	if len(done) >= len(config.RetentionTypes) {
		return nil
	}
	if mode == ModeDelete && !l.Sweep.Holds(periods) {
		l.metrics().Refused.Add(1)
		if day := now.Format(time.DateOnly); l.refusedOn != day {
			l.refusedOn = day
			l.log().Error("retention: deletion refused", "reason", "retention_not_confirmed")
		}
		return ErrNotConfirmed
	}
	hospitals, err := l.hospitals(ctx)
	if err != nil {
		l.fail("hospitals", uuid.Nil, err)
		return err
	}
	for _, typ := range config.RetentionTypes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if done[typ] {
			continue
		}
		if err := l.runType(ctx, typ, periods[typ], hospitals); err != nil {
			l.fail("run", uuid.Nil, err)
		}
	}
	return nil
}

func readPeriods(ctx context.Context, tx pgx.Tx) (map[string]int, error) {
	rows, err := tx.Query(ctx, `SELECT type, days FROM platform_retention`)
	if err != nil {
		return nil, err
	}
	out := map[string]int{}
	for rows.Next() {
		var t string
		var d int
		if err := rows.Scan(&t, &d); err != nil {
			rows.Close()
			return nil, err
		}
		out[t] = d
	}
	return out, rows.Err()
}

// totals are one type's counts over every hospital.
type totals struct {
	due, deleted, keptForHolds, keptReferenced int64
	paused, failed                             bool
}

func (l *Loop) runType(ctx context.Context, typ string, days int, hospitals []uuid.UUID) error {
	mode := l.Sweep.Mode
	var signoff *string
	if mode == ModeDelete {
		s := l.Sweep.Signoff
		signoff = &s
	}
	var run uuid.UUID
	if err := l.in(ctx, uuid.Nil, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `INSERT INTO platform_retention_runs (type, mode, days, signoff) VALUES ($1, $2, $3, $4)
			RETURNING id`, typ, mode, days, signoff).Scan(&run)
	}); err != nil {
		return err
	}
	var tot totals
	for _, h := range hospitals {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := l.sweepHospital(ctx, typ, h, &tot); err != nil {
			l.fail("sweep", h, err)
			tot.failed = true
		}
	}
	err := l.in(ctx, uuid.Nil, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE platform_retention_runs SET finished_at = now(), ok = $2, paused = $3, due = $4,
			deleted = $5, kept_for_holds = $6, kept_referenced = $7 WHERE id = $1 AND finished_at IS NULL`,
			run, !tot.failed, tot.paused, tot.due, tot.deleted, tot.keptForHolds, tot.keptReferenced)
		return err
	})
	if err == nil {
		l.metrics().Runs.Add(1)
	}
	return err
}

// result is mhai_retention_sweep's reply.
type result struct {
	Days           int   `json:"days"`
	Held           bool  `json:"held"`
	Paused         bool  `json:"paused"`
	Excluded       bool  `json:"excluded"`
	Due            int64 `json:"due"`
	KeptForHolds   int64 `json:"kept_for_holds"`
	KeptReferenced int64 `json:"kept_referenced"`
	Deleted        int64 `json:"deleted"`
	More           bool  `json:"more"`
}

// sweepHospital runs the type's passes for hospital h: one in report mode,
// in delete mode until one reports no more. Each pass and its audit row
// share a transaction.
func (l *Loop) sweepHospital(ctx context.Context, typ string, h uuid.UUID, tot *totals) error {
	mode := l.Sweep.Mode
	var signoff *string
	var confirmed *int
	if mode == ModeDelete {
		s, d := l.Sweep.Signoff, l.Sweep.Confirmed[typ]
		signoff, confirmed = &s, &d
	}
	for pass := 0; pass < maxPasses; pass++ {
		var res result
		err := l.in(ctx, h, func(tx pgx.Tx) error {
			var raw []byte
			if err := tx.QueryRow(ctx, `SELECT mhai_retention_sweep($1, $2, $3, $4, $5)`,
				typ, mode, l.cap(), signoff, confirmed).Scan(&raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			// After the first pass only deletions are news.
			if pass > 0 && res.Deleted == 0 {
				return nil
			}
			if res.Due+res.KeptForHolds+res.KeptReferenced+res.Deleted == 0 {
				return nil
			}
			return audit.Write(ctx, tx, audit.Event{HospitalID: h.String(), Action: "platform.retention_swept",
				Entity: "hospital", EntityID: h.String(), Payload: map[string]any{
					"mode": mode, "type": typ, "days": res.Days, "held": res.Held, "paused": res.Paused,
					"excluded": res.Excluded, "due": res.Due, "deleted": res.Deleted,
					"kept_for_holds": res.KeptForHolds, "kept_referenced": res.KeptReferenced}})
		})
		if err != nil {
			return err
		}
		if pass == 0 {
			tot.due += res.Due
			tot.keptForHolds += res.KeptForHolds
			tot.keptReferenced += res.KeptReferenced
			tot.paused = tot.paused || res.Paused
		}
		tot.deleted += res.Deleted
		l.metrics().Deleted.Add(res.Deleted)
		if mode != ModeDelete || !res.More {
			return nil
		}
	}
	return nil
}

// fail counts and logs a failed step: the step, the hospital id and the
// SQLSTATE, never the error's text.
func (l *Loop) fail(step string, h uuid.UUID, err error) {
	l.metrics().Failures.Add(1)
	attrs := []any{"step", step, "reason", "internal_error"}
	if h != uuid.Nil {
		attrs = append(attrs, "hospital", h.String())
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		attrs = append(attrs, "sqlstate", pe.Code)
	}
	l.log().Error("retention: step failed", attrs...)
}

// in runs fn as the loop's role with hospital h set (h nil: none).
func (l *Loop) in(ctx context.Context, h uuid.UUID, fn func(pgx.Tx) error) error {
	tx, err := l.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+role); err != nil {
		return err
	}
	if h != uuid.Nil {
		if _, err := tx.Exec(ctx, `SELECT set_config('mhai.hospital_id', $1, true)`, h.String()); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (l *Loop) hospitals(ctx context.Context) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := l.in(ctx, uuid.Nil, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT h FROM mhai_retention_hospitals() h`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	return out, err
}
