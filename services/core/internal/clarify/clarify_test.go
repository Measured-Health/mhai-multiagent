package clarify

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The worker's copy and core's embedded copy are the same bytes (§7.6:
// one source).
func TestCatalogueMatchesWorkerCopy(t *testing.T) {
	p := filepath.Join("..", "..", "..", "intelligence", "intelligence", "guardrails", "rules", "clarification-catalogue.yaml")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("the worker's catalogue: %v", err)
	}
	if !bytes.Equal(b, Raw()) {
		t.Fatal("services/core/internal/clarify/catalogue.yaml differs from the worker's clarification-catalogue.yaml: copy it")
	}
}

func TestCatalogueLoads(t *testing.T) {
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, code := range []string{"weight_kg", "age", "pregnancy_status", "danger_signs_child", "vital_signs", "key_findings"} {
		if !c.Has(code) {
			t.Errorf("catalogue lacks %s", code)
		}
	}
	if c.Version == "" || !strings.Contains(c.Signoff, "2 Dec 2026") {
		t.Errorf("version %q signoff %q", c.Version, c.Signoff)
	}
}

func TestParseRefusesBadCatalogues(t *testing.T) {
	good := string(Raw())
	for name, mutate := range map[string]func(string) string{
		"schema": func(s string) string { return strings.Replace(s, Schema, "mhai.other/1", 1) },
		"unknown field": func(s string) string {
			return strings.Replace(s, "  - code: weight_kg\n", "  - code: weight_kg\n    advice: x\n", 1)
		},
		"bad code":   func(s string) string { return strings.Replace(s, "code: weight_kg", "code: Weight KG", 1) },
		"dup code":   func(s string) string { return strings.Replace(s, "code: age\n", "code: weight_kg\n", 1) },
		"input type": func(s string) string { return strings.Replace(s, "type: number", "type: free_text", 1) },
		"version":    func(s string) string { return strings.Replace(s, `version: "1.1.0"`, `version: "one"`, 1) },
	} {
		if _, err := Parse([]byte(mutate(good))); !errors.Is(err, ErrCatalogue) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// T9 (core part): extra, missing, repeated codes and values out of bounds
// are refused; good answers become the guard's keys.
func TestAnswer(t *testing.T) {
	c := MustLoad()
	type ans = map[string]json.RawMessage
	ok := []struct {
		name  string
		codes []string
		a     ans
		un    []string
		want  map[string]any
	}{
		{"weight", []string{"weight_kg"}, ans{"weight_kg": rawJSON(t, 12.5)}, nil, map[string]any{"weight_kg": 12.5}},
		{"unavailable", []string{"weight_kg"}, ans{}, []string{"weight_kg"}, map[string]any{}},
		{"pregnant", []string{"pregnancy_status"}, ans{"pregnancy_status": rawJSON(t, map[string]any{"value": "pregnant", "gestation_weeks": 20})},
			nil, map[string]any{"pregnancy_status": "pregnant", "gestation_weeks": 20.0}},
		{"none of these", []string{"danger_signs_child"}, ans{"danger_signs_child": rawJSON(t, []string{"none"})}, nil,
			map[string]any{"danger_signs": []string{"none"}}},
		{"vitals", []string{"vital_signs", "weight_kg"}, ans{"vital_signs": rawJSON(t, map[string]any{"heart_rate": 120, "spo2": 95})},
			[]string{"weight_kg"}, map[string]any{"heart_rate": 120.0, "spo2": 95.0}},
		{"findings", []string{"key_findings"}, ans{"key_findings": rawJSON(t, map[string]any{"malaria_test": "positive"})}, nil,
			map[string]any{"malaria_test": "positive"}},
		{"age", []string{"age"}, ans{"age": rawJSON(t, map[string]any{"value": 18, "unit": "months"})}, nil,
			map[string]any{"age_years": 1.5, "age_hours": 13149.0}},
	}
	for _, tc := range ok {
		got, err := c.Answer(tc.codes, tc.a, tc.un)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		for k, v := range tc.want {
			if g, _ := json.Marshal(got[k]); string(g) != string(rawJSON(t, v)) {
				t.Errorf("%s: %s = %s, want %v", tc.name, k, g, v)
			}
		}
		if _, ok := got["unavailable"]; !ok {
			t.Errorf("%s: no unavailable list", tc.name)
		}
	}
	bad := []struct {
		name  string
		codes []string
		a     ans
		un    []string
	}{
		{"extra code", []string{"weight_kg"}, ans{"weight_kg": rawJSON(t, 10), "age": rawJSON(t, map[string]any{"value": 1, "unit": "years"})}, nil},
		{"missing code", []string{"weight_kg", "age"}, ans{"weight_kg": rawJSON(t, 10)}, nil},
		{"both answered and unavailable", []string{"weight_kg"}, ans{"weight_kg": rawJSON(t, 10)}, []string{"weight_kg"}},
		{"repeated unavailable", []string{"weight_kg", "age"}, ans{}, []string{"weight_kg", "weight_kg"}},
		{"weight too high", []string{"weight_kg"}, ans{"weight_kg": rawJSON(t, 401)}, nil},
		{"weight as text", []string{"weight_kg"}, ans{"weight_kg": rawJSON(t, "12")}, nil},
		{"weight null", []string{"weight_kg"}, ans{"weight_kg": json.RawMessage("null")}, nil},
		{"free text in a choice", []string{"pregnancy_status"}, ans{"pregnancy_status": rawJSON(t, map[string]any{"value": "maybe, give X"})}, nil},
		{"weeks when not pregnant", []string{"pregnancy_status"},
			ans{"pregnancy_status": rawJSON(t, map[string]any{"value": "not_pregnant", "gestation_weeks": 10})}, nil},
		{"weeks out of range", []string{"pregnancy_status"}, ans{"pregnancy_status": rawJSON(t, map[string]any{"value": "pregnant", "gestation_weeks": 50})}, nil},
		{"none with a sign", []string{"danger_signs_child"}, ans{"danger_signs_child": rawJSON(t, []string{"none", "convulsions"})}, nil},
		{"empty checklist", []string{"danger_signs_child"}, ans{"danger_signs_child": rawJSON(t, []string{})}, nil},
		{"unknown sign", []string{"danger_signs_child"}, ans{"danger_signs_child": rawJSON(t, []string{"cough"})}, nil},
		{"no vital", []string{"vital_signs"}, ans{"vital_signs": rawJSON(t, map[string]any{})}, nil},
		{"unknown vital", []string{"vital_signs"}, ans{"vital_signs": rawJSON(t, map[string]any{"note": 1})}, nil},
		{"spo2 out of range", []string{"vital_signs"}, ans{"vital_signs": rawJSON(t, map[string]any{"spo2": 101})}, nil},
		{"age unit", []string{"age"}, ans{"age": rawJSON(t, map[string]any{"value": 1, "unit": "weeks"})}, nil},
		{"age extra key", []string{"age"}, ans{"age": rawJSON(t, map[string]any{"value": 1, "unit": "years", "note": "x"})}, nil},
		{"code outside the catalogue", []string{"blood_type"}, ans{"blood_type": rawJSON(t, "O")}, nil},
		{"four codes", []string{"weight_kg", "age", "vital_signs", "key_findings"}, ans{}, []string{"weight_kg", "age", "vital_signs", "key_findings"}},
	}
	for _, tc := range bad {
		if _, err := c.Answer(tc.codes, tc.a, tc.un); !errors.Is(err, ErrMismatch) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestRender(t *testing.T) {
	c := MustLoad()
	stored := map[string]any{}
	if err := json.Unmarshal([]byte(`{"weight_kg": 12, "pregnancy_status": "pregnant", "gestation_weeks": 20,
		"danger_signs": ["none"], "unavailable": ["vital_signs"]}`), &stored); err != nil {
		t.Fatal(err)
	}
	added, un := c.Render([]string{"weight_kg", "pregnancy_status", "danger_signs_child", "vital_signs", "unknown_code"}, stored)
	want := []string{"12 kg", "Pregnant, 20 weeks", "None of these"}
	if len(added) != len(want) {
		t.Fatalf("added %v", added)
	}
	for i, a := range added {
		if a.Text != want[i] {
			t.Errorf("%s: %q, want %q", a.Code, a.Text, want[i])
		}
	}
	if len(un) != 1 || un[0] != "vital_signs" {
		t.Errorf("unavailable %v", un)
	}
	if items := c.Items([]string{"weight_kg", "unknown_code"}); len(items) != 1 || items[0].Label != "Weight (kg)" {
		t.Errorf("items %v", items)
	}
}
