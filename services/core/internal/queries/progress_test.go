package queries

import (
	"encoding/json"
	"strings"
	"testing"
)

func sp(s string) *string { return &s }
func ip(n int) *int        { return &n }

// The pipeline's activity (1.50.0) is shown only while the question runs,
// only from the closed set of steps, and with counts only when they make
// sense; anything else is no activity, so the app shows today's screen.
func TestActivityOut(t *testing.T) {
	for _, c := range []struct {
		name string
		row  statusRow
		want string // the JSON of activity
	}{
		{"running, step", statusRow{status: "running", step: sp("writing")}, `{"step":"writing","done":null,"total":null}`},
		{"checking with counts", statusRow{status: "running", step: sp("checking_claims"), done: ip(4), total: ip(9)},
			`{"step":"checking_claims","done":4,"total":9}`},
		{"checking, none done yet", statusRow{status: "running", step: sp("checking_claims"), done: ip(0), total: ip(9)},
			`{"step":"checking_claims","done":0,"total":9}`},
		{"done over total", statusRow{status: "running", step: sp("checking_claims"), done: ip(10), total: ip(9)},
			`{"step":"checking_claims","done":null,"total":null}`},
		{"negative done", statusRow{status: "running", step: sp("checking_claims"), done: ip(-1), total: ip(9)},
			`{"step":"checking_claims","done":null,"total":null}`},
		{"zero total", statusRow{status: "running", step: sp("checking_claims"), done: ip(0), total: ip(0)},
			`{"step":"checking_claims","done":null,"total":null}`},
		{"total over 200", statusRow{status: "running", step: sp("checking_claims"), done: ip(1), total: ip(201)},
			`{"step":"checking_claims","done":null,"total":null}`},
		{"counts on another step", statusRow{status: "running", step: sp("writing"), done: ip(1), total: ip(2)},
			`{"step":"writing","done":null,"total":null}`},
		{"only total", statusRow{status: "running", step: sp("checking_claims"), total: ip(9)},
			`{"step":"checking_claims","done":null,"total":null}`},
		{"unknown step", statusRow{status: "running", step: sp("The dose is 5 mg")}, `null`},
		{"old stage name", statusRow{status: "running", step: sp("generation")}, `null`},
		{"no step", statusRow{status: "running"}, `null`},
		{"queued", statusRow{status: "queued", step: sp("writing")}, `null`},
		{"completed", statusRow{status: "completed", step: sp("finishing")}, `null`},
		{"failed", statusRow{status: "failed", step: sp("writing")}, `null`},
	} {
		raw, _ := json.Marshal(activityOut(c.row))
		if string(raw) != c.want {
			t.Errorf("%s: %s, want %s", c.name, raw, c.want)
		}
	}
}

// The queue count is for a queued question only, and never more than 3.
func TestQueueOut(t *testing.T) {
	for _, c := range []struct {
		name string
		row  statusRow
		want string
	}{
		{"next", statusRow{status: "queued", ahead: ip(0)}, "0"},
		{"one ahead", statusRow{status: "queued", ahead: ip(1)}, "1"},
		{"three", statusRow{status: "queued", ahead: ip(3)}, "3"},
		{"capped", statusRow{status: "queued", ahead: ip(40)}, "3"},
		{"negative", statusRow{status: "queued", ahead: ip(-1)}, "null"},
		{"unknown", statusRow{status: "queued"}, "null"},
		{"running", statusRow{status: "running", ahead: ip(1)}, "null"},
		{"completed", statusRow{status: "completed", ahead: ip(1)}, "null"},
	} {
		raw, _ := json.Marshal(queueOut(c.row))
		if string(raw) != c.want {
			t.Errorf("%s: %s, want %s", c.name, raw, c.want)
		}
	}
}

// Both fields are always in the reply (null when empty), and the mapping of
// status, stage and error is unchanged.
func TestStatusOutCarriesActivity(t *testing.T) {
	out, ok := statusOut("q", statusRow{status: "running", progress: 0.6, stage: sp("hga_verification"),
		step: sp("checking_claims"), done: ip(4), total: ip(9)})
	if !ok {
		t.Fatal("not ok")
	}
	raw, _ := json.Marshal(out)
	for _, want := range []string{`"status":"processing"`, `"current_stage":"hga_verification"`,
		`"activity":{"step":"checking_claims","done":4,"total":9}`, `"queue_ahead":null`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s lacks %s", raw, want)
		}
	}
	out, _ = statusOut("q", statusRow{status: "queued", ahead: ip(2)})
	raw, _ = json.Marshal(out)
	for _, want := range []string{`"status":"queued"`, `"activity":null`, `"queue_ahead":2`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("%s lacks %s", raw, want)
		}
	}
	if _, ok := statusOut("q", statusRow{status: "paused"}); ok {
		t.Error("an unknown status mapped")
	}
}
