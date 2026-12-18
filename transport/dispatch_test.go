package transport

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// refuseDispatch is a stub DispatchFunc for parse-layer tests: input
// that fails envelope parsing / validation must be rejected BEFORE the
// dispatcher is consulted, so reaching it is a test failure.
func refuseDispatch(t *testing.T) DispatchFunc {
	return func(ctx context.Context, in envelope.Envelope) (envelope.Envelope, bool) {
		t.Fatalf("dispatch reached for input that must be rejected at parse layer (kind=%q)", in.Kind)
		return envelope.Envelope{}, false
	}
}

func TestParseAndDispatchMalformedJSON(t *testing.T) {
	got, _ := parseAndDispatch(context.Background(), []byte(`not-json`), refuseDispatch(t))
	if got.Kind != envelope.KindError {
		t.Fatalf("kind = %q, want error", got.Kind)
	}
	var p envelope.ErrorPayload
	_ = json.Unmarshal(got.Payload, &p)
	if p.Code != envelope.ErrMalformed {
		t.Errorf("code = %q, want malformed", p.Code)
	}
	if got.CorrelationID != "" {
		t.Errorf("correlation_id should be empty when id can't be parsed: %q", got.CorrelationID)
	}
}

func TestParseAndDispatchMissingFields(t *testing.T) {
	cases := []struct {
		name string
		req  string
		want envelope.ErrorCode
	}{
		{"no id", `{"v":2,"kind":"ping","ts":"2026-04-30T15:00:00.000Z","payload":{}}`, envelope.ErrMalformed},
		{"no kind", `{"v":2,"id":"01HK7","ts":"2026-04-30T15:00:00.000Z","payload":{}}`, envelope.ErrMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := parseAndDispatch(context.Background(), []byte(tc.req), refuseDispatch(t))
			if got.Kind != envelope.KindError {
				t.Fatalf("kind = %q, want error", got.Kind)
			}
			var p envelope.ErrorPayload
			_ = json.Unmarshal(got.Payload, &p)
			if p.Code != tc.want {
				t.Errorf("code = %q, want %q", p.Code, tc.want)
			}
		})
	}
}

func TestParseAndDispatchUnsupportedVersion(t *testing.T) {
	got, _ := parseAndDispatch(context.Background(), []byte(`{"v":99,"kind":"ping","id":"01HK7","ts":"2026-04-30T15:00:00.000Z","payload":{}}`), refuseDispatch(t))
	if got.Kind != envelope.KindError {
		t.Fatalf("kind = %q, want error", got.Kind)
	}
	var p envelope.ErrorPayload
	_ = json.Unmarshal(got.Payload, &p)
	if p.Code != envelope.ErrUnsupportedVersion {
		t.Errorf("code = %q, want unsupported_version", p.Code)
	}
}

// Multi-envelope-on-one-conn and oversize-line tests live in the agent
// package's listen_test.go where they run over a real Unix socket.
// net.Pipe is unbuffered, so a pump-and-respond loop deadlocks on it:
// the server can't write a reply until the client has finished
// blocking-writing the request body.

// TestParseAndDispatchIllegalAddress pins the #1237 decode-boundary
// enforcement of the Address channel/session mutual exclusion: an
// envelope whose from (or to) carries BOTH enrichments is rejected as
// malformed before any handler sees it.
func TestParseAndDispatchIllegalAddress(t *testing.T) {
	for _, field := range []string{"from", "to"} {
		t.Run(field, func(t *testing.T) {
			req := []byte(`{"v":2,"kind":"ping","id":"01HK7","ts":"2026-04-30T15:00:00.000Z","` + field +
				`":{"channel":{"channel":"telegram","channel_id":"1"},"session":{"owner":"alice"}},"payload":{}}`)
			got, _ := parseAndDispatch(context.Background(), req, refuseDispatch(t))
			if got.Kind != envelope.KindError {
				t.Fatalf("kind = %q, want error", got.Kind)
			}
			var p envelope.ErrorPayload
			_ = json.Unmarshal(got.Payload, &p)
			if p.Code != envelope.ErrMalformed {
				t.Errorf("code = %q, want malformed", p.Code)
			}
			if !strings.Contains(p.Message, field+":") {
				t.Errorf("message %q should name the offending field %q", p.Message, field)
			}
		})
	}
}
