package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	core "github.com/Measured-Health/mhai-multiagent/services/core"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/alerts"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/analysis"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/analysis/letters"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/analytics/scheduler"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/apidocs"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/auth"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/bus"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/cloudreap"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/config"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/db"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/delivery"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/emrctl"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/emrmaint"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/grant"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/httpx"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/intel"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/natsapi"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/notify"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/notifyctl"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/password"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/patients"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/platform"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/retention"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/server"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/telemetry"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/textpurge"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/token"
	"github.com/Measured-Health/mhai-multiagent/services/gokit/logx"
	"github.com/Measured-Health/mhai-multiagent/services/gokit/reqtoken"
)

// SweepEvery is how often serve deletes expired Idempotency-Key rows.
const SweepEvery = 10 * time.Minute

// app is the running service's parts.
type app struct {
	handler http.Handler
	pool    *pgxpool.Pool
	nc      *nats.Conn
	intel   *intel.Client
	js      jetstream.JetStream
	health  jetstream.KeyValue // the health bucket (platform.RunSampler)
	log     *slog.Logger
	// analysis is Patient Analysis's nightly run (as mhai_analysis_job).
	analysis *analysis.Nightly
	// emrMaint runs the EMR purges and retention (run only with
	// CORE_EMR_ENABLED).
	emrMaint *emrmaint.Loop
	// cloudReaper settles stale cloud budget reservations as fully used
	// (00047; nil with CORE_CLOUD_RESERVATION_REAPER=off).
	cloudReaper *cloudreap.Loop
	// textPurge overwrites question and answer text 24 hours after the
	// answer (00071; CORE_QUESTION_TEXT_TTL; nil when off, development only).
	textPurge *textpurge.Loop
	// emrConsumer turns EMR findings into alerts (core_emr; run only with
	// CORE_EMR_ENABLED).
	emrConsumer *alerts.Consumer
	// notifyDrainer publishes due outbox rows to the notifications service
	// after commit (nil unless CORE_NOTIFY_ENABLED).
	notifyDrainer *notify.Drainer
	// stopAPI ends core's NATS API (natsapi.Serve) and stopGrant its grant
	// endpoint (grant.Server) before NATS closes.
	stopAPI, stopGrant func()
}

func (a *app) close() {
	if a.stopGrant != nil {
		a.stopGrant()
	}
	if a.stopAPI != nil {
		a.stopAPI()
	}
	if a.nc != nil {
		a.nc.Close()
	}
	if a.pool != nil {
		a.pool.Close()
	}
}

// newApp connects everything serve needs and assembles the routes:
//   - Postgres as a login that is only a member of mhai_app (anything else,
//     the owner or the provisioning login included, is refused);
//   - NATS with the core service's own credentials, inbox prefix and TLS
//     files, the KV buckets, and the JOBS and DEAD streams with their
//     consumers;
//   - the access-token key, the auth service and the principal middleware
//     with both idempotency stores (authz.NewMux refuses a guard without);
//   - the request-token key (a different key from the access-token key)
//     and the intelligence client on core's own connection;
//   - the frontend contract over NATS (natsapi.Serve on api.v1.clinical and
//     api.v1.platform, queue group core) always, and over HTTP with the BFF
//     key only while CORE_HTTP_API is on. Off, HTTP serves the probes only;
//   - the grant endpoint (grant.Server on authz.v1.grant.>, queue group
//     core) with the same guard, so a BFF-direct call is checked by the
//     principal middleware's own code. Test-only operations are granted
//     only in development.
func newApp(ctx context.Context, cfg config.Config, log *slog.Logger) (*app, error) {
	if err := cfg.ValidateServe(); err != nil {
		return nil, err
	}
	if cfg.SingleNode() {
		log.Warn("core: single-node install (CORE_ALLOW_SINGLE_NODE): JetStream has fewer than 3 replicas, so a node's loss loses queued jobs and the denylist",
			"replicas", cfg.NATSJSReplicas)
	}
	issuer, err := token.LoadIssuer(cfg.AccessKeyPath)
	if err != nil {
		return nil, err
	}
	signer, err := reqtoken.LoadSigner(cfg.RequestKeyPath)
	if err != nil {
		return nil, err
	}
	if err := checkSigningKeys(issuer, signer); err != nil {
		return nil, err
	}
	// EMR (off by default): the emr service's sealing public key and the
	// idempotency HMAC key for the credential routes; either missing or
	// unusable stops the service.
	var (
		sealer  *emrctl.Sealer
		idemKey []byte
	)
	if cfg.EMREnabled {
		if sealer, err = emrctl.LoadSealer(cfg.EMRSealPublicKeyPath); err != nil {
			return nil, err
		}
		if idemKey, err = config.LoadIdempotencyHMACKey(cfg.IdempotencyHMACKeyPath); err != nil {
			return nil, err
		}
	}
	a := &app{log: log}
	if a.pool, err = openDB(ctx, cfg.DatabaseURL); err != nil {
		return nil, err
	}
	// The link flips /readyz while the connection is down (TODO T3 M6).
	link := bus.NewLink(log)
	nc, js, err := bus.Connect(ctx, cfg.NATSURL, cfg.NATSNkeySeedPath, bus.GatewayInboxPrefix, bus.TLS(cfg.NATSTLS),
		link.Options()...)
	if err != nil {
		a.close()
		return nil, err
	}
	a.nc = nc
	buckets, err := bus.OpenBuckets(ctx, js, cfg.NATSJSReplicas)
	if err != nil {
		a.close()
		return nil, err
	}
	if a.health, err = bus.OpenHealthBucket(ctx, js, cfg.NATSJSReplicas); err != nil {
		a.close()
		return nil, err
	}
	if err := bus.EnsureStreams(ctx, js, bus.StreamConfig{
		Replicas: cfg.NATSJSReplicas, PipelineMaxAckPending: cfg.JobsPipelineMaxAckPending,
	}); err != nil {
		a.close()
		return nil, err
	}
	if err := ensureEMR(ctx, cfg, js); err != nil {
		a.close()
		return nil, err
	}
	if err := ensureDocuments(ctx, cfg, js); err != nil {
		a.close()
		return nil, err
	}
	if err := ensureNotify(ctx, cfg, js); err != nil {
		a.close()
		return nil, err
	}
	if cfg.NotifyEnabled {
		a.notifyDrainer = notify.New(a.pool, js, log)
	}
	a.emrConsumer = &alerts.Consumer{Pool: a.pool, Pub: alerts.JSPublisher{JS: js}, AllowNullMRN: cfg.EMRAllowNullMRN,
		Log: log, Metrics: &alerts.ConsumerMetrics{}}
	a.emrMaint = &emrmaint.Loop{Pool: a.pool, Log: log, Retention: cfg.EMRRetentionSweep, Metrics: &emrmaint.Metrics{}}
	if cfg.QuestionTextTTL > 0 {
		a.textPurge = &textpurge.Loop{Pool: a.pool, Log: log, TTL: cfg.QuestionTextTTL, Metrics: &textpurge.Metrics{}}
	} else {
		log.Warn("core: question text purge is off (CORE_QUESTION_TEXT_TTL=off, development only)")
	}
	if cfg.CloudReaper {
		a.cloudReaper = &cloudreap.Loop{Pool: a.pool, Log: log, Age: cfg.CloudReapAfter, Metrics: &cloudreap.Metrics{}}
	}
	a.intel = &intel.Client{NC: nc, JS: js, Signer: signer, Log: log, Metrics: &intel.Metrics{}, Pool: a.pool,
		Patients: cfg.EMREnabled, Interactive: cfg.InteractiveConsultations}
	a.js = js
	if cfg.RequestTrustedKeysPath != "" {
		// The workers' public file: a kid missing from it is one an
		// emergency rotation removed (dead-letter re-mint, spec §7.5).
		if a.intel.Trusted, err = intel.LoadTrustedKeys(cfg.RequestTrustedKeysPath); err != nil {
			a.close()
			return nil, errors.New("REQUEST_TRUSTED_KEYS_PATH: the trusted request-keys file is missing or not valid")
		}
		if !a.intel.Trusted.Has(signer.KeyID) {
			log.Warn("core: the request-signing kid is not in the trusted request-keys file; workers will refuse its tokens",
				"kid", signer.KeyID)
		}
	}
	keys := issuer.PublicKeys()
	svc := &auth.Service{
		Pool: a.pool, Buckets: buckets, Issuer: issuer, Keys: keys, Log: log,
		MFAKey: cfg.MFAKey, Argon: password.DefaultGate, NotesInput: cfg.NotesInput,
	}
	guard := &authz.Guard{
		Keys: keys, Denylist: buckets.Denylist, Pool: a.pool, Log: log,
		Idem:      httpx.IdempotentLog(a.pool, log),
		IdemAnon:  httpx.IdempotentAnonLog(a.pool, log),
		IdemKeyed: httpx.IdempotentKeyed(a.pool, log, idemKey),
	}
	// Patient Analysis's keys (none by default): the nightly run's
	// reference keys and the routes' drill keys. Without them no count has
	// a drill and every list is refused.
	var analysisKeys *analysis.Keys
	if k := cfg.Analysis; k.Set() {
		if analysisKeys, err = analysis.NewKeys(k.RefHMAC, k.RefEnc, k.Drill, k.Note); err != nil {
			a.close()
			return nil, err
		}
	}
	// Named lists' names (analysis plan Task 23): the live source answers
	// unavailable until the EMR service has its identity operation (H7);
	// the synthetic demo fixture only when chosen, and never beside the
	// EMR integration (T27).
	var identity analysis.Resolver = analysis.Unavailable{}
	if cfg.AnalysisNamedIdentity == config.NamedIdentityDemo {
		demo, err := analysis.NewDemoIdentity(cfg.EMREnabled)
		if err != nil {
			a.close()
			return nil, err
		}
		identity = demo
		log.Warn("core: named lists resolve synthetic names from the demo fixture (ANALYSIS_NAMED_IDENTITY=demo-fixture)")
	}
	m := authz.NewMux(guard)
	contact := platform.SecurityContact{Name: cfg.SecurityContactName, Email: cfg.SecurityContactEmail}
	if !contact.OK() {
		log.Warn("core: no usable security contact (SECURITY_CONTACT_NAME, SECURITY_CONTACT_EMAIL); the audit integrity status answers 503")
	}
	var sender delivery.Sender
	if cfg.Delivery == config.DeliveryLog {
		sender = delivery.Log{Logger: log}
		log.Warn("core: CORE_DELIVERY=log: invites, reset links, notices and reminders are recorded as due, never sent")
	}
	if cfg.Delivery == config.DeliveryNotify {
		// Invites and resets go to the notifications service by send_link
		// (their link in memory only); every other kind from the outbox.
		sender = notifyctl.Sender{Client: &notifyctl.Client{NC: nc, Signer: signer, Log: log}, Log: log}
	}
	if sender != nil && a.notifyDrainer != nil {
		sender = kickSender{Sender: sender, kick: a.notifyDrainer.Kick}
	}
	// The security notices (a password changed or reset, two-step turned on,
	// a backup code used or new ones made) go the same way, from the
	// outbox; with no sender, none is recorded and the change still goes
	// ahead.
	svc.Notices = sender
	server.Register(m, server.Deps{Auth: svc, Pool: a.pool, Ready: server.WithLink(server.Readiness(a.pool, nc, buckets.All()), link),
		Intel: a.intel, QueryCap: cfg.IntelligenceQueryCap, SecurityContact: contact, Health: a.health,
		CloudProviders: cfg.CloudProviders, OwnModelAllowed: cfg.OwnModelAllowed, EMREnabled: cfg.EMREnabled, EMRTypes: cfg.EMRConnectorTypes,
		EMR: &emrctl.Client{NC: nc, Signer: signer, Log: log}, EMRSealer: sealer, EMRDevelopment: cfg.Development(),
		Analysis: analysis.NewEngine(a.pool, log), AnalysisKeys: analysisKeys,
		PatientLookup: patients.Limits{PerMinute: cfg.PatientLookupPerMinute, PerDay: cfg.PatientLookupPerDay,
			HospitalPerDay: cfg.PatientLookupHospitalPerDay},
		AnalysisIdentity: identity, AuditExports: cfg.AuditExports, Retention: cfg.RetentionSweep, QuestionTextTTL: cfg.QuestionTextTTL, Sender: sender,
		AppURL: cfg.AppURL, ShowLinks: cfg.ShowLinks(), Drafts: cfg.Drafts, Interactive: cfg.InteractiveConsultations,
		NotesInput: cfg.NotesInput})
	// The same chain over NATS, without the BFF key (the bff_<app> NATS
	// user is the credential) and without the probes or the docs.
	apiMetrics := &natsapi.Metrics{}
	if a.stopAPI, err = natsapi.Serve(ctx, nc, m.NATSHandler(), log, natsapi.WithConcurrency(cfg.NATSAPIConcurrency),
		natsapi.WithMetrics(apiMetrics)); err != nil {
		a.close()
		return nil, err
	}
	grantMetrics := &grant.Metrics{}
	grants := &grant.Server{Guard: guard, Signer: signer, Pool: a.pool, Log: log, Metrics: grantMetrics,
		AllowTestOnly: cfg.Development()}
	if a.stopGrant, err = grants.Serve(ctx, nc); err != nil {
		a.close()
		return nil, err
	}
	// Patient Analysis's nightly run: it serves only hospitals whose
	// analysis switch is on (none by default) and needs its keys only to
	// ingest a signed-off hospital, where it fails closed without them.
	a.analysis = analysis.NewNightly(a.pool, analysisKeys, log)
	// Consultations and EMR facts are read only with ANALYSIS_INGEST=true
	// (off by default; analysis plan departure 79).
	a.analysis.Ingest = cfg.AnalysisIngest
	// Then the clearance letters: end those past their hospital's last day
	// and record reminders (none exist until a hospital has letters).
	a.analysis.After = func(ctx context.Context, now time.Time) error {
		due, err := analysis.ClearancesDue(ctx, a.pool, now)
		if err != nil {
			return err
		}
		_, err = letters.Nightly(ctx, a.pool, due, now, log)
		return err
	}
	registerMetrics(a, apiMetrics, grantMetrics)
	if !cfg.HTTPAPI {
		a.handler = m.ProbesHandler()
		return a, nil
	}
	// The docs routes sit outside the API chain and are never served over
	// NATS (see internal/apidocs): only this HTTP handler carries them.
	a.handler = apidocs.Wrap(cfg.APIDocs, core.OpenAPI, m.Handler(cfg.BFFServiceKeys))
	return a, nil
}

// ensureEMR creates the EMR stream and its durables only when
// CORE_EMR_ENABLED is on (K4: off by default, no stream exists). Off, it
// doesn't touch JetStream.
func ensureEMR(ctx context.Context, cfg config.Config, js jetstream.JetStream) error {
	if !cfg.EMREnabled {
		return nil
	}
	return bus.EnsureEMRStream(ctx, js, cfg.NATSJSReplicas)
}

// ensureDocuments creates the DOCS stream and its documents_scan durable
// when CORE_DOCUMENTS_ENABLED is on (documents PR 4); off, none exists.
func ensureDocuments(ctx context.Context, cfg config.Config, js jetstream.JetStream) error {
	if !cfg.DocumentsEnabled {
		return nil
	}
	return bus.EnsureDocsStream(ctx, js, cfg.NATSJSReplicas)
}

// ensureNotify creates the NOTIFY stream and the notifications service's
// notify_send durable when CORE_NOTIFY_ENABLED is on (notifications PR 3);
// off, none exists and core publishes nothing.
func ensureNotify(ctx context.Context, cfg config.Config, js jetstream.JetStream) error {
	if !cfg.NotifyEnabled {
		return nil
	}
	return bus.EnsureNotifyStream(ctx, js, cfg.NATSJSReplicas)
}

// kickSender asks the drainer for a pass after each send: Send runs after
// the action's commit, so the outbox row is there to publish.
type kickSender struct {
	delivery.Sender
	kick func()
}

// Send hands m to the sender, then kicks the drainer whatever it returned
// (the row is committed either way).
func (k kickSender) Send(ctx context.Context, m delivery.Message) error {
	err := k.Sender.Send(ctx, m)
	k.kick()
	return err
}

// checkSigningKeys refuses one key for both token kinds (spec §7.2): the
// files must differ (config.ValidateServe) and so must the keys, so a
// copied key can't turn one token kind into the other. Key ids are the
// key's hash, so equal kids mean the same key.
func checkSigningKeys(access token.Issuer, request reqtoken.Signer) error {
	if access.KeyID == request.KeyID || access.Key.Equal(request.Key) {
		return errors.New("REQUEST_KEY_PATH holds the same key as ACCESS_KEY_PATH; make a separate request-token key (core keys new --kind request)")
	}
	return nil
}

// runSweeper deletes expired Idempotency-Key rows now and then every
// interval until ctx ends. A failed sweep is logged and retried next tick.
func runSweeper(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		n, err := db.SweepIdempotency(ctx, pool)
		if err != nil && ctx.Err() == nil {
			log.Error("core: idempotency sweep failed")
		} else if n > 0 {
			log.Info("core: idempotency sweep", "deleted", n)
		}
		// Expired drafts (24 hours after their last save) go on the same
		// tick, whether or not CORE_DRAFTS is on now.
		if n, err := db.SweepDrafts(ctx, pool); err != nil && ctx.Err() == nil {
			log.Error("core: draft sweep failed")
		} else if n > 0 {
			log.Info("core: draft sweep", "deleted", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// reloadTrustedOnHUP re-reads t on every SIGHUP until ctx ends; a failed
// read keeps the last good set.
func reloadTrustedOnHUP(ctx context.Context, t *intel.TrustedKeys, log *slog.Logger) {
	if t == nil {
		return
	}
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	for {
		select {
		case <-ctx.Done():
			return
		case <-hup:
			if err := t.Reload(); err != nil {
				log.Error("core: trusted request-keys reload failed; keeping the last set")
			} else {
				log.Info("core: trusted request-keys reloaded")
			}
		}
	}
}

// telemetryWarnings are the start-up warnings about the telemetry
// settings: OTEL_EXPORTER_OTLP_INSECURE outside development sends spans
// and metrics in plaintext to a non-loopback collector.
func telemetryWarnings(cfg config.Config) []string {
	if cfg.OTLPEndpoint != "" && cfg.OTLPInsecure && !cfg.Development() {
		return []string{"core: OTEL_EXPORTER_OTLP_INSECURE is on outside development: traces and metrics may leave the host in plaintext"}
	}
	return nil
}

func serve() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := password.Preload(); err != nil {
		return err
	}
	log := logx.New(os.Stdout)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// Telemetry is off unless OTEL_EXPORTER_OTLP_ENDPOINT is set, and a bad
	// endpoint turns it off with a warning: observability never keeps the
	// service from starting.
	for _, w := range telemetryWarnings(cfg) {
		log.Warn(w)
	}
	shutdownTelemetry, terr := telemetry.Setup(ctx, cfg.OTLPEndpoint, telemetry.AllowPlaintext(cfg.OTLPInsecure || cfg.Development()))
	if terr != nil {
		// The reason is one of telemetry's fixed messages (a plaintext
		// endpoint refused, say); it never carries the endpoint itself.
		log.Warn("core: telemetry is off: OTEL_EXPORTER_OTLP_ENDPOINT is not usable", "reason", terr.Error())
	} else {
		defer func() {
			c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = shutdownTelemetry(c)
		}()
	}
	a, err := newApp(ctx, cfg, log)
	if err != nil {
		return err
	}
	defer a.close()
	go runSweeper(ctx, a.pool, log, SweepEvery)
	// Republishes queued questions whose publish after commit was lost.
	go intel.RunPublishSweeper(ctx, a.pool, a.intel, intel.SweepEvery)
	// Moves the workers' job facts (intelligence_audit_outbox) onto the chain.
	go intel.RunDrainer(ctx, a.pool, intel.DrainEvery, log)
	// Marks dead-lettered jobs failed, or re-mints them after an emergency
	// key rotation (core_dead, shared by every core copy).
	go func() {
		if err := intel.RunDeadLetters(ctx, a.pool, a.js, a.intel); err != nil {
			log.Error("core: dead-letter consumer stopped", "error", err)
		}
	}()
	// EMR findings into alerts (core_emr, shared by every core copy): only
	// with CORE_EMR_ENABLED, which creates the durable at start-up.
	if cfg.EMREnabled {
		go func() {
			if err := a.emrConsumer.Run(ctx, a.js); err != nil {
				log.Error("core: EMR finding consumer stopped", "reason", "internal_error")
			}
		}()
	}
	// EMR purges and retention (EMR design §10.6, §14.2): only with
	// CORE_EMR_ENABLED; one core copy runs them (an advisory lock), as
	// mhai_emr_maint. The nightly sweep also needs CORE_EMR_RETENTION_SWEEP.
	if cfg.EMREnabled {
		go func() {
			if err := a.emrMaint.Run(ctx); err != nil {
				log.Error("core: EMR maintenance loop stopped", "reason", "internal_error")
			}
		}()
	}
	// The platform retention sweep (00063): off by default
	// (CORE_RETENTION_SWEEP); report counts, delete needs the privacy
	// sign-off (H5). One core copy runs it (an advisory lock), as
	// mhai_retention. Off, Run returns at once.
	go func() {
		l := &retention.Loop{Pool: a.pool, Log: log, Sweep: cfg.RetentionSweep, Metrics: &retention.Metrics{}}
		if err := l.Run(ctx); err != nil {
			log.Error("core: retention sweep stopped", "reason", "internal_error")
		}
	}()
	// The 24-hour question text purge (00071): on by default
	// (CORE_QUESTION_TEXT_TTL=24h); one core copy (an advisory lock), as
	// mhai_retention, every 5 minutes. Not gated by the retention sweep's
	// sign-off or pause; legal holds stop it per hospital.
	if a.textPurge != nil {
		go func() {
			if err := a.textPurge.Run(ctx); err != nil {
				log.Error("core: question text purge stopped", "reason", "internal_error")
			}
		}()
	}
	// Stale cloud budget reservations (00047): one core copy (an advisory
	// lock), as mhai_cloud_reaper, settles every reservation older than
	// CORE_CLOUD_RESERVATION_REAP_AFTER as fully used. Budget-neutral; off
	// with CORE_CLOUD_RESERVATION_REAPER=off.
	if a.cloudReaper != nil {
		go func() {
			if err := a.cloudReaper.Run(ctx); err != nil {
				log.Error("core: cloud reservation reaper stopped", "reason", "internal_error")
			}
		}()
	}
	// Due notifications (notifications PR 3): every core copy drains (the
	// stream drops duplicate ids); only with CORE_NOTIFY_ENABLED.
	if a.notifyDrainer != nil {
		go a.notifyDrainer.Run(ctx)
	}
	// The daily audit chain check at 06:00 UTC; one core copy starts it
	// (an advisory lock). It also sets audit_chain_broken at start-up.
	go func() {
		if err := audit.RunScheduler(ctx, a.pool, audit.ScheduleAt, log); err != nil {
			log.Error("core: audit check schedule stopped", "reason", "internal_error")
		}
	}()
	// The platform health reading every 30 s; one core copy samples (an
	// advisory lock) and GET /platform/health serves it from KV.
	go func() {
		if err := platform.RunSampler(ctx, platform.Deps{Pool: a.pool, Intel: a.intel, Health: a.health, Log: log},
			platform.SampleEvery); err != nil {
			log.Error("core: health sampler stopped", "reason", "internal_error")
		}
	}()
	// Platform analytics (Plan 7c): one guarded snapshot per finished
	// calendar period, built as mhai_analytics_job; one core copy builds
	// (an advisory lock) and every copy serves the stored rows.
	go func() {
		s := scheduler.Scheduler{Pool: a.pool, Builder: scheduler.Builder{Src: scheduler.DB{Pool: a.pool}}, Log: log}
		if err := s.Run(ctx); err != nil {
			log.Error("core: analytics scheduler stopped", "reason", "internal_error")
		}
	}()
	// Patient Analysis (analysis plan Task 3): per switched-on hospital,
	// after its local midnight + 30 minutes, ingest, sweep and freeze; one
	// core copy runs (an advisory lock).
	go func() {
		if err := a.analysis.Run(ctx); err != nil {
			log.Error("core: analysis nightly run stopped", "reason", "internal_error")
		}
	}()
	// SIGHUP re-reads the trusted request-keys file (after keys untrust).
	go reloadTrustedOnHUP(ctx, a.intel.Trusted, log)
	srv := &http.Server{
		Addr:              cfg.HTTPAddr,
		Handler:           a.handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("core listening", "addr", cfg.HTTPAddr, "env", cfg.Env, "http_api", cfg.HTTPAPI,
		"api_docs", cfg.APIDocs && cfg.HTTPAPI, "nats_api", natsapi.SubjectClinical+","+natsapi.SubjectPlatform, "grants", grant.Subject)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
