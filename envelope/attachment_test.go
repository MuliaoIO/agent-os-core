package envelope

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestAudioMimeToFormat pins the v0.1 whitelist mapping. Outside
// the whitelist returns "" so freeze falls back to placeholder.
// (Moved from internal/agent/context_test.go in #948 T1 when the
// helper was extracted into this package.)
func TestAudioMimeToFormat(t *testing.T) {
	cases := []struct {
		mime string
		want string
	}{
		{"audio/ogg", "ogg"},
		{"audio/ogg; codecs=opus", "ogg"},
		{"AUDIO/OGG", "ogg"}, // case-insensitive
		{"audio/mpeg", "mp3"},
		{"audio/wav", "wav"},
		{"audio/x-wav", "wav"},
		{"audio/wave", "wav"},
		{"audio/mp4", "m4a"},
		{"audio/m4a", "m4a"},
		{"audio/x-m4a", "m4a"},
		{"audio/aac", ""}, // outside whitelist
		{"audio/flac", ""},
		{"image/png", ""}, // wrong family
		{"", ""},
	}
	for _, tc := range cases {
		if got := AudioMimeToFormat(tc.mime); got != tc.want {
			t.Errorf("AudioMimeToFormat(%q) = %q, want %q", tc.mime, got, tc.want)
		}
	}
}

// TestMessageAttachment_KindJSONRoundtrip pins the wire format for
// the new Kind field: present when set, omitted when empty.
// (Moved from internal/agent/context_test.go in #948 T1.)
func TestMessageAttachment_KindJSONRoundtrip(t *testing.T) {
	// Round-trip with Kind set.
	att := MessageAttachment{
		Name:   "x.jpg",
		Sha256: "a",
		Kind:   "photo",
	}
	b, err := json.Marshal(att)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if !strings.Contains(string(b), `"kind":"photo"`) {
		t.Errorf("Kind should appear in JSON when set, got %s", string(b))
	}
	var decoded MessageAttachment
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if decoded.Kind != "photo" {
		t.Errorf("Kind round trip: want photo, got %q", decoded.Kind)
	}

	// Empty Kind must be omitted on the wire (omitempty).
	plain := MessageAttachment{Name: "x", Sha256: "a"}
	b2, _ := json.Marshal(plain)
	if strings.Contains(string(b2), `"kind"`) {
		t.Errorf("empty Kind should be omitted on the wire, got %s", string(b2))
	}
}
