package notes

import (
	"errors"
	"math"
	"regexp"
	"slices"
	"unicode/utf8"

	intelpb "github.com/Measured-Health/mhai-multiagent/services/core/internal/intelpb"
)

// The reply's bounds (design §5.6). A worker reply outside any of them is
// refused whole (503 unavailable), never trimmed or passed on: core is the
// boundary the app trusts (design §15.3 S2).
const (
	// MaxMasked is the longest masked_notes, in code points: masking can
	// lengthen the 6,000 the clinician sent.
	MaxMasked = 6600
	// maxText is the longest value of any field, in code points (a
	// question with its abbreviations expanded in brackets can be longer
	// than the notes it came from).
	maxText       = 2 * MaxMasked
	maxComplaints = 20
	maxItems      = 30
	maxMeds       = 20
	// maxExpanded bounds the expanded abbreviations: one per lexicon entry
	// at most (about 250 in lexicon 1.0.0).
	maxExpanded = 500
	maxSpans    = 64
	maxMeanings = 10
	maxAgeYears = 120
	maxGestWks  = 45
)

// Fields are the parser's fields, in the order the design lists them
// (§5.3); not_found names only these.
var Fields = []string{"age", "sex", "pregnancy", "complaints", "vitals", "findings", "tests", "medications",
	"history", "allergies", "negatives", "question"}

// VitalKeys are the vital signs the parser reads, each in its own unit.
var VitalKeys = []string{"temperature_c", "systolic_bp", "diastolic_bp", "heart_rate", "respiratory_rate", "spo2",
	"weight_kg", "glucose_mg_dl"}

var (
	ageUnits        = []string{"year", "month", "week", "day"}
	durationUnits   = []string{"", "hour", "day", "week", "month", "year"}
	sexes           = []string{"female", "male"}
	pregnancyStates = []string{"pregnant", "not_pregnant"}
	conflictFields  = []string{"age", "sex", "pregnancy"}
	unreadReasons   = []string{"unknown", "implausible"}
	lexiconVersion  = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}\.[0-9]{1,3}$`)
)

// errReply is any reply that doesn't validate. It names nothing of the
// reply: the log says notes_reply_invalid, never a value.
var errReply = errors.New("notes: reply out of bounds")

// Span is [start, end) in Unicode code points of masked_notes.
type Span [2]int

// AgeOut is the age as written: value in unit.
type AgeOut struct {
	Value int    `json:"value"`
	Unit  string `json:"unit"`
	Text  string `json:"text"`
	Spans []Span `json:"spans"`
}

// SexOut is female or male, only when the notes say so.
type SexOut struct {
	Value string `json:"value"`
	Spans []Span `json:"spans"`
}

// PregnancyOut is pregnant or not_pregnant, only when the notes say so.
type PregnancyOut struct {
	Status         string `json:"status"`
	GestationWeeks *int   `json:"gestation_weeks"`
	Spans          []Span `json:"spans"`
}

// DurationOut is a complaint's duration as written; value and unit only
// when they could be read.
type DurationOut struct {
	Value *float64 `json:"value"`
	Unit  *string  `json:"unit"`
	Text  string   `json:"text"`
}

// ItemOut is one placed piece of text.
type ItemOut struct {
	Text     string       `json:"text"`
	Spans    []Span       `json:"spans"`
	Duration *DurationOut `json:"duration"`
}

// VitalOut is one vital sign in its key's unit.
type VitalOut struct {
	Value float64 `json:"value"`
	Text  string  `json:"text"`
	Raw   string  `json:"raw"`
	Spans []Span  `json:"spans"`
}

// TestOut is a test and its result as written.
type TestOut struct {
	Name   string `json:"name"`
	Result string `json:"result"`
	Text   string `json:"text"`
	Spans  []Span `json:"spans"`
}

// FieldsOut are the fields found; null or an empty list or map is not
// found.
type FieldsOut struct {
	Age         *AgeOut             `json:"age"`
	Sex         *SexOut             `json:"sex"`
	Pregnancy   *PregnancyOut       `json:"pregnancy"`
	Complaints  []ItemOut           `json:"complaints"`
	Vitals      map[string]VitalOut `json:"vitals"`
	Findings    []ItemOut           `json:"findings"`
	Tests       []TestOut           `json:"tests"`
	Medications []ItemOut           `json:"medications"`
	History     []ItemOut           `json:"history"`
	Allergies   []ItemOut           `json:"allergies"`
	Negatives   []ItemOut           `json:"negatives"`
	Question    *ItemOut            `json:"question"`
	Unplaced    []ItemOut           `json:"unplaced"`
}

// ExpandedOut is shorthand MHAI read: its meaning.
type ExpandedOut struct {
	Text    string `json:"text"`
	Meaning string `json:"meaning"`
	Span    Span   `json:"span"`
}

// UnreadOut is shorthand or a value MHAI couldn't read, and why.
type UnreadOut struct {
	Text   string `json:"text"`
	Reason string `json:"reason"`
	Span   Span   `json:"span"`
}

// AmbiguousOut is shorthand with more than one meaning, never chosen
// between.
type AmbiguousOut struct {
	Text     string   `json:"text"`
	Meanings []string `json:"meanings"`
	Span     Span     `json:"span"`
}

// AbbreviationsOut are the three lists.
type AbbreviationsOut struct {
	Expanded  []ExpandedOut  `json:"expanded"`
	Unread    []UnreadOut    `json:"unread"`
	Ambiguous []AmbiguousOut `json:"ambiguous"`
}

// ExtractOut is POST /notes/extract's 200 body.
type ExtractOut struct {
	LexiconVersion string           `json:"lexicon_version"`
	MaskedNotes    string           `json:"masked_notes"`
	Fields         FieldsOut        `json:"fields"`
	NotFound       []string         `json:"not_found"`
	Conflicts      []string         `json:"conflicts"`
	Abbreviations  AbbreviationsOut `json:"abbreviations"`
}

// counts are the audit entry's numbers.
type counts struct {
	found, notFound, unread, ambiguous int
}

// checker validates one reply against its masked notes' length.
type checker struct {
	n   int // code points of masked_notes
	bad bool
}

func (c *checker) text(s string, allowEmpty bool) string {
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxText || (!allowEmpty && s == "") {
		c.bad = true
	}
	return s
}

func (c *checker) span(s *intelpb.NotesSpan) Span {
	if s == nil || s.GetStart() > s.GetEnd() || int(s.GetEnd()) > c.n {
		c.bad = true
		return Span{}
	}
	return Span{int(s.GetStart()), int(s.GetEnd())}
}

func (c *checker) spans(in []*intelpb.NotesSpan) []Span {
	if len(in) == 0 || len(in) > maxSpans {
		c.bad = true
	}
	out := make([]Span, 0, len(in))
	for _, s := range in {
		out = append(out, c.span(s))
	}
	return out
}

func (c *checker) finite(f float64) float64 {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.bad = true
		return 0
	}
	return f
}

func (c *checker) oneOf(v string, set []string) string {
	if !slices.Contains(set, v) {
		c.bad = true
	}
	return v
}

func (c *checker) item(in *intelpb.NotesItem) ItemOut {
	if in == nil {
		c.bad = true
		return ItemOut{Spans: []Span{}}
	}
	out := ItemOut{Text: c.text(in.GetText(), false), Spans: c.spans(in.GetSpans())}
	if d := in.GetDuration(); d != nil {
		do := &DurationOut{Text: c.text(d.GetText(), false)}
		if d.Value != nil {
			v := c.finite(d.GetValue())
			if v < 0 {
				c.bad = true
			}
			do.Value = &v
		}
		if u := c.oneOf(d.GetUnit(), durationUnits); u != "" {
			do.Unit = &u
		}
		out.Duration = do
	}
	return out
}

func (c *checker) items(in []*intelpb.NotesItem, max int) []ItemOut {
	if len(in) > max {
		c.bad = true
	}
	out := make([]ItemOut, 0, len(in))
	for _, it := range in {
		out = append(out, c.item(it))
	}
	return out
}

// toOut checks resp and builds the reply, or errReply. Nothing of a
// refused reply is kept or logged.
func toOut(resp *intelpb.ExtractNotesResponse) (ExtractOut, counts, error) {
	masked := resp.GetMaskedNotes()
	if !utf8.ValidString(masked) {
		return ExtractOut{}, counts{}, errReply
	}
	c := &checker{n: utf8.RuneCountInString(masked)}
	if c.n == 0 || c.n > MaxMasked || !lexiconVersion.MatchString(resp.GetLexiconVersion()) || resp.GetFields() == nil {
		return ExtractOut{}, counts{}, errReply
	}
	f := resp.GetFields()
	out := ExtractOut{LexiconVersion: resp.GetLexiconVersion(), MaskedNotes: masked, NotFound: []string{}, Conflicts: []string{},
		Abbreviations: AbbreviationsOut{Expanded: []ExpandedOut{}, Unread: []UnreadOut{}, Ambiguous: []AmbiguousOut{}}}
	fo := &out.Fields
	if a := f.GetAge(); a != nil {
		unit := c.oneOf(a.GetUnit(), ageUnits)
		if (unit == "year" && (a.GetValue() < 1 || a.GetValue() > maxAgeYears)) || a.GetValue() > 1000 {
			c.bad = true
		}
		fo.Age = &AgeOut{Value: int(a.GetValue()), Unit: unit, Text: c.text(a.GetText(), true), Spans: c.spans(a.GetSpans())}
	}
	if s := f.GetSex(); s != nil {
		fo.Sex = &SexOut{Value: c.oneOf(s.GetValue(), sexes), Spans: c.spans(s.GetSpans())}
	}
	if p := f.GetPregnancy(); p != nil {
		po := &PregnancyOut{Status: c.oneOf(p.GetStatus(), pregnancyStates), Spans: c.spans(p.GetSpans())}
		if p.GestationWeeks != nil {
			w := int(p.GetGestationWeeks())
			if w > maxGestWks || p.GetStatus() != "pregnant" {
				c.bad = true
			}
			po.GestationWeeks = &w
		}
		fo.Pregnancy = po
	}
	fo.Complaints = c.items(f.GetComplaints(), maxComplaints)
	fo.Vitals = map[string]VitalOut{}
	if len(f.GetVitals()) > len(VitalKeys) {
		c.bad = true
	}
	for k, v := range f.GetVitals() {
		if !slices.Contains(VitalKeys, k) || v == nil {
			c.bad = true
			continue
		}
		fo.Vitals[k] = VitalOut{Value: c.finite(v.GetValue()), Text: c.text(v.GetText(), false), Raw: c.text(v.GetRaw(), true),
			Spans: c.spans(v.GetSpans())}
	}
	fo.Findings = c.items(f.GetFindings(), maxItems)
	if len(f.GetTests()) > maxItems {
		c.bad = true
	}
	fo.Tests = make([]TestOut, 0, len(f.GetTests()))
	for _, t := range f.GetTests() {
		if t == nil {
			c.bad = true
			continue
		}
		fo.Tests = append(fo.Tests, TestOut{Name: c.text(t.GetName(), false), Result: c.text(t.GetResult(), true),
			Text: c.text(t.GetText(), false), Spans: c.spans(t.GetSpans())})
	}
	fo.Medications = c.items(f.GetMedications(), maxMeds)
	fo.History = c.items(f.GetHistory(), maxItems)
	fo.Allergies = c.items(f.GetAllergies(), maxItems)
	fo.Negatives = c.items(f.GetNegatives(), maxItems)
	if q := f.GetQuestion(); q != nil {
		qo := c.item(q)
		fo.Question = &qo
	}
	fo.Unplaced = c.items(f.GetUnplaced(), maxItems)
	for _, n := range resp.GetNotFound() {
		if slices.Contains(out.NotFound, c.oneOf(n, Fields)) {
			c.bad = true
		}
		out.NotFound = append(out.NotFound, n)
	}
	for _, n := range resp.GetConflicts() {
		if slices.Contains(out.Conflicts, c.oneOf(n, conflictFields)) {
			c.bad = true
		}
		out.Conflicts = append(out.Conflicts, n)
	}
	if len(resp.GetExpanded()) > maxExpanded || len(resp.GetUnread()) > maxItems || len(resp.GetAmbiguous()) > maxItems {
		c.bad = true
	}
	for _, a := range resp.GetExpanded() {
		if a == nil {
			c.bad = true
			continue
		}
		out.Abbreviations.Expanded = append(out.Abbreviations.Expanded, ExpandedOut{Text: c.text(a.GetText(), false),
			Meaning: c.text(a.GetMeaning(), false), Span: c.span(a.GetSpan())})
	}
	for _, a := range resp.GetUnread() {
		if a == nil {
			c.bad = true
			continue
		}
		out.Abbreviations.Unread = append(out.Abbreviations.Unread, UnreadOut{Text: c.text(a.GetText(), false),
			Reason: c.oneOf(a.GetReason(), unreadReasons), Span: c.span(a.GetSpan())})
	}
	for _, a := range resp.GetAmbiguous() {
		if a == nil {
			c.bad = true
			continue
		}
		ms := a.GetMeanings()
		if len(ms) < 2 || len(ms) > maxMeanings {
			c.bad = true
		}
		meanings := make([]string, 0, len(ms))
		for _, m := range ms {
			meanings = append(meanings, c.text(m, false))
		}
		out.Abbreviations.Ambiguous = append(out.Abbreviations.Ambiguous, AmbiguousOut{Text: c.text(a.GetText(), false),
			Meanings: meanings, Span: c.span(a.GetSpan())})
	}
	if c.bad {
		return ExtractOut{}, counts{}, errReply
	}
	return out, countsOf(out), nil
}

// countsOf counts what the audit entry records: the fields found (of the
// twelve), the fields not found, and the unread and ambiguous shorthand.
func countsOf(o ExtractOut) counts {
	f := o.Fields
	present := []bool{f.Age != nil, f.Sex != nil, f.Pregnancy != nil, len(f.Complaints) > 0, len(f.Vitals) > 0,
		len(f.Findings) > 0, len(f.Tests) > 0, len(f.Medications) > 0, len(f.History) > 0, len(f.Allergies) > 0,
		len(f.Negatives) > 0, f.Question != nil}
	n := 0
	for _, p := range present {
		if p {
			n++
		}
	}
	return counts{found: n, notFound: len(o.NotFound), unread: len(o.Abbreviations.Unread),
		ambiguous: len(o.Abbreviations.Ambiguous)}
}
