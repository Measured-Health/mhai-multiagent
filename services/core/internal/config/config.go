// Package config loads the core service's settings from the environment.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Measured-Health/mhai-multiagent/services/gokit/emrtypes"
)

const minSecretLen = 32

// Config holds the core service's settings.
type Config struct {
	Env              string
	HTTPAddr         string
	DatabaseURL      string
	NATSURL          string
	NATSNkeySeedPath string // production: the service's NKey seed file
	AccessKeyPath    string
	RequestKeyPath   string // the request-token signing key (spec §7.2), never the access key
	// RequestTrustedKeysPath is the public trusted-keys file the workers
	// read (spec §7.5). Optional: with it, the dead-letter consumer can tell
	// a job refused for a removed kid (an emergency rotation) and re-mint
	// it; without it, such a job fails like any refusal.
	RequestTrustedKeysPath string
	MFAKey                 []byte
	BFFServiceKeys         []string
	BreachedListPath       string
	NATSTLS                NATSTLS // required outside development (ValidateServe)
	// NATSJSReplicas is the replica count for JOBS, DEAD and the KV
	// buckets: 1 in dev compose, 3 on the production cluster.
	NATSJSReplicas int
	// AllowSingleNode (CORE_ALLOW_SINGLE_NODE=true) lets a non-development
	// core run with fewer than 3 JetStream replicas, a single-node install
	// on purpose; serve logs a warning (SingleNode). There is no such
	// escape for the database's TLS.
	AllowSingleNode bool
	// JobsPipelineMaxAckPending bounds the pipeline consumer's jobs in
	// flight: the worker count times its concurrency.
	JobsPipelineMaxAckPending int
	// IntelligenceQueryCap is how many clinical questions one hospital may
	// have queued or running at once (INTELLIGENCE_QUERY_CAP, decision 8);
	// past it a submit is 429 rate_limited (intel.ReserveInFlight).
	IntelligenceQueryCap int
	// The clinician's patient lookup by MRN (POST /patients/lookup), per
	// clinician: lookups in any minute (CORE_PATIENT_LOOKUP_PER_MINUTE,
	// default 5, 1 to 100) and in a hospital day
	// (CORE_PATIENT_LOOKUP_PER_DAY, default 50, 1 to 1000); and per
	// hospital in a day (CORE_PATIENT_LOOKUP_HOSPITAL_PER_DAY, default
	// 1000, 1 to 100000). Misses count as well as hits; past a limit a
	// lookup is 429 rate_limited.
	PatientLookupPerMinute      int
	PatientLookupPerDay         int
	PatientLookupHospitalPerDay int
	// Delivery is CORE_DELIVERY, how core hands over the messages it owes
	// a person (invites, reset links, notices, reminders): "notify" (the
	// notifications service sends them by email: PR 5), "log" (the outbox
	// and the log record that a message is due; nothing is sent;
	// development only, and its default there) or "" (none: every action
	// that must send something answers 503 no_delivery).
	Delivery string
	// AppURL is CORE_APP_URL, the clinical app's address that invite and
	// reset links point at (https outside development; http allowed in
	// development). Empty: the links are relative paths.
	AppURL string
	// APIDocs serves the Redoc page and openapi.yaml (CORE_API_DOCS).
	APIDocs            bool
	HTTPAPI            bool
	NATSAPIConcurrency int
	// OTLPEndpoint is where traces and metrics go (OTEL_EXPORTER_OTLP_ENDPOINT,
	// OTLP/gRPC: a URL or host:port). Empty: telemetry is off.
	OTLPEndpoint string
	// OTLPInsecure (OTEL_EXPORTER_OTLP_INSECURE=true) allows a plaintext
	// non-loopback endpoint; development allows it too.
	OTLPInsecure bool
	// SecurityContactName and SecurityContactEmail are who the audit
	// integrity page names (SECURITY_CONTACT_NAME, SECURITY_CONTACT_EMAIL;
	// Plan 4 spec §5.2). Required outside development (ValidateServe); in
	// development, unset, GET /platform/audit/verify/status answers 503
	// not_ready and serve warns at start-up.
	SecurityContactName  string
	SecurityContactEmail string
	// CloudProviders are the cloud model providers this deployment enables
	// (CORE_CLOUD_PROVIDERS: a comma list of CloudProviderNames, each at
	// most once; empty by default). A hospital's policy may name only one of
	// these (cloud model providers plan, Task 2). Sorted.
	CloudProviders []string
	// OwnModelAllowed (CORE_OWN_MODEL_ALLOWED=true) lets a hospital's model
	// policy turn own_model on: the deployment serves our own model on the
	// GPU (deploy/README.md, "Answering with our own model only"). Off by
	// default: turning it on is then 422, as a provider not in
	// CORE_CLOUD_PROVIDERS is refused. Switching it off is always allowed.
	OwnModelAllowed bool
	// CloudReaper runs the stale cloud reservation reaper
	// (CORE_CLOUD_RESERVATION_REAPER: on by default, off to stop it;
	// migration 00047). It is budget-neutral: a reaped reservation is
	// charged in full, never released.
	CloudReaper bool
	// CloudReapAfter is how old a reservation is before the reaper settles
	// it as fully used (CORE_CLOUD_RESERVATION_REAP_AFTER, a Go duration:
	// 1h by default, 30m to 168h).
	CloudReapAfter time.Duration
	// EMREnabled (CORE_EMR_ENABLED=true) switches the EMR integration on:
	// the EMR stream and its durables, and later the connection routes and
	// the finding consumer. Off by default (EMR plan, Global Constraints).
	EMREnabled bool
	// InteractiveConsultations (CORE_INTERACTIVE_CONSULTATIONS, on by
	// default: owner, 2 Dec 2026) is the deployment-wide switch above every
	// hospital's position (interactive consultations design §3.3). Off: the
	// thread routes are 404 and every new question is stored with the
	// position off, so the worker never asks for details.
	InteractiveConsultations bool
	// NotesInput (CORE_NOTES_INPUT, off by default) is the deployment-wide
	// switch of "Paste your clinical notes" (design
	// docs/specs/2026-12-08-clinical-notes-input-design.md §3.3), above
	// every hospital's hospital_model_policy.notes_input. Off: POST
	// /notes/extract is 404 and no user's features.notes_input is true.
	NotesInput bool
	// DocumentsEnabled (CORE_DOCUMENTS_ENABLED=true) switches documents on:
	// from documents PR 4, core creates the DOCS stream and the documents
	// service's documents_scan durable; the routes come in PR 5. Off by
	// default: no DOCS stream exists (documents design §13).
	DocumentsEnabled bool
	// NotifyEnabled (CORE_NOTIFY_ENABLED=true) switches outbound
	// notifications on: core creates the NOTIFY stream and the
	// notifications service's notify_send durable, and its drainer
	// publishes each due outbox row's id after commit (notifications design
	// §9.1). Off by default: no NOTIFY stream exists and core publishes
	// nothing; the outbox rows are still written.
	NotifyEnabled bool
	// EMRSealPublicKeyPath is the emr service's sealing public key
	// (CORE_EMR_SEAL_PUBLIC_KEY_PATH; EMR design §6.2), required when
	// EMREnabled. A public key: core never holds the private one.
	EMRSealPublicKeyPath string
	// EMRConnectorTypes are the connector types offered
	// (CORE_EMR_CONNECTOR_TYPES: a comma list; empty by default, so none
	// is). Each must be built (gokit/emrtypes), the stub only in
	// development.
	EMRConnectorTypes []string
	// EMRAllowNullMRN (CORE_EMR_ALLOW_NULL_MRN=true) lets the finding
	// consumer raise alerts for patients with no MRN (known only from
	// documents). Off by default: such a finding is recorded as not raised
	// (null_mrn) until mhai-web shows a missing MRN (EMR design §16.4).
	EMRAllowNullMRN bool
	// EMRRetentionSweep (CORE_EMR_RETENTION_SWEEP=true) runs the nightly
	// EMR retention sweep (EMR design §14.2) in core's maintenance loop,
	// which runs only with EMREnabled. Off by default: the retention values
	// wait on the privacy lead (H5). Exclusion purges run either way.
	EMRRetentionSweep bool
	// RetentionSweep is the platform retention sweep (CORE_RETENTION_SWEEP,
	// CORE_RETENTION_SIGNOFF, CORE_RETENTION_CONFIRMED): off by default.
	RetentionSweep RetentionSweep
	// QuestionTextTTL is how long the text of a clinical question and its
	// answer is kept after the answer (CORE_QUESTION_TEXT_TTL; owner
	// decision, 10 Dec 2026): 24 hours by default, 1 to 24 hours; 0 is off,
	// allowed only with CORE_ENV=development.
	QuestionTextTTL time.Duration
	// IdempotencyHMACKeyPath is the key the idempotency store hashes the
	// credential routes' requests under (CORE_IDEMPOTENCY_HMAC_KEY_PATH;
	// EMR design §6.2), required when EMREnabled.
	IdempotencyHMACKeyPath string
	// Analysis holds Patient Analysis's four keys (ANALYSIS_*_KEY_FILE),
	// all or none; it never prints them.
	Analysis AnalysisKeys
	// AnalysisNamedIdentity is where named lists' names come from
	// (ANALYSIS_NAMED_IDENTITY): empty, the live source, which answers
	// unavailable until the EMR service has its identity operation (H7);
	// or demo-fixture, the synthetic demo fixture, refused with
	// CORE_EMR_ENABLED (analysis plan Task 23, T27).
	AnalysisNamedIdentity string
	// AuditExports (CORE_AUDIT_EXPORTS=true) turns the platform audit
	// exports and the legal-reference route on (analysis plan departure
	// 61). Off by default: they answer 404.
	AuditExports bool
	// Drafts (CORE_DRAFTS=true) keeps a clinician's unsent consultation,
	// sealed, for 24 hours so it survives a sign-out (GET, PUT and DELETE
	// /me/draft). Off by default (they answer 404); on for the live site by
	// owner decision, 1 Dec 2026, through the deployment's .env.
	Drafts bool
	// AnalysisIngest (ANALYSIS_INGEST=true) lets the Analysis nightly run
	// read consultations and EMR facts for a hospital whose switch is on
	// with real references (analysis plan departure 79). Off by default;
	// refused without the four analysis keys.
	AnalysisIngest bool
}

// DeliveryLog is CORE_DELIVERY's log sender (internal/delivery.Log).
const DeliveryLog = "log"

// DeliveryNotify is CORE_DELIVERY's notifications service sender
// (internal/notifyctl.Sender; notifications PR 5): invites and resets by
// send_link, every other kind from the outbox. It needs CORE_NOTIFY_ENABLED
// and CORE_APP_URL.
const DeliveryNotify = "notify"

// NamedIdentityDemo selects the synthetic demo identity fixture.
const NamedIdentityDemo = "demo-fixture"

// errConnectorTypes names the variable only, never its value.
var errConnectorTypes = errors.New("CORE_EMR_CONNECTOR_TYPES must list built connector types, each once, comma separated (the development connector in development only)")

// ParseConnectorTypes reads CORE_EMR_CONNECTOR_TYPES: blank is none; each
// name must be a built type for this environment and appear once.
func ParseConnectorTypes(raw string, development bool) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	built := emrtypes.Built(development)
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if !slices.Contains(built, p) || slices.Contains(out, p) {
			return nil, errConnectorTypes
		}
		out = append(out, p)
	}
	return out, nil
}

// MinIdempotencyHMACKey is the shortest idempotency HMAC key accepted.
const MinIdempotencyHMACKey = 32

// LoadIdempotencyHMACKey reads the idempotency HMAC key file: at least 32
// bytes (surrounding space trimmed), not a placeholder. Errors name the
// variable, never the path or the key.
func LoadIdempotencyHMACKey(path string) ([]byte, error) {
	errKey := errors.New("CORE_IDEMPOTENCY_HMAC_KEY_PATH: the key file is missing, under 32 bytes or a placeholder")
	f, err := os.Open(path)
	if err != nil {
		return nil, errKey
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 {
		return nil, errKey
	}
	k := bytes.TrimSpace(raw)
	if len(k) < MinIdempotencyHMACKey || checkPlaceholder("CORE_IDEMPOTENCY_HMAC_KEY_PATH", string(k)) != nil {
		return nil, errKey
	}
	return bytes.Clone(k), nil
}

// CloudProviderNames are the cloud model providers core knows (the closed
// vocabulary of the design; Python holds the same list).
var CloudProviderNames = []string{"anthropic", "gemini", "openai", "xai"}

// CloudProviderEnumV1 are the providers that openapi 1.x's response enums
// name (ModelPolicy.cloud_provider and generated_by.provider). Widening a
// response enum breaks /api/v1 (ADR 0012), so a provider added later
// (gemini) is reported in the provider_code property only, and those enum
// fields say null for it. Never add a value here.
var CloudProviderEnumV1 = []string{"anthropic", "openai", "xai"}

// EnumV1Provider is provider when openapi 1.x's response enums name it,
// else nil (see CloudProviderEnumV1).
func EnumV1Provider(provider *string) *string {
	if provider == nil || !slices.Contains(CloudProviderEnumV1, *provider) {
		return nil
	}
	p := *provider
	return &p
}

// CloudOutcomes are the cloud call's outcome codes (design §11), the closed
// set of query.completed's cloud_outcome. The worker holds the same list
// (boundary/cloud/vocab.py OUTCOMES; TestOutcomeVocabularyMatchesWorker).
// local_unverified is the local route's: the pinned answer model's sidecar
// could not be shown to serve the verified model (own answer model plan,
// PR 3), so the job escalated before anything was generated. It tells a
// verification escalation from a model's own in the audit chain.
var CloudOutcomes = []string{"ok", "egress_blocked", "budget_exhausted", "unconfigured", "unavailable", "timeout",
	"auth_failed", "refused", "truncated", "malformed", "insufficient", "retention_unconfirmed",
	"local_unverified"}

// GuardReasons are query.completed's guard_reasons: the worker's escalation
// guard's reason codes (ADR 0017). The worker holds the same list
// (guardrails/escalation_guard.py REASONS; TestGuardReasonsMatchWorker).
// recital is a downgrade (PASS to REGENERATE); the others escalate. outside_scope
// (guard 1.2.0) is a question MHAI does not answer: another patient's record, a
// purchase or legal question, a non-clinical task, specialist procedure steps.
// Interactive consultations (design 2026-12-01 §7.4, §7.5, §7.7):
// context_overflow (the cumulative case over its budget) and clarify_limit
// (details still missing, rounds used up) from the worker's part 1;
// clarify_malformed and clarify_unjustified for a model's NEED INFO reply
// (part 2).
var GuardReasons = []string{"red_flag", "missing_information", "out_of_scope", "outside_scope", "recital",
	"guard_unavailable", "context_overflow", "clarify_limit", "clarify_malformed", "clarify_unjustified"}

// EgressValues are query.completed's egress codes: where an answer's text
// went, "none" or one of CloudProviderNames. A fresh slice each call.
func EgressValues() []string { return append([]string{"none"}, CloudProviderNames...) }

// errCloudProviders names the variable only, never its value.
var errCloudProviders = errors.New("CORE_CLOUD_PROVIDERS must list each of anthropic gemini openai xai at most once, comma separated")

// ParseCloudProviders reads CORE_CLOUD_PROVIDERS: blank is none; otherwise
// each comma-separated name, trimmed, must be one of CloudProviderNames and
// appear once. The result is sorted. The error never holds the value.
func ParseCloudProviders(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []string
	for _, p := range strings.Split(raw, ",") {
		p = strings.TrimSpace(p)
		if !slices.Contains(CloudProviderNames, p) || slices.Contains(out, p) {
			return nil, errCloudProviders
		}
		out = append(out, p)
	}
	slices.Sort(out)
	return out, nil
}

// errOwnModelAllowed names the variable only, never its value.
var errOwnModelAllowed = errors.New("CORE_OWN_MODEL_ALLOWED must be true or false")

// ParseOwnModelAllowed reads CORE_OWN_MODEL_ALLOWED: blank or false is off,
// true is on (case and surrounding space ignored); anything else is an
// error naming the variable only.
func ParseOwnModelAllowed(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	}
	return false, errOwnModelAllowed
}

// Bounds of CORE_CLOUD_RESERVATION_REAP_AFTER (cloudreap.MinAge and
// MaxAge; the database refuses under 30 minutes too).
const (
	CloudReapAfterDefault = time.Hour
	CloudReapAfterMin     = 30 * time.Minute
	CloudReapAfterMax     = 7 * 24 * time.Hour
)

var errReapAfter = errors.New("CORE_CLOUD_RESERVATION_REAP_AFTER must be a duration from 30m to 168h")

// ParseReapAfter reads CORE_CLOUD_RESERVATION_REAP_AFTER: blank is one
// hour; otherwise a Go duration from 30 minutes to 7 days. A reservation
// younger than that may still be in flight, so less is refused, not raised.
func ParseReapAfter(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return CloudReapAfterDefault, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d < CloudReapAfterMin || d > CloudReapAfterMax {
		return 0, errReapAfter
	}
	return d, nil
}

// NATSTLS names the PEM files for TLS to NATS with a client certificate.
type NATSTLS struct {
	CAPath   string // NATS_TLS_CA_PATH
	CertPath string // NATS_TLS_CERT_PATH
	KeyPath  string // NATS_TLS_KEY_PATH
}

// Load reads the environment. Secrets are required, at least 32 bytes and
// must not be placeholders. Errors name the variable, never its value.
func Load() (Config, error) {
	c := Config{
		// Unset is production: everything that development relaxes (the
		// API docs, NATS without TLS, test-only intelligence operations)
		// stays off unless development is named.
		Env:                    getenv("CORE_ENV", "production"),
		HTTPAddr:               os.Getenv("HTTP_ADDR"),
		DatabaseURL:            os.Getenv("DATABASE_URL"),
		NATSURL:                os.Getenv("NATS_URL"),
		NATSNkeySeedPath:       os.Getenv("NATS_NKEY_SEED_PATH"),
		AccessKeyPath:          os.Getenv("ACCESS_KEY_PATH"),
		RequestKeyPath:         os.Getenv("REQUEST_KEY_PATH"),
		RequestTrustedKeysPath: os.Getenv("REQUEST_TRUSTED_KEYS_PATH"),
		BreachedListPath:       os.Getenv("BREACHED_LIST_PATH"),
		OTLPEndpoint:           strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")),
		OTLPInsecure:           strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_INSECURE")), "true"),
		SecurityContactName:    strings.TrimSpace(os.Getenv("SECURITY_CONTACT_NAME")),
		SecurityContactEmail:   strings.TrimSpace(os.Getenv("SECURITY_CONTACT_EMAIL")),
		EMRSealPublicKeyPath:   strings.TrimSpace(os.Getenv("CORE_EMR_SEAL_PUBLIC_KEY_PATH")),
		NATSTLS: NATSTLS{
			CAPath:   os.Getenv("NATS_TLS_CA_PATH"),
			CertPath: os.Getenv("NATS_TLS_CERT_PATH"),
			KeyPath:  os.Getenv("NATS_TLS_KEY_PATH"),
		},
	}
	var errs []error

	var err error
	if c.NATSJSReplicas, err = intEnv("NATS_JS_REPLICAS", 1, func(n int) bool { return n == 1 || n == 3 || n == 5 }); err != nil {
		errs = append(errs, errors.New("NATS_JS_REPLICAS must be 1, 3 or 5"))
	}
	if c.JobsPipelineMaxAckPending, err = intEnv("JOBS_PIPELINE_MAX_ACK_PENDING", 8, func(n int) bool { return n >= 1 && n <= 100000 }); err != nil {
		errs = append(errs, errors.New("JOBS_PIPELINE_MAX_ACK_PENDING must be 1 to 100000"))
	}
	if c.IntelligenceQueryCap, err = intEnv("INTELLIGENCE_QUERY_CAP", 10, func(n int) bool { return n >= 1 && n <= 1000 }); err != nil {
		errs = append(errs, errors.New("INTELLIGENCE_QUERY_CAP must be 1 to 1000"))
	}

	if c.PatientLookupPerMinute, err = intEnv("CORE_PATIENT_LOOKUP_PER_MINUTE", 5, func(n int) bool { return n >= 1 && n <= 100 }); err != nil {
		errs = append(errs, errors.New("CORE_PATIENT_LOOKUP_PER_MINUTE must be 1 to 100"))
	}
	if c.PatientLookupPerDay, err = intEnv("CORE_PATIENT_LOOKUP_PER_DAY", 50, func(n int) bool { return n >= 1 && n <= 1000 }); err != nil {
		errs = append(errs, errors.New("CORE_PATIENT_LOOKUP_PER_DAY must be 1 to 1000"))
	}
	if c.PatientLookupHospitalPerDay, err = intEnv("CORE_PATIENT_LOOKUP_HOSPITAL_PER_DAY", 1000, func(n int) bool { return n >= 1 && n <= 100000 }); err != nil {
		errs = append(errs, errors.New("CORE_PATIENT_LOOKUP_HOSPITAL_PER_DAY must be 1 to 100000"))
	}

	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_ALLOW_SINGLE_NODE"))) {
	case "", "false":
	case "true":
		c.AllowSingleNode = true
	default:
		errs = append(errs, errors.New("CORE_ALLOW_SINGLE_NODE must be true or false"))
	}

	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_INTERACTIVE_CONSULTATIONS"))) {
	case "", "on":
		c.InteractiveConsultations = true
	case "off":
	default:
		errs = append(errs, errors.New("CORE_INTERACTIVE_CONSULTATIONS must be on or off"))
	}

	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_NOTES_INPUT"))) {
	case "", "off":
	case "on":
		c.NotesInput = true
	default:
		errs = append(errs, errors.New("CORE_NOTES_INPUT must be on or off"))
	}

	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_EMR_ENABLED"))) {
	case "", "false":
	case "true":
		c.EMREnabled = true
	default:
		errs = append(errs, errors.New("CORE_EMR_ENABLED must be true or false"))
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_DOCUMENTS_ENABLED"))) {
	case "", "false":
	case "true":
		c.DocumentsEnabled = true
	default:
		errs = append(errs, errors.New("CORE_DOCUMENTS_ENABLED must be true or false"))
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_NOTIFY_ENABLED"))) {
	case "", "false":
	case "true":
		c.NotifyEnabled = true
	default:
		errs = append(errs, errors.New("CORE_NOTIFY_ENABLED must be true or false"))
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_AUDIT_EXPORTS"))) {
	case "", "false":
	case "true":
		c.AuditExports = true
	default:
		errs = append(errs, errors.New("CORE_AUDIT_EXPORTS must be true or false"))
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_DRAFTS"))) {
	case "", "false":
	case "true":
		c.Drafts = true
	default:
		errs = append(errs, errors.New("CORE_DRAFTS must be true or false"))
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("ANALYSIS_INGEST"))) {
	case "", "false":
	case "true":
		c.AnalysisIngest = true
	default:
		errs = append(errs, errors.New("ANALYSIS_INGEST must be true or false"))
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_EMR_ALLOW_NULL_MRN"))) {
	case "", "false":
	case "true":
		c.EMRAllowNullMRN = true
	default:
		errs = append(errs, errors.New("CORE_EMR_ALLOW_NULL_MRN must be true or false"))
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_EMR_RETENTION_SWEEP"))) {
	case "", "false":
	case "true":
		c.EMRRetentionSweep = true
	default:
		errs = append(errs, errors.New("CORE_EMR_RETENTION_SWEEP must be true or false"))
	}

	if c.RetentionSweep, err = ParseRetentionSweep(os.Getenv("CORE_RETENTION_SWEEP"),
		os.Getenv("CORE_RETENTION_SIGNOFF"), os.Getenv("CORE_RETENTION_CONFIRMED")); err != nil {
		errs = append(errs, err)
	}

	if c.QuestionTextTTL, err = ParseQuestionTextTTL(os.Getenv("CORE_QUESTION_TEXT_TTL"), c.Development()); err != nil {
		errs = append(errs, err)
	}

	if c.CloudProviders, err = ParseCloudProviders(os.Getenv("CORE_CLOUD_PROVIDERS")); err != nil {
		errs = append(errs, err)
	}
	if c.OwnModelAllowed, err = ParseOwnModelAllowed(os.Getenv("CORE_OWN_MODEL_ALLOWED")); err != nil {
		errs = append(errs, err)
	}
	c.CloudReaper = true
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_CLOUD_RESERVATION_REAPER"))) {
	case "", "on", "true":
	case "off", "false":
		c.CloudReaper = false
	default:
		errs = append(errs, errors.New("CORE_CLOUD_RESERVATION_REAPER must be on or off"))
	}
	if c.CloudReapAfter, err = ParseReapAfter(os.Getenv("CORE_CLOUD_RESERVATION_REAP_AFTER")); err != nil {
		errs = append(errs, err)
	}
	if c.EMRConnectorTypes, err = ParseConnectorTypes(os.Getenv("CORE_EMR_CONNECTOR_TYPES"), c.Development()); err != nil {
		errs = append(errs, err)
	}
	c.IdempotencyHMACKeyPath = strings.TrimSpace(os.Getenv("CORE_IDEMPOTENCY_HMAC_KEY_PATH"))

	if c.NATSAPIConcurrency, err = intEnv("CORE_NATS_API_CONCURRENCY", 256, func(n int) bool { return n >= 1 && n <= 100000 }); err != nil {
		errs = append(errs, errors.New("CORE_NATS_API_CONCURRENCY must be 1 to 100000"))
	}

	// CORE_HTTP_API: on until mhai-web's BFF uses NATS. Off, HTTP serves
	// the probes only, and only on a loopback address.
	c.HTTPAPI = true
	switch strings.ToLower(strings.TrimSpace(os.Getenv("CORE_HTTP_API"))) {
	case "", "on", "true":
	case "off", "false":
		c.HTTPAPI = false
	default:
		errs = append(errs, errors.New("CORE_HTTP_API must be on or off"))
	}
	switch {
	case c.HTTPAddr == "" && c.HTTPAPI:
		c.HTTPAddr = ":8080"
	case c.HTTPAddr == "":
		c.HTTPAddr = "127.0.0.1:8080"
	case !c.HTTPAPI && !loopback(c.HTTPAddr):
		errs = append(errs, errors.New("HTTP_ADDR must be a loopback address (127.0.0.1 or [::1]) when CORE_HTTP_API is off"))
	}

	// CORE_API_DOCS: on by default only in development, so production
	// (also the value when CORE_ENV is unset) or an unrecognised
	// environment fails closed.
	c.APIDocs = c.Development()
	if raw := strings.TrimSpace(os.Getenv("CORE_API_DOCS")); raw != "" {
		b, err := strconv.ParseBool(raw)
		if err != nil {
			errs = append(errs, errors.New("CORE_API_DOCS must be true or false"))
		}
		c.APIDocs = b
	}

	// CORE_DELIVERY: the log sender delivers nothing, so it is refused
	// outside development, where an action would otherwise report a
	// message sent that never was. Unset: log in development, none
	// elsewhere (the message actions fail closed).
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("CORE_DELIVERY"))); {
	case v == "" && c.Development():
		c.Delivery = DeliveryLog
	case v == "" || v == "none":
	case v == DeliveryLog && c.Development():
		c.Delivery = DeliveryLog
	case v == DeliveryLog:
		errs = append(errs, errors.New("CORE_DELIVERY=log is refused outside development (it sends nothing); use notify or leave it unset"))
	case v == DeliveryNotify:
		c.Delivery = DeliveryNotify
	default:
		errs = append(errs, errors.New("CORE_DELIVERY must be notify, log or none"))
	}

	if u, err := appURL(os.Getenv("CORE_APP_URL"), c.Development()); err != nil {
		errs = append(errs, err)
	} else {
		c.AppURL = u
	}
	// The notifications service sends the links: they must be absolute,
	// and the outbox's other kinds need the drainer.
	if c.Delivery == DeliveryNotify && (c.AppURL == "" || !c.NotifyEnabled) {
		errs = append(errs, errors.New("CORE_DELIVERY=notify needs CORE_APP_URL and CORE_NOTIFY_ENABLED=true"))
	}

	// Only this service's own credentials are read: the NATS password is in
	// NATS_URL (or the NKey seed), the database password in DATABASE_URL.
	// Other services' secrets (the worker's NATS password) are not in the
	// core service's environment at all.
	if err := checkNATSURL(c.NATSURL); err != nil {
		errs = append(errs, err)
	}
	if err := checkURLPassword("DATABASE_URL", c.DatabaseURL); err != nil {
		errs = append(errs, err)
	}

	if v, err := secret("MFA_ENCRYPTION_KEY"); err != nil {
		errs = append(errs, err)
	} else {
		c.MFAKey = []byte(v)
	}

	// The BFF key guards the HTTP API only; over NATS the BFF's NATS user
	// is the credential (spec §17.1).
	if raw := os.Getenv("BFF_SERVICE_KEYS"); strings.TrimSpace(raw) == "" {
		if c.HTTPAPI {
			errs = append(errs, errors.New("BFF_SERVICE_KEYS is required while CORE_HTTP_API is on"))
		}
	} else {
		for _, k := range strings.Split(raw, ",") {
			k = strings.TrimSpace(k)
			if err := checkSecret("BFF_SERVICE_KEYS", k); err != nil {
				errs = append(errs, err)
				break
			}
			c.BFFServiceKeys = append(c.BFFServiceKeys, k)
		}
	}

	if c.Analysis, err = loadAnalysisKeys(os.Getenv); err != nil {
		errs = append(errs, err)
	}
	if c.AnalysisIngest && !c.Analysis.Set() {
		errs = append(errs, errors.New("ANALYSIS_INGEST=true needs the four ANALYSIS_*_KEY_FILE keys"))
	}
	switch c.AnalysisNamedIdentity = strings.TrimSpace(os.Getenv("ANALYSIS_NAMED_IDENTITY")); c.AnalysisNamedIdentity {
	case "":
	case NamedIdentityDemo:
		if c.EMREnabled {
			errs = append(errs, errors.New("ANALYSIS_NAMED_IDENTITY=demo-fixture is refused with CORE_EMR_ENABLED (the demo fixture never stands in for live identity)"))
		}
	default:
		errs = append(errs, errors.New("ANALYSIS_NAMED_IDENTITY must be empty or demo-fixture"))
	}

	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return c, nil
}

// pseudonymIn is mhai-web's PSEUDONYM_IN: a pseudonym anywhere in a string.
var pseudonymIn = regexp.MustCompile(`(^|[^A-Za-z0-9])P-[A-Z0-9]{4,12}([^A-Za-z0-9]|$)`)

// SecurityContactOK reports whether name and email are a contact mhai-web
// shows: a trimmed name of 1 to 120 characters with no control or format
// character and nothing of the pseudonym's shape, and a plain address (no
// display name) of at most 254 characters.
func SecurityContactOK(name, email string) bool {
	if name == "" || strings.TrimSpace(name) != name || utf8.RuneCountInString(name) > 120 || !utf8.ValidString(name) ||
		strings.ContainsFunc(name, func(r rune) bool { return unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Cf, r) }) ||
		pseudonymIn.MatchString(name) {
		return false
	}
	if email == "" || len(email) > 254 {
		return false
	}
	a, err := mail.ParseAddress(email)
	return err == nil && a.Address == email && a.Name == ""
}

func secret(name string) (string, error) {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	if err := checkSecret(name, v); err != nil {
		return "", err
	}
	return v, nil
}

// checkNATSURL rejects an unparsable NATS_URL and a placeholder password in
// it. Errors never carry the URL.
func checkNATSURL(raw string) error {
	if raw == "" {
		return nil
	}
	for _, part := range strings.Split(raw, ",") {
		u, err := url.Parse(strings.TrimSpace(part))
		if err != nil || u.Host == "" {
			return errors.New("NATS_URL is invalid")
		}
		if pw, ok := u.User.Password(); ok {
			if err := checkPlaceholder("NATS_URL", pw); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkURLPassword rejects an unparsable URL and a placeholder password in
// it. Errors never carry the URL.
func checkURLPassword(name, raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s is invalid", name)
	}
	if pw, ok := u.User.Password(); ok {
		return checkPlaceholder(name, pw)
	}
	return nil
}

// ValidateServe checks what "core serve" needs beyond Load: the database,
// NATS, the access-token signing key and the request-token signing key, in
// separate files (spec §7.2: a leak or bug in one can't mint the other
// kind).
func (c Config) ValidateServe() error {
	var errs []error
	for name, v := range map[string]string{"DATABASE_URL": c.DatabaseURL, "NATS_URL": c.NATSURL,
		"ACCESS_KEY_PATH": c.AccessKeyPath, "REQUEST_KEY_PATH": c.RequestKeyPath} {
		if strings.TrimSpace(v) == "" {
			errs = append(errs, fmt.Errorf("%s is required", name))
		}
	}
	if c.RequestKeyPath != "" && filepath.Clean(c.RequestKeyPath) == filepath.Clean(c.AccessKeyPath) {
		errs = append(errs, errors.New("REQUEST_KEY_PATH must be a different file from ACCESS_KEY_PATH"))
	}
	// NATS carries the frontend's API traffic and access tokens since
	// spec §17, so TLS with a client certificate is required everywhere
	// but development; an empty or unknown environment fails closed.
	t := c.NATSTLS
	anyTLS := t.CAPath != "" || t.CertPath != "" || t.KeyPath != ""
	allTLS := t.CAPath != "" && t.CertPath != "" && t.KeyPath != ""
	switch {
	case anyTLS && !allTLS:
		errs = append(errs, errors.New("NATS_TLS_CA_PATH, NATS_TLS_CERT_PATH and NATS_TLS_KEY_PATH must be set together"))
	case !allTLS && !c.Development():
		errs = append(errs, errors.New("NATS_TLS_CA_PATH, NATS_TLS_CERT_PATH and NATS_TLS_KEY_PATH are required outside development"))
	}
	if c.EMREnabled && c.EMRSealPublicKeyPath == "" {
		errs = append(errs, errors.New("CORE_EMR_SEAL_PUBLIC_KEY_PATH is required when CORE_EMR_ENABLED is true"))
	}
	if c.EMREnabled && c.IdempotencyHMACKeyPath == "" {
		errs = append(errs, errors.New("CORE_IDEMPOTENCY_HMAC_KEY_PATH is required when CORE_EMR_ENABLED is true"))
	}
	// The audit integrity page names a security contact (Plan 4 §5.2):
	// required outside development, and always well formed when set.
	switch {
	case c.SecurityContactName == "" && c.SecurityContactEmail == "":
		if !c.Development() {
			errs = append(errs, errors.New("SECURITY_CONTACT_NAME and SECURITY_CONTACT_EMAIL are required outside development"))
		}
	case !SecurityContactOK(c.SecurityContactName, c.SecurityContactEmail):
		errs = append(errs, errors.New("SECURITY_CONTACT_NAME must be 1 to 120 characters with no control character, and SECURITY_CONTACT_EMAIL a plain address; set both"))
	}
	if !c.Development() {
		// Final review I-2: the database carries every hospital's clinical
		// data, so outside development the connection is TLS with the
		// server's certificate and name checked. There is no escape hatch.
		if c.DatabaseURL != "" && !verifyFull(c.DatabaseURL) {
			errs = append(errs, errors.New("DATABASE_URL must be a postgres:// URL with sslmode=verify-full outside development"))
		}
		// One replica loses every queued job and the denylist with its
		// node; a single-node install must say so.
		if c.NATSJSReplicas < 3 && !c.AllowSingleNode {
			errs = append(errs, errors.New("NATS_JS_REPLICAS must be 3 or more outside development (CORE_ALLOW_SINGLE_NODE=true for a single-node install)"))
		}
	}
	return errors.Join(errs...)
}

// verifyFull reports whether raw is a postgres:// (or postgresql://) URL
// whose one sslmode is verify-full. A key=value DSN is refused: a URL is
// the one form checked here. Never logs or returns raw.
func verifyFull(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return false
	}
	modes := u.Query()["sslmode"]
	return len(modes) == 1 && modes[0] == "verify-full"
}

// MinPasswordLen is the shortest database login password accepted.
const MinPasswordLen = 16

// CheckPassword checks a database login password read from the
// environment variable name: present, at least MinPasswordLen bytes and not
// a placeholder. Errors name the variable, never the value.
func CheckPassword(name, v string) error {
	if v == "" {
		return fmt.Errorf("%s is required", name)
	}
	if err := checkPlaceholder(name, v); err != nil {
		return err
	}
	if len(v) < MinPasswordLen {
		return fmt.Errorf("%s must be at least %d bytes", name, MinPasswordLen)
	}
	return nil
}

func checkPlaceholder(name, v string) error {
	lower := strings.ToLower(v)
	for _, p := range []string{"change-me", "changeme", "placeholder"} {
		if strings.Contains(lower, p) {
			return fmt.Errorf("%s is a placeholder", name)
		}
	}
	return nil
}

func checkSecret(name, v string) error {
	if err := checkPlaceholder(name, v); err != nil {
		return err
	}
	if len(v) < minSecretLen {
		return fmt.Errorf("%s must be at least %d bytes", name, minSecretLen)
	}
	return nil
}

// intEnv reads an integer variable, def when unset, refused when it isn't
// a number or ok says no.
func intEnv(name string, def int, ok func(int) bool) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return def, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || !ok(n) {
		return def, fmt.Errorf("%s is invalid", name)
	}
	return n, nil
}

// loopback reports whether addr is host:port with a loopback IP literal
// for host. A name (localhost) is refused: it resolves at listen time.
func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

// Development reports whether CORE_ENV names development. Only then are
// the development relaxations on: API docs by default, NATS without TLS,
// test-only intelligence operations granted. Anything else, an unset
// CORE_ENV (production) included, fails closed.
// SingleNode reports whether this is a non-development core running on
// fewer than 3 JetStream replicas because CORE_ALLOW_SINGLE_NODE said so:
// serve logs a warning at start.
func (c Config) SingleNode() bool {
	return !c.Development() && c.AllowSingleNode && c.NATSJSReplicas < 3
}

func (c Config) Development() bool { return strings.EqualFold(strings.TrimSpace(c.Env), "development") }

// ShowLinks reports whether a hospital admin's invite and reset replies
// carry the link: development with the log sender only (which sends
// nothing), so the demo's admin can pass the link on.
func (c Config) ShowLinks() bool { return c.Development() && c.Delivery == DeliveryLog }

// appURL checks CORE_APP_URL: an absolute https URL (http in development)
// with a host and nothing after the path; empty is allowed. The error
// names the variable, never the value.
func appURL(raw string, dev bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	bad := errors.New("CORE_APP_URL must be an absolute https URL of the clinical app (http only in development), without a query or fragment")
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", bad
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !dev) {
		return "", bad
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func getenv(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

// RetentionTypes are the platform retention types (00062).
var RetentionTypes = []string{"records", "documents", "pending_corrections", "audit_log"}

// RetentionSignoffPattern is a sign-off's document reference (as a legal
// hold's): never a name.
var RetentionSignoffPattern = regexp.MustCompile(`^[A-Z]{2,8}-[0-9]{4}-[0-9]{2,8}$`)

// RetentionSweep is the platform retention sweep's deployment setting.
//
//   - Mode (CORE_RETENTION_SWEEP): off (the default: nothing runs),
//     report (counts what is past its period, deletes nothing) or delete.
//   - Signoff (CORE_RETENTION_SIGNOFF): the privacy lead's sign-off
//     reference (H5), as PRV-2026-0001.
//   - Confirmed (CORE_RETENTION_CONFIRMED): the period, in days, the
//     sign-off confirmed for every type, as
//     records=2190,documents=2190,pending_corrections=365,audit_log=2190.
//
// delete needs both, with all four types: otherwise core doesn't start.
// The loop also refuses a run whose period is now shorter than the one
// signed off, and the database refuses the deletion itself.
type RetentionSweep struct {
	Mode      string
	Signoff   string
	Confirmed map[string]int
}

// ParseRetentionSweep reads the three variables. Errors name the variable,
// never echo its value.
func ParseRetentionSweep(mode, signoff, confirmed string) (RetentionSweep, error) {
	var r RetentionSweep
	switch m := strings.ToLower(strings.TrimSpace(mode)); m {
	case "", "off":
		r.Mode = "off"
	case "report", "delete":
		r.Mode = m
	default:
		return r, errors.New("CORE_RETENTION_SWEEP must be off, report or delete")
	}
	r.Signoff = strings.TrimSpace(signoff)
	if r.Signoff != "" && !RetentionSignoffPattern.MatchString(r.Signoff) {
		return r, errors.New("CORE_RETENTION_SIGNOFF must be a document reference such as PRV-2026-0001")
	}
	if strings.TrimSpace(confirmed) != "" {
		r.Confirmed = map[string]int{}
		for _, part := range strings.Split(confirmed, ",") {
			k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
			k = strings.TrimSpace(k)
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if !ok || err != nil || n < 1 || n > 36500 || !slices.Contains(RetentionTypes, k) {
				return r, errors.New("CORE_RETENTION_CONFIRMED must list type=days (records, documents, pending_corrections, audit_log; 1 to 36500 days)")
			}
			if _, dup := r.Confirmed[k]; dup {
				return r, errors.New("CORE_RETENTION_CONFIRMED names a type twice")
			}
			r.Confirmed[k] = n
		}
	}
	if r.Mode == "delete" {
		if r.Signoff == "" {
			return r, errors.New("CORE_RETENTION_SWEEP=delete needs CORE_RETENTION_SIGNOFF (the privacy sign-off, H5)")
		}
		for _, t := range RetentionTypes {
			if _, ok := r.Confirmed[t]; !ok {
				return r, errors.New("CORE_RETENTION_SWEEP=delete needs CORE_RETENTION_CONFIRMED with every type")
			}
		}
	}
	return r, nil
}

// The text purge's bounds (docs/designs/2026-12-10-question-text-24h.md):
// the promise is 24 hours, so nothing longer is accepted; under an hour
// would leave no time to read an answer or suggest a correction.
const (
	QuestionTextTTLDefault = 24 * time.Hour
	QuestionTextTTLMin     = time.Hour
	QuestionTextTTLMax     = 24 * time.Hour
)

// ParseQuestionTextTTL reads CORE_QUESTION_TEXT_TTL: unset is 24h; a Go
// duration from 1h to 24h; off (0) only in development. Anything else,
// a longer period included, is an error: core doesn't start. Errors name
// the variable, never echo its value.
func ParseQuestionTextTTL(raw string, development bool) (time.Duration, error) {
	v := strings.ToLower(strings.TrimSpace(raw))
	switch v {
	case "":
		return QuestionTextTTLDefault, nil
	case "off":
		if !development {
			return 0, errors.New("CORE_QUESTION_TEXT_TTL=off is allowed only with CORE_ENV=development (the 24-hour deletion is promised to hospitals)")
		}
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < QuestionTextTTLMin || d > QuestionTextTTLMax {
		return 0, errors.New("CORE_QUESTION_TEXT_TTL must be a duration from 1h to 24h (or off in development)")
	}
	return d, nil
}

// Holds reports whether delete may run with these periods: delete mode,
// and every type's period at least as long as the one signed off (a
// longer one only keeps more).
func (r RetentionSweep) Holds(periods map[string]int) bool {
	if r.Mode != "delete" || r.Signoff == "" {
		return false
	}
	for _, t := range RetentionTypes {
		want, ok := r.Confirmed[t]
		got, have := periods[t]
		if !ok || !have || got < want {
			return false
		}
	}
	return true
}
