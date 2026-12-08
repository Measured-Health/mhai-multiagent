package intelpb

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// The golden files are shared with the Python tests in
// services/intelligence/tests/boundary/test_golden_messages.py. Each side
// writes <Name>.<lang>.bin; both decode every .bin and compare it with
// <Name>.json. All values are synthetic.
const goldenDir = "../../../../testdata/proto-golden"

var update = flag.Bool("update", false, "write the Go golden files")

func mustStruct(t *testing.T, m map[string]any) *structpb.Struct {
	t.Helper()
	s, err := structpb.NewStruct(m)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func samples(t *testing.T) map[string]proto.Message {
	t.Helper()
	meta := &ResponseMeta{
		AuditFacts: []*AuditFact{{
			Action:   "query.run",
			Entity:   "clinical_query",
			EntityId: "00000000-0000-4000-8000-000000000001",
			Payload:  mustStruct(t, map[string]any{"agents": 5, "mode": "synthetic"}),
		}},
		ModelVersions: map[string]string{"nli": "synthetic-1", "embedder": "synthetic-2"},
		TimingsMs:     map[string]float64{"mask": 1.5, "generate": 250.25},
	}
	return map[string]proto.Message{
		"Error": &Error{Code: "deadline_exceeded", Retryable: true},
		"AuditFact": &AuditFact{
			Action:   "query.run",
			Entity:   "clinical_query",
			EntityId: "00000000-0000-4000-8000-000000000001",
			Payload:  mustStruct(t, map[string]any{"agents": 5, "mode": "synthetic"}),
		},
		"ResponseMeta": meta,
		"DeadLetter": &DeadLetter{
			JobId:           "00000000-0000-4000-8000-000000000002",
			Type:            "run_query",
			SubjectHospital: "00000000-0000-4000-8000-0000000000a1",
			Attempts:        3,
			Code:            "unauthorized",
			Reason:          "signature",
			Kid:             "synthetic-kid-1",
		},
		"RunQueryJob": &RunQueryJob{QueryId: "00000000-0000-4000-8000-000000000003"},
		"ApproveCorrectionJob": &ApproveCorrectionJob{
			JobId:        "00000000-0000-4000-8000-000000000005",
			CorrectionId: "00000000-0000-4000-8000-000000000006",
		},
		"HealthRequest": &HealthRequest{},
		"HealthResponse": &HealthResponse{
			Meta:          meta,
			ModelsReady:   true,
			DatabaseReady: false,
		},
		"PingRequest": &PingRequest{Text: "hello", HospitalId: "00000000-0000-4000-8000-0000000000a1"},
		"PingResponse": &PingResponse{
			Meta: meta,
			Text: "hello",
		},
		"GrantRequest": &GrantRequest{
			AccessToken: "synthetic-access-token",
			Operation:   "echo.ping",
			Subject:     "inference.v1.echo.ping",
			BodyHash:    "synthetic-body-hash",
			PatientIds:  []string{"00000000-0000-4000-8000-0000000000b1", "00000000-0000-4000-8000-0000000000b2"},
			ReplyPrefix: "_INBOX_bff.clinical.",
			RequestId:   "00000000-0000-4000-8000-000000000004",
			DeadlineMs:  5000,
		},
		"GrantResponse": &GrantResponse{RequestToken: "synthetic-request-token"},
		"GrantRefused":  &GrantRefused{Code: "forbidden"},
		// pipeline.extract_notes (synthetic notes; no person).
		"ExtractNotesRequest":  &ExtractNotesRequest{Notes: "33F c/o fever x3/7, HA. T 38.6. ?malaria"},
		"ExtractNotesResponse": notesResponse(meta),
		"NotesSpan":            span(0, 3),
		"NotesAge":             notesAge(),
		"NotesSex":             &NotesSex{Value: "female", Spans: []*NotesSpan{span(2, 3)}},
		"NotesPregnancy":       &NotesPregnancy{Status: "pregnant", GestationWeeks: proto.Uint32(32), Spans: []*NotesSpan{span(4, 9)}},
		"NotesDuration":        notesDuration(),
		"NotesItem":            fever(),
		"NotesVital":           temperature(),
		"NotesTest":            &NotesTest{Name: "Malaria RDT", Result: "negative", Text: "RDT -ve", Spans: []*NotesSpan{span(40, 47)}},
		"NotesFields":          notesFields(),
		"NotesAbbreviation":    &NotesAbbreviation{Text: "PT", Span: span(50, 52), Meanings: []string{"pregnancy test", "prothrombin time"}},
	}
}

func span(s, e uint32) *NotesSpan { return &NotesSpan{Start: s, End: e} }

func notesAge() *NotesAge {
	return &NotesAge{Value: 33, Unit: "year", Text: "33F", Spans: []*NotesSpan{span(0, 3)}}
}

func notesDuration() *NotesDuration {
	return &NotesDuration{Value: proto.Float64(3), Unit: "day", Text: "x3/7"}
}

func fever() *NotesItem {
	return &NotesItem{Text: "Fever for 3 days (x3/7)", Spans: []*NotesSpan{span(8, 13), span(14, 18)}, Duration: notesDuration()}
}

func temperature() *NotesVital {
	return &NotesVital{Value: 38.6, Text: "T 38.6", Raw: "38.6", Spans: []*NotesSpan{span(24, 30)}}
}

func notesFields() *NotesFields {
	return &NotesFields{
		Age:        notesAge(),
		Sex:        &NotesSex{Value: "female", Spans: []*NotesSpan{span(2, 3)}},
		Complaints: []*NotesItem{fever(), {Text: "Headache (HA)", Spans: []*NotesSpan{span(20, 22)}}},
		Vitals:     map[string]*NotesVital{"temperature_c": temperature()},
		Question:   &NotesItem{Text: "?malaria", Spans: []*NotesSpan{span(32, 40)}},
	}
}

func notesResponse(meta *ResponseMeta) *ExtractNotesResponse {
	return &ExtractNotesResponse{
		Meta:           meta,
		LexiconVersion: "1.0.0",
		MaskedNotes:    "33F c/o fever x3/7, HA. T 38.6. ?malaria",
		Fields:         notesFields(),
		NotFound:       []string{"pregnancy", "tests"},
		Expanded:       []*NotesAbbreviation{{Text: "HA", Span: span(20, 22), Meaning: "headache"}},
		Unread:         []*NotesAbbreviation{{Text: "xyzq", Span: span(41, 45), Reason: "unknown"}},
		Conflicts:      []string{"sex"},
	}
}

func TestGoldenMessagesRoundTrip(t *testing.T) {
	marshal := proto.MarshalOptions{Deterministic: true}
	want := samples(t)

	if *update {
		for name, msg := range want {
			b, err := marshal.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(goldenDir, name+".go.bin"), b, 0o644); err != nil {
				t.Fatal(err)
			}
			jsonPath := filepath.Join(goldenDir, name+".json")
			if cur, err := os.ReadFile(jsonPath); err == nil {
				got := msg.ProtoReflect().New().Interface()
				if protojson.Unmarshal(cur, got) == nil && proto.Equal(got, msg) {
					continue // keep the file byte-for-byte; protojson output is not stable
				}
			}
			j, err := protojson.MarshalOptions{Multiline: true, Indent: "  "}.Marshal(msg)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(jsonPath, append(j, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	// The JSON is the shared source of truth: it must equal what Go builds.
	for name, msg := range want {
		raw, err := os.ReadFile(filepath.Join(goldenDir, name+".json"))
		if err != nil {
			t.Fatalf("%s.json: %v (run with -update)", name, err)
		}
		fromJSON := msg.ProtoReflect().New().Interface()
		if err := protojson.Unmarshal(raw, fromJSON); err != nil {
			t.Fatalf("%s.json: %v", name, err)
		}
		if !proto.Equal(fromJSON, msg) {
			t.Errorf("%s.json differs from the Go sample", name)
		}
	}

	// Every .bin, Go-written and Python-written, decodes to that value.
	bins, err := filepath.Glob(filepath.Join(goldenDir, "*.bin"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(bins)
	byName := map[string]map[string][]byte{}
	for _, p := range bins {
		base := filepath.Base(p)
		parts := strings.Split(base, ".")
		if len(parts) != 3 || (parts[1] != "go" && parts[1] != "py") {
			t.Errorf("unexpected golden file %s", base)
			continue
		}
		msg, ok := want[parts[0]]
		if !ok {
			t.Errorf("golden file %s has no Go sample", base)
			continue
		}
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		got := msg.ProtoReflect().New().Interface()
		if err := proto.Unmarshal(b, got); err != nil {
			t.Errorf("%s: %v", base, err)
			continue
		}
		if !proto.Equal(got, msg) {
			t.Errorf("%s decodes to a different value", base)
		}
		if byName[parts[0]] == nil {
			byName[parts[0]] = map[string][]byte{}
		}
		byName[parts[0]][parts[1]] = b
	}

	// Both languages wrote every message, and with deterministic encoding the
	// bytes are identical.
	for name := range want {
		files := byName[name]
		if files["go"] == nil || files["py"] == nil {
			t.Errorf("%s: need both .go.bin and .py.bin (update both sides)", name)
			continue
		}
		if !bytes.Equal(files["go"], files["py"]) {
			t.Errorf("%s: Go and Python encode different bytes", name)
		}
	}
}
