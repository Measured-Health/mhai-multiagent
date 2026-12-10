package queries

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/config"
)

// The frontend contract's shapes (mhai-web apps/clinical/lib/api/contract.ts,
// plan departure 8): QueryCreateIn, QueryStatusOut, ClinicalResultOut.

// Limits on a question (Plan 3 T12).
const (
	maxQuestion   = 4000
	maxSymptoms   = 50
	maxSymptom    = 200
	maxHistory    = 4000
	maxSpecialty  = 32 // clinical_queries.category is varchar(32)
	maxAge        = 130
	maxClientTime = 64
)

var (
	sexes     = map[string]bool{"female": true, "male": true, "other": true, "unknown": true}
	urgencies = map[string]bool{"routine": true, "urgent": true, "emergency": true}
	stages    = map[string]bool{"pii_masking": true, "retrieval": true, "generation": true,
		"nli_verification": true, "hga_verification": true, "decision": true}
	decisions = map[string]bool{"PASS": true, "REGENERATE": true, "ESCALATE": true}
	agents    = map[string]bool{"CCA": true, "HGA": true}
	bands     = map[string]bool{"low": true, "mid": true, "high": true}
	// A specialty is a word or two (letters, spaces, hyphens), stored as the
	// category: no digits (dates, record numbers). It is never audited.
	specialtyRe = regexp.MustCompile(`^[A-Za-z][A-Za-z -]{0,31}$`)
)

// PatientData is QueryCreateIn.patient_data.
type PatientData struct {
	Age            *int     `json:"age"`
	Sex            string   `json:"sex"`
	Symptoms       []string `json:"symptoms"`
	MedicalHistory *string  `json:"medical_history,omitempty"`
}

// QueryCreateIn is the body of POST /queries, plus the optional
// client_created_at (the app's own time, when it queued the question
// offline; checked, not stored).
type QueryCreateIn struct {
	PatientData      *PatientData `json:"patient_data"`
	ClinicalQuestion string       `json:"clinical_question"`
	Urgency          string       `json:"urgency"`
	Specialty        *string      `json:"specialty,omitempty"`
	ClientCreatedAt  *string      `json:"client_created_at,omitempty"`
	// PatientID is the MHAI patient the question is about (EMR design
	// §10.5): a lower-case uuid, checked against the caller's hospital
	// before anything is stored (404 not_found otherwise).
	PatientID *string `json:"patient_id,omitempty"`
}

// valid checks q. It never says which field failed: the answer is 422
// validation_failed with a fixed body either way.
func (q *QueryCreateIn) valid() bool {
	p := q.PatientData
	if p == nil || p.Age == nil || *p.Age < 0 || *p.Age > maxAge || !sexes[p.Sex] || p.Symptoms == nil ||
		len(p.Symptoms) > maxSymptoms {
		return false
	}
	for _, s := range p.Symptoms {
		if !text(s, 1, maxSymptom) {
			return false
		}
	}
	if p.MedicalHistory != nil && !text(*p.MedicalHistory, 0, maxHistory) {
		return false
	}
	if !text(q.ClinicalQuestion, 1, maxQuestion) || !urgencies[q.Urgency] {
		return false
	}
	if q.Specialty != nil && *q.Specialty != "" && !specialtyRe.MatchString(*q.Specialty) {
		return false
	}
	if q.ClientCreatedAt != nil {
		if len(*q.ClientCreatedAt) > maxClientTime {
			return false
		}
		if _, err := time.Parse(time.RFC3339, *q.ClientCreatedAt); err != nil {
			return false
		}
	}
	if q.PatientID != nil {
		if _, ok := q.patient(); !ok {
			return false
		}
	}
	return true
}

// patient is the patient id the question names: ok is false when it isn't
// a canonical (lower-case, hyphenated, non-nil) uuid; uuid.Nil with ok for
// none.
func (q *QueryCreateIn) patient() (uuid.UUID, bool) {
	if q.PatientID == nil {
		return uuid.Nil, true
	}
	id, err := uuid.Parse(*q.PatientID)
	if err != nil || id == uuid.Nil || id.String() != *q.PatientID {
		return uuid.Nil, false
	}
	return id, true
}

// category is the stored specialty, or "" for none.
func (q *QueryCreateIn) category() string {
	if q.Specialty == nil {
		return ""
	}
	return strings.TrimSpace(*q.Specialty)
}

// text: valid UTF-8 of min to max characters, not only white space when
// min > 0, and no NUL (Postgres text refuses it).
func text(s string, min, max int) bool {
	if !utf8.ValidString(s) || strings.ContainsRune(s, 0) {
		return false
	}
	n := utf8.RuneCountInString(s)
	if n < min || n > max {
		return false
	}
	return min == 0 || strings.TrimSpace(s) != ""
}

// QueryCreated is the 202 answer of POST /queries.
type QueryCreated struct {
	QueryID string `json:"query_id"`
	Status  string `json:"status"`
}

// QueryStatusOut is GET /queries/{id}. Activity and QueueAhead (added in
// 1.50.0) are always sent, null when there is nothing to show.
type QueryStatusOut struct {
	QueryID      string    `json:"query_id"`
	Status       string    `json:"status"`
	Progress     float64   `json:"progress"`
	CurrentStage *string   `json:"current_stage"`
	ErrorCode    string    `json:"error_code,omitempty"`
	Activity     *Activity `json:"activity"`
	QueueAhead   *int      `json:"queue_ahead"`
	// Interactive consultations (1.51.0): the turn's thread, number and
	// kind, and what a completed turn produced: answer (GET .../result) or
	// needs_info (GET /queries/{thread}/thread shows the details asked).
	ThreadID string  `json:"thread_id"`
	TurnNo   int     `json:"turn_no"`
	TurnKind string  `json:"turn_kind"`
	Outcome  *string `json:"outcome"`
	// TextPurged (1.55.0): the question's and answer's text was deleted
	// 24 hours after the answer (00071); the record stays.
	TextPurged bool `json:"text_purged"`
}

// Activity is what the pipeline is doing now (1.50.0): a step from a closed
// set and, while it checks claims, how many of how many. Names and counts
// only: never text of the draft answer (design 2026-12-01).
type Activity struct {
	Step  string `json:"step"`
	Done  *int   `json:"done"`
	Total *int   `json:"total"`
}

// Activity steps (00068's clinical_queries_progress_step_check), and the
// bounds on the claim counts.
var activitySteps = map[string]bool{"preparing": true, "finding_passages": true, "writing": true,
	"checking_claims": true, "rewriting_claim": true, "finishing": true}

const (
	maxClaims = 200
	// maxAhead is where the queue count stops: 3 means 3 or more.
	maxAhead = 3
)

// statusRow is what GET /queries/{id} reads from clinical_queries.
type statusRow struct {
	status      string
	progress    float64
	stage       *string
	errCode     *string
	step        *string
	done, total *int
	ahead       *int
	thread      uuid.UUID
	turnNo      int
	turnKind    string
	outcome     *string
	purged      bool
}

// activityOut is the row's activity, only while it runs and only from the
// closed set: an unknown step is no activity (the app shows today's
// screen), and counts outside 0 <= done <= total <= 200 are dropped.
func activityOut(r statusRow) *Activity {
	if r.status != "running" || r.step == nil || !activitySteps[*r.step] {
		return nil
	}
	a := &Activity{Step: *r.step}
	if a.Step == "checking_claims" && r.done != nil && r.total != nil &&
		*r.total >= 1 && *r.total <= maxClaims && *r.done >= 0 && *r.done <= *r.total {
		done, total := *r.done, *r.total
		a.Done, a.Total = &done, &total
	}
	return a
}

// queueOut is the questions ahead of a queued one: 0 to maxAhead, or nil.
func queueOut(r statusRow) *int {
	if r.status != "queued" || r.ahead == nil || *r.ahead < 0 {
		return nil
	}
	n := min(*r.ahead, maxAhead)
	return &n
}

// statusOut maps a row's status to the contract's (departure 8): running
// is processing; cancelled is failed with error_code cancelled; a failed
// row's error_code is its code. A running row may carry its activity, a
// queued one the questions ahead of it (1.50.0).
func statusOut(id string, r statusRow) (QueryStatusOut, bool) {
	status, stage, errCode := r.status, r.stage, r.errCode
	out := QueryStatusOut{QueryID: id, Progress: r.progress, Activity: activityOut(r), QueueAhead: queueOut(r),
		ThreadID: r.thread.String(), TurnNo: r.turnNo, TurnKind: r.turnKind, TextPurged: r.purged}
	if r.thread == uuid.Nil {
		out.ThreadID = id
	}
	if out.TurnKind != "follow_up" && out.TurnKind != "clarification" {
		out.TurnKind = "question"
	}
	if r.status == "completed" && r.outcome != nil && (*r.outcome == "answer" || *r.outcome == "needs_info") {
		o := *r.outcome
		out.Outcome = &o
	}
	if out.Progress < 0 || out.Progress != out.Progress {
		out.Progress = 0
	}
	if out.Progress > 1 {
		out.Progress = 1
	}
	if stage != nil && stages[*stage] {
		out.CurrentStage = stage
	}
	switch status {
	case "queued", "completed":
		out.Status = status
	case "running":
		out.Status = "processing"
	case "failed":
		out.Status = "failed"
		out.ErrorCode = "internal"
		if errCode != nil && *errCode != "" {
			out.ErrorCode = *errCode
		}
	case "cancelled":
		out.Status, out.ErrorCode = "failed", "cancelled"
	default:
		return out, false
	}
	return out, true
}

// Citation is one cited source.
type Citation struct {
	ChunkID       string  `json:"chunk_id"`
	SourceTitle   string  `json:"source_title"`
	Excerpt       string  `json:"excerpt"`
	ClaimText     string  `json:"claim_text"`
	NLILabel      string  `json:"nli_label"`
	NLIConfidence float64 `json:"nli_confidence"`
	Action        string  `json:"action"`
	Reason        string  `json:"reason"`
	// ChangedFromEarlier (1.52.0, interactive consultations §7.8): the claim
	// differs from an earlier checked answer of the consultation. A marker for
	// the screen ("Differs from the earlier answer"), never a gate; omitted
	// when false.
	ChangedFromEarlier bool `json:"changed_from_earlier,omitempty"`
}

// CitedSource is one entry of ClinicalResultOut.cited_sources (added in
// 1.30.0): a cited shared reference row's title, link and source credit, as
// the pipeline stored them with the answer (clinical_decisions
// .cited_sources_json, 00041). URL and Attribution are null when unknown.
type CitedSource struct {
	ChunkID     string  `json:"chunk_id"`
	Title       string  `json:"title"`
	URL         *string `json:"url"`
	Source      string  `json:"source"`
	Attribution *string `json:"attribution"`
}

// Limits on a cited source's fields (the pipeline's cited_sources.py).
const (
	maxCitedSources   = 50
	maxSourceTitle    = 300
	maxSourceName     = 64
	maxSourceCredit   = 600
	maxSourceURLBytes = 500
)

// sourceURL is the only link shape shown: https, a host name, then an
// optional path and query of URL-safe characters (no userinfo, port,
// fragment, quote, angle bracket or space).
var sourceURL = regexp.MustCompile(`^https://(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}(?:/[A-Za-z0-9._~%/?=&+-]*)?$`)

// sourceText is a stored text field when it is a plain, non-empty string
// within limit runes with no control or format characters.
func sourceText(v any, limit int) (string, bool) {
	s, ok := v.(string)
	if !ok || s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > limit {
		return "", false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return "", false
		}
	}
	return s, true
}

// citedSources decodes a decision's cited_sources_json and keeps, in order
// and once each, the entries for ids in cited whose fields pass the checks;
// anything else is dropped rather than shown. Never nil.
func citedSources(raw []byte, cited []string) []CitedSource {
	out := []CitedSource{}
	var entries []map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &entries) != nil {
		return out
	}
	seen := map[string]bool{}
	for _, e := range entries {
		id, ok := e["chunk_id"].(string)
		if !ok || seen[id] || !slices.Contains(cited, id) {
			continue
		}
		title, okT := sourceText(e["title"], maxSourceTitle)
		source, okS := sourceText(e["source"], maxSourceName)
		if !okT || !okS {
			continue
		}
		c := CitedSource{ChunkID: id, Title: title, Source: source}
		if u, ok := e["url"].(string); ok && len(u) <= maxSourceURLBytes && sourceURL.MatchString(u) {
			c.URL = &u
		}
		if a, ok := sourceText(e["attribution"], maxSourceCredit); ok {
			c.Attribution = &a
		}
		seen[id] = true
		out = append(out, c)
		if len(out) == maxCitedSources {
			break
		}
	}
	return out
}

// L3NLI is guardrail_details.l3_nli.
type L3NLI struct {
	PassRate      float64 `json:"pass_rate"`
	ClaimsChecked int     `json:"claims_checked"`
	ModelLoaded   bool    `json:"model_loaded"`
}

// L4Trust is guardrail_details.l4_trust.
type L4Trust struct {
	TrustScore  float64 `json:"trust_score"`
	BaseTrust   float64 `json:"base_trust"`
	FlagPenalty float64 `json:"flag_penalty"`
}

// GuardrailDetails is ClinicalResultOut.guardrail_details.
type GuardrailDetails struct {
	L1Persona *struct{} `json:"l1_persona"`
	L2Entropy *struct {
		Stability float64 `json:"stability"`
	} `json:"l2_entropy"`
	L3NLI       L3NLI    `json:"l3_nli"`
	L4Trust     *L4Trust `json:"l4_trust"`
	CascadePass bool     `json:"cascade_pass"`
}

// ClinicalResultOut is GET /queries/{id}/result. trust_band (low, mid,
// high or null when unverified), cited_chunk_ids and generated_by (absent
// when unknown) are additions to the contract (clients ignore unknown
// fields, ADR 0012).
type ClinicalResultOut struct {
	QueryID           string           `json:"query_id"`
	Decision          string           `json:"decision"`
	Verified          bool             `json:"verified"`
	Degraded          bool             `json:"degraded"`
	FailedAgents      []string         `json:"failed_agents"`
	ResponseAvailable bool             `json:"response_available"`
	Diagnosis         *string          `json:"diagnosis"`
	ICD10Code         *string          `json:"icd10_code"`
	ResponseText      string           `json:"response_text"`
	TrustScore        *float64         `json:"trust_score"`
	TrustBand         *string          `json:"trust_band"`
	Citations         []Citation       `json:"citations"`
	CitedChunkIDs     []string         `json:"cited_chunk_ids"`
	CitedSources      []CitedSource    `json:"cited_sources"`
	GuardrailDetails  GuardrailDetails `json:"guardrail_details"`
	RetrievalMS       float64          `json:"retrieval_ms"`
	GenerationMS      float64          `json:"generation_ms"`
	GeneratedBy       *GeneratedBy     `json:"generated_by,omitempty"`
	// EscalationReasons are the escalation guard's reason codes of an
	// ESCALATE (added in 1.53.0): red_flag, outside_scope and the rest of
	// config.GuardReasons but recital (a downgrade, never an escalation).
	// Empty for PASS and REGENERATE, and for an escalation the guard didn't
	// cause (the answer checks). Never nil.
	EscalationReasons []string `json:"escalation_reasons"`
	// TextPurged (1.55.0): the text was deleted 24 hours after the answer
	// (00071). response_text is empty, diagnosis null and citations empty
	// (their claim text is gone); the decision, band, codes, cited ids and
	// sources are the record that stays.
	TextPurged bool `json:"text_purged"`
}

// escalationReasons decodes a decision's guardrail_report_json.guard_reasons
// and keeps, once each and in order, the codes of config.GuardReasons that
// escalate; anything else is dropped. Only an ESCALATE has any. Never nil.
func escalationReasons(decision string, report []byte) []string {
	out := []string{}
	if decision != "ESCALATE" || len(report) == 0 {
		return out
	}
	var r struct {
		Reasons []any `json:"guard_reasons"`
	}
	if json.Unmarshal(report, &r) != nil {
		return out
	}
	for _, v := range r.Reasons {
		c, ok := v.(string)
		if !ok || c == "recital" || !slices.Contains(config.GuardReasons, c) || slices.Contains(out, c) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// GeneratedBy is ClinicalResultOut.generated_by: the route that drafted the
// answer, and the cloud provider when it was a cloud model.
//
// Provider is null on a local answer, and on a cloud answer from a provider
// openapi 1.x's enum doesn't name (gemini; config.EnumV1Provider).
// ProviderCode is the cloud provider, any of config.CloudProviderNames, or
// null on a local answer (added in 1.16.0).
type GeneratedBy struct {
	Route        string  `json:"route"`         // "local" or "cloud"
	Provider     *string `json:"provider"`      // null on a local answer
	ProviderCode *string `json:"provider_code"` // null on a local answer
}

// generatedBy reads where the answer was drafted from the decision's own
// model_versions (cloud model providers plan, departure 15): never from the
// route the row was inserted with, nor from the hospital's policy now, so a
// question run local after the policy was switched off says local, and a
// cloud answer keeps its provider after the policy changes. cca_route
// "local" gives {local, null}; "cloud" gives {cloud, <provider>}, where the
// provider is the cca value's prefix before "/" and must be one of
// config.CloudProviderNames. Anything else (no cca_route: an older worker,
// or a cloud failure with no draft; an unknown route or provider; a
// malformed cca) gives nil, and the field is omitted.
func generatedBy(modelVersions map[string]string) *GeneratedBy {
	switch modelVersions["cca_route"] {
	case "local":
		return &GeneratedBy{Route: "local"}
	case "cloud":
		provider, _, ok := strings.Cut(modelVersions["cca"], "/")
		if !ok || !slices.Contains(config.CloudProviderNames, provider) {
			return nil
		}
		return &GeneratedBy{Route: "cloud", Provider: config.EnumV1Provider(&provider), ProviderCode: &provider}
	}
	return nil
}

// stringVersions decodes a decision's model_versions (jsonb) and keeps its
// string values; anything that isn't a JSON object gives nil.
func stringVersions(raw []byte) map[string]string {
	var m map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}
