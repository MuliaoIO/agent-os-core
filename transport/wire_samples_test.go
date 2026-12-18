package transport

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// The envelope samples every program goes by (docs/wire/envelope.samples.json):
// each frame goes through parseFrame, the decode an agent's socket runs on
// every line, and each message payload through the same json decode the
// agent's message.in handler runs (parseMessageIn).

type wireSample struct {
	Why     string          `json:"why"`
	Line    json.RawMessage `json:"line"`
	Raw     *string         `json:"raw"`
	Payload json.RawMessage `json:"payload"`
	Data    json.RawMessage `json:"data"`
	OverMax bool            `json:"data_over_limit"`
	Code    string          `json:"code"`
	ReadsAs json.RawMessage `json:"reads_as"`
}

type wireSection struct {
	Valid    []wireSample `json:"valid"`
	Refuse   []wireSample `json:"refuse"`
	Tolerate []wireSample `json:"tolerate"`
}

func TestRepo_WireEnvelopeSamples(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "docs", "wire", "envelope.samples.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]json.RawMessage
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	sections := map[string]func(*testing.T, string, wireSample){
		"frame":           frameSample,
		"message_payload": messagePayloadSample,
		"data":            dataSample,
		"message_lookup":  lookupSample,
		// Answers: what agentctl send --check and agentctl status decode
		// (json into the envelope type), and what the agent encodes.
		"message_lookup_result": answerSample[envelope.MessageLookupResultPayload],
		"pong":                  answerSample[envelope.PongPayload],
	}
	for key := range file {
		if key == "_about" || key == "tested_by" {
			continue
		}
		if sections[key] == nil {
			t.Errorf("section %q: no test reads it — add it to TestRepo_WireEnvelopeSamples", key)
		}
	}
	for name, judge := range sections {
		var sec wireSection
		dec := json.NewDecoder(bytes.NewReader(file[name]))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&sec); err != nil {
			t.Fatalf("section %q: %v", name, err)
		}
		if len(sec.Valid) == 0 || len(sec.Refuse) == 0 {
			t.Errorf("section %q: needs at least one valid and one refuse sample", name)
		}
		for cat, list := range map[string][]wireSample{"valid": sec.Valid, "refuse": sec.Refuse, "tolerate": sec.Tolerate} {
			for _, s := range list {
				t.Run(name+"/"+cat+"/"+s.Why, func(t *testing.T) { judge(t, cat, s) })
			}
		}
	}
}

func frameSample(t *testing.T, cat string, s wireSample) {
	line := []byte(s.Line)
	if s.Raw != nil {
		line = []byte(*s.Raw)
	}
	if len(line) == 0 {
		t.Fatal("sample has neither line nor raw")
	}
	env, errEnv, ok := parseFrame(line)
	if cat == "refuse" {
		if ok {
			t.Fatalf("taken, want refused with %q", s.Code)
		}
		if got := errorCode(t, errEnv); got != s.Code || s.Code == "" {
			t.Fatalf("refused with %q, want %q", got, s.Code)
		}
		return
	}
	if !ok {
		t.Fatalf("refused with %q, want taken", errorCode(t, errEnv))
	}
	want := s.Line
	if cat == "tolerate" {
		if len(s.ReadsAs) == 0 {
			t.Fatal("a tolerate sample needs reads_as")
		}
		want = s.ReadsAs
	}
	sameJSON(t, env, want)
}

func messagePayloadSample(t *testing.T, cat string, s wireSample) {
	var p envelope.MessagePayload
	err := json.Unmarshal(s.Payload, &p)
	if cat == "refuse" {
		// parseMessageIn answers a payload it cannot decode with malformed.
		if err == nil {
			t.Fatalf("decoded, want refused (%s)", s.Code)
		}
		if s.Code != string(envelope.ErrMalformed) {
			t.Fatalf("sample says %q; a payload that does not decode is refused as %q", s.Code, envelope.ErrMalformed)
		}
		return
	}
	if err != nil {
		t.Fatalf("does not decode: %v", err)
	}
	want := s.Payload
	if cat == "tolerate" {
		if len(s.ReadsAs) == 0 {
			t.Fatal("a tolerate sample needs reads_as")
		}
		want = s.ReadsAs
	}
	sameJSON(t, p, want)
}

// lookupSample judges a message.lookup payload as the agent's handler
// does (handleMessageLookup): decode, then read envelope_id as a ULID.
func lookupSample(t *testing.T, cat string, s wireSample) {
	var p envelope.MessageLookupPayload
	err := json.Unmarshal(s.Payload, &p)
	if err == nil {
		_, err = p.Minted()
	}
	if cat == "refuse" {
		if err == nil {
			t.Fatalf("taken, want refused (%s)", s.Code)
		}
		if s.Code != string(envelope.ErrMalformed) {
			t.Fatalf("sample says %q; the handler refuses a lookup it cannot read as %q", s.Code, envelope.ErrMalformed)
		}
		return
	}
	if err != nil {
		t.Fatalf("refused: %v", err)
	}
	sameJSON(t, p, readsAs(t, cat, s))
}

// answerSample judges the payload of an answer: decoded into T, and for a
// valid one, T encoded gives the sample back (what the writer sends). A
// reader does not answer an answer, so a refusal has no code.
func answerSample[T any](t *testing.T, cat string, s wireSample) {
	var p T
	err := json.Unmarshal(s.Payload, &p)
	if cat == "refuse" {
		if err == nil {
			t.Fatal("decoded, want refused")
		}
		if s.Code != "" {
			t.Fatalf("sample says code %q; nobody answers an answer", s.Code)
		}
		return
	}
	if err != nil {
		t.Fatalf("does not decode: %v", err)
	}
	sameJSON(t, p, readsAs(t, cat, s))
}

// readsAs is what a taken sample must read as: itself, or for a tolerate
// sample its reads_as.
func readsAs(t *testing.T, cat string, s wireSample) json.RawMessage {
	t.Helper()
	if cat != "tolerate" {
		return s.Payload
	}
	if len(s.ReadsAs) == 0 {
		t.Fatal("a tolerate sample needs reads_as")
	}
	return s.ReadsAs
}

func dataSample(t *testing.T, cat string, s wireSample) {
	data := []byte(s.Data)
	if s.OverMax {
		data = []byte(`{"k":"` + strings.Repeat("x", envelope.MaxDataBytes) + `"}`)
	}
	if len(data) == 0 {
		t.Fatal("sample has no data")
	}
	if cat == "tolerate" {
		if envelope.HasData(data) {
			t.Fatalf("%s reads as data; a tolerate sample here is one that is no data at all", data)
		}
		return
	}
	if !envelope.HasData(data) {
		t.Fatalf("%s reads as no data", data)
	}
	err := envelope.CheckData(data)
	if cat == "refuse" && err == nil {
		t.Fatal("taken, want refused")
	}
	if cat == "valid" && err != nil {
		t.Fatalf("refused: %v", err)
	}
}

func errorCode(t *testing.T, env envelope.Envelope) string {
	t.Helper()
	if env.Kind != envelope.KindError {
		t.Fatalf("answer is %q, not an error envelope", env.Kind)
	}
	var p envelope.ErrorPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return string(p.Code)
}

// sameJSON says whether got, encoded, is the same JSON value as want
// (numbers compared as written, key order ignored).
func sameJSON(t *testing.T, got any, want json.RawMessage) {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(jsonValue(t, b), jsonValue(t, want)) {
		t.Fatalf("reads as\n  %s\nwant\n  %s", b, want)
	}
}

func jsonValue(t *testing.T, b []byte) any {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return v
}
