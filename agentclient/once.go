package agentclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/MuliaoIO/agent-os-core/agentaddr"
	"github.com/MuliaoIO/agent-os-core/envelope"
)

// once.go — handing a message to an agent exactly once and waiting for its
// answer on the same connection (no re-dial, no second copy).
//
// Why the wait is on the SAME connection: an agent that is busy or stopped
// (SIGSTOP) leaves the connection queued in the kernel with the envelope in
// its buffer; when it resumes it accepts, reads, records and answers. A
// sender that gives up and asks again only puts a second copy in that
// queue, and giving up does not take the first back — an envelope written
// before the sender closes is still read when the agent accepts (checked on
// macOS and Linux).
//
// What a failure tells the caller:
//   - *NotSentError: the agent certainly does not have the envelope — no
//     connection was made, or not one byte was written.
//   - ErrNoAnswer (wrapped with ErrTransport): the deadline came with no
//     answer — the envelope written in full and unanswered, or only partly
//     written because the agent never read the rest (a frame larger than
//     the socket buffer). It may or may not have it.
//   - any other error after the write (closed or reset connection, a reply
//     that does not parse, a partial write): it may or may not have it. On
//     macOS an agent that never accepted, one that accepted and did not
//     read, and one that read everything all look the same to the sender
//     (EOF), and the agent takes a line whose closing newline was the only
//     byte missing.
//   - *AgentRejectedError: the agent answered with an error envelope;
//     whether it recorded anything first depends on the code, and the
//     caller decides (internal/mailbox).

// ErrNoAnswer: the deadline came before an answer — whether the
// envelope was by then written in full or the agent had not yet read
// all of it. Always wrapped together with ErrTransport. Request and
// RequestLongRead say it too when their read of the reply ran out.
var ErrNoAnswer = errors.New("agentclient: no answer before the deadline")

// NotSentError wraps a failure that happened before any byte of the
// envelope reached the agent's socket: the agent does not have it, and
// sending it again cannot make a second copy.
type NotSentError struct{ Err error }

func (e *NotSentError) Error() string { return e.Err.Error() }
func (e *NotSentError) Unwrap() error { return e.Err }

// IsNotSent reports whether err says the envelope never reached the agent.
func IsNotSent(err error) bool {
	var ns *NotSentError
	return errors.As(err, &ns)
}

// SendOnce dials addr, writes env once, and waits for the ack until
// `until`. It checks the reply is an ack of env (version, correlation id,
// kind) and hands that ack envelope back as it came: what its payload says
// is the receiver's, decoded by the receiver's api package. The dial keeps its usual budget; the write and the wait both
// run to `until`, since a frame larger than the socket buffer is only
// written once the agent reads. Cancelling
// ctx closes the connection and ends the wait at once — that is the
// caller giving up, not the agent failing to answer, so it is not
// ErrNoAnswer.
func SendOnce(ctx context.Context, addr string, env envelope.Envelope, until time.Time) (envelope.Envelope, error) {
	resp, err := RequestOnce(ctx, addr, env, until)
	if err != nil {
		return resp, err
	}
	return ackReply(resp)
}

// SendOnceOn is SendOnce on a connection the caller dialled and closes:
// for a caller that has to own the connection, as our tests do to set up
// the order they are about — the
// first byte of a write out before the deadline by construction, not
// because the host was fast enough (internal/mailbox's deadline tests).
func SendOnceOn(ctx context.Context, conn net.Conn, env envelope.Envelope, until time.Time) (envelope.Envelope, error) {
	resp, err := RequestOnceOn(ctx, conn, env, until)
	if err != nil {
		return resp, err
	}
	return ackReply(resp)
}

// RequestOnceOn is RequestOnce on a connection the caller dialled and
// closes — what SendOnceOn is to SendOnce (internal/agentctl's handover
// tests use it).
func RequestOnceOn(ctx context.Context, conn net.Conn, env envelope.Envelope, until time.Time) (envelope.Envelope, error) {
	wireBuf, err := encodeEnvelope(env)
	if err != nil {
		return envelope.Envelope{}, &NotSentError{fmt.Errorf("agentclient: marshal envelope: %w", err)}
	}
	return requestOnConn(ctx, conn, wireBuf, env.ID, until)
}

// RequestOnce is SendOnce without "the reply must be an ack": it hands
// back the validated reply envelope whatever its kind. Same hand-over,
// same failures.
func RequestOnce(ctx context.Context, addr string, env envelope.Envelope, until time.Time) (envelope.Envelope, error) {
	var zero envelope.Envelope
	wireBuf, err := encodeEnvelope(env)
	if err != nil {
		return zero, &NotSentError{fmt.Errorf("agentclient: marshal envelope: %w", err)}
	}
	conn, err := dialAgent(ctx, addr)
	if err != nil {
		return zero, &NotSentError{err}
	}
	defer conn.Close()
	return requestOnConn(ctx, conn, wireBuf, env.ID, until)
}

// requestOnConn is RequestOnce past the dial: write the frame once and
// wait for the reply on the same connection, both up to `until`.
func requestOnConn(ctx context.Context, conn net.Conn, wireBuf []byte, id string, until time.Time) (envelope.Envelope, error) {
	var zero envelope.Envelope
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if err := writeOnce(ctx, conn, wireBuf, until); err != nil {
		return zero, err
	}
	if err := conn.SetReadDeadline(capByCtx(ctx, until)); err != nil {
		return zero, fmt.Errorf("%w: set read deadline: %v", ErrTransport, err)
	}
	line, err := ReadEnvelopeLine(conn, envelope.MaxEnvelopeBytes)
	if err != nil {
		return zero, readErr(ctx, err)
	}
	return parseReplyEnvelope(line, id)
}

// writeOnce writes the whole frame, telling apart "nothing went out"
// (NotSentError) from "some of it did" (ErrTransport).
//
// The write may wait as long as the answer may (`until`), not a short
// write budget: a frame larger than the socket's send buffer (about
// 8 KB on macOS, a few hundred KB on Linux) only goes out as the agent
// reads it, and an agent that is stopped or busy reads nothing until it
// resumes. Giving up early would leave the agent a cut-off frame it
// drops — the message lost, and recorded only as "may have arrived".
//
// n == 0 is "not sent" also when `until` had already passed before the
// write began (a dial slowed by a loaded host): Go then fails the write
// without calling write(2), so not one byte reached the agent's socket.
func writeOnce(ctx context.Context, conn net.Conn, buf []byte, until time.Time) error {
	deadline := capByCtx(ctx, until)
	if err := conn.SetWriteDeadline(deadline); err != nil {
		return &NotSentError{fmt.Errorf("%w: set write deadline: %v", ErrTransport, err)}
	}
	n, err := conn.Write(buf)
	if err == nil {
		return nil
	}
	if n == 0 {
		return &NotSentError{fmt.Errorf("%w: write (nothing written): %v", ErrTransport, err)}
	}
	part := &PartialWriteError{Written: n, Total: len(buf)}
	if ctx.Err() == nil && !deadline.Before(until) && agentaddr.IsTimeout(err) {
		// Ran out of time, not the connection ending: the agent was
		// not reading (stopped, busy) for the whole wait. To the owner
		// that is the same as an envelope written and never answered.
		return fmt.Errorf("%w: %w: write (%w by the deadline): %v", ErrTransport, ErrNoAnswer, part, err)
	}
	return fmt.Errorf("%w: write (%w): %v", ErrTransport, part, err)
}

// PartialWriteError is a frame that was only partly written: Written of
// its Total bytes reached the receiver's socket before the write failed.
// SendOnce / RequestOnce (and their …On forms) return it inside their
// ErrTransport error: find it with errors.As.
type PartialWriteError struct{ Written, Total int }

func (e *PartialWriteError) Error() string {
	return fmt.Sprintf("%d of %d bytes written", e.Written, e.Total)
}

// IsCutOff reports whether err is a write that left the receiver less
// than the whole JSON object: more than the closing newline is missing,
// so the object's closing brace is too. The receiver cannot parse such a
// line and acts on nothing (with only the newline missing it takes the
// line — see the note above SendOnce). Sending the envelope again cannot
// make a second copy.
func IsCutOff(err error) bool {
	var p *PartialWriteError
	return errors.As(err, &p) && p.Total-p.Written >= 2
}

// readErr classifies a failed read of the answer.
func readErr(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, ErrEnvelopeLineTooLong):
		return fmt.Errorf("%w: reply oversized", ErrProtocol)
	case ctx.Err() != nil:
		return fmt.Errorf("%w: read ack: gave up (%v): %v", ErrTransport, ctx.Err(), err)
	case agentaddr.IsTimeout(err):
		return fmt.Errorf("%w: %w: read ack: %v", ErrTransport, ErrNoAnswer, err)
	default:
		return fmt.Errorf("%w: read ack: %v", ErrTransport, err)
	}
}

func capByCtx(ctx context.Context, t time.Time) time.Time {
	if dl, ok := ctx.Deadline(); ok && dl.Before(t) {
		return dl
	}
	return t
}
