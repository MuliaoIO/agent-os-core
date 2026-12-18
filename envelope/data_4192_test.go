package envelope

import (
	"encoding/json"
	"strings"
	"testing"
)

// #4192: data rides MessagePayload as the sender's bytes through a decode
// and re-encode of the struct (OwnerLetter: owner_letter_test.go).
func TestDataKeepsItsBytes(t *testing.T) {
	data := `{"zeta":1,"alpha":{"b":2,"a":1},"big":12345678901234567890123}`
	for name, v := range map[string]any{"message": &MessagePayload{}} {
		t.Run(name, func(t *testing.T) {
			if err := json.Unmarshal([]byte(`{"text":"x","data":`+data+`}`), v); err != nil {
				t.Fatal(err)
			}
			out, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(out), `"data":`+data) {
				t.Fatalf("re-encoded %s", out)
			}
		})
	}
	// AC-16: none given, none on the wire.
	out, _ := json.Marshal(MessagePayload{Text: "x"})
	if strings.Contains(string(out), "data") {
		t.Fatalf("empty data on the wire: %s", out)
	}
}

func TestAddressRunIsExclusive(t *testing.T) {
	run := &RunRef{Run: "R", Node: "n"}
	if err := (&Address{Socket: "unix:///a", Run: run}).Validate(); err != nil {
		t.Fatalf("run alone: %v", err)
	}
	for name, a := range map[string]*Address{
		"run + session": {Run: run, Session: &SessionRef{ID: "x"}},
		"run + channel": {Run: run, Channel: &ChannelRef{Channel: "telegram"}},
	} {
		if err := a.Validate(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestHasData(t *testing.T) {
	for raw, want := range map[string]bool{
		``: false, `null`: false, ` null `: false, `  `: false,
		`{}`: true, `{"a":1}`: true,
	} {
		if got := HasData(json.RawMessage(raw)); got != want {
			t.Errorf("HasData(%q) = %v, want %v", raw, got, want)
		}
	}
}

func TestCheckData(t *testing.T) {
	for in, want := range map[string]string{
		`{"a":1}`:   "",
		` {"a":1} `: "",
		`[1]`:       "got an array",
		`"x"`:       "got a string",
		`1`:         "got a number",
		`null`:      "got null",
		`{`:         "not valid JSON",
		`{"k":"` + strings.Repeat("x", MaxDataBytes) + `"}`: "attachments",
	} {
		err := CheckData(json.RawMessage(in))
		if (want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("CheckData(%.20s…) = %v, want %q", in, err, want)
		}
	}
}
