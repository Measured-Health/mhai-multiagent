// Package textpurge deletes the text of clinical questions and answers 24
// hours after the answer (owner decision, 10 Dec 2026; migration 00071;
// docs/designs/2026-12-10-question-text-24h.md). The rows stay as the
// six-year record; only their text is overwritten.
//
// Every 5 minutes one core copy (the holder of a session advisory lock)
// visits every hospital in transactions of its own, as mhai_retention with
// the hospital set, and calls mhai_question_text_purge with the TTL less
// one tick (so, while the loop is healthy, no text outlives the TTL), in
// passes of at most Cap turns until a pass reports no more. Each pass that
// purged anything writes one platform.question_text_purged audit row
// (counts only) in its own transaction, so a failed audit write rolls the
// purge back.
//
// The database decides every legal hold (a held hospital purges nothing),
// every pending correction (its turn and the earlier turns of its
// consultation are kept until 24 hours after the review) and every turn in
// flight. It is on by default (CORE_QUESTION_TEXT_TTL=24h); off (TTL 0) is
// possible only in development. It does not depend on the platform
// retention sweep's sign-off (H5) or its pause. Logs carry hospital ids,
// codes and counts only; database errors by SQLSTATE.
package textpurge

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
)

const (
	// Every is how often the leader runs.
	Every = 5 * time.Minute
	// Cap is the most turns one pass purges (one transaction).
	Cap = 1000
	// maxPasses bounds one run's passes for one hospital; the next tick
	// carries on.
	maxPasses = 100
	// MinAge and MaxAge are the definer's bounds on the age it is given.
	MinAge = 30 * time.Minute
	MaxAge = 24 * time.Hour
	// role is the database role the loop works as.
	role = "mhai_retention"
	// lockName keeps the loop to one core copy.
	lockName = "mhai.question_text.purge"
)

var errNoPool = errors.New("textpurge: no pool")

// Metrics are the loop's in-process counts.
type Metrics struct {
	Runs     atomic.Int64 // runs finished (every hospital visited)
	Purged   atomic.Int64 // turns whose text was purged
	Failures atomic.Int64 // failed steps (page when it rises)
}

// Loop is the purge. Run runs it as the leader.
type Loop struct {
	Pool *pgxpool.Pool
	Log  *slog.Logger
	// TTL is CORE_QUESTION_TEXT_TTL: 0 is off.
	TTL time.Duration
	// Every is the period (Every when 0); Cap the pass size (Cap when 0).
	Every time.Duration
	Cap   int
	// Lock replaces the advisory lock (tests). nil: pg_try_advisory_lock.
	Lock    func(ctx context.Context) (unlock func(), ok bool, err error)
	Metrics *Metrics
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

func (l *Loop) every() time.Duration {
	if l.Every > 0 {
		return l.Every
	}
	return Every
}

func (l *Loop) cap() int {
	if l.Cap > 0 {
		return l.Cap
	}
	return Cap
}

// Age is the cut-off the database is given for ttl and a tick of every:
// the TTL less one tick, so a turn is purged before its TTL has passed
// rather than up to a tick after; never under MinAge nor over MaxAge.
func Age(ttl, every time.Duration) time.Duration {
	a := ttl - every
	if a < MinAge {
		a = MinAge
	}
	if a > MaxAge {
		a = MaxAge
	}
	return a
}

// Run ticks until ctx ends. Off (TTL 0), it returns at once.
func (l *Loop) Run(ctx context.Context) error {
	if l.TTL <= 0 {
		return nil
	}
	if l.Pool == nil {
		return errNoPool
	}
	t := time.NewTicker(l.every())
	defer t.Stop()
	for {
		if _, err := l.Tick(ctx); err != nil && ctx.Err() == nil {
			l.fail("tick", uuid.Nil, err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// beginner starts a transaction: the pool, or the one connection that
// holds the leader lock.
type beginner interface {
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

// Tick runs once if this copy takes the lock; false when another leads.
// The run uses the lock's own connection, never a second one: a loop that
// holds one pooled connection while it waits for another can starve the
// pool at start, when every leader loop takes its lock at once (the
// boundary smoke's readyz never answered).
func (l *Loop) Tick(ctx context.Context) (bool, error) {
	conn, unlock, ok, err := l.lock(ctx)
	if err != nil || !ok {
		return false, err
	}
	defer unlock()
	if conn == nil {
		return true, l.RunOnce(ctx)
	}
	return true, l.run(ctx, conn)
}

func (l *Loop) lock(ctx context.Context) (beginner, func(), bool, error) {
	if l.Lock != nil {
		unlock, ok, err := l.Lock(ctx)
		return nil, unlock, ok, err
	}
	conn, err := l.Pool.Acquire(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, lockName).Scan(&locked); err != nil || !locked {
		conn.Release()
		return nil, nil, false, err
	}
	return conn, func() {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if _, err := conn.Exec(uctx, `SELECT pg_advisory_unlock(hashtext($1))`, lockName); err != nil {
			_ = conn.Conn().Close(uctx)
		}
		conn.Release()
	}, true, nil
}

// result is mhai_question_text_purge's reply.
type result struct {
	Held              bool  `json:"held"`
	Past              int64 `json:"past"`
	Purged            int64 `json:"purged"`
	CorrectionsPurged int64 `json:"corrections_purged"`
	KeptPendingReview int64 `json:"kept_pending_review"`
	KeptInFlight      int64 `json:"kept_in_flight"`
	KeptForHolds      int64 `json:"kept_for_holds"`
	More              bool  `json:"more"`
}

// RunOnce visits every hospital once, without the leader lock (Tick holds
// it). Off, it does nothing. A hospital that fails is logged and counted;
// the others still run.
func (l *Loop) RunOnce(ctx context.Context) error {
	if l.TTL > 0 && l.Pool == nil {
		return errNoPool
	}
	return l.run(ctx, l.Pool)
}

// run is RunOnce on db: the pool, or the leader lock's connection.
func (l *Loop) run(ctx context.Context, db beginner) error {
	if l.TTL <= 0 {
		return nil
	}
	hospitals, err := l.hospitals(ctx, db)
	if err != nil {
		l.fail("hospitals", uuid.Nil, err)
		return err
	}
	for _, h := range hospitals {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := l.purgeHospital(ctx, db, h); err != nil {
			l.fail("purge", h, err)
		}
	}
	l.metrics().Runs.Add(1)
	return nil
}

// purgeHospital runs hospital h's passes until one reports no more. Each
// pass and its audit row share a transaction.
func (l *Loop) purgeHospital(ctx context.Context, db beginner, h uuid.UUID) error {
	age := int(Age(l.TTL, l.every()) / time.Second)
	hours := int((l.TTL + time.Hour - 1) / time.Hour)
	for pass := 0; pass < maxPasses; pass++ {
		var res result
		err := l.in(ctx, db, h, func(tx pgx.Tx) error {
			var raw []byte
			if err := tx.QueryRow(ctx, `SELECT mhai_question_text_purge($1, $2)`, age, l.cap()).Scan(&raw); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				return err
			}
			if res.Purged == 0 && res.CorrectionsPurged == 0 {
				return nil
			}
			return audit.Write(ctx, tx, audit.Event{HospitalID: h.String(), Action: "platform.question_text_purged",
				Entity: "hospital", EntityID: h.String(), Payload: map[string]any{
					"ttl_hours": hours, "purged": res.Purged, "corrections_purged": res.CorrectionsPurged,
					"kept_pending_review": res.KeptPendingReview, "kept_in_flight": res.KeptInFlight}})
		})
		if err != nil {
			return err
		}
		l.metrics().Purged.Add(res.Purged)
		if !res.More {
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
	l.log().Error("textpurge: step failed", attrs...)
}

// in runs fn as the loop's role with hospital h set (h nil: none).
func (l *Loop) in(ctx context.Context, db beginner, h uuid.UUID, fn func(pgx.Tx) error) error {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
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

// hospitals is every hospital (00063's mhai_retention_hospitals).
func (l *Loop) hospitals(ctx context.Context, db beginner) ([]uuid.UUID, error) {
	var out []uuid.UUID
	err := l.in(ctx, db, uuid.Nil, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT h FROM mhai_retention_hospitals() h`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		return err
	})
	return out, err
}
