package transport

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// states.go — the receiving half of the state delivery: a message.in with
// delivery "state" (KIND-DESIGN 1.5 rules 10 and 12). A state is not
// answered (the sender only writes on that connection), not stored, and
// the receiver keeps only the latest per sender and state key; when the
// sender's connection ends, every state it sent on it is dropped. A
// connection that has carried a state is the sender's state connection:
// it may be quiet between turns for as long as it likes (no idle limit).

// StateHandler takes states for a component (WithStates).
type StateHandler interface {
	// State takes one state. ctx carries the sender (SenderFrom) and the
	// connection (ConnID). It must not block on the network.
	State(ctx context.Context, env envelope.Envelope, p envelope.MessagePayload)
	// ConnClosed says the connection ctx names ended: drop what it sent.
	// Called once, only for a connection that carried a state.
	ConnClosed(ctx context.Context)
}

// WithStates hands every message.in with delivery "state" to h instead of
// Dispatch.
func WithStates(h StateHandler) BindOption {
	return func(l *Listener) { l.states = h }
}

type connIDKey struct{}

var nextConnID atomic.Uint64

func withConnID(ctx context.Context, id uint64) context.Context {
	return context.WithValue(ctx, connIDKey{}, id)
}

// ConnID names the connection a request came on (0 outside a listener).
func ConnID(ctx context.Context) uint64 {
	id, _ := ctx.Value(connIDKey{}).(uint64)
	return id
}

// stateOf decodes env as a state, or ok=false when it is not one.
func stateOf(env envelope.Envelope) (envelope.MessagePayload, bool) {
	if env.Kind != envelope.KindMessageIn {
		return envelope.MessagePayload{}, false
	}
	var probe struct {
		Delivery envelope.Delivery `json:"delivery"`
	}
	if json.Unmarshal(env.Payload, &probe) != nil || probe.Delivery != envelope.DeliveryState {
		return envelope.MessagePayload{}, false
	}
	var p envelope.MessagePayload
	if json.Unmarshal(env.Payload, &p) != nil {
		return envelope.MessagePayload{}, false
	}
	return p, true
}
