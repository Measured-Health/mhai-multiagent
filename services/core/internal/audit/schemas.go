package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/authz"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/config"
	"github.com/Measured-Health/mhai-multiagent/services/gokit/emrtypes"
)

// The closed payload schemas of every action core writes (Plan 4 spec §9).
// Plan 3 closed intelligence's facts; this closes core's own actions too:
// each action names its keys, and every value is a closed-set code, an id
// of a fixed shape, a bool or a bounded integer. Write refuses an action
// with no schema, or a payload that doesn't fit (ErrSchema), before it
// touches the chain, so the caller's transaction rolls back and nothing
// half-checked reaches the append-only log. A payload that doesn't fit is a
// programming error: the request answers 500.
//
// The Plan 2 and Plan 3 actions are registered with the payloads they
// already write, frozen. No action carries free text, a name, an email, a
// diagnosis or a note.

// The Analysis read's period and filter shapes (codes and opaque ids only).
var (
	analysisPeriod      = regexp.MustCompile(`^(week|month|quarter):[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	analysisFilterKey   = regexp.MustCompile(`^(condition|age_band|sex|location|setting|specialty|source)$`)
	analysisFilterValue = regexp.MustCompile(`^([0-9a-f-]{36}|[a-z0-9_+-]{1,40})$`) // ids and codes; never a pid shape
	// A drill-down's filters: only the dimensions its rows show (departure 19).
	analysisDrillFilterKey = regexp.MustCompile(`^(condition|age_band|sex|setting)$`)
)

// Check reports whether one payload value fits. Values are as
// encoding/json decodes them: string, float64, bool, nil, []any,
// map[string]any.
type Check func(v any) bool

// Schema is one action's payload: the keys it may carry, the check for
// each, and the keys it must carry.
type Schema struct {
	Fields   map[string]Check
	Required []string
	// Shapes, when set, are the payload's alternatives: it must fit one of
	// them, carrying all of that shape's required keys and no key outside
	// its keys (an action two writers use with two shapes: job.retried and
	// job.cancelled, per job and per platform call).
	Shapes []Shape
	// Holds, when set, is a rule across the payload's keys that it must
	// also meet (checked after the keys and values fit).
	Holds func(payload map[string]any) bool
}

// Shape is one alternative payload of an action: the keys it may carry and
// those it must.
type Shape struct {
	Keys, Required []string
}

// fits reports whether payload's keys fit shape.
func (sh Shape) fits(payload map[string]any) bool {
	for k := range payload {
		if !slices.Contains(sh.Keys, k) {
			return false
		}
	}
	for _, k := range sh.Required {
		if _, ok := payload[k]; !ok {
			return false
		}
	}
	return true
}

// ErrSchema is returned by Write for an action with no schema, or a
// payload with a key, a value or a missing key outside it. The error never
// names a value.
var ErrSchema = errors.New("audit: payload does not fit the action's schema")

var (
	registryMu sync.RWMutex
	registry   = map[string]Schema{}
)

var actionPattern = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z][a-z0-9_]*){1,4}$`)

// Register adds action's schema. It panics on a malformed action name, a
// second schema for the same action, a nil check, or a required key with no
// check: the registry is built at init, so a mistake stops the binary.
func Register(action string, s Schema) {
	if !actionPattern.MatchString(action) {
		panic(fmt.Sprintf("audit: malformed action %q", action))
	}
	for k, c := range s.Fields {
		if c == nil {
			panic(fmt.Sprintf("audit: %s: nil check for %q", action, k))
		}
	}
	for _, k := range s.Required {
		if s.Fields[k] == nil {
			panic(fmt.Sprintf("audit: %s: required key %q has no check", action, k))
		}
	}
	for _, sh := range s.Shapes {
		for _, k := range append(slices.Clone(sh.Keys), sh.Required...) {
			if s.Fields[k] == nil {
				panic(fmt.Sprintf("audit: %s: shape key %q has no check", action, k))
			}
		}
		for _, k := range sh.Required {
			if !slices.Contains(sh.Keys, k) {
				panic(fmt.Sprintf("audit: %s: shape requires %q outside its keys", action, k))
			}
		}
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, dup := registry[action]; dup {
		panic(fmt.Sprintf("audit: second schema for %s", action))
	}
	registry[action] = s
}

// Registered reports whether action has a schema.
func Registered(action string) bool {
	registryMu.RLock()
	defer registryMu.RUnlock()
	_, ok := registry[action]
	return ok
}

// checkPayload checks raw (the payload as Write marshalled it) against
// action's schema.
func checkPayload(action string, raw []byte) error {
	registryMu.RLock()
	s, ok := registry[action]
	registryMu.RUnlock()
	if !ok {
		return fmt.Errorf("%w: no schema for %q", ErrSchema, action)
	}
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil || payload == nil {
		return ErrSchema
	}
	for k, v := range payload {
		c, ok := s.Fields[k]
		if !ok || !c(v) {
			// The key is code's own (the schema names it, or it is the
			// caller's mistake); its value is never reported.
			return fmt.Errorf("%w: %s key %q", ErrSchema, action, k)
		}
	}
	for _, k := range s.Required {
		if _, ok := payload[k]; !ok {
			return fmt.Errorf("%w: %s lacks %q", ErrSchema, action, k)
		}
	}
	if len(s.Shapes) > 0 && !slices.ContainsFunc(s.Shapes, func(sh Shape) bool { return sh.fits(payload) }) {
		return fmt.Errorf("%w: %s fits none of its shapes", ErrSchema, action)
	}
	if s.Holds != nil && !s.Holds(payload) {
		return fmt.Errorf("%w: %s breaks its rule across keys", ErrSchema, action)
	}
	return nil
}

// CheckActionPayload reports whether payload fits action's registered schema, as
// Write checks it. Tests in other packages use it to hold a second copy of a
// schema (intel's drained facts) against this registry.
func CheckActionPayload(action string, payload map[string]any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return ErrSchema
	}
	return checkPayload(action, raw)
}

// UUID: a canonical (lower-case, hyphenated) uuid string.
func UUID(v any) bool {
	s, ok := v.(string)
	if !ok {
		return false
	}
	u, err := uuid.Parse(s)
	return err == nil && u.String() == s
}

// Bool: true or false.
func Bool(v any) bool { _, ok := v.(bool); return ok }

// OneOf: a string from the set.
func OneOf(set ...string) Check {
	m := make(map[string]bool, len(set))
	for _, s := range set {
		m[s] = true
	}
	return func(v any) bool {
		s, ok := v.(string)
		return ok && m[s]
	}
}

// Pattern: a string matching re (which must be anchored and bounded).
func Pattern(re *regexp.Regexp) Check {
	return func(v any) bool {
		s, ok := v.(string)
		return ok && re.MatchString(s)
	}
}

// Int: a whole number from lo to hi.
func Int(lo, hi float64) Check {
	return func(v any) bool {
		n, ok := v.(float64)
		return ok && n >= lo && n <= hi && n == math.Trunc(n)
	}
}

// Nullable: null, or a value c accepts.
func Nullable(c Check) Check { return func(v any) bool { return v == nil || c(v) } }

// List: an array of at most max values, each accepted by c.
func List(max int, c Check) Check {
	return func(v any) bool {
		l, ok := v.([]any)
		if !ok || len(l) > max {
			return false
		}
		for _, e := range l {
			if !c(e) {
				return false
			}
		}
		return true
	}
}

// StringMap: an object of at most max entries, keys matching key and
// values accepted by c.
func StringMap(max int, key *regexp.Regexp, c Check) Check {
	return func(v any) bool {
		m, ok := v.(map[string]any)
		if !ok || len(m) > max {
			return false
		}
		for k, e := range m {
			if !key.MatchString(k) || !c(e) {
				return false
			}
		}
		return true
	}
}

// Object: an object whose keys are all in fields, each value accepted by
// its check. None is required.
func Object(fields map[string]Check) Check {
	return func(v any) bool {
		m, ok := v.(map[string]any)
		if !ok {
			return false
		}
		for k, e := range m {
			c, known := fields[k]
			if !known || !c(e) {
				return false
			}
		}
		return true
	}
}

// Instant: an RFC 3339 time with its zone, as the audit filters carry it.
func Instant(v any) bool {
	s, ok := v.(string)
	if !ok || !instantPattern.MatchString(s) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, s)
	return err == nil
}

// RejectReasonCodes are the codes a correction is rejected with (spec §4.2).
var RejectReasonCodes = []string{"not_supported", "needs_rewording", "unsafe", "out_of_scope"}

const maxCount = 1 << 16

var (
	// Ids and words of a fixed alphabet: request keys, jtis, body hashes,
	// message ids, services and operations as core names them.
	tokenPattern     = regexp.MustCompile(`^[A-Za-z0-9_.:+/=@-]{1,128}$`)
	operationPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}\.[a-z][a-z0-9_]{0,63}$`)
	servicePattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	codePattern      = regexp.MustCompile(`^[a-z][a-z_]{0,47}$`)
	// A terms version as POST /auth/terms accepts it (Plan 2): at most 64
	// characters with no control characters.
	termsVersion = regexp.MustCompile(`^[^\x00-\x1f\x7f]{1,64}$`)
	// An instant with its zone, never a local time (the audit filters).
	instantPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T([01]\d|2[0-3]):[0-5]\d:[0-5]\d(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$`)
	// An audit event id as core sends it: the entry's sequence number.
	eventIDPattern = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
	// checksumPattern is an export's SHA-256, lowercase hex.
	checksumPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
	// intelligence's facts, as intel/factschema.go checks them first.
	chunkIDPattern   = regexp.MustCompile(`^[A-Za-z0-9#_.:-]{1,128}$`)
	modelNamePattern = regexp.MustCompile(`^[A-Za-z0-9_.:/-]{1,64}$`)
	// A version with no '#', or a pinned model's
	// "<name>@<version>#<12 hex>" (intel's pinnedModelVersion, the same form).
	modelVersionPattern = regexp.MustCompile(`^(?:[A-Za-z0-9_.:/@+-]{1,128}|[a-z0-9][a-z0-9-]{1,62}@(?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8})#[0-9a-f]{12})$`)
	factEntityPattern   = regexp.MustCompile(`^[a-z0-9_.]{0,64}$`)
	factEntityIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,128}$`)
	// A model policy's agreement reference (00018's CHECK): AGR-YYYY-NNNN,
	// DPA-YYYY-NNNN or DEMO-SYNTHETIC, never a word, a name or a pseudonym.
	agreementRefPattern = regexp.MustCompile(`^(DEMO-SYNTHETIC|(AGR|DPA)-[0-9]{4}-[0-9]{2,8})$`)
	// A reference library's name and version (00040's CHECKs).
	reflibNamePattern    = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)
	reflibVersionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
	// A clarification catalogue code and an escalation guard rule id
	// (interactive consultations, migration 00069's shapes).
	clarifyCodePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,40}$`)
	guardRulePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
)

func fields(kv ...any) map[string]Check {
	m := map[string]Check{}
	for i := 0; i < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1].(Check)
	}
	return m
}

func init() {
	count := Check(Int(0, maxCount))
	errorCode := func() Check {
		var codes []string
		for _, c := range authz.ErrorCodes() {
			codes = append(codes, c.Code)
		}
		return OneOf(codes...)
	}()
	token, operation, service, code := Pattern(tokenPattern), Pattern(operationPattern), Pattern(servicePattern), Pattern(codePattern)
	id := Check(UUID)
	b := Check(Bool)

	// Plan 2: sign-in, sessions, two-step, password, terms (internal/auth).
	Register("auth.logout", Schema{})
	Register("auth.session.revoked", Schema{Fields: fields("reason", OneOf("password_changed"))})
	Register("auth.login.locked", Schema{Fields: fields("reason", OneOf("locked")), Required: []string{"reason"}})
	Register("auth.login.ceiling", Schema{Fields: fields("outcome", OneOf("device", "locked")), Required: []string{"outcome"}})
	Register("auth.login.failed", Schema{Fields: fields("reason", OneOf("bad_credentials", "not_platform", "platform_account")),
		Required: []string{"reason"}})
	Register("auth.login.succeeded", Schema{Fields: fields(
		"mfa_required", b, "mfa", b, "amr", List(4, OneOf("pwd", "otp", "backup", "device")))})
	Register("auth.refresh.reuse", Schema{Fields: fields("revoked", b), Required: []string{"revoked"}})
	Register("auth.terms.accepted", Schema{Fields: fields("version", Pattern(termsVersion)), Required: []string{"version"}})
	Register("auth.password.failed", Schema{Fields: fields("reason", OneOf("locked", "bad_current", "weak")), Required: []string{"reason"}})
	Register("auth.password.changed", Schema{Fields: fields("sessions_revoked", count), Required: []string{"sessions_revoked"}})
	// An invite's or a reset's link redeemed (POST /auth/password/reset).
	Register("auth.password.reset", Schema{Fields: fields("purpose", OneOf("invite", "password_reset"), "sessions_revoked", count),
		Required: []string{"purpose", "sessions_revoked"}})
	Register("auth.mfa.locked", Schema{Fields: fields("reason", OneOf("token_attempts", "account_attempts")), Required: []string{"reason"}})
	Register("auth.mfa.failed", Schema{Fields: fields("method", OneOf("token_mismatch", "otp", "backup", "none", "step_up", "replace")),
		Required: []string{"method"}})
	Register("auth.mfa.verified", Schema{Fields: fields("method", OneOf("otp"), "confirmed", b)})
	// One renewable backup code: a use replaces it, so left is 1 and
	// renewed true (rows from before the rule have left only).
	Register("auth.mfa.backup_used", Schema{Fields: fields("left", Int(0, 100), "renewed", b), Required: []string{"left", "renewed"}})
	Register("auth.mfa.enrolled", Schema{Fields: fields("confirmed", b), Required: []string{"confirmed"}})
	Register("auth.mfa.codes_regenerated", Schema{Fields: fields("count", Int(0, 100)), Required: []string{"count"}})
	Register("auth.device.trusted", Schema{Fields: fields("days", Int(0, 366)), Required: []string{"days"}})
	// Moving two-step to a new authenticator app (POST /auth/mfa/replace,
	// then /auth/mfa/replace/confirm): how the start's step-up was proven,
	// and how many trusted devices the confirm removed.
	Register("auth.mfa.replace_started", Schema{Fields: fields("method", OneOf("otp", "backup")), Required: []string{"method"}})
	Register("auth.mfa.replaced", Schema{Fields: fields("trusted_devices_revoked", count), Required: []string{"trusted_devices_revoked"}})

	// Plan 2: the provisioning CLI (internal/account).
	// via platform: POST /platform/hospitals (migration 00059).
	Register("hospital.created", Schema{Fields: fields("via", OneOf("cli", "platform")), Required: []string{"via"}})
	// PATCH /platform/hospitals/{id} (00059): which details changed, never
	// their values.
	Register("hospital.updated", Schema{Fields: fields("hospital_id", id,
		"fields", List(5, OneOf("name", "short_code", "country", "time_zone", "email_domains")),
		"via", OneOf("platform")), Required: []string{"hospital_id", "fields", "via"}})
	// POST /platform/hospitals/{id}/deactivate and /reactivate (00060): the
	// reason's code, the status left and restored, and how many sessions
	// the deactivation ended; never the note or the reactivation's reason.
	Register("hospital.deactivated", Schema{Fields: fields("hospital_id", id,
		"reason", OneOf("contract_ended", "security_concern", "hospital_request", "other"),
		"from", OneOf("active", "setup_incomplete"), "sessions_revoked", count),
		Required: []string{"hospital_id", "reason", "from", "sessions_revoked"}})
	Register("hospital.reactivated", Schema{Fields: fields("hospital_id", id, "to", OneOf("active", "setup_incomplete")),
		Required: []string{"hospital_id", "to"}})
	// POST /platform/hospitals/{id}/release-accounts and core hospitals
	// release-accounts (00064): how many of a deactivated hospital's
	// accounts were removed (each has its own staff.removed) and how many
	// sessions that ended; never an email or a name.
	Register("hospital.accounts_released", Schema{Fields: fields("hospital_id", id,
		"accounts_released", count, "sessions_revoked", count, "via", OneOf("platform", "cli")),
		Required: []string{"hospital_id", "accounts_released", "sessions_revoked", "via"}})
	// via cli: core hospitals activate (00010), with the hospital set and
	// no actor. via platform: POST /platform/hospitals/{id}/activate
	// (00066), with an actor and the hospital in the payload.
	Register("hospital.activated", Schema{Fields: fields("via", OneOf("cli", "platform"), "from", OneOf("setup_incomplete"),
		"hospital_id", id), Required: []string{"via", "from"}})
	Register("user.created", Schema{Fields: fields("via", OneOf("cli")), Required: []string{"via"}})

	// Cloud model providers (plan 2026-11-06 Task 2, design §5.3): a
	// hospital's model policy set by a platform admin (as mhai_platform)
	// or the CLI twin (as mhai_provision). The row has no hospital (a
	// platform action); the hospital is in the payload. The agreement
	// reference has the id shape and is absent when none was given.
	// The reference is present exactly when a provider is (off clears it).
	provider := OneOf("none", "openai", "anthropic", "xai", "gemini")
	agreementRef := func(v any) bool {
		s, ok := v.(string)
		return ok && agreementRefPattern.MatchString(s) && !pseudonymS.MatchString(s)
	}
	Register("hospital.model_policy_changed", Schema{Fields: fields(
		"hospital_id", id, "provider", provider, "previous", provider,
		"agreement_ref", Check(agreementRef),
		"monthly_token_budget", Int(1, 1000000000),
		"via", OneOf("platform", "cli"),
		// Our own model on the GPU (00055): the switch after and before
		// the change. Absent on entries written before 00055.
		"own_model", Check(Bool), "previous_own_model", Check(Bool)),
		Required: []string{"hospital_id", "provider", "previous", "monthly_token_budget", "via"},
		// A reference exactly when a provider is set; the own model never
		// on with a provider.
		Holds: func(p map[string]any) bool {
			_, hasRef := p["agreement_ref"]
			return hasRef == (p["provider"] != "none") && (p["own_model"] != true || p["provider"] == "none")
		}})

	// EMR connections (EMR design §12.6, plan Task 11): ids, the type, the
	// keys that changed (never a value), closed outcome codes and bools.
	// The platform writes them with no hospital column (00020's
	// platform_append); the hospital is the payload's id.
	emrConn := fields("hospital_id", id, "connection_id", id)
	withConn := func(kv ...any) map[string]Check {
		m := fields(kv...)
		for k, c := range emrConn {
			m[k] = c
		}
		return m
	}
	connReq := []string{"hospital_id", "connection_id"}
	Register("emr.connection_added", Schema{Fields: withConn("type", OneOf(emrTypeIDs()...)),
		Required: append(slices.Clone(connReq), "type")})
	Register("emr.connection_changed", Schema{Fields: withConn("fields_changed", List(40, OneOf(EMRConnectionKeys()...)),
		"credentials_replaced", Check(Bool), "credentials_wiped", Check(Bool)),
		Required: append(slices.Clone(connReq), "fields_changed", "credentials_replaced", "credentials_wiped")})
	Register("emr.connection_switched_on", Schema{Fields: withConn(), Required: connReq})
	Register("emr.connection_switched_off", Schema{Fields: withConn(), Required: connReq})
	Register("emr.connection_tested", Schema{Fields: withConn("outcome", OneOf(emrtypes.Codes...)),
		Required: append(slices.Clone(connReq), "outcome")})
	Register("emr.source_resumed", Schema{Fields: withConn("reason", OneOf("platform_resume")),
		Required: append(slices.Clone(connReq), "reason")})
	// Core's finding consumer records a breaker trip (EMR plan Task 37),
	// with its hospital on the row as well.
	Register("emr.source_paused", Schema{Fields: withConn("reason", OneOf("breaker_tripped")),
		Required: append(slices.Clone(connReq), "reason")})

	// A hospital's EMR rule set switched by a platform admin (EMR plan Task
	// 30; design §11.5): the version activated or "shadow", the one it
	// replaced, and the rule set file's SHA-256 (hex) when one is
	// activated (ApplyRuleSet writes it exactly then). No hospital column
	// (a platform action).
	ruleSetVersion := Pattern(regexp.MustCompile(`^(shadow|[a-z0-9][a-z0-9-]{0,62})$`))
	Register("emr.rule_set_switched", Schema{Fields: fields(
		"hospital_id", id, "version", ruleSetVersion, "previous", ruleSetVersion,
		"sha256", Pattern(regexp.MustCompile(`^[0-9a-f]{64}$`)), "via", OneOf("platform")),
		Required: []string{"hospital_id", "version", "previous", "via"}})

	// The EMR patient index (EMR design §10.2, §10.6, §12.6; plan Task 16,
	// written by Task 34's routes): ids, closed reason codes and counts;
	// never a name, an MRN or a source id. The gateway writes them with its
	// hospital.
	Register("emr.patients_merged", Schema{Fields: fields("match_id", id, "merge_id", id, "kept_patient_id", id,
		"merged_patient_id", id), Required: []string{"match_id", "merge_id", "kept_patient_id", "merged_patient_id"}})
	Register("emr.patient_match_rejected", Schema{Fields: fields("match_id", id), Required: []string{"match_id"}})
	Register("emr.patient_excluded", Schema{Fields: fields("patient_id", id,
		"reason", OneOf("objection", "hospital_policy", "other"), "via", OneOf("route", "cli"),
		"observations", count, "medications", count, "encounters", count, "raw_records", count, "matches", count,
		"alerts", count, "findings", count, "request_id", id, "held", Check(Bool)),
		Required: []string{"patient_id", "reason", "via", "observations", "medications", "encounters", "raw_records", "matches"}})
	// The exclusion purge and legal holds (EMR design §10.6, §14.2; plan
	// Tasks 39-40, migration 00032): ids, counts and closed codes. The
	// route and the operator CLI write them with the exclusion; core's
	// maintenance loop writes them with its hospital and no actor.
	purgeVia := OneOf("route", "cli", "loop")
	Register("emr.exclusion_purged", Schema{Fields: fields("request_id", id, "patient_id", id, "via", purgeVia,
		"observations", count, "medications", count, "encounters", count, "raw_records", count, "matches", count,
		"findings", count, "alerts", count),
		Required: []string{"request_id", "patient_id", "via", "observations", "medications", "encounters", "raw_records",
			"matches", "findings", "alerts"}})
	Register("emr.exclusion_purge_held", Schema{Fields: fields("request_id", id, "patient_id", id, "via", purgeVia),
		Required: []string{"request_id", "patient_id", "via"}})
	Register("emr.exclusion_purge_released", Schema{Fields: fields("request_ids", List(500, id), "count", count),
		Required: []string{"request_ids", "count"}})
	Register("emr.retention_swept", Schema{Fields: fields("raw_payloads", count, "findings", count, "observations", count,
		"medications", count, "encounters", count, "raw_records", count, "alert_patients", count, "alerts", count,
		"consumed", count, "patients", count),
		Required: []string{"raw_payloads", "findings", "observations", "medications", "encounters", "raw_records",
			"alert_patients", "alerts", "consumed", "patients"}})
	// The cloud reservation reaper (00047): one stale reservation settled
	// as fully used, by core's loop with its hospital and no actor. Its id,
	// month, tokens and age; nothing about the question or a person.
	Register("cloud.reservation_reaped", Schema{Fields: fields("reservation_id", id,
		"month", Pattern(regexp.MustCompile(`^[0-9]{4}-(0[1-9]|1[0-2])$`)), "reserved_tokens", count, "age_minutes", count),
		Required: []string{"reservation_id", "month", "reserved_tokens", "age_minutes"}})
	// Legal holds: the CLI's (00032: the hold and via cli) and the platform
	// app's (00037: the hold, its hospital and a reason code or the lift
	// request's id, no via; the row has no hospital, as every platform
	// action). Never a name, a note or a reference.
	holdReason := OneOf("court_case", "regulator", "complaint", "investigation", "other")
	Register("legal_hold.placed", Schema{Fields: fields("hold_id", id, "via", OneOf("cli"), "hospital_id", id, "reason", holdReason),
		Shapes: []Shape{{Keys: []string{"hold_id", "via"}, Required: []string{"hold_id", "via"}},
			{Keys: []string{"hold_id", "hospital_id", "reason"}, Required: []string{"hold_id", "hospital_id", "reason"}}}})
	Register("legal_hold.lifted", Schema{Fields: fields("hold_id", id, "via", OneOf("cli"), "hospital_id", id, "lift_id", id),
		Shapes: []Shape{{Keys: []string{"hold_id", "via"}, Required: []string{"hold_id", "via"}},
			{Keys: []string{"hold_id", "hospital_id", "lift_id"}, Required: []string{"hold_id", "hospital_id", "lift_id"}}}})
	Register("legal_hold.lift_requested", Schema{Fields: fields("hold_id", id, "hospital_id", id, "lift_id", id,
		"reason", OneOf("case_closed", "withdrawn", "mistake", "other")),
		Required: []string{"hold_id", "hospital_id", "lift_id", "reason"}})
	Register("legal_hold.lift_cancelled", Schema{Fields: fields("hold_id", id, "hospital_id", id, "lift_id", id),
		Required: []string{"hold_id", "hospital_id", "lift_id"}})
	// The platform team and the analytics e-mail setting (00037): ids and
	// codes only, never a name or an email.
	teamRole := OneOf("platform_admin", "auditor")
	Register("platform.team_role_changed", Schema{Fields: fields("user_id", id, "role", teamRole, "previous", teamRole),
		Required: []string{"user_id", "role", "previous"}})
	Register("platform.team_member_removed", Schema{Fields: fields("user_id", id, "role", teamRole),
		Required: []string{"user_id", "role"}})
	emailMode := OneOf("off", "critical", "critical_and_digest")
	Register("platform.analytics_email_changed", Schema{Fields: fields("mode", emailMode, "previous", emailMode),
		Required: []string{"mode", "previous"}})
	// Platform settings and team invites (00062): the record type, the
	// periods in days and ids; never a reason, a name or an email.
	retentionType := OneOf("records", "documents", "pending_corrections", "audit_log")
	period := Int(1, 36500)
	Register("platform.retention_changed", Schema{Fields: fields("type", retentionType, "from", period, "to", period),
		Required: []string{"type", "from", "to"}})
	for _, a := range []string{"platform.setting_change_requested", "platform.setting_change_approved",
		"platform.setting_change_cancelled", "platform.setting_change_lapsed"} {
		Register(a, Schema{Fields: fields("request_id", id, "type", retentionType, "from", period, "to", period),
			Required: []string{"request_id", "type", "from", "to"}})
	}
	Register("platform.clean_up_paused", Schema{Fields: fields()})
	Register("platform.clean_up_resumed", Schema{Fields: fields()})
	Register("platform.feedback_buffer_cleared", Schema{Fields: fields("reset_id", id, "cleared", count),
		Required: []string{"reset_id", "cleared"}})
	// The platform retention sweep (00063): one row per hospital, type and
	// pass that found anything, counts and codes only (never a row id).
	Register("platform.retention_swept", Schema{Fields: fields("mode", OneOf("report", "delete"), "type", retentionType,
		"days", period, "held", Check(Bool), "paused", Check(Bool), "excluded", Check(Bool), "due", count, "deleted", count,
		"kept_for_holds", count, "kept_referenced", count),
		Required: []string{"mode", "type", "days", "held", "paused", "excluded", "due", "deleted", "kept_for_holds",
			"kept_referenced"}})
	// The 24-hour question text purge (00071): one row per hospital and
	// pass that purged anything, counts only (never a row id or text).
	Register("platform.question_text_purged", Schema{Fields: fields("ttl_hours", Int(1, 24), "purged", count,
		"corrections_purged", count, "kept_pending_review", count, "kept_in_flight", count),
		Required: []string{"ttl_hours", "purged", "corrections_purged", "kept_pending_review", "kept_in_flight"}})
	Register("platform.team_invited", Schema{Fields: fields("user_id", id, "role", teamRole),
		Required: []string{"user_id", "role"}})
	removed := fields("via", OneOf("cli"))
	for _, k := range HospitalDataRemovedKeys {
		removed[k] = count
	}
	Register("emr.hospital_data_removed", Schema{Fields: removed, Required: []string{"via"}})
	// A hospital admin read the possible duplicates (the cards carry names
	// and MRNs): the match ids served, at most a page.
	Register("emr.patient_matches_read", Schema{Fields: fields("match_ids", List(100, id)), Required: []string{"match_ids"}})
	// A clinician's patient lookup by MRN (POST /patients/lookup, migration
	// 00039): every lookup. A hit names the patient found (patient_id); an
	// MRN of two active patients names both (patient_ids), since the 409
	// tells the caller the MRN exists; a miss says so (result). Never the
	// MRN typed or a name. Past a limit, one flagged entry per clinician
	// and hospital day, naming the limit.
	Register("patients.lookup", Schema{Fields: fields("result", OneOf("miss"), "patient_id", id, "patient_ids", List(2, id)),
		Shapes: []Shape{{Keys: []string{"patient_id"}, Required: []string{"patient_id"}},
			{Keys: []string{"patient_ids"}, Required: []string{"patient_ids"}},
			{Keys: []string{"result"}, Required: []string{"result"}}}})
	Register("patients.lookup_limit_reached", Schema{Fields: fields("window", OneOf("minute", "day", "hospital_day")),
		Required: []string{"window"}})

	// Alerts (EMR design §12.5, §12.6; plan Tasks 31-34): ids, closed codes,
	// counts and bools; never a name, an MRN, a value or the dismissal note.
	// The settings saves carry counts only (A21).
	Register("alert_settings.units_changed", Schema{Fields: fields("covered", count, "units", count),
		Required: []string{"covered", "units"}})
	Register("alert_settings.rules_changed", Schema{Fields: fields("levels_changed", count),
		Required: []string{"levels_changed"}})
	Register("alert_settings.recipients_changed", Schema{Fields: fields("recipients", count, "queue", Check(Bool),
		"requeued", count), Required: []string{"recipients", "queue", "requeued"}})
	Register("alert.acknowledged", Schema{Fields: fields("alert_id", id), Required: []string{"alert_id"}})
	Register("alert.dismissed", Schema{Fields: fields("alert_id", id,
		"reason", OneOf("not_relevant", "already_known", "wrong_patient", "other")), Required: []string{"alert_id", "reason"}})
	Register("alert.withdrawn", Schema{Fields: fields("alert_id", id,
		"reason", OneOf("source_amended", "source_retracted", "excluded")), Required: []string{"alert_id", "reason"}})
	// Core's finding consumer (EMR plan Tasks 35-37, migration 00031):
	// with the hospital and no actor. An alert raised names its routing by
	// counts; one updated says whether by an amended result or a new hit
	// on the same rule and analyte; a finding not raised gives its reason.
	severity := OneOf("critical", "urgent", "info")
	Register("alert.raised", Schema{Fields: fields("alert_id", id, "finding_id", id,
		"rule_set_version", Pattern(regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)),
		"rule_id", Pattern(regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)),
		"category", OneOf("blood_chemistry", "blood_count", "kidney_function", "blood_gases_lactate", "heart_markers",
			"blood_sugar", "vital_signs", "infection_markers"),
		"severity", severity, "routed_queue", Check(Bool), "routed_named", count, "grouped", Check(Bool)),
		Required: []string{"alert_id", "finding_id", "rule_set_version", "rule_id", "category", "severity", "routed_queue",
			"routed_named", "grouped"}})
	Register("alert.updated", Schema{Fields: fields("alert_id", id, "finding_id", id, "severity", severity,
		"change", OneOf("amended", "new_hit", "regrouped")), Required: []string{"alert_id", "finding_id", "severity", "change"}})
	Register("alert.not_raised", Schema{Fields: fields("finding_id", id,
		"reason", OneOf("unit_not_covered", "level_off", "null_mrn", "hospital_inactive", "no_connection", "already_open",
			"already_handled", "patient_excluded")), Required: []string{"finding_id", "reason"}})
	// Written by 00029's definers through the outbox (the drainer checks
	// it); a payload that doesn't fit is replaced by payload_refused.
	Register("alert.requeued", Schema{Fields: fields("alert_ids", List(500, id),
		"reason", OneOf("user_deactivated", "role_removed", "recipient_removed"), "payload_refused", Check(Bool)),
		Shapes: []Shape{{Keys: []string{"alert_ids", "reason"}, Required: []string{"alert_ids", "reason"}},
			{Keys: []string{"payload_refused"}, Required: []string{"payload_refused"}}}})
	// A list page served (design §12.6): the ids served (at most the page
	// limit) and the filters by code; the source label is free text, so
	// only whether one was given.
	Register("alerts.read", Schema{Fields: fields("alert_ids", List(100, id),
		"status", OneOf("new", "handled", "dismissed"), "severity", OneOf("critical", "urgent", "info"),
		"sent_to", OneOf("you", "queue"), "source", Check(Bool), "page", Check(Bool)),
		Required: []string{"alert_ids", "source", "page"}})
	Register("notification_settings.changed", Schema{Fields: fields("alert_popups", Check(Bool),
		"correction_popups", Check(Bool)), Required: []string{"alert_popups", "correction_popups"}})

	// Plan 7c-3: a platform admin follows a change up, edits the note or
	// undoes it (spec §7.4). Ids and whether there is a note only: the note
	// itself never reaches the log (A15).
	Register("analytics.followed_up", Schema{Fields: fields("change_id", id, "has_note", Check(Bool)),
		Required: []string{"change_id", "has_note"}})
	Register("analytics.follow_up_edited", Schema{Fields: fields("change_id", id), Required: []string{"change_id"}})
	Register("analytics.follow_up_undone", Schema{Fields: fields("change_id", id), Required: []string{"change_id"}})

	// Patient Analysis (analysis plan Task 4): the provisioning CLI raises
	// a switch for the synthetic demo only, and lowers one. The row has no
	// hospital and no actor; the payload names the hospital for a
	// hospital's switch and nothing for the global one.
	Register("analysis.switch_raised", Schema{Fields: fields("hospital_id", id, "via", OneOf("cli"), "refs", OneOf("demo")),
		Required: []string{"via", "refs"}})
	// A hospital made before hospitals.is_demo, marked as the demo once
	// (core hospitals mark-demo); the hospital is the row's entity.
	Register("hospital.marked_demo", Schema{Fields: fields("via", OneOf("cli")), Required: []string{"via"}})
	// The public demo's seed (core demo seed, demo host only): the demo
	// hospital is the row's entity; counts of accounts created and reset.
	Register("demo.seeded", Schema{Fields: fields("via", OneOf("cli"), "created", count, "reset", count),
		Required: []string{"via", "created", "reset"}})
	// The public demo's scheduled reset (core demo reset, demo host only):
	// counts of what visitors made in the demo hospital and was removed, the
	// accounts they added and were deactivated, what was kept in flight,
	// and the sample accounts' sign-in counters cleared. Counts only.
	Register("demo.reset", Schema{Fields: fields("via", OneOf("cli"), "consultations", count, "feedback", count,
		"jobs", count, "deactivated", count, "in_flight", count, "counters", count),
		Required: []string{"via", "consultations", "feedback", "jobs", "deactivated", "in_flight", "counters"}})
	// The shared reference library (core reference-library load, 00056):
	// the library loaded, its digest and row count, and the version it
	// replaced (null for the first). Reference metadata only: no hospital,
	// no actor, no row text.
	Register("reference_library.loaded", Schema{Fields: fields("via", OneOf("cli"),
		"name", Check(Pattern(reflibNamePattern)), "version", Check(Pattern(reflibVersionPattern)),
		"sha256", Check(Pattern(checksumPattern)), "rows", count,
		"replaced", Check(Nullable(Pattern(reflibVersionPattern)))),
		Required: []string{"via", "name", "version", "sha256", "rows", "replaced"}})
	// Patient Analysis reads (analysis backend design D7; plan Task 10):
	// the view, the period and the filters' codes and opaque ids, once per
	// session, filter set and period; and the day a person passes 100
	// distinct filter sets. Never a count from a body, never free text.
	Register("analysis.viewed", Schema{Fields: fields(
		"view", OneOf("prevalence", "affected", "co-occurring", "findings", "quality"),
		"period", Pattern(analysisPeriod),
		"filters", StringMap(2, analysisFilterKey, Pattern(analysisFilterValue))),
		Required: []string{"view", "period", "filters"}})
	Register("analysis.unusual_querying", Schema{Fields: fields("filter_sets", Int(101, 1e6)), Required: []string{"filter_sets"}})
	Register("analysis.switch_lowered", Schema{Fields: fields("hospital_id", id, "via", OneOf("cli")),
		Required: []string{"via"}})
	// Patient Analysis drill-down (plan Tasks 13-14): a de-identified list
	// (the list is the entity; its source view, period and filter codes,
	// the matched count, which is the shown cell's, and the rows sent;
	// never a pid or a subject); a list limit or the patient cap that
	// refused one (flagged, once a day); and a platform reveal of a list's
	// pids (the entry revealed is the entity; how many were sent back).
	Register("analysis.patients_viewed", Schema{Fields: fields(
		"view", OneOf("affected", "co-occurring", "findings"),
		"period", Pattern(analysisPeriod),
		"filters", StringMap(2, analysisDrillFilterKey, Pattern(analysisFilterValue)),
		"patient_count", Check(Int(5, 1e7)), "rows", Check(Int(1, 200))),
		Required: []string{"view", "period", "filters", "patient_count", "rows"}})
	Register("analysis.list_limit_reached", Schema{Fields: fields("window", OneOf("minute", "day")), Required: []string{"window"}})
	Register("analysis.patient_cap_reached", Schema{Fields: fields("cap", Check(Int(1, 300))), Required: []string{"cap"}})
	Register("audit.patients_viewed", Schema{Fields: fields("rows", Check(Int(0, 200))), Required: []string{"rows"}})
	// Named access (plan Task 22, migration 00042): a named list or a
	// replay of one (the list is the entity; the de-identified list's facts,
	// the purpose code, the replay's number, 0 for the list itself, and the
	// letter that covered the person). Never a name, an MRN, a pid or the
	// note. A list or replay that failed at the identity call (flagged; the
	// letter only), and a person's named-view limit reached (flagged; once a
	// day). 00042 refuses to commit a named list or a replay without its entry.
	Register("analysis.named_viewed", Schema{Fields: fields(
		"view", OneOf("affected", "co-occurring", "findings"),
		"period", Pattern(analysisPeriod),
		"filters", StringMap(2, analysisDrillFilterKey, Pattern(analysisFilterValue)),
		"patient_count", Check(Int(5, 1e7)), "rows", Check(Int(1, 200)),
		"purpose", OneOf("clinical_follow_up", "quality_improvement", "audit", "other"),
		"replays", Check(Int(0, 1000)), "clearance_id", id),
		Required: []string{"view", "period", "filters", "patient_count", "rows", "purpose", "replays", "clearance_id"}})
	Register("analysis.named_view_failed", Schema{Fields: fields("clearance_id", id), Required: []string{"clearance_id"}})
	Register("analysis.named_limit_reached", Schema{Fields: fields("limit", Check(Int(1, 5))), Required: []string{"limit"}})
	// The analyst grant (plan Tasks 15-16, migration 00030): the person is
	// the row's entity (user) and is named by display name at read time
	// only; the payload is the database's change id, the channel and, for
	// a removal, why. 00030 refuses to commit a change without its entry.
	Register("analyst.granted", Schema{Fields: fields("change_id", id, "via", OneOf("app", "cli")),
		Required: []string{"change_id", "via"}})
	Register("analyst.removed", Schema{Fields: fields("change_id", id, "via", OneOf("app", "cli"),
		"reason", OneOf("removed", "clinician_removed")), Required: []string{"change_id", "via", "reason"}})
	// The hospital admin's staff and settings routes (internal/hospital,
	// migration 00035): the person is the row's entity (user), named at
	// read time only; payloads are role codes, field names, counts and
	// flags, never a name, an email or a specialty. The analyst role is
	// audited by analyst.granted and analyst.removed alone.
	clinicalRole := OneOf("clinician", "hospital_admin")
	Register("staff.roles_changed", Schema{Fields: fields("added", List(2, clinicalRole), "removed", List(2, clinicalRole),
		"self", b), Required: []string{"added", "removed", "self"}})
	Register("staff.specialty_changed", Schema{})
	Register("staff.deactivated", Schema{Fields: fields("sessions_revoked", count), Required: []string{"sessions_revoked"}})
	Register("staff.reactivated", Schema{})
	// The account and review actions (migration 00049): ids and counts
	// only; the outbox (message_outbox) holds that a message is due.
	Register("staff.removed", Schema{Fields: fields("sessions_revoked", count), Required: []string{"sessions_revoked"}})
	Register("staff.mfa_reset", Schema{Fields: fields("sessions_revoked", count), Required: []string{"sessions_revoked"}})
	Register("staff.mfa_reminded", Schema{})
	Register("correction.reviewer_assigned", Schema{Fields: fields("assignee", id)})
	Register("staff.invited", Schema{Fields: fields("roles", List(2, clinicalRole)), Required: []string{"roles"}})
	Register("staff.invite_resent", Schema{})
	// Addresses an invite skipped because they are in use outside the
	// hospital (or by a platform account): a count, never an address.
	Register("staff.invite_unavailable", Schema{Fields: fields("count", count), Required: []string{"count"}})
	Register("staff.password_reset_sent", Schema{Fields: fields("sessions_revoked", count), Required: []string{"sessions_revoked"}})
	Register("correction.reviewers_reminded", Schema{Fields: fields("recipients", count), Required: []string{"recipients"}})
	// Interactive consultation limits (owner, 2 Dec 2026): the field names
	// as before, and each changed limit's old and new value (integers).
	icLimit := Object(fields("old", Int(0, 100), "new", Int(0, 100)))
	icLimits := Object(fields("follow_ups", icLimit, "clarify_rounds", icLimit, "clarify_items", icLimit,
		"open_hours", icLimit, "turns_per_hour", icLimit))
	icCeiling := Object(fields("old", Nullable(Int(0, 100)), "new", Nullable(Int(0, 100))))
	icCeilings := Object(fields("follow_ups", icCeiling, "clarify_rounds", icCeiling, "clarify_items", icCeiling,
		"open_hours", icCeiling, "turns_per_hour", icCeiling))
	icPositions := OneOf("off", "shadow", "clarify", "clarify_and_follow_ups")
	Register("hospital_settings.changed", Schema{Fields: fields(
		"fields", List(9, OneOf("review_overdue_hours", "require_mfa_for_clinicians", "idle_timeout_minutes", "allow_trust_device",
			"interactive_follow_ups", "interactive_clarify_rounds", "interactive_clarify_items", "interactive_open_hours",
			"interactive_turns_per_hour")),
		"loosened", b, "interactive_limits", icLimits), Required: []string{"fields", "loosened"}})
	// A hospital's interactive consultations position, limits or ceilings
	// changed: by a platform admin (via platform), or switched off by a
	// hospital admin (via hospital_off). Old and new values only.
	Register("hospital.interactive_changed", Schema{Fields: fields(
		"hospital_id", id,
		"position", Object(fields("old", icPositions, "new", icPositions)),
		"limits", icLimits, "ceilings", icCeilings,
		"raised", b, "via", OneOf("platform", "hospital_off")),
		Required: []string{"hospital_id", "raised", "via"}})
	// Paste your clinical notes (design 2026-12-08 §8.3, migration 00070):
	// a hospital's switch changed, by a platform admin (via platform: on
	// with a step-up code, or off) or switched off by a hospital admin (via
	// hospital_off). Old and new values only.
	notesInput := OneOf("off", "parser")
	Register("hospital.notes_input_changed", Schema{Fields: fields(
		"hospital_id", id, "old", notesInput, "new", notesInput, "via", OneOf("platform", "hospital_off")),
		Required: []string{"hospital_id", "old", "new", "via"}})
	// One clinician's POST /notes/extract: counts and a closed outcome
	// only. Never the notes, a span, a value or an abbreviation.
	Register("notes.extracted", Schema{Fields: fields(
		"chars", Int(0, 6000), "fields_found", Int(0, 12), "not_found", Int(0, 12), "unread", Int(0, 30),
		"ambiguous", Int(0, 30), "outcome", OneOf("ok", "unavailable", "rate_limited")),
		Required: []string{"chars", "outcome"}})

	// Clearance letters, hospital side (analysis plan Tasks 18-20,
	// migration 00038): the letter is the row's entity; the payload is the
	// database's event id and codes. Never a note, a signer, a file name or
	// an email. 00038 refuses to commit a letter change without its entry.
	Register("clearance.uploaded", Schema{Fields: fields("event_id", id), Required: []string{"event_id"}})
	Register("clearance.ready", Schema{Fields: fields("event_id", id, "pages", Check(Int(1, 20))),
		Required: []string{"event_id", "pages"}})
	Register("clearance.refused", Schema{Fields: fields("event_id", id, "reason", OneOf("file_type", "file_too_large",
		"too_many_pages", "password_protected", "unreadable", "failed_safety_check")), Required: []string{"event_id", "reason"}})
	Register("clearance.verified", Schema{Fields: fields("event_id", id), Required: []string{"event_id"}})
	Register("clearance.rejected", Schema{Fields: fields("event_id", id, "reason", OneOf("wrong_people", "end_date_mismatch",
		"not_leadership", "unreadable", "other")), Required: []string{"event_id", "reason"}})
	Register("clearance.narrowed", Schema{Fields: fields("event_id", id, "person", id, "reason", OneOf("person_left",
		"no_longer_needed", "uploaded_in_error", "other")), Required: []string{"event_id", "person", "reason"}})
	Register("clearance.revoked", Schema{Fields: fields("event_id", id, "side", OneOf("hospital", "platform"),
		"reason", OneOf("no_longer_needed", "person_left", "uploaded_in_error", "security_concern", "other")),
		Required: []string{"event_id", "side", "reason"}})
	Register("clearance.ended", Schema{Fields: fields("event_id", id), Required: []string{"event_id"}})
	Register("clearance.reminder_sent", Schema{Fields: fields("event_id", id, "days", Check(func(v any) bool { n, ok := v.(float64); return ok && (n == 30 || n == 7 || n == 1) }),
		"delivery", OneOf("pending")), Required: []string{"event_id", "days", "delivery"}})
	// A person reached the day's limit of eligibility refusals on letter
	// uploads (flagged; once a day).
	Register("clearance.check_limit_reached", Schema{Fields: fields("limit", Check(Int(1, 100))), Required: []string{"limit"}})
	// A page of a letter shown to a hospital admin (no event: nothing changed).
	Register("clearance.viewed", Schema{Fields: fields("page", Check(Int(1, 20))), Required: []string{"page"}})
	// The CLI's demo raise and lowering of the named-access switch (plan
	// departure 39), as analysis.switch_raised: no actor, the hospital in
	// the payload for a hospital's row.
	Register("named_access.changed", Schema{Fields: fields("hospital_id", id, "via", OneOf("cli"),
		"position", OneOf("off", "letters_only", "on"), "refs", OneOf("demo")), Required: []string{"via", "position"}})

	// Plan 3: the request-token boundary (internal/account, grant, intel).
	Register("intelligence.key_rotated", Schema{Fields: fields(
		"kid", token, "rotation", OneOf("planned", "emergency"), "change", OneOf("added", "removed")),
		Required: []string{"kid", "rotation", "change"}})
	Register("intelligence.granted", Schema{Fields: fields(
		"operation", operation, "jti", token, "bh", token, "patient_ids", List(50, id), "service", service),
		Required: []string{"operation", "jti", "service"}})
	Register("intelligence.grant_refused", Schema{Fields: fields("reason", code, "service", service, "operation", operation),
		Required: []string{"reason", "service"}})
	Register("intelligence.refused", Schema{Fields: fields(
		"operation", operation, "reason", OneOf("unauthorized", "forbidden", "invalid_request"), "kid", token),
		Required: []string{"operation", "reason"}})
	// Request/reply facts core records (intel replyFactSchemas).
	Register("intelligence.echo.pinged", Schema{})

	// Plan 3: questions (internal/queries) and their job facts (the
	// drainer, the sweeper, the dead-letter consumer). The drainer may add
	// fact_entity and fact_entity_id, or replace a payload that doesn't fit
	// intel's schema with {query_id, payload_refused}.
	// patient: the question named a checked MHAI patient (EMR design §10.5);
	// never which one (the chain is never purged).
	// Interactive consultations (1.51.0): every turn says its kind, number
	// and thread (optional: entries written before carry none).
	turnKind := OneOf("question", "follow_up", "clarification")
	turnNo := Int(0, 20)
	Register("query.submitted", Schema{Fields: fields("query_id", id, "urgency", OneOf("routine", "urgent", "emergency"),
		"patient", Check(Bool), "turn_kind", turnKind, "turn_no", turnNo, "thread_id", id),
		Required: []string{"query_id", "urgency"}})
	// A clinician's "Was this needed?" on a clarifying question: the
	// clarification's id and the rating, nothing else.
	Register("query.clarification_rated", Schema{Fields: fields("clarification_id", id, "rating", OneOf("needed", "not_needed")),
		Required: []string{"clarification_id", "rating"}})
	drained := func(kv ...any) map[string]Check {
		m := fields(kv...)
		m["query_id"] = id
		m["fact_entity"] = Pattern(factEntityPattern)
		m["fact_entity_id"] = Pattern(factEntityIDPattern)
		m["payload_refused"] = b
		return m
	}
	Register("query.completed", Schema{Fields: drained(
		"decision", OneOf("PASS", "REGENERATE", "ESCALATE"),
		"trust_band", Nullable(OneOf("low", "mid", "high")),
		"chunk_ids", List(50, Pattern(chunkIDPattern)),
		"model_versions", StringMap(16, modelNamePattern, Pattern(modelVersionPattern)),
		"attempts", count,
		// Cloud model providers (plan Task 3): where the answer's text went
		// and the cloud outcome code; optional (older workers send neither).
		"egress", OneOf(config.EgressValues()...),
		"cloud_outcome", OneOf(config.CloudOutcomes...),
		// The escalation guard's reason codes (ADR 0017); optional.
		"guard_reasons", List(len(config.GuardReasons), OneOf(config.GuardReasons...)),
		"turn_kind", turnKind, "turn_no", turnNo)})
	// A turn that ended asking for details (worker outbox fact): the
	// catalogue codes, who asked (the guard or the model), the guard rules
	// that fired and the catalogue version. Codes only.
	Register("query.needs_info", Schema{Fields: drained(
		"codes", List(3, Pattern(clarifyCodePattern)),
		"source", OneOf("guard", "model"),
		"rule_ids", List(20, Pattern(guardRulePattern)),
		"catalogue_version", Pattern(reflibVersionPattern),
		"attempts", count,
		"turn_kind", turnKind, "turn_no", turnNo)})
	Register("query.failed", Schema{Fields: drained("error", errorCode, "attempts", count)})
	Register("query.cancelled", Schema{Fields: drained("reason", OneOf("user_deactivated", "hospital_deactivated", "account_unusable",
		"turned_off"))})
	Register("job.dead_lettered", Schema{Fields: fields(
		"job_id", id, "type", OneOf("run_query", "approve_correction"), "error", errorCode, "attempts", count, "kid", token),
		Required: []string{"job_id", "type", "error"}})
	// Two shapes (spec §9, Plan 4 Task 12): core's per-job row (the
	// dead-letter re-mint: job_id, msg_id) and the platform's one row per
	// retry call (job_count, 1-50, no job), whose actor is the admin. The
	// catalogue shows only the batch row (batchRow; ruling R24).
	Register("job.retried", Schema{Fields: fields("job_id", id, "msg_id", token, "job_count", Int(1, 50)),
		Shapes: []Shape{
			{Keys: []string{"job_id", "msg_id"}, Required: []string{"job_id", "msg_id"}},
			{Keys: []string{"job_count"}, Required: []string{"job_count"}},
		}})

	// Plan 4 (spec §9 rows 1-6): feedback and corrections. Ids and codes
	// only: never the reason, the corrected diagnosis or a rejection note.
	Register("feedback.validated", Schema{Fields: fields("query_id", id), Required: []string{"query_id"}})
	Register("correction.submitted", Schema{Fields: fields("correction_id", id, "query_id", id),
		Required: []string{"correction_id", "query_id"}})
	Register("correction.approved", Schema{Fields: fields("correction_id", id, "job_id", id),
		Required: []string{"correction_id", "job_id"}})
	Register("correction.rejected", Schema{Fields: fields("correction_id", id, "reason_code", OneOf(RejectReasonCodes...)),
		Required: []string{"correction_id", "reason_code"}})
	Register("correction.withdrawn", Schema{Fields: fields("correction_id", id), Required: []string{"correction_id"}})
	// Spec §9 names the refusal's key "code", but "code" is on the
	// sensitive-key list (an MFA code) that Write refuses at any depth;
	// "reason" is the key core's other refusals use for their code
	// (intelligence.refused, intelligence.grant_refused).
	Register("correction.decision_refused", Schema{Fields: fields(
		"correction_id", id,
		"reason", OneOf("self_approval", "forbidden", "already_decided"),
		"attempted", OneOf("approve", "reject", "withdraw")),
		Required: []string{"correction_id", "reason", "attempted"}})

	// Plan 4 (spec §9): the approve_correction job's facts, through the
	// outbox and the drainer, which checks intel's schema first (keys
	// required there, and correction_id bound to the job's subject) and
	// may replace a payload that doesn't fit with {job_id,
	// payload_refused}. The row's entity is the correction (the jobs row's
	// subject); job_id is the job's id, which the drainer sets.
	jobFact := func(kv ...any) map[string]Check {
		m := fields(kv...)
		m["job_id"] = id
		m["payload_refused"] = b
		return m
	}
	Register("correction.applied", Schema{Fields: jobFact(
		"correction_id", id, "attempts", count,
		"model_versions", StringMap(16, modelNamePattern, Pattern(modelVersionPattern)),
		"persona_update", OneOf("skipped", "applied")), Required: []string{"job_id"}})
	Register("correction.apply_failed", Schema{Fields: jobFact("correction_id", id, "error", errorCode, "attempts", count),
		Required: []string{"job_id"}})
	// A jobs row core cancelled (the sweeper: its creator can't use the
	// service any more), against the job. Keys as job.dead_lettered's
	// (type, not spec §9's job_type: Plan 3's frozen key) and as
	// query.cancelled's reason codes.
	// Widened for the platform's one row per cancel call (Plan 4 Task 12):
	// job_count (1-50), no job, and the reason as one of the platform's
	// three codes. Never the note (C16).
	Register("job.cancelled", Schema{Fields: fields(
		"job_id", id, "type", OneOf("run_query", "approve_correction"),
		"reason", OneOf("user_deactivated", "hospital_deactivated", "account_unusable",
			"no_longer_needed", "cant_succeed", "other"),
		"job_count", Int(1, 50)),
		Required: []string{"reason"},
		Shapes: []Shape{
			{Keys: []string{"job_id", "type", "reason"}, Required: []string{"job_id", "type", "reason"}},
			{Keys: []string{"job_count", "reason"}, Required: []string{"job_count", "reason"}},
		}})

	// Plan 4 (spec §9): the audit reader's own actions, written by core as
	// mhai_platform (00014's platform_append). Never the searched text, the
	// outcome note, or anything of the entries read.
	seq := Int(1, 1<<53-1)
	// The recorded filters (mhai-web RecordedFilters, with the named-access
	// list's clearance): ids, codes and instants, never q.
	recordedFilters := Object(map[string]Check{
		"hospital":  func(v any) bool { return v == "platform" || UUID(v) },
		"person":    id,
		"clearance": id,
		"type":      List(len(AuditTypes), OneOf(AuditTypes...)),
		"outcome":   OneOf(Outcomes...),
		"flagged":   b,
		"from":      Instant,
		"to":        Instant,
	})
	Register("audit.viewed", Schema{Fields: fields(
		"list", OneOf("events", "named_access"),
		"filters", recordedFilters),
		Required: []string{"list"}})
	// Exports (contract §14.9; plan Task 25): the export is the row's
	// entity; an events or a named-access export; its row count, recorded
	// filters and, for an events export, its checksum (a named export's
	// entry is written before its pids are read, so before its file and
	// checksum exist; the record holds the checksum). Never the
	// note or the reference. A download, and a refused one (why). 00044
	// refuses to commit an export or a download without its entry.
	exported := Schema{Fields: fields("rows", Check(Int(0, 50000)), "capped", b,
		"checksum", Pattern(checksumPattern), "filters", recordedFilters),
		Required: []string{"rows", "capped", "filters"}}
	Register("audit.exported", exported)
	Register("audit.named_access_exported", exported)
	Register("audit.export_downloaded", Schema{})
	Register("audit.export_download_refused", Schema{Fields: fields("reason", OneOf("not_owner", "gone", "unavailable")),
		Required: []string{"reason"}})
	// The legal path (design §8.9; plan Task 26): a reference binding a
	// named export (flagged; the reference is the entity; the export, its
	// hospital and the named admins by id, never a name or the reference's
	// text); a resolution or replay of one (flagged; the export, the letter
	// covering the admin, the rows, the replay's number); and one that sent
	// no names (flagged). 00044 refuses to commit a reference or a use
	// without its entry.
	Register("legal_reference.created", Schema{Fields: fields("export_id", id, "hospital_id", id, "admins", List(3, id)),
		Required: []string{"export_id", "hospital_id", "admins"}})
	Register("analysis.legal_resolved", Schema{Fields: fields("export_id", id, "clearance_id", id,
		"rows", Check(Int(1, 200)), "replays", Check(Int(0, 3))),
		Required: []string{"export_id", "clearance_id", "rows", "replays"}})
	Register("analysis.legal_resolve_failed", Schema{Fields: fields("export_id", id), Required: []string{"export_id"}})
	// A refused resolution of a reference the admin is named on (flagged
	// by kind; why, as the route's code; security review).
	Register("analysis.legal_resolve_refused", Schema{Fields: fields("reason", OneOf("already_used", "not_cleared",
		"clearance_ended", "forbidden", "named_access_off", "unavailable")), Required: []string{"reason"}})
	// person and hospital: the person picker and the hospitals list (Task 9
	// review); run: the chain checks' reads (runs, a run, the status).
	// mhai-web has no such searched_kind yet, so those rows are gated out
	// of the catalogue and sent bare (TODO.md).
	Register("audit.searched", Schema{Fields: fields("searched_kind", OneOf("event", "request", "person", "hospital", "run", "export")),
		Required: []string{"searched_kind"}})
	Register("audit.verify_started", Schema{Fields: fields("run_id", id, "by", OneOf("person", "schedule")),
		Required: []string{"run_id", "by"}})
	Register("audit.verify_finished", Schema{Fields: fields(
		"run_id", id, "state", OneOf("intact", "broken", "error"),
		"entries_checked", Int(0, 1<<53-1), "first_broken_seq", seq,
		"error_code", OneOf("timed_out", "unreachable", "unexpected_reply")),
		Required: []string{"run_id", "state"}})
	Register("audit.check_outcome", Schema{Fields: fields("run_id", id), Required: []string{"run_id"}})
	Register("audit.undisplayable_reported", Schema{Fields: fields(
		"count", Int(1, 50), "first_id", Pattern(eventIDPattern), "last_id", Pattern(eventIDPattern)),
		Required: []string{"count", "first_id", "last_id"}})
}

// emrTypeIDs are the connector type ids (gokit/emrtypes).
func emrTypeIDs() []string {
	var out []string
	for _, t := range emrtypes.Types {
		out = append(out, t.ID)
	}
	return out
}

// EMRConnectionKeys are the keys an emr.connection_changed payload may name
// in fields_changed: the connection's own settings and every field a
// connector type declares (gokit/emrtypes). Keys, never values.
func EMRConnectionKeys() []string {
	out := []string{"source_label", "base_url", "poll_seconds", "private_network", "private_cidrs"}
	for _, t := range emrtypes.Types {
		for _, f := range t.Fields {
			if !slices.Contains(out, f.Key) {
				out = append(out, f.Key)
			}
		}
	}
	return out
}

// HospitalDataRemovedKeys are the counts emr_remove_hospital_data
// (migration 00032) returns: one per table it empties, by table name.
var HospitalDataRemovedKeys = []string{"purge_held_alerts", "alert_deliveries", "alerts", "alert_recipients", "alert_levels",
	"alert_units", "alert_settings", "user_notification_settings", "emr_consumed", "findings", "breaker_trips",
	"observations", "medications", "encounters", "units", "merges", "possible_matches", "purge_requests", "patient_links",
	"patients", "raw_records", "unmapped_codes", "sync_state", "sync_runs", "connection_errors", "emr_rule_set_activation",
	"emr_connections"}
