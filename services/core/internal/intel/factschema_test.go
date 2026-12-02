package intel

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/Measured-Health/mhai-multiagent/services/core/internal/audit"
	"github.com/Measured-Health/mhai-multiagent/services/core/internal/config"
)

// Every fact intelligence may hand core has a schema in core's audit
// registry too, so a fact that passes intel's check is never refused by
// audit.Write (which would stall the drainer).
func TestFactActionsHaveAuditSchemas(t *testing.T) {
	for a := range jobFactSchemas {
		if !audit.Registered(a) {
			t.Errorf("job fact %s has no audit schema", a)
		}
	}
	for a := range replyFactSchemas {
		if !audit.Registered(a) {
			t.Errorf("reply fact %s has no audit schema", a)
		}
	}
}

// TestDrainedFactsFitAuditSchemas holds the drainer's output for every action in
// jobFactSchemas against the audit registry: whatever DrainOnce builds, fit
// or refused, audit.Write must accept, or the whole drain batch rolls back
// and stalls. Valid, edge and refused payloads, with and without a fact
// entity, for each action.
func TestDrainedFactsFitAuditSchemas(t *testing.T) {
	jobID, hid, user, subject := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	str := func(s string) *string { return &s }
	chunks := make([]any, maxChunkIDs)
	for i := range chunks {
		chunks[i] = "KB#0001"
	}
	versions := map[string]any{"model.a": "v1.2@sha+x/y"}
	manyVersions := map[string]any{}
	for i := 0; i < maxModelVersions; i++ {
		manyVersions[fmt.Sprintf("m%d", i)] = "1"
	}
	sub := subject.String()
	payloads := map[string][]map[string]any{
		"query.completed": {
			{"decision": "PASS", "attempts": 1},
			{"decision": "ESCALATE", "trust_band": nil, "chunk_ids": chunks, "model_versions": manyVersions, "attempts": maxAttempts},
			{"decision": "REGENERATE", "trust_band": "mid", "chunk_ids": []any{}, "model_versions": versions, "attempts": 0},
			{"decision": "PASS", "attempts": 1, "egress": "anthropic", "cloud_outcome": "ok", "model_versions": versions},
			{"decision": "ESCALATE", "attempts": 1, "egress": "none", "cloud_outcome": "egress_blocked"},
			{"decision": "ESCALATE", "attempts": 1, "egress": "elsewhere", "cloud_outcome": "free text"},
			{"decision": "free text"}, {"free": "text"}, {},
			{"decision": "PASS", "attempts": 1, "turn_kind": "follow_up", "turn_no": 3},
			{"decision": "PASS", "attempts": 1, "turn_kind": "chat", "turn_no": 99},
		},
		"query.needs_info": {
			{"codes": []any{"weight_kg"}, "source": "guard", "rule_ids": []any{"paediatric-dose-without-weight"},
				"catalogue_version": "1.0.0", "attempts": 1, "turn_kind": "question", "turn_no": 0},
			{"codes": []any{"weight_kg", "age", "vital_signs"}, "source": "model", "catalogue_version": "1.0.0", "attempts": 2},
			{"codes": []any{"give amoxicillin now"}, "source": "model", "catalogue_version": "1.0.0", "attempts": 1},
			{"codes": []any{"a1", "b2", "c3", "d4"}, "source": "guard", "catalogue_version": "1.0.0", "attempts": 1},
			{"codes": []any{"weight_kg"}, "source": "nurse", "catalogue_version": "x", "attempts": 1},
			{"codes": []any{"weight_kg"}, "source": "guard", "catalogue_version": "1.0.0", "attempts": 1, "turn_no": 21},
		},
		"query.failed": {
			{"error": "unauthorized", "attempts": 2},
			{"error": "not a code", "attempts": 2}, {"attempts": 2}, {"error": "unauthorized", "attempts": -1},
		},
		"query.cancelled": {
			{"reason": "user_deactivated"}, {"reason": "hospital_deactivated"}, {"reason": cancelUnusable},
			{"reason": "other"},
		},
		"correction.applied": {
			{"correction_id": sub, "attempts": 3, "persona_update": "applied"},
			{"correction_id": sub, "attempts": 0, "persona_update": "skipped", "model_versions": manyVersions},
			{"correction_id": sub, "attempts": 3, "persona_update": "applied", "job_id": jobID.String()},
			{"correction_id": uuid.New().String(), "attempts": 3, "persona_update": "applied"}, // another subject
			{"correction_id": sub, "attempts": 3, "persona_update": "applied", "job_id": uuid.New().String()},
			{"correction_id": sub, "persona_update": "applied"}, {"reason": "free text"},
		},
		"correction.apply_failed": {
			{"correction_id": sub, "error": "unauthorized", "attempts": 5},
			{"correction_id": sub, "error": "free text", "attempts": 5},
			{"correction_id": sub},
		},
	}
	entities := []struct{ ent, id *string }{
		{nil, nil}, {str("query"), str(jobID.String())}, {str("correction"), str(sub)}, {str("job"), str(jobID.String())},
		{str("other.thing"), str("x-1")}, {str("bad entity!"), str("y")}, {str("correction"), str(uuid.New().String())},
	}
	for action := range jobFactSchemas {
		cases, ok := payloads[action]
		if !ok {
			t.Fatalf("no payloads for %s: add the drained shapes", action)
		}
		f := jobFactSchemas[action]
		for ci, p := range cases {
			for ei, en := range entities {
				raw, _ := json.Marshal(p)
				o := outboxRow{action: action, entity: en.ent, entityID: en.id, payload: raw,
					jobID: jobID, hospital: hid, createdBy: &user, status: str(f.status)}
				if f.jobType != "" {
					o.jobType, o.subject = str(f.jobType), &subject
				}
				e := drainEvent(o, slog.New(slog.NewTextHandler(io.Discard, nil)))
				if err := audit.CheckActionPayload(action, e.Payload); err != nil {
					t.Errorf("%s case %d entity %d: drained payload %v refused by audit schema: %v", action, ci, ei, e.Payload, err)
				}
			}
		}
	}
	// The refused shape, explicitly, for a question and a job.
	for _, a := range []string{"query.failed", "correction.applied"} {
		f := jobFactSchemas[a]
		o := outboxRow{action: a, payload: []byte(`{"x":"free text"}`), jobID: jobID, hospital: hid, status: str(f.status)}
		if f.jobType != "" {
			o.jobType, o.subject = str(f.jobType), &subject
		}
		e := drainEvent(o, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if e.Payload["payload_refused"] != true {
			t.Errorf("%s: expected payload_refused, got %v", a, e.Payload)
		}
		if err := audit.CheckActionPayload(a, e.Payload); err != nil {
			t.Errorf("%s: refused payload %v not accepted by audit: %v", a, e.Payload, err)
		}
	}
}

// pinnedVersionExamples are the strings tests/boundary/test_model_versions_pinned.py
// uses too: a pinned role's "<name>@<version>#<first 12 hex of the manifest
// SHA-256>" (design §7.5) passes; '#' in any other form does not.
var pinnedVersionExamples = struct{ good, bad []string }{
	good: []string{
		"doc-extract-tiny@0.1.0#3f9a1c2b4d5e",
		"mhai-tiny-extractor@12.0.345#0123456789ab",
		"cross-encoder/nli-deberta-v3-base", // the legacy forms still pass
		"v1.2@sha+x/y",
	},
	bad: []string{
		"doc-extract-tiny@0.1.0#3f9a1c2b4d5",   // 11 hex
		"doc-extract-tiny@0.1.0#3f9a1c2b4d5e0", // 13 hex
		"doc-extract-tiny@0.1.0#3F9A1C2B4D5E",  // upper case
		"doc-extract-tiny#3f9a1c2b4d5e",        // no version
		"doc-extract-tiny@0.1#3f9a1c2b4d5e",    // not semver
		"doc-extract-tiny@01.1.0#3f9a1c2b4d5e", // leading zero
		"Doc-Extract@0.1.0#3f9a1c2b4d5e",       // not a model name
		"doc-extract-tiny@0.1.0#3f9a1c2b4d5e#",
		"x#y",
		"#3f9a1c2b4d5e",
		"doc-extract-tiny@0.1.0 #3f9a1c2b4d5e",
	},
}

// TestModelVersionAllowsHash: a pinned model's version string survives intel's
// fact check and audit's schema; '#' anywhere else is refused by both.
func TestModelVersionAllowsHash(t *testing.T) {
	completed := jobFactSchemas["query.completed"].schema
	payload := func(v string) map[string]any {
		return map[string]any{
			"decision": "PASS", "attempts": float64(1),
			"model_versions": map[string]any{"extract": v},
		}
	}
	for _, v := range pinnedVersionExamples.good {
		if !modelVersionPattern.MatchString(v) || !completed.check(payload(v), uuid.Nil) {
			t.Errorf("intel refused %q", v)
		}
		if err := audit.CheckActionPayload("query.completed", payload(v)); err != nil {
			t.Errorf("audit refused %q: %v", v, err)
		}
	}
	for _, v := range pinnedVersionExamples.bad {
		if modelVersionPattern.MatchString(v) || completed.check(payload(v), uuid.Nil) {
			t.Errorf("intel accepted %q", v)
		}
		if err := audit.CheckActionPayload("query.completed", payload(v)); err == nil {
			t.Errorf("audit accepted %q", v)
		}
	}
}

// A16 (cloud model providers plan, Task 3): query.completed records where
// the answer's text went (egress) and the cloud outcome code, each from a
// closed set; a fact from an older worker, without either, stays valid.
// Both intel's schema and the audit registry are held to the same sets.
func TestQueryCompletedEgressAndOutcome(t *testing.T) {
	qid := uuid.New()
	schema := jobFactSchemas["query.completed"].schema
	base := func(kv ...any) map[string]any {
		p := map[string]any{"decision": "ESCALATE", "attempts": float64(1), "query_id": qid.String()}
		for i := 0; i+1 < len(kv); i += 2 {
			p[kv[i].(string)] = kv[i+1]
		}
		return p
	}
	accept := []map[string]any{base()}
	for _, e := range []string{"none", "openai", "anthropic", "xai"} {
		accept = append(accept, base("egress", e))
	}
	outcomes := []string{"ok", "egress_blocked", "budget_exhausted", "unconfigured", "unavailable", "timeout",
		"auth_failed", "refused", "truncated", "malformed", "insufficient", "retention_unconfirmed",
		"local_unverified"}
	for _, o := range outcomes {
		accept = append(accept, base("cloud_outcome", o), base("egress", "anthropic", "cloud_outcome", o))
	}
	for i, p := range accept {
		if !schema.check(p, qid) {
			t.Errorf("accept %d: intel refused %v", i, p)
		}
		if err := audit.CheckActionPayload("query.completed", p); err != nil {
			t.Errorf("accept %d: audit refused %v: %v", i, p, err)
		}
	}
	refuse := []map[string]any{
		base("egress", "mistral"), base("egress", "Gemini"), base("egress", "OpenAI"), base("egress", ""), base("egress", float64(1)),
		base("egress", nil), base("egress", "sent the note to anthropic"), base("egress", []any{"openai"}),
		base("cloud_outcome", "nope"), base("cloud_outcome", "OK"), base("cloud_outcome", float64(0)),
		base("cloud_outcome", nil), base("cloud_outcome", "timeout: Adaeze Okafor"), base("cloud_outcome", map[string]any{}),
		base("cloud", "anthropic"),
	}
	for i, p := range refuse {
		if schema.check(p, qid) {
			t.Errorf("refuse %d: intel accepted %v", i, p)
		}
		if err := audit.CheckActionPayload("query.completed", p); err == nil {
			t.Errorf("refuse %d: audit accepted %v", i, p)
		}
	}
	// The Go lists are exactly these (the worker's are pinned below).
	if !slices.Equal(config.CloudOutcomes, outcomes) {
		t.Errorf("config.CloudOutcomes %v", config.CloudOutcomes)
	}
	if !slices.Equal(config.EgressValues(), []string{"none", "anthropic", "gemini", "openai", "xai"}) {
		t.Errorf("config.EgressValues %v", config.EgressValues())
	}
}

// ADR 0017: query.completed may carry the escalation guard's reasons, codes
// from a closed set only, never text; a fact without them stays valid.
func TestQueryCompletedGuardReasons(t *testing.T) {
	qid := uuid.New()
	schema := jobFactSchemas["query.completed"].schema
	base := func(v any) map[string]any {
		return map[string]any{"decision": "ESCALATE", "attempts": float64(1), "query_id": qid.String(), "guard_reasons": v}
	}
	reasons := []string{"red_flag", "missing_information", "out_of_scope", "outside_scope", "recital",
		"guard_unavailable", "context_overflow", "clarify_limit", "clarify_malformed", "clarify_unjustified"}
	accept := []map[string]any{
		base([]any{"red_flag"}), base([]any{"red_flag", "missing_information", "out_of_scope"}),
		base([]any{"recital"}), base([]any{"guard_unavailable"}), base([]any{"outside_scope"}),
		// Interactive consultations (the worker's part 1).
		base([]any{"context_overflow"}), base([]any{"missing_information", "clarify_limit"}),
	}
	for i, p := range accept {
		if !schema.check(p, qid) {
			t.Errorf("accept %d: intel refused %v", i, p)
		}
		if err := audit.CheckActionPayload("query.completed", p); err != nil {
			t.Errorf("accept %d: audit refused %v: %v", i, p, err)
		}
	}
	refuse := []map[string]any{
		base([]any{"chest pain, Adaeze Okafor"}), base([]any{"RED_FLAG"}), base("red_flag"),
		base([]any{float64(1)}), base([]any{nil}), base(map[string]any{"red_flag": true}),
		base([]any{"red_flag", "red_flag"}), base([]any{}), base(nil),
	}
	for i, p := range refuse {
		if schema.check(p, qid) {
			t.Errorf("refuse %d: intel accepted %v", i, p)
		}
	}
	// The audit registry refuses any value outside the set, and more codes than exist.
	for i, p := range []map[string]any{
		base([]any{"chest pain, Adaeze Okafor"}), base([]any{"RED_FLAG"}), base("red_flag"), base([]any{float64(1)}),
		base([]any{"red_flag", "red_flag", "red_flag", "red_flag", "red_flag", "red_flag", "red_flag", "red_flag",
			"red_flag", "red_flag", "red_flag"}),
	} {
		if err := audit.CheckActionPayload("query.completed", p); err == nil {
			t.Errorf("refuse %d: audit accepted %v", i, p)
		}
	}
	if !slices.Equal(config.GuardReasons, reasons) {
		t.Errorf("config.GuardReasons %v", config.GuardReasons)
	}
}

// ADR 0017: Go's guard reasons equal the worker's
// (services/intelligence/intelligence/guardrails/escalation_guard.py REASONS,
// read as text), so the two sides can't drift.
func TestGuardReasonsMatchWorker(t *testing.T) {
	path := filepath.Join("..", "..", "..", "intelligence", "intelligence", "guardrails", "escalation_guard.py")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := pyStrings(t, string(raw), "REASONS"); !slices.Equal(got, config.GuardReasons) {
		t.Errorf("escalation_guard.REASONS = %v, Go has %v", got, config.GuardReasons)
	}
}

// K14: Go's outcome, provider and egress lists equal the worker's
// (services/intelligence/intelligence/boundary/cloud/vocab.py, read as
// text), so the two sides can't drift.
func TestOutcomeVocabularyMatchesWorker(t *testing.T) {
	path := filepath.Join("..", "..", "..", "intelligence", "intelligence", "boundary", "cloud", "vocab.py")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	for name, want := range map[string][]string{
		"OUTCOMES":  config.CloudOutcomes,
		"PROVIDERS": config.CloudProviderNames,
		"EGRESS":    config.EgressValues(),
	} {
		got := pyStrings(t, src, name)
		if !slices.Equal(sorted(got), sorted(want)) {
			t.Errorf("vocab.%s = %v, Go has %v", name, got, want)
		}
	}
}

// pyStrings returns the quoted strings of the tuple, list or set assigned
// to name at the start of a line in src. It reads literal strings only, so
// vocab.py spells each list out (no `*PROVIDERS` unpacking).
func pyStrings(t *testing.T, src, name string) []string {
	t.Helper()
	re := regexp.MustCompile(`(?ms)^` + regexp.QuoteMeta(name) + `\b[^=\n]*=\s*[(\[{](.*?)[)\]}]`)
	m := re.FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("vocab.py has no %s = (...)", name)
	}
	var out []string
	for _, s := range regexp.MustCompile(`["']([^"']*)["']`).FindAllStringSubmatch(m[1], -1) {
		out = append(out, s[1])
	}
	return out
}

func sorted(s []string) []string {
	c := slices.Clone(s)
	slices.Sort(c)
	return c
}
