package transport

import (
	"context"

	"github.com/MuliaoIO/agent-os-core/peer"
)

// ctxSenderKey is the unexported key used to attach a SenderEndpoint
// to a context.Context.  Type-defined as an empty struct so callers
// outside this package cannot construct it; access is via the
// WithSender / SenderFromCtx helpers below.
//
// This is the ctx-flow contract: instead of changing
// DispatchFunc to grow a sender argument (which would touch every
// existing test and every future handler), the listener attaches the
// PEERCRED-derived sender to ctx as soon as the connection accepts,
// and dispatch handlers that need it pull it back out.
type ctxSenderKey struct{}

// WithSender returns a copy of ctx carrying s.  Used by Listener.
// handleConn after PEERCRED so downstream Dispatch handlers can pull
// the sender via SenderFromCtx.  An empty SenderEndpoint is treated
// as absent — callers that fail to derive a sender should NOT call
// WithSender so SenderFromCtx returns ok=false and the handler can
// reject the envelope cleanly.
func WithSender(ctx context.Context, s peer.SenderEndpoint) context.Context {
	if s.ID == "" {
		// Defensive: refuse to stamp an empty sender so callers
		// can't accidentally erase the contract.
		return ctx
	}
	return context.WithValue(ctx, ctxSenderKey{}, s)
}

// SenderFromCtx extracts the SenderEndpoint stamped by WithSender.
// Returns ok=false when no sender is present (either because the
// listener couldn't derive one, or because the ctx came from a
// non-listener path).  Handlers that require a sender should reject
// the envelope with error{internal} when ok=false.
func SenderFromCtx(ctx context.Context) (peer.SenderEndpoint, bool) {
	s, ok := ctx.Value(ctxSenderKey{}).(peer.SenderEndpoint)
	if !ok {
		return peer.SenderEndpoint{}, false
	}
	return s, true
}
