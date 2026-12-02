// Package clarify is the clarification catalogue (interactive consultations
// design §7.6): the closed list of details MHAI may ask a clinician for, as
// core reads it. The catalogue is embedded (catalogue.yaml, a byte-identical
// copy of the worker's guardrails/rules/clarification-catalogue.yaml; a test
// compares the two), loaded and checked once at start-up.
//
// Core uses it to validate a clarification answer (every requested code
// exactly once, across the answers and "Not available", each value of its
// type and within its bounds; anything else is refused), to turn the answer
// into the guard's structured keys stored on the clarification turn
// (§5.5), and to describe the codes a turn asked for (label, reason and
// input, our own signed-off wording: never model text).
package clarify

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

//go:embed catalogue.yaml
var raw []byte

// Schema is the catalogue file's schema id.
const Schema = "mhai.clarification_catalogue/1"

// MaxCodes is the most codes one clarification asks for (§4.5's ceiling;
// a hospital's clarify_items is at most this).
const MaxCodes = 3

// Choice is one choice of an input.
type Choice struct {
	Value string `yaml:"value" json:"value"`
	Label string `yaml:"label" json:"label"`
}

// Extra is a number asked with one choice (weeks pregnant when Pregnant).
type Extra struct {
	When     string  `yaml:"when" json:"when"`
	Key      string  `yaml:"key" json:"key"`
	Label    string  `yaml:"label" json:"label"`
	Min      float64 `yaml:"min" json:"min"`
	Max      float64 `yaml:"max" json:"max"`
	Required bool    `yaml:"required" json:"required"`
}

// AgeUnit is one unit an age may be given in.
type AgeUnit struct {
	Unit string  `yaml:"unit" json:"unit"`
	Min  float64 `yaml:"min" json:"min"`
	Max  float64 `yaml:"max" json:"max"`
}

// Field is one field of a fields input: a number or a choice.
type Field struct {
	Key     string   `yaml:"key" json:"key"`
	Label   string   `yaml:"label" json:"label"`
	Unit    string   `yaml:"unit,omitempty" json:"unit,omitempty"`
	Min     *float64 `yaml:"min,omitempty" json:"min,omitempty"`
	Max     *float64 `yaml:"max,omitempty" json:"max,omitempty"`
	Step    *float64 `yaml:"step,omitempty" json:"step,omitempty"`
	Choices []Choice `yaml:"choices,omitempty" json:"choices,omitempty"`
}

// Input is what the form asks; the web renders it as given.
type Input struct {
	Type      string    `yaml:"type" json:"type"`
	Unit      string    `yaml:"unit,omitempty" json:"unit,omitempty"`
	Min       *float64  `yaml:"min,omitempty" json:"min,omitempty"`
	Max       *float64  `yaml:"max,omitempty" json:"max,omitempty"`
	Step      *float64  `yaml:"step,omitempty" json:"step,omitempty"`
	Units     []AgeUnit `yaml:"units,omitempty" json:"units,omitempty"`
	Choices   []Choice  `yaml:"choices,omitempty" json:"choices,omitempty"`
	Extra     *Extra    `yaml:"extra,omitempty" json:"extra,omitempty"`
	None      *Choice   `yaml:"none,omitempty" json:"none,omitempty"`
	Fields    []Field   `yaml:"fields,omitempty" json:"fields,omitempty"`
	MinFilled int       `yaml:"min_filled,omitempty" json:"min_filled,omitempty"`
}

// Entry is one catalogue code.
type Entry struct {
	Code     string   `yaml:"code"`
	Label    string   `yaml:"label"`
	Reason   string   `yaml:"reason"`
	Input    Input    `yaml:"input"`
	Fills    []string `yaml:"fills"`
	AskedFor []string `yaml:"asked_for"`
}

// Catalogue is the loaded file.
type Catalogue struct {
	Schema  string  `yaml:"schema"`
	Version string  `yaml:"version"`
	Signoff string  `yaml:"signoff"`
	Entries []Entry `yaml:"entries"`

	byCode map[string]*Entry
	sha    [32]byte
}

var (
	codePattern    = regexp.MustCompile(`^[a-z][a-z0-9_]{1,40}$`)
	keyPattern     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)
	versionPattern = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)
	ruleIDPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	inputTypes     = map[string]bool{"number": true, "age": true, "choice": true, "checklist": true, "fields": true}
	ageUnits       = map[string]float64{"days": 24, "months": 730.5, "years": 8766} // hours per unit (the guard's)
)

var (
	once   sync.Once
	loaded *Catalogue
	errLd  error
)

// Load returns the embedded catalogue, checked. An error means core must not
// start (the worker refuses jobs on the same failure).
func Load() (*Catalogue, error) {
	once.Do(func() { loaded, errLd = Parse(raw) })
	return loaded, errLd
}

// MustLoad is Load for start-up: it panics on a bad catalogue.
func MustLoad() *Catalogue {
	c, err := Load()
	if err != nil {
		panic(err)
	}
	return c
}

// Raw is the embedded file's bytes.
func Raw() []byte { return bytes.Clone(raw) }

// ErrCatalogue is a catalogue that doesn't fit the schema.
var ErrCatalogue = errors.New("clarify: invalid catalogue")

func bad(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrCatalogue, fmt.Sprintf(format, a...))
}

// Parse reads and checks a catalogue.
func Parse(b []byte) (*Catalogue, error) {
	var c Catalogue
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil {
		return nil, bad("yaml: %v", err)
	}
	if c.Schema != Schema {
		return nil, bad("schema %q", c.Schema)
	}
	if !versionPattern.MatchString(c.Version) {
		return nil, bad("version %q", c.Version)
	}
	if len(c.Entries) == 0 || len(c.Entries) > 40 {
		return nil, bad("%d entries", len(c.Entries))
	}
	c.byCode = map[string]*Entry{}
	for i := range c.Entries {
		e := &c.Entries[i]
		if !codePattern.MatchString(e.Code) || c.byCode[e.Code] != nil {
			return nil, bad("code %q", e.Code)
		}
		if strings.TrimSpace(e.Label) == "" || strings.TrimSpace(e.Reason) == "" || len(e.Label) > 80 || len(e.Reason) > 200 {
			return nil, bad("%s: label or reason", e.Code)
		}
		if len(e.Fills) == 0 {
			return nil, bad("%s: fills nothing", e.Code)
		}
		for _, f := range e.Fills {
			if !keyPattern.MatchString(f) {
				return nil, bad("%s: fills %q", e.Code, f)
			}
		}
		for _, r := range e.AskedFor {
			if !ruleIDPattern.MatchString(r) {
				return nil, bad("%s: rule %q", e.Code, r)
			}
		}
		if err := checkInput(e); err != nil {
			return nil, err
		}
		c.byCode[e.Code] = e
	}
	return &c, nil
}

func checkInput(e *Entry) error {
	in := e.Input
	if !inputTypes[in.Type] {
		return bad("%s: input type %q", e.Code, in.Type)
	}
	bounds := func(min, max *float64) bool {
		return min != nil && max != nil && *min <= *max && !math.IsNaN(*min) && !math.IsNaN(*max)
	}
	choices := func(cs []Choice) bool {
		if len(cs) == 0 {
			return false
		}
		seen := map[string]bool{}
		for _, ch := range cs {
			if !keyPattern.MatchString(ch.Value) || seen[ch.Value] || strings.TrimSpace(ch.Label) == "" {
				return false
			}
			seen[ch.Value] = true
		}
		return true
	}
	switch in.Type {
	case "number":
		if !bounds(in.Min, in.Max) || len(e.Fills) != 1 {
			return bad("%s: number", e.Code)
		}
	case "age":
		if len(in.Units) == 0 {
			return bad("%s: age units", e.Code)
		}
		for _, u := range in.Units {
			if _, ok := ageUnits[u.Unit]; !ok || u.Min > u.Max || u.Min < 0 {
				return bad("%s: age unit %q", e.Code, u.Unit)
			}
		}
	case "choice":
		if !choices(in.Choices) {
			return bad("%s: choices", e.Code)
		}
		if x := in.Extra; x != nil {
			if !keyPattern.MatchString(x.Key) || x.Min > x.Max || !slices.ContainsFunc(in.Choices, func(c Choice) bool { return c.Value == x.When }) ||
				!slices.Contains(e.Fills, x.Key) {
				return bad("%s: extra", e.Code)
			}
		}
	case "checklist":
		if !choices(in.Choices) || in.None == nil || !keyPattern.MatchString(in.None.Value) ||
			slices.ContainsFunc(in.Choices, func(c Choice) bool { return c.Value == in.None.Value }) || len(e.Fills) != 1 {
			return bad("%s: checklist", e.Code)
		}
	case "fields":
		if len(in.Fields) == 0 || in.MinFilled < 1 || in.MinFilled > len(in.Fields) {
			return bad("%s: fields", e.Code)
		}
		seen := map[string]bool{}
		for _, f := range in.Fields {
			if !keyPattern.MatchString(f.Key) || seen[f.Key] || !slices.Contains(e.Fills, f.Key) {
				return bad("%s: field %q", e.Code, f.Key)
			}
			seen[f.Key] = true
			if (f.Choices == nil) == (f.Min == nil) || (f.Choices == nil && !bounds(f.Min, f.Max)) ||
				(f.Choices != nil && !choices(f.Choices)) {
				return bad("%s: field %q bounds or choices", e.Code, f.Key)
			}
		}
	}
	return nil
}

// Entry returns a code's entry.
func (c *Catalogue) Entry(code string) (*Entry, bool) {
	e, ok := c.byCode[code]
	return e, ok
}

// Has reports whether code is in the catalogue.
func (c *Catalogue) Has(code string) bool {
	_, ok := c.byCode[code]
	return ok
}

// Item is one requested code as the thread shows it: our own wording and
// the input to render.
type Item struct {
	Code   string `json:"code"`
	Label  string `json:"label"`
	Reason string `json:"reason"`
	Input  Input  `json:"input"`
}

// Items describes codes, in order. A code outside the catalogue (a stored
// clarification of another catalogue version) is left out: never shown.
func (c *Catalogue) Items(codes []string) []Item {
	out := []Item{}
	for _, code := range codes {
		if e, ok := c.byCode[code]; ok {
			out = append(out, Item{Code: e.Code, Label: e.Label, Reason: e.Reason, Input: e.Input})
		}
	}
	return out
}

// ErrMismatch is an answer that doesn't fit the open clarification: an
// extra, missing or repeated code, or a value of the wrong type or out of
// its bounds (422 clarification_mismatch).
var ErrMismatch = errors.New("clarify: answers don't match the clarification")

// Added is one answered code, for the thread view.
type Added struct {
	Code  string `json:"code"`
	Label string `json:"label"`
	Text  string `json:"text"`
}

// Answer checks a clarification's answers against the requested codes:
// every code exactly once, across answers and unavailable. It returns the
// case additions to store on the clarification turn (§5.5: each value
// under the guard's structured keys, plus "unavailable": [codes]).
func (c *Catalogue) Answer(requested []string, answers map[string]json.RawMessage, unavailable []string) (map[string]any, error) {
	if len(requested) == 0 || len(requested) > MaxCodes {
		return nil, ErrMismatch
	}
	seen := map[string]bool{}
	for _, code := range unavailable {
		if seen[code] {
			return nil, ErrMismatch
		}
		seen[code] = true
	}
	for code := range answers {
		if seen[code] {
			return nil, ErrMismatch
		}
		seen[code] = true
	}
	if len(seen) != len(requested) {
		return nil, ErrMismatch
	}
	for _, code := range requested {
		if !seen[code] {
			return nil, ErrMismatch
		}
	}
	out := map[string]any{}
	for _, code := range requested {
		v, ok := answers[code]
		if !ok {
			continue
		}
		e, ok := c.byCode[code]
		if !ok {
			return nil, ErrMismatch
		}
		vals, err := e.value(v)
		if err != nil {
			return nil, ErrMismatch
		}
		for k, x := range vals {
			out[k] = x
		}
	}
	un := slices.Clone(unavailable)
	slices.Sort(un)
	if un == nil {
		un = []string{}
	}
	out["unavailable"] = un
	return out, nil
}

func inBounds(x float64, min, max *float64) bool {
	return !math.IsNaN(x) && !math.IsInf(x, 0) && min != nil && max != nil && x >= *min && x <= *max
}

// number decodes a JSON number (never a string).
func number(raw json.RawMessage) (float64, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0, false
	}
	var x float64
	if err := json.Unmarshal(raw, &x); err != nil {
		return 0, false
	}
	return x, true
}

func strict(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data")
	}
	return nil
}

// value checks one answer and returns the structured keys it fills.
func (e *Entry) value(raw json.RawMessage) (map[string]any, error) {
	in := e.Input
	switch in.Type {
	case "number":
		x, ok := number(raw)
		if !ok || !inBounds(x, in.Min, in.Max) {
			return nil, ErrMismatch
		}
		return map[string]any{e.Fills[0]: x}, nil
	case "age":
		var a struct {
			Value *json.RawMessage `json:"value"`
			Unit  string           `json:"unit"`
		}
		if strict(raw, &a) != nil || a.Value == nil {
			return nil, ErrMismatch
		}
		x, ok := number(*a.Value)
		i := slices.IndexFunc(in.Units, func(u AgeUnit) bool { return u.Unit == a.Unit })
		if !ok || i < 0 || x < in.Units[i].Min || x > in.Units[i].Max {
			return nil, ErrMismatch
		}
		hours := x * ageUnits[a.Unit]
		return map[string]any{"age_years": math.Round(hours/8766*100) / 100, "age_hours": math.Round(hours)}, nil
	case "choice":
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil || obj == nil {
			return nil, ErrMismatch
		}
		var v string
		if json.Unmarshal(obj["value"], &v) != nil || !slices.ContainsFunc(in.Choices, func(c Choice) bool { return c.Value == v }) {
			return nil, ErrMismatch
		}
		out := map[string]any{e.Fills[0]: v}
		for k, x := range obj {
			switch {
			case k == "value":
			case in.Extra != nil && k == in.Extra.Key && v == in.Extra.When:
				n, ok := number(x)
				if !ok || n < in.Extra.Min || n > in.Extra.Max || n != math.Trunc(n) {
					return nil, ErrMismatch
				}
				out[k] = n
			default:
				return nil, ErrMismatch
			}
		}
		if in.Extra != nil && in.Extra.Required && v == in.Extra.When {
			if _, ok := out[in.Extra.Key]; !ok {
				return nil, ErrMismatch
			}
		}
		return out, nil
	case "checklist":
		var vs []string
		if strict(raw, &vs) != nil || len(vs) == 0 || len(vs) > len(in.Choices) {
			return nil, ErrMismatch
		}
		seen := map[string]bool{}
		for _, v := range vs {
			ok := v == in.None.Value || slices.ContainsFunc(in.Choices, func(c Choice) bool { return c.Value == v })
			if !ok || seen[v] {
				return nil, ErrMismatch
			}
			seen[v] = true
		}
		if seen[in.None.Value] && len(vs) != 1 {
			return nil, ErrMismatch // "None of these" with a sign ticked
		}
		slices.Sort(vs)
		return map[string]any{e.Fills[0]: vs}, nil
	case "fields":
		var obj map[string]json.RawMessage
		if json.Unmarshal(raw, &obj) != nil || len(obj) < in.MinFilled || len(obj) > len(in.Fields) {
			return nil, ErrMismatch
		}
		out := map[string]any{}
		for k, x := range obj {
			i := slices.IndexFunc(in.Fields, func(f Field) bool { return f.Key == k })
			if i < 0 {
				return nil, ErrMismatch
			}
			f := in.Fields[i]
			if f.Choices != nil {
				var v string
				if json.Unmarshal(x, &v) != nil || !slices.ContainsFunc(f.Choices, func(c Choice) bool { return c.Value == v }) {
					return nil, ErrMismatch
				}
				out[k] = v
				continue
			}
			n, ok := number(x)
			if !ok || !inBounds(n, f.Min, f.Max) {
				return nil, ErrMismatch
			}
			out[k] = n
		}
		return out, nil
	}
	return nil, ErrMismatch
}

// Render is the thread view of one clarification turn's stored additions:
// each answered code, in the requested order, in the catalogue's wording
// ("Weight (kg)": "12"). Values outside the catalogue are not shown.
func (c *Catalogue) Render(requested []string, stored map[string]any) (added []Added, unavailable []string) {
	added, unavailable = []Added{}, []string{}
	un := map[string]bool{}
	if xs, ok := stored["unavailable"].([]any); ok {
		for _, x := range xs {
			if s, ok := x.(string); ok {
				un[s] = true
			}
		}
	}
	for _, code := range requested {
		e, ok := c.byCode[code]
		if !ok {
			continue
		}
		if un[code] {
			unavailable = append(unavailable, code)
			continue
		}
		if text, ok := e.render(stored); ok {
			added = append(added, Added{Code: code, Label: e.Label, Text: text})
		}
	}
	return added, unavailable
}

func num(v any) (float64, bool) {
	x, ok := v.(float64)
	return x, ok && !math.IsNaN(x) && !math.IsInf(x, 0)
}

func fmtNum(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }

func choiceLabel(cs []Choice, v any) (string, bool) {
	s, ok := v.(string)
	if !ok {
		return "", false
	}
	i := slices.IndexFunc(cs, func(c Choice) bool { return c.Value == s })
	if i < 0 {
		return "", false
	}
	return cs[i].Label, true
}

func (e *Entry) render(stored map[string]any) (string, bool) {
	in := e.Input
	switch in.Type {
	case "number":
		x, ok := num(stored[e.Fills[0]])
		if !ok || !inBounds(x, in.Min, in.Max) {
			return "", false
		}
		return fmtNum(x) + " " + in.Unit, true
	case "age":
		h, ok := num(stored["age_hours"])
		if !ok || h < 0 {
			return "", false
		}
		switch {
		case h < 24*91:
			return fmtNum(math.Round(h/24)) + " days", true
		case h < 8766*5:
			return fmtNum(math.Round(h/730.5)) + " months", true
		}
		return fmtNum(math.Round(h/8766)) + " years", true
	case "choice":
		label, ok := choiceLabel(in.Choices, stored[e.Fills[0]])
		if !ok {
			return "", false
		}
		if x := in.Extra; x != nil && stored[e.Fills[0]] == x.When {
			if n, ok := num(stored[x.Key]); ok && n >= x.Min && n <= x.Max {
				label += ", " + fmtNum(n) + " weeks"
			}
		}
		return label, true
	case "checklist":
		xs, ok := stored[e.Fills[0]].([]any)
		if !ok || len(xs) == 0 {
			return "", false
		}
		parts := []string{}
		for _, x := range xs {
			if x == in.None.Value {
				return in.None.Label, true
			}
			l, ok := choiceLabel(in.Choices, x)
			if !ok {
				return "", false
			}
			parts = append(parts, l)
		}
		return strings.Join(parts, "; "), true
	case "fields":
		parts := []string{}
		for _, f := range in.Fields {
			v, ok := stored[f.Key]
			if !ok {
				continue
			}
			if f.Choices != nil {
				if l, ok := choiceLabel(f.Choices, v); ok {
					parts = append(parts, f.Label+": "+l)
				}
				continue
			}
			if x, ok := num(v); ok && inBounds(x, f.Min, f.Max) {
				parts = append(parts, f.Label+" "+fmtNum(x)+" "+f.Unit)
			}
		}
		if len(parts) == 0 {
			return "", false
		}
		return strings.Join(parts, "; "), true
	}
	return "", false
}
