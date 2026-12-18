package agentclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/MuliaoIO/agent-os-core/envelope"
	"io"
	"net"
	"os"
	"time"

	"github.com/MuliaoIO/agent-os-core/agentaddr"
)

// Budgets. The dial gets its own ("is the agent up?"). Writing the
// request and reading the answer share ONE deadline, set when the write
// starts: a request larger than the socket buffers (8 KB on macOS) is
// only taken in as the other end reads it, so a peer that pauses before
// reading the rest is the same case as a peer slow to answer, and a
// separate short write stage cut such a request in half (#4355; the
// 60 KB inbox delivery of #4354, a long session prompt from the console).
//
// ⚠️ A caller's ctx deadline can only SHRINK a budget, never widen
// one. stageDeadline takes whichever is EARLIER — the budget or the ctx
// deadline — so passing a 10s ctx does not buy a 10s read; it stays at
// 2.5s and the ctx is just an outer ceiling on the call as a whole.
// (Reading it as a budget that gets subdivided across the stages is how
// a caller came to believe its 10s was the RPC's budget — #1660.)
//
// defaultReadTimeout is where a QUERY gives up (history, files, status,
// pings, the first frame of a subscription): past it the caller reports
// it could not get an answer and may ask again, which repeats nothing.
// It is not a correctness test. The figure sits well above what such a
// query takes when computed (under 250 ms) and is the point where a page
// already feels broken. Handing over something the agent must store
// (a message, a trigger) does not use it: that waits on the connection
// for the answer (SendOnce / RequestOnce), because a late answer there
// almost always means "stored, slowly", and giving up invites a second
// copy.
//
// Vars (not const) so test code can shorten them when exercising
// timeout-mapping branches.
var (
	defaultDialTimeout = 500 * time.Millisecond
	defaultReadTimeout = 2500 * time.Millisecond
)

// Request dials addr, writes env (NDJSON-framed), reads exactly one reply
// envelope, validates the version + correlation id, maps an `error`
// envelope to *AgentRejectedError, and hands back the reply for the caller
// to decode. It is for asking (a query, or setting something to a value):
// a kind the other side stores (envelope.Kind.Appends) is refused with
// ErrHandOverKind before anything is dialed — that goes through SendOnce /
// RequestOnce. addr is a unix socket path.
//
// Error mapping:
//
//   - dial failures (ENOENT, ECONNREFUSED on stat'd path, EACCES) →
//     ErrAgentUnreachable. The agent process is not reachable on
//     this host right now; retrying without operator action is
//     unlikely to help.
//   - any failure before a byte of the envelope went out (every dial
//     failure, a write that wrote nothing) is also a *NotSentError
//     (IsNotSent), whatever its sentinel.
//   - write/read network failures (broken pipe, deadline exceeded,
//     mid-stream EOF) → ErrTransport.
//   - reply violates the envelope contract → ErrProtocol.
//   - reply is an `error` envelope from the agent → an
//     *AgentRejectedError that errors.Is(ErrAgentRejected). The
//     agent code/message survive on the wrapped struct.
//
// The connection is always closed before returning.
func Request(ctx context.Context, addr string, env envelope.Envelope) (envelope.Envelope, error) {
	return requestWithRead(ctx, addr, env, defaultReadTimeout, false)
}

// RequestLongRead is Request with a longer read stage, for a request
// whose answer may be slow to come (a daemon applying a setting, reading
// a status): read is the budget the request's write and its answer share.
// The dial keeps its usual budget — a server that is not there must still
// be found out in half a second — and ctx stays the outer ceiling.
//
// Unlike Request, cancelling ctx also ends a read that is already
// waiting (the connection is closed under it): a caller that holds a
// request open for seconds must be able to give up on it. A server that
// dies mid-wait closes the connection, and the read returns at once
// with ErrTransport — "no answer", which is NOT "not done": the server
// may have acted before it died.
func RequestLongRead(ctx context.Context, addr string, env envelope.Envelope, read time.Duration) (envelope.Envelope, error) {
	return requestWithRead(ctx, addr, env, read, true)
}

func requestWithRead(ctx context.Context, addr string, env envelope.Envelope, readBudget time.Duration, closeOnCancel bool) (envelope.Envelope, error) {
	var zero envelope.Envelope
	if env.Kind.Appends() {
		return zero, &NotSentError{fmt.Errorf("%w: %s stores something on the other side; send it with SendOnce / RequestOnce (one deadline for writing it and its answer, no second copy on a late answer)", ErrHandOverKind, env.Kind)}
	}
	wireBuf, err := encodeEnvelope(env)
	if err != nil {
		return zero, fmt.Errorf("agentclient: marshal envelope: %w", err)
	}

	conn, err := dialAgent(ctx, addr)
	if err != nil {
		// Nothing reached the agent: say so in the type, as SendOnce
		// does, so a caller can tell "not sent" from "sent, no answer".
		return zero, &NotSentError{err}
	}
	defer conn.Close()
	if closeOnCancel {
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		defer stop()
	}

	// one deadline for writing the request and reading its answer
	until := stageDeadline(ctx, readBudget)
	if err := conn.SetWriteDeadline(until); err != nil {
		return zero, fmt.Errorf("%w: set write deadline: %v", ErrTransport, err)
	}
	if n, err := conn.Write(wireBuf); err != nil {
		if n == 0 {
			return zero, &NotSentError{fmt.Errorf("%w: write (nothing written): %v", ErrTransport, err)}
		}
		return zero, fmt.Errorf("%w: write (%d of %d bytes written): %v", ErrTransport, n, len(wireBuf), err)
	}

	if err := conn.SetReadDeadline(until); err != nil {
		return zero, fmt.Errorf("%w: set read deadline: %v", ErrTransport, err)
	}
	respLine, err := ReadEnvelopeLine(conn, envelope.MaxEnvelopeBytes)
	if err != nil {
		switch {
		case errors.Is(err, ErrEnvelopeLineTooLong):
			return zero, fmt.Errorf("%w: reply oversized", ErrProtocol)
		case agentaddr.IsTimeout(err):
			// the read limit (or the caller's deadline) came first: a caller
			// can tell an agent that does not answer from one that is gone
			return zero, fmt.Errorf("%w: %w: read ack: %v", ErrTransport, ErrNoAnswer, err)
		case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
			return zero, fmt.Errorf("%w: read ack: %v", ErrTransport, err)
		default:
			return zero, fmt.Errorf("%w: read ack: %v", ErrTransport, err)
		}
	}

	return parseReplyEnvelope(respLine, env.ID)
}

// encodeEnvelope marshals env and appends '\n'. Returns
// ErrProtocol if the resulting frame exceeds the wire-format cap;
// callers should treat that as a self-bug (we shouldn't construct
// envelopes we can't send).
func encodeEnvelope(env envelope.Envelope) ([]byte, error) {
	wireBuf, err := json.Marshal(env)
	if err != nil {
		return nil, err
	}
	wireBuf = append(wireBuf, '\n')
	if len(wireBuf) > envelope.MaxEnvelopeBytes {
		return nil, fmt.Errorf("envelope too large (%d > %d bytes)",
			len(wireBuf), envelope.MaxEnvelopeBytes)
	}
	return wireBuf, nil
}

// parseReplyEnvelope does the part that is true for EVERY
// reply kind: decode, check the schema version, check the
// correlation id threads back to our request, and turn an `error`
// envelope into the typed rejection. What a valid reply then MEANS is the
// caller's business — an ack for SendOnce, a result payload for a query.
func parseReplyEnvelope(line []byte, requestID string) (envelope.Envelope, error) {
	var resp envelope.Envelope
	if err := json.Unmarshal(line, &resp); err != nil {
		return resp, fmt.Errorf("%w: unmarshal reply: %v", ErrProtocol, err)
	}
	if resp.V != envelope.SchemaVersion {
		return resp, fmt.Errorf("%w: unsupported envelope version %d", ErrProtocol, resp.V)
	}
	if resp.CorrelationID != requestID {
		return resp, fmt.Errorf("%w: correlation_id mismatch (got %q, want %q)",
			ErrProtocol, resp.CorrelationID, requestID)
	}
	if resp.Kind == envelope.KindError {
		var e envelope.ErrorPayload
		_ = json.Unmarshal(resp.Payload, &e) // best-effort
		return resp, &AgentRejectedError{Code: e.Code, Message: e.Message, Class: e.Class}
	}
	return resp, nil
}

// ackReply is an already-validated reply that must be an ack. The ack's
// payload is the receiver's own (the kernel defines none): it is handed
// back as it came, for the receiver's api package to decode (the agent's
// api.AckFromReply, mailboxd's api.LetterAck).
func ackReply(resp envelope.Envelope) (envelope.Envelope, error) {
	if resp.Kind != envelope.KindAck {
		return resp, fmt.Errorf("%w: unexpected reply kind: %s", ErrProtocol, resp.Kind)
	}
	return resp, nil
}

type dialTimeoutKey struct{}

// WithDialTimeout returns a ctx whose requests give each dial of the
// agent's socket d instead of the default 500 ms (still at most two
// attempts, still capped by ctx's own deadline). Callers that pass
// nothing keep the default. It is for a caller that knows its host
// stalls processes for longer than that and would rather wait than see
// "timed out twice"; a test dialing a real socket on a loaded runner is
// one (#4547).
func WithDialTimeout(ctx context.Context, d time.Duration) context.Context {
	return context.WithValue(ctx, dialTimeoutKey{}, d)
}

// dialDeadlineFrom returns the absolute deadline for the dial
// stage: now + the dial budget (WithDialTimeout's, else
// defaultDialTimeout), capped at the ctx deadline if any.
func dialDeadlineFrom(ctx context.Context) time.Time {
	budget := defaultDialTimeout
	if d, ok := ctx.Value(dialTimeoutKey{}).(time.Duration); ok && d > 0 {
		budget = d
	}
	return stageDeadline(ctx, budget)
}

// stageDeadline returns now + budget, capped at the ctx deadline
// if the ctx has one. Each stage (dial / write / read) calls this
// at the start of its work so the budget is measured from when
// that stage actually begins, not from Send entry.
func stageDeadline(ctx context.Context, budget time.Duration) time.Time {
	local := time.Now().Add(budget)
	if ctxDL, ok := ctx.Deadline(); ok {
		return earlier(local, ctxDL)
	}
	return local
}

func earlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// dialAgent performs the stat-then-dial half of a request, with the
// error mapping every caller shares.
//
// Extracted so the ask client (Get / Do / Follow) reaches the daemon
// exactly the way Request does — the "no daemon" vs "daemon
// stuck" distinction, the EACCES mapping and the dial budget are one
// implementation, not two that drift.
//
// A dial that "times out" on a unix socket is almost never a slow daemon:
// connect(2) on a unix stream socket doesn't wait for accept(), it is queued
// in the listener's backlog at once. With the backlog full it fails at once
// instead; on Linux that is EAGAIN, which Go also reports as a timeout
// (measured in a guest for #2253). What does run out the 500 ms is this
// process stalling before connect is even called (an overloaded host pausing
// the goroutine, a slow stat on a busy disk; #2253: macOS CI at load
// 93–150): Go then reports a timeout without calling connect. Hence:
//   - the budget starts after the stat, right before the dial, so the stat
//     can't eat it;
//   - a dial timeout is retried once with a fresh budget. Either way nothing
//     reached the daemon: no connection was made, not a byte was written. So
//     the retry is the same request, not a second one, and can't duplicate a
//     send (#2163's rule is about envelopes the daemon received). With a
//     genuinely full backlog the retry fails at once too, so it costs
//     nothing measurable.
func dialAgent(ctx context.Context, addr string) (net.Conn, error) {
	// Stat-before-dial preserves the "no daemon" vs "daemon stuck"
	// distinction agentctl's CLI code relied on: ENOENT → "agent
	// not running", EACCES → "permission denied". We surface both
	// as ErrAgentUnreachable here; the CLI maps to its own exit
	// codes via errors.Is. Note: dial timeout is *not* an
	// "unreachable" — the path exists but the agent didn't accept
	// in budget, surface as Transport so callers can retry.
	if _, statErr := os.Stat(addr); statErr != nil {
		if os.IsNotExist(statErr) {
			return nil, fmt.Errorf("%w: %s does not exist", ErrAgentUnreachable, addr)
		}
		if errors.Is(statErr, os.ErrPermission) || agentaddr.IsEACCES(statErr) {
			// The cause stays in the chain (%w): a caller has to tell
			// "not allowed to dial" from "nothing there" (#2277).
			return nil, fmt.Errorf("%w: stat %s: %w", ErrAgentUnreachable, addr, statErr)
		}
		return nil, fmt.Errorf("%w: stat %s: %v", ErrTransport, addr, statErr)
	}
	testHookAfterStat()

	var err error
	for attempt := 1; attempt <= 2; attempt++ {
		var conn net.Conn
		dialDeadline := dialDeadlineFrom(ctx)
		// The hook may fail this attempt by construction (a test's own stall,
		// with no clock deciding it: 12-06, CI red on #3441 — both attempts
		// timed out under -race on a loaded runner, while the second one only
		// had to dial a listening unix socket). Its error takes the dial's
		// place and goes through the SAME decision below — one copy of it, so
		// a test cannot end up covering a copy that drifts from the real one.
		err = testHookBeforeDial(attempt, dialDeadline)
		if err == nil {
			conn, err = agentaddr.DialUnixContext(ctx, addr, dialDeadline)
			if err == nil {
				// Connected, nothing written yet: the one place a caller's
				// WithPeerUID is held to (peer.go).
				return checkDialedPeer(ctx, conn, addr)
			}
		}
		// Retry only our own stall: a dial timeout while the caller's
		// ctx is still live. A cancelled or expired ctx is the caller's
		// answer, not a stall.
		if !agentaddr.IsTimeout(err) || ctx.Err() != nil {
			break
		}
	}
	switch {
	case agentaddr.IsEACCES(err):
		return nil, fmt.Errorf("%w: dial %s: %w", ErrAgentUnreachable, addr, err)
	case agentaddr.IsTimeout(err):
		return nil, fmt.Errorf("%w: dial %s timed out twice; nothing was sent (this machine may be overloaded, or the agent's accept queue is full)", ErrTransport, addr)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return nil, fmt.Errorf("%w: dial %s: %v", ErrTransport, addr, err)
	default:
		// ECONNREFUSED on a path that *did* stat = stale socket.
		// agentctl maps to "not running" too; same here.
		return nil, fmt.Errorf("%w: dial %s: %v", ErrAgentUnreachable, addr, err)
	}
}

// Test seams for #2253: where a stalled process loses its dial budget.
// No-ops in production. testHookBeforeDial may also fail an attempt by
// returning a non-nil error (it is then handled exactly as a dial result), and
// it is handed the deadline this attempt would dial with, so a test can assert
// that the second attempt gets a FRESH budget without racing a clock.
var (
	testHookAfterStat  = func() {}
	testHookBeforeDial = func(attempt int, deadline time.Time) error { return nil }
)

// noDeadline clears a deadline (a follow stream is legitimately quiet for
// as long as nothing happens).
var noDeadline time.Time
