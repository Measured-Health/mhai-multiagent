package main

import (
	"context"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/grant"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/intel"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/natsapi"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/telemetry"
)

// jobTypeLabel is the one job type with a queue today; labels are the job
// type only, never a hospital, user or query id.
var jobTypeLabel = attribute.String("type", "run_query")

// registerMetrics exposes core's in-process counters as OpenTelemetry
// metrics (read at each collection), Prometheus-style names, low-cardinality
// labels. With telemetry off, none of it does anything.
func registerMetrics(a *app, nm *natsapi.Metrics, gm *grant.Metrics) {
	count := func(name, help string, read func() int64, attrs ...attribute.KeyValue) {
		if err := telemetry.ObserveCount(name, help, read, attrs...); err != nil {
			a.log.Warn("core: a metric was not registered", "metric", name)
		}
	}
	count("natsapi_refused_replies_total", "NATS API messages dropped for a bad reply subject.", nm.RefusedReply.Load)
	count("natsapi_overflow_total", "NATS API messages answered unavailable because the pool was full.", nm.Overflow.Load)
	count("grant_refusals_total", "Grant requests refused (not the rate or in-flight bounds).", gm.Refused.Load)
	count("grant_verified_refusals_total", "Grant refusals of a verified token; its rate shows a flood the audit does not cap.", gm.VerifiedRefused.Load)
	count("grant_refusal_flood_total", "Times one session reached a multiple of grant.FloodEvery refusals in a minute.", gm.RefusalFlood.Load)
	count("grant_audit_skipped_total", "Unverified-token refusals counted but not audited (past the per-service rate).", gm.AuditSkipped.Load)
	count("grant_audit_failed_total", "Grant audit writes that failed.", gm.AuditFailed.Load)
	count("grant_dropped_replies_total", "Grant requests dropped for a bad subject or reply subject.", gm.DroppedReply.Load)
	count("grant_rate_limited_total", "Grant requests refused by the session or hospital rate.", gm.RateLimited.Load)
	count("grant_overloaded_total", "Grant requests refused because too many were in flight.", gm.Overloaded.Load)
	count("grant_granted_total", "Grants given.", gm.Granted.Load)
	if an := a.analysis; an != nil {
		count("analysis_late_facts_total", "Analysis facts that arrived after their block froze (never counted).", an.LateFacts.Load)
		count("analysis_freeze_failed_total", "Failed analysis nightly steps (alert analysis_freeze_failed).", an.Failures.Load)
	}
	if c := a.emrConsumer; c != nil && c.Metrics != nil {
		em := c.Metrics
		count("emr_alerts_raised_total", "Alerts raised from EMR findings.", em.Raised.Load)
		count("emr_alerts_updated_total", "Open alerts updated by an amended result or a new hit.", em.Updated.Load)
		count("emr_alerts_withdrawn_total", "Alerts withdrawn or marked withdrawn by the source.", em.Withdrawn.Load)
		count("emr_alerts_not_raised_total", "Findings recorded as not raised (filtered, gated or already open).", em.NotRaised.Load)
		count("emr_finding_foreign_total", "Finding messages naming no finding of their subject's hospital.", em.Foreign.Load)
		count("emr_core_refused_total", "Malformed EMR messages refused.", em.Refused.Load)
		count("emr_core_retried_total", "EMR messages naked for a retry.", em.Retried.Load)
		count("emr_core_dead_lettered_total", "EMR messages core dead-lettered after five deliveries (page).", em.DeadLettered.Load)
		count("emr_core_dead_letter_failed_total", "Dead letters core couldn't send; the message is kept (page).", em.DeadFailed.Load)
		count("emr_source_paused_total", "EMR sources paused by their breaker (page).", em.SourcePaused.Load)
	}
	if lm := a.emrMaint; lm != nil && lm.Metrics != nil {
		mm := lm.Metrics
		count("emr_purges_total", "EMR exclusion purges run by the maintenance loop.", mm.Purged.Load)
		count("emr_purges_held_total", "EMR purge requests found under a legal hold when due.", mm.Held.Load)
		count("emr_purges_released_total", "Held EMR purge requests released after a hold was lifted.", mm.Released.Load)
		count("emr_retention_passes_total", "EMR retention sweep passes.", mm.SweepPasses.Load)
		count("emr_maint_failures_total", "Failed EMR maintenance steps (page when it rises).", mm.Failures.Load)
		if err := telemetry.Observe("emr_purges_held_overdue", "EMR purge requests held over 90 days (list them to the operators).", false,
			func(context.Context) []telemetry.Sample {
				return []telemetry.Sample{{Value: float64(mm.HeldOverdue.Load())}}
			}); err != nil {
			a.log.Warn("core: a metric was not registered", "metric", "emr_purges_held_overdue")
		}
	}
	if cr := a.cloudReaper; cr != nil && cr.Metrics != nil {
		cm := cr.Metrics
		count("cloud_reservations_reaped_total", "Stale cloud budget reservations settled as fully used (a worker crashed or a settle failed).", cm.Reaped.Load)
		count("cloud_reaped_tokens_total", "Tokens of the stale cloud reservations reaped, charged as used.", cm.Tokens.Load)
		count("cloud_reaper_failures_total", "Failed cloud reservation reaper steps (alert when it rises).", cm.Failures.Load)
		count("cloud_reaper_empty_total", "Hospitals listed with stale reservations whose reap found none (alert when it keeps rising).", cm.Empty.Load)
	}
	if tp := a.textPurge; tp != nil && tp.Metrics != nil {
		tm := tp.Metrics
		count("question_text_purge_runs_total", "Question text purge runs finished (every hospital visited); alert when it stops rising.", tm.Runs.Load)
		count("question_text_purged_total", "Consultation turns whose question and answer text was purged.", tm.Purged.Load)
		count("question_text_purge_failures_total", "Failed question text purge steps (alert when it rises: the 24-hour promise is at risk).", tm.Failures.Load)
	}
	im := a.intel.Metrics
	count("jobs_dead_letters_total", "Dead letters read from workers.", im.DeadReceived.Load, jobTypeLabel)
	count("intelligence_dead_ignored_total", "Dead letters that changed nothing (malformed, replayed, or naming no job).", im.DeadIgnored.Load)
	count("intelligence_dead_refused_total", "Jobs a worker refused at the boundary (alert).", im.DeadRefused.Load)

	pool := a.pool
	var mu sync.Mutex
	var depth, oldest float64
	var read time.Time
	// One query feeds both gauges per collection.
	stats := func(ctx context.Context) (float64, float64) {
		mu.Lock()
		defer mu.Unlock()
		if pool == nil || time.Since(read) < time.Second {
			return depth, oldest
		}
		read = time.Now()
		if n, d, err := intel.QueueStats(ctx, pool); err == nil {
			depth, oldest = float64(n), d.Seconds()
		}
		return depth, oldest
	}
	if err := telemetry.Observe("jobs_queue_depth", "Queued run_query jobs.", false, func(ctx context.Context) []telemetry.Sample {
		depth, _ := stats(ctx)
		return []telemetry.Sample{{Value: depth, Attrs: []attribute.KeyValue{jobTypeLabel}}}
	}); err != nil {
		a.log.Warn("core: a metric was not registered", "metric", "jobs_queue_depth")
	}
	if err := telemetry.Observe("jobs_oldest_wait_seconds", "Age of the oldest queued run_query job.", false, func(ctx context.Context) []telemetry.Sample {
		_, oldest := stats(ctx)
		return []telemetry.Sample{{Value: oldest, Attrs: []attribute.KeyValue{jobTypeLabel}}}
	}); err != nil {
		a.log.Warn("core: a metric was not registered", "metric", "jobs_oldest_wait_seconds")
	}
}
