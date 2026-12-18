package transport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/MuliaoIO/agent-os-core/ask"
	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/wireconn"
)

// pumpFrame reads ONE NDJSON envelope from reader, parses it, claims the
// descriptors it says it carries, dispatches it, and writes the response
// (when there is one) through w. Returns more=true when the caller should
// continue reading the next frame, more=false when this conn is done
// (graceful EOF). Any transport-level error (read timeout, broken pipe, a
// descriptor protocol error) is returned as err and ends the connection.
//
// One wireconn.Reader is held across frames, so bytes of frame N+1 that
// arrived in the same read as frame N's '\n' are not lost, and neither
// are descriptors (they are queued until their envelope claims them).
// ctx is the listener's (streams run under it and end at a stop); dctx
// is what an ordinary request is answered under — it outlives a stop by
// the drain, so a request taken just before it still gets its answer.
// ac is the connection's follows (nil when the listener answers no
// names).
func pumpFrame(ctx, dctx context.Context, reader *wireconn.Reader, w *wireconn.Writer, conn net.Conn, l *Listener, ac *ask.Conn) (more, state bool, err error) {
	line, err := reader.ReadLine(l.maxLineCap())
	if err != nil {
		switch {
		case errors.Is(err, io.EOF):
			return false, false, nil
		case errors.Is(err, wireconn.ErrLineTooLong):
			resp := envelope.NewErrorEnvelope("", envelope.ErrPayloadTooLarge,
				fmt.Sprintf("envelope exceeds %d bytes", l.maxLineCap()))
			_ = w.Write(resp)
			l.logf("reply kind=%s id=%s correlation_id= elapsed_ms=0 (oversize)", resp.Kind, resp.ID)
			return false, false, nil
		default:
			return false, false, err
		}
	}

	started := time.Now()

	env, errResp, valid := parseFrame(line)
	// The descriptors this envelope says it carries are at the front of
	// the queue (wireconn), and must be its own: a refused frame's too,
	// so they are closed here and not left for the next one. A line that
	// is not JSON says nothing (FDs 0), so any descriptor that came with
	// it ends the connection.
	files, ferr := reader.TakeFDs(env.FDs)
	if ferr != nil {
		_ = w.Write(envelope.NewErrorEnvelope(env.ID, envelope.ErrMalformed, ferr.Error()))
		l.logf("reject conn: kind=%s id=%s: %v", env.Kind, env.ID, ferr)
		return false, false, ferr
	}
	if !valid {
		closeFiles(files)
		if err := w.Write(errResp); err != nil {
			return false, false, err
		}
		return true, false, nil
	}

	// A connection with follows open takes only the ways of asking: any
	// other kind would be answered beside the follows' writer.
	if ac != nil && !env.Kind.IsAsk() && ac.Active() > 0 {
		closeFiles(files)
		if err := w.Write(envelope.NewErrorEnvelope(env.ID, envelope.ErrUnavailable,
			"this connection has follows open; send "+string(env.Kind)+" on another connection")); err != nil {
			return false, false, err
		}
		return true, false, nil
	}

	// A state (message.in, delivery "state") is not answered: the sender
	// only writes on this connection. Its handler keeps the latest.
	if l.states != nil {
		if p, ok := stateOf(env); ok {
			closeFiles(files)
			l.states.State(ctx, env, p)
			return true, true, nil
		}
	}

	// get / do / follow and the reader's follow controls go to the name
	// registry; the connection stays open for more (several follows may
	// run on it at once, their items written through w). A get or do is
	// answered here, before the next frame is read, so it can watch its
	// asker as a dispatched request does (WhileCallerWaits, #4485); a
	// follow runs under ctx and ends when the pump sees the connection
	// close (ask.Conn.Close).
	if ac != nil && env.Kind.IsAsk() {
		if err := ac.Handle(ctx, withCallerConn(dctx, conn, reader.Buffered()), env, files); err != nil {
			l.logf("reply kind=%s id=%s not delivered: %v", env.Kind, env.ID, err)
			return false, false, err
		}
		l.logf("ask kind=%s id=%s elapsed_ms=%d", env.Kind, env.ID, time.Since(started).Milliseconds())
		return true, false, nil
	}
	// Every other kind takes no descriptors today.
	closeFiles(files)

	if l.Dispatch == nil {
		resp := envelope.NewErrorEnvelope(env.ID, envelope.ErrInternal, "no dispatcher configured")
		return true, false, w.Write(resp)
	}
	// what a handler needs to notice its asker hanging up (WhileCallerWaits)
	resp, ok := l.Dispatch(withCallerConn(dctx, conn, reader.Buffered()), env)
	if !ok {
		// Dispatcher signalled "no reply" — keep the connection open.
		return true, false, nil
	}
	if err := w.Write(resp); err != nil {
		// Most often the asker gave up waiting and hung up. Logged, so a
		// request answered too late shows in the log with how long it
		// took — without this line the slow ones vanished from it.
		l.logf("reply kind=%s id=%s correlation_id=%s elapsed_ms=%d not delivered: %v",
			resp.Kind, resp.ID, resp.CorrelationID, time.Since(started).Milliseconds(), err)
		return false, false, err
	}
	elapsed := time.Since(started).Milliseconds()
	l.logf("reply kind=%s id=%s correlation_id=%s elapsed_ms=%d",
		resp.Kind, resp.ID, resp.CorrelationID, elapsed)
	return true, false, nil
}

// parseAndDispatch validates a single line and dispatches it.  All the
// envelope-validation rules live here; the
// caller-supplied DispatchFunc only sees envelopes that already passed
// schema validation.
func parseAndDispatch(ctx context.Context, line []byte, dispatch DispatchFunc) (envelope.Envelope, bool) {
	env, errResp, ok := parseFrame(line)
	if !ok {
		return errResp, true
	}
	if dispatch == nil {
		return envelope.NewErrorEnvelope(env.ID, envelope.ErrInternal, "no dispatcher configured"), true
	}
	return dispatch(ctx, env)
}

// parseFrame decodes and VALIDATES one line. ok=false means the line
// never becomes an envelope anyone dispatches, and the returned
// envelope is the error to write back.
//
// Split out so every way an envelope is answered (the ask registry, the
// dispatcher) sees exactly the same validated envelope — a second, laxer
// parse in front of one of them would be a way in around these checks.
func parseFrame(line []byte) (envelope.Envelope, envelope.Envelope, bool) {
	var env envelope.Envelope
	if err := json.Unmarshal(line, &env); err != nil {
		return env, envelope.NewErrorEnvelope("", envelope.ErrMalformed,
			fmt.Sprintf("envelope JSON parse: %v", err)), false
	}
	if env.V != envelope.SchemaVersion {
		return env, envelope.NewErrorEnvelope(env.ID, envelope.ErrUnsupportedVersion,
			fmt.Sprintf("envelope v=%d, this build expects v=%d", env.V, envelope.SchemaVersion)), false
	}
	if env.ID == "" {
		return env, envelope.NewErrorEnvelope("", envelope.ErrMalformed, "envelope missing required field: id"), false
	}
	if env.Kind == "" {
		return env, envelope.NewErrorEnvelope(env.ID, envelope.ErrMalformed, "envelope missing required field: kind"), false
	}
	// Enforce the Address channel/session mutual exclusion at the
	// decode boundary. Every legitimate producer sets at most one
	// enrichment (envelope.Address godoc); an illegal address here means
	// a buggy or hostile peer — reject before any handler routes on it.
	if err := env.From.Validate(); err != nil {
		return env, envelope.NewErrorEnvelope(env.ID, envelope.ErrMalformed, "from: "+err.Error()), false
	}
	if err := env.To.Validate(); err != nil {
		return env, envelope.NewErrorEnvelope(env.ID, envelope.ErrMalformed, "to: "+err.Error()), false
	}
	return env, envelope.Envelope{}, true
}

// writeEnvelope marshals env to NDJSON and writes it on conn.  A
// trailing '\n' is appended; embedded newlines in any string field
// were already stripped by envelope.NewErrorEnvelope, and json.Marshal escapes
// '\n' inside payload strings.
func writeEnvelope(w io.Writer, env envelope.Envelope) error {
	buf, err := envelopeLine(env)
	if err != nil {
		return err
	}
	if _, err := w.Write(buf); err != nil {
		return fmt.Errorf("write envelope: %w", err)
	}
	return nil
}

// envelopeLine marshals env into its NDJSON wire line (trailing '\n'
// included). Split from writeEnvelope so the fd-passing writer, which
// must hand the bytes to WriteMsgUnix rather than to an io.Writer,
// frames them the same way instead of assembling a second line format.
func envelopeLine(env envelope.Envelope) ([]byte, error) {
	return wireconn.Line(env)
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}
