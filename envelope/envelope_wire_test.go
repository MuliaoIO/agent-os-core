package envelope

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/ulid"
)

func TestEnvelopeRoundTrip(t *testing.T) {
	in := Envelope{
		V:       SchemaVersion,
		Kind:    KindPing,
		ID:      "01HK7QXYZ0000000000000000A",
		Ts:      "2026-04-30T15:00:00.000Z",
		Payload: json.RawMessage(`{}`),
	}
	buf, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out Envelope
	if err := json.Unmarshal(buf, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if out.V != in.V || out.Kind != in.Kind || out.ID != in.ID {
		t.Errorf("round-trip mismatch: %+v vs %+v", out, in)
	}
	if string(out.Payload) != "{}" {
		t.Errorf("payload mismatch: %q", string(out.Payload))
	}
	// correlation_id omitempty: it must NOT appear when empty.
	if strings.Contains(string(buf), "correlation_id") {
		t.Errorf("correlation_id should be omitempty when blank: %s", buf)
	}
}

func TestKindIsControl(t *testing.T) {
	cases := map[Kind]bool{
		KindPing:      true,
		KindPong:      true,
		KindError:     true,
		KindAck:       false,
		KindMessageIn: false,
		"foobar":      false,
	}
	for k, want := range cases {
		if got := k.IsControl(); got != want {
			t.Errorf("Kind(%q).IsControl() = %v, want %v", k, got, want)
		}
	}
}

func TestNewErrorEnvelopeStripsNewlines(t *testing.T) {
	got := NewErrorEnvelope("01HK7", ErrMalformed, "bad\nthing\rwith\nnewlines")
	var p ErrorPayload
	if err := json.Unmarshal(got.Payload, &p); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if strings.ContainsAny(p.Message, "\r\n") {
		t.Errorf("message should be single-line: %q", p.Message)
	}
	if p.Code != ErrMalformed {
		t.Errorf("code: got %q want %q", p.Code, ErrMalformed)
	}
	if got.CorrelationID != "01HK7" {
		t.Errorf("correlation_id not preserved: %q", got.CorrelationID)
	}
}

func TestNewErrorEnvelopeTruncatesLongMessage(t *testing.T) {
	long := strings.Repeat("x", errorMessageMaxLen+50)
	env := NewErrorEnvelope("", ErrInternal, long)
	var p ErrorPayload
	_ = json.Unmarshal(env.Payload, &p)
	if len(p.Message) > errorMessageMaxLen {
		t.Errorf("message len = %d, want ≤ %d", len(p.Message), errorMessageMaxLen)
	}
}

// TestMustNewULIDForwards verifies envelope.go's MustNewULID alias
// still produces output indistinguishable from ulid.MustNew.
// The exhaustive ULID format / time-ordering / parse tests live in
// ulid; this one only proves the forward is wired right.
func TestMustNewULIDForwards(t *testing.T) {
	id := MustNewULID()
	if len(id) != ulid.Length {
		t.Fatalf("ulid len = %d, want %d: %q", len(id), ulid.Length, id)
	}
	for _, c := range id {
		if !strings.ContainsRune(ulid.Alphabet(), c) {
			t.Fatalf("ulid char %q not in Crockford base32: %q", c, id)
		}
	}
	if _, err := ulid.Parse(id); err != nil {
		t.Errorf("ulid.Parse(%q): %v", id, err)
	}
}

func TestNowUTCFormat(t *testing.T) {
	got := NowUTC()
	if _, err := time.Parse("2006-01-02T15:04:05.000Z", got); err != nil {
		t.Errorf("NowUTC() = %q, parse error: %v", got, err)
	}
}

// TestEnvelopeSenderAcceptsLegacyKindField is the #520 wire
// compatibility fence: old envelopes that still carry
// `from.sender.kind` ("human" / "agent") must decode cleanly under
// the new schema where the field has been removed. Go's json
// decoder ignores unknown fields by default; this test guards
// against a future regression that would call DisallowUnknownFields
// or add stricter parsing somewhere on the inbound path.
func TestEnvelopeSenderAcceptsLegacyKindField(t *testing.T) {
	legacy := []byte(`{
		"v": 1,
		"kind": "message.in",
		"id": "01JTEST",
		"ts": "2026-05-06T12:00:00.000Z",
		"by": {
			"kind": "human",
			"id": "alice",
			"display": "Alice"
		},
		"payload": {"text": "hello"}
	}`)
	var env Envelope
	if err := json.Unmarshal(legacy, &env); err != nil {
		t.Fatalf("legacy envelope failed to decode: %v", err)
	}
	if env.By == nil || env.By.ID != "alice" {
		t.Fatalf("by.id not preserved: %+v", env.By)
	}
	if env.By.Display != "Alice" {
		t.Fatalf("by.display not preserved: %+v", env.By)
	}
}

// Wire-compat contract for runtime self-events (#520 PR 2: empty
// Actor, `by` field omitted on wire so event.kind is the sole source
// signal) lives in internal/session/edge_test.go:
//   - TestEventEmptyByOmitsOnWire
//   - TestEventNonEmptyByPresent
//
// Kept as a comment-only doc anchor so reviewers searching the
// agent package for the omitempty invariant find both tests.

// TestSessionRefTarget covers the logical-vs-pinned rendering that the
// whole detached return-address change hinges on (#1052): a pinned id
// (detached session) renders as session:<id> and WINS over owner/label;
// an attached session renders logically as owner:<id>[/label]; a nil or
// empty ref renders "".
func TestSessionRefTarget(t *testing.T) {
	cases := []struct {
		name string
		ref  *SessionRef
		want string
	}{
		{"nil", nil, ""},
		{"empty", &SessionRef{}, ""},
		{"owner only (default → follows /new)", &SessionRef{Owner: "alice"}, "owner:alice"},
		{"owner + label (named)", &SessionRef{Owner: "alice", Label: "research"}, "owner:alice/research"},
		{"pinned id (detached)", &SessionRef{ID: "01SUB"}, "session:01SUB"},
		{"pinned id wins over owner/label", &SessionRef{Owner: "alice", Label: "research", ID: "01SUB"}, "session:01SUB"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.ref.Target(); got != c.want {
				t.Errorf("Target() = %q, want %q", got, c.want)
			}
		})
	}
}
