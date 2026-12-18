package agentclient

// ask.go — the reference client of the three ways of asking: Get, Do and
// Follow, and Names to learn what the other side answers. Every exchange
// reads its connection through wireconn (recvmsg, descriptors queued and
// claimed by the count on each envelope), so an answer that carries a
// descriptor and one that does not are read the same way.
//
// Do has the two kinds of the baseline's group C (KIND-DESIGN 1.5 rule 6),
// chosen by the name's Appends (its NameInfo):
//   - a do that hands something over (Appends): sent once; writing it and
//     waiting for its answer share one deadline; an answer that comes late
//     means "stored, slowly". To send it again, first ask message.lookup
//     whether it was stored and, if not, send it with the SAME envelope id
//     (DoCall.ID). Failures say whether the other side certainly lacks it
//     (*NotSentError) or may have it (ErrNoAnswer and the rest).
//   - a do that sets something (not Appends): safe to send again.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/wireconn"
)

// RejectedClass is the class of a rejection (how to act on it), from the
// error envelope's class or, without one, its code.
func (e *AgentRejectedError) RejectedClass() envelope.ErrorClass {
	return envelope.ErrorPayload{Code: e.Code, Class: e.Class}.EffectiveClass()
}

// Answer is a get's value or a do's result, with the descriptors that came
// with it (the caller closes them).
type Answer struct {
	Name  string
	V     int
	Value json.RawMessage
	Files []*os.File
}

// Decode decodes the value into v.
func (a Answer) Decode(v any) error {
	if len(a.Value) == 0 {
		return nil
	}
	if err := json.Unmarshal(a.Value, v); err != nil {
		return fmt.Errorf("%w: %s value: %v", ErrProtocol, a.Name, err)
	}
	return nil
}

// Close closes the answer's descriptors.
func (a Answer) Close() {
	for _, f := range a.Files {
		_ = f.Close()
	}
}

func marshalArgs(args any) (json.RawMessage, error) {
	switch a := args.(type) {
	case nil:
		return nil, nil
	case json.RawMessage:
		return a, nil
	}
	return json.Marshal(args)
}

func newEnvelope(kind envelope.Kind, id string, payload any) (envelope.Envelope, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return envelope.Envelope{}, err
	}
	if id == "" {
		id = envelope.MustNewULID()
	}
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: kind, ID: id, Ts: envelope.NowUTC(), Payload: raw}, nil
}

// exchange writes req (with files) on a fresh connection and reads the one
// answer, both by `until`. once: the request hands something over (write
// failures are classified for a resend decision).
func exchange(ctx context.Context, addr string, req envelope.Envelope, files []*os.File, until time.Time, once bool) (envelope.Envelope, []*os.File, error) {
	var zero envelope.Envelope
	line, err := requestLine(&req, files)
	if err != nil {
		return zero, nil, err
	}
	conn, err := dialAgent(ctx, addr)
	if err != nil {
		return zero, nil, &NotSentError{err}
	}
	defer conn.Close()
	r := wireconn.NewReader(conn)
	defer r.Close()
	return roundTrip(ctx, conn, r, req, line, files, until, once)
}

// requestLine frames req with its descriptor count.
func requestLine(req *envelope.Envelope, files []*os.File) ([]byte, error) {
	if len(files) > envelope.MaxFDsPerEnvelope {
		return nil, &NotSentError{fmt.Errorf("%w: at most %d descriptors", ErrProtocol, envelope.MaxFDsPerEnvelope)}
	}
	req.FDs = len(files)
	line, err := wireconn.Line(*req)
	if err != nil {
		return nil, &NotSentError{fmt.Errorf("agentclient: marshal envelope: %w", err)}
	}
	if len(line) > envelope.MaxEnvelopeBytes {
		return nil, &NotSentError{fmt.Errorf("%w: envelope too large (%d > %d bytes)", ErrProtocol, len(line), envelope.MaxEnvelopeBytes)}
	}
	return line, nil
}

// roundTrip writes one request on conn and reads its answer through r.
func roundTrip(ctx context.Context, conn net.Conn, r *wireconn.Reader, req envelope.Envelope, line []byte, files []*os.File, until time.Time, once bool) (envelope.Envelope, []*os.File, error) {
	var zero envelope.Envelope
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := writeLineOnce(ctx, conn, line, files, until, once); err != nil {
		return zero, nil, err
	}
	if err := conn.SetReadDeadline(capByCtx(ctx, until)); err != nil {
		return zero, nil, fmt.Errorf("%w: set read deadline: %v", ErrTransport, err)
	}
	for {
		respLine, err := r.ReadLine(envelope.MaxEnvelopeBytes)
		if err != nil {
			if errors.Is(err, wireconn.ErrLineTooLong) {
				err = ErrEnvelopeLineTooLong
			}
			return zero, nil, readErr(ctx, err)
		}
		resp, err := parseReplyEnvelope(respLine, req.ID)
		got, ferr := r.TakeFDs(resp.FDs)
		if ferr != nil {
			return resp, nil, fmt.Errorf("%w: %v", ErrProtocol, ferr)
		}
		if err != nil {
			closeAll(got)
			return resp, nil, err
		}
		return resp, got, nil
	}
}

// Client holds one connection open for several gets and dos in turn —
// for an exchange whose steps the other side ties to the connection (a
// file handed out on it is reclaimed when it closes). One request at a
// time; Close ends it.
type Client struct {
	mu   sync.Mutex
	conn net.Conn
	r    *wireconn.Reader
}

// Dial opens a Client on addr.
func Dial(ctx context.Context, addr string) (*Client, error) {
	conn, err := dialAgent(ctx, addr)
	if err != nil {
		return nil, err
	}
	return &Client{conn: conn, r: wireconn.NewReader(conn)}, nil
}

// Close closes the connection.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.r.Close()
	return c.conn.Close()
}

func (c *Client) exchange(ctx context.Context, req envelope.Envelope, files []*os.File, until time.Time, once bool) (envelope.Envelope, []*os.File, error) {
	line, err := requestLine(&req, files)
	if err != nil {
		return envelope.Envelope{}, nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return roundTrip(ctx, c.conn, c.r, req, line, files, until, once)
}

// Get is the package Get on this connection.
func (c *Client) Get(ctx context.Context, call GetCall) (Answer, error) {
	return get(ctx, call, c.exchange)
}

// Do is the package Do on this connection.
func (c *Client) Do(ctx context.Context, call DoCall) (Answer, error) {
	return do(ctx, call, c.exchange)
}

type exchangeFunc func(ctx context.Context, req envelope.Envelope, files []*os.File, until time.Time, once bool) (envelope.Envelope, []*os.File, error)

func dialed(addr string) exchangeFunc {
	return func(ctx context.Context, req envelope.Envelope, files []*os.File, until time.Time, once bool) (envelope.Envelope, []*os.File, error) {
		return exchange(ctx, addr, req, files, until, once)
	}
}

// writeLineOnce writes the line with its descriptors (they go with the
// first byte). For a hand-over the failure says whether anything went out.
func writeLineOnce(ctx context.Context, conn net.Conn, line []byte, files []*os.File, until time.Time, once bool) error {
	if len(files) == 0 {
		if once {
			return writeOnce(ctx, conn, line, until)
		}
		if err := conn.SetWriteDeadline(capByCtx(ctx, until)); err != nil {
			return &NotSentError{fmt.Errorf("%w: set write deadline: %v", ErrTransport, err)}
		}
		if _, err := conn.Write(line); err != nil {
			return fmt.Errorf("%w: write: %v", ErrTransport, err)
		}
		return nil
	}
	if err := conn.SetWriteDeadline(capByCtx(ctx, until)); err != nil {
		return &NotSentError{fmt.Errorf("%w: set write deadline: %v", ErrTransport, err)}
	}
	if err := wireconn.WriteLine(conn, line, files...); err != nil {
		return fmt.Errorf("%w: %v", ErrTransport, err)
	}
	return nil
}

// askBudget is how long a Get, or a Do that does not hand anything over,
// waits for writing and its answer by default.
var askBudget = defaultReadTimeout

// GetCall is one get.
type GetCall struct {
	Name string
	V    int
	Args any
	// Wait overrides askBudget (a slow read).
	Wait time.Duration
}

// Get asks for a state or a piece of data by name. The answer's Files (a
// value that comes with bytes) are the caller's to close.
func Get(ctx context.Context, addr string, c GetCall) (Answer, error) {
	return get(ctx, c, dialed(addr))
}

func get(ctx context.Context, c GetCall, ex exchangeFunc) (Answer, error) {
	args, err := marshalArgs(c.Args)
	if err != nil {
		return Answer{}, &NotSentError{fmt.Errorf("agentclient: %s args: %w", c.Name, err)}
	}
	req, err := newEnvelope(envelope.KindGet, "", envelope.GetPayload{Name: c.Name, V: c.V, Args: args})
	if err != nil {
		return Answer{}, &NotSentError{err}
	}
	wait := c.Wait
	if wait <= 0 {
		wait = askBudget
	}
	resp, files, err := ex(ctx, req, nil, time.Now().Add(wait), false)
	if err != nil {
		return Answer{}, err
	}
	if resp.Kind != envelope.KindGetResult {
		closeAll(files)
		return Answer{}, fmt.Errorf("%w: get answered with %s", ErrProtocol, resp.Kind)
	}
	var p envelope.GetResultPayload
	if err := json.Unmarshal(resp.Payload, &p); err != nil {
		closeAll(files)
		return Answer{}, fmt.Errorf("%w: get.result payload: %v", ErrProtocol, err)
	}
	return Answer{Name: p.Name, V: p.V, Value: p.Value, Files: files}, nil
}

// Names asks what the other side answers (to this asker).
func Names(ctx context.Context, addr string) (envelope.NamesValue, error) {
	a, err := Get(ctx, addr, GetCall{Name: envelope.NameNames, V: 1})
	if err != nil {
		return envelope.NamesValue{}, err
	}
	defer a.Close()
	var v envelope.NamesValue
	err = a.Decode(&v)
	return v, err
}

// DoCall is one do.
type DoCall struct {
	Name string
	V    int
	Args any
	// Files go with the request (an upload). The caller keeps and closes
	// its copies.
	Files []*os.File
	// Appends is the name's NameInfo.Appends: the other side stores
	// something. Such a do is sent once, and Until must be set.
	Appends bool
	// ID is the envelope id; empty = a new one. A resend of a hand-over
	// that message.lookup said was not stored reuses the first id.
	ID string
	// Until is when writing and the answer must be done by (a hand-over);
	// for a setting, zero means askBudget from now.
	Until time.Time
}

// Do carries out an operation by name. The answer's Files are the
// caller's to close. For a hand-over, see the package note in ask.go on
// what a failure says.
func Do(ctx context.Context, addr string, c DoCall) (Answer, error) {
	return do(ctx, c, dialed(addr))
}

func do(ctx context.Context, c DoCall, ex exchangeFunc) (Answer, error) {
	args, err := marshalArgs(c.Args)
	if err != nil {
		return Answer{}, &NotSentError{fmt.Errorf("agentclient: %s args: %w", c.Name, err)}
	}
	until := c.Until
	if until.IsZero() {
		if c.Appends {
			return Answer{}, &NotSentError{fmt.Errorf("%w: %s hands something over: give it a deadline (DoCall.Until) its write and answer share", ErrHandOverKind, c.Name)}
		}
		until = time.Now().Add(askBudget)
	}
	req, err := newEnvelope(envelope.KindDo, c.ID, envelope.DoPayload{Name: c.Name, V: c.V, Args: args})
	if err != nil {
		return Answer{}, &NotSentError{err}
	}
	resp, files, err := ex(ctx, req, c.Files, until, c.Appends)
	if err != nil {
		return Answer{}, err
	}
	if resp.Kind != envelope.KindDoResult {
		closeAll(files)
		return Answer{}, fmt.Errorf("%w: do answered with %s", ErrProtocol, resp.Kind)
	}
	var p envelope.DoResultPayload
	if err := json.Unmarshal(resp.Payload, &p); err != nil {
		closeAll(files)
		return Answer{}, fmt.Errorf("%w: do.result payload: %v", ErrProtocol, err)
	}
	return Answer{Name: p.Name, V: p.V, Value: p.Result, Files: files}, nil
}

func closeAll(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// FollowCall starts one follow.
type FollowCall struct {
	Name     string
	V        int
	Args     any
	From     string
	Limit    int
	UntilEnd bool
}

// Item is one follow.item.
type Item struct {
	Cursor string
	Item   json.RawMessage
	Gap    bool
	// Ts is the follow.item envelope's Ts: when the server wrote the item
	// to this reader. For diagnostics (a frame's delay, split by hop).
	Ts string
}

// Follow is one open follow on its own connection. Items come on Items
// until the follow ends; then End says how (nil: the connection dropped
// with no end — a lost connection, not an end).
type Follow struct {
	OK    envelope.FollowOKPayload
	Items <-chan Item

	conn   net.Conn
	w      *wireconn.Writer
	id     string
	mu     sync.Mutex
	end    *envelope.FollowEndPayload
	err    error
	done   chan struct{}
	cancel sync.Once
}

// StartFollow dials, asks for the follow and waits (up to askBudget) for
// follow.ok. Items are read until the follow ends or ctx is cancelled
// (which closes the connection).
func StartFollow(ctx context.Context, addr string, c FollowCall) (*Follow, error) {
	args, err := marshalArgs(c.Args)
	if err != nil {
		return nil, fmt.Errorf("agentclient: %s args: %w", c.Name, err)
	}
	req, err := newEnvelope(envelope.KindFollow, "", envelope.FollowPayload{
		Name: c.Name, V: c.V, Args: args, From: c.From, Limit: c.Limit, UntilEnd: c.UntilEnd,
	})
	if err != nil {
		return nil, err
	}
	conn, err := dialAgent(ctx, addr)
	if err != nil {
		return nil, err
	}
	w := wireconn.NewWriter(conn)
	if err := conn.SetWriteDeadline(capByCtx(ctx, time.Now().Add(askBudget))); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: set write deadline: %v", ErrTransport, err)
	}
	if err := w.Write(req); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: %v", ErrTransport, err)
	}
	_ = conn.SetWriteDeadline(noDeadline)
	if err := conn.SetReadDeadline(capByCtx(ctx, time.Now().Add(askBudget))); err != nil {
		conn.Close()
		return nil, fmt.Errorf("%w: set read deadline: %v", ErrTransport, err)
	}
	r := wireconn.NewReader(conn)
	line, err := r.ReadLine(envelope.MaxEnvelopeBytes)
	if err != nil {
		r.Close()
		conn.Close()
		return nil, readErr(ctx, err)
	}
	first, err := parseReplyEnvelope(line, req.ID)
	if err != nil {
		r.Close()
		conn.Close()
		return nil, err
	}
	f := &Follow{conn: conn, w: w, id: req.ID, done: make(chan struct{})}
	items := make(chan Item, 64)
	f.Items = items
	switch first.Kind {
	case envelope.KindFollowOK:
		if err := json.Unmarshal(first.Payload, &f.OK); err != nil {
			r.Close()
			conn.Close()
			return nil, fmt.Errorf("%w: follow.ok payload: %v", ErrProtocol, err)
		}
	case envelope.KindFollowEnd:
		// Ended before anything: an empty bounded follow, or a gap.
		var e envelope.FollowEndPayload
		_ = json.Unmarshal(first.Payload, &e)
		f.end = &e
		close(items)
		close(f.done)
		r.Close()
		conn.Close()
		return f, nil
	default:
		r.Close()
		conn.Close()
		return nil, fmt.Errorf("%w: follow answered with %s", ErrProtocol, first.Kind)
	}
	_ = conn.SetReadDeadline(noDeadline)
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	go func() {
		defer stop()
		defer close(f.done)
		defer close(items)
		defer conn.Close()
		defer r.Close()
		for {
			line, err := r.ReadLine(envelope.MaxEnvelopeBytes)
			if err != nil {
				f.setErr(err)
				return
			}
			var env envelope.Envelope
			if err := json.Unmarshal(line, &env); err != nil {
				f.setErr(fmt.Errorf("%w: %v", ErrProtocol, err))
				return
			}
			if env.FDs > 0 {
				// A follow.item never carries a descriptor.
				f.setErr(fmt.Errorf("%w: follow frame with descriptors", ErrProtocol))
				return
			}
			if env.CorrelationID != f.id {
				continue
			}
			switch env.Kind {
			case envelope.KindFollowItem:
				var p envelope.FollowItemPayload
				if err := json.Unmarshal(env.Payload, &p); err != nil {
					f.setErr(fmt.Errorf("%w: follow.item: %v", ErrProtocol, err))
					return
				}
				select {
				case items <- Item{Cursor: p.Cursor, Item: p.Item, Gap: p.Gap, Ts: env.Ts}:
				case <-ctx.Done():
					return
				}
			case envelope.KindFollowEnd:
				var p envelope.FollowEndPayload
				_ = json.Unmarshal(env.Payload, &p)
				f.mu.Lock()
				f.end = &p
				f.mu.Unlock()
				return
			case envelope.KindError:
				var p envelope.ErrorPayload
				_ = json.Unmarshal(env.Payload, &p)
				f.setErr(&AgentRejectedError{Code: p.Code, Message: p.Message, Class: p.Class})
				return
			}
		}
	}()
	return f, nil
}

func (f *Follow) setErr(err error) {
	f.mu.Lock()
	if f.err == nil && f.end == nil {
		f.err = err
	}
	f.mu.Unlock()
}

// Ack says "processed up to cursor" (a follow that does not drop).
func (f *Follow) Ack(cursor string) error {
	env, err := newEnvelope(envelope.KindFollowAck, "", envelope.FollowAckPayload{Cursor: cursor})
	if err != nil {
		return err
	}
	env.CorrelationID = f.id
	return f.w.Write(env)
}

// Cancel asks the provider to end the follow; items already on the way
// still come (and may be dropped by the caller) until its end.
func (f *Follow) Cancel() error {
	var err error
	f.cancel.Do(func() {
		var env envelope.Envelope
		env, err = newEnvelope(envelope.KindFollowEnd, "", envelope.FollowEndPayload{Reason: envelope.FollowClosed})
		if err == nil {
			env.CorrelationID = f.id
			err = f.w.Write(env)
		}
	})
	return err
}

// Close drops the connection at once.
func (f *Follow) Close() error { return f.conn.Close() }

// Wait waits for the follow to end: its end, or the error that cut it
// off (a connection that dropped without an end).
func (f *Follow) Wait() (*envelope.FollowEndPayload, error) {
	<-f.done
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.end != nil {
		return f.end, nil
	}
	if f.err == nil {
		return nil, fmt.Errorf("%w: follow connection closed without an end", ErrTransport)
	}
	return nil, fmt.Errorf("%w: follow: %v", ErrTransport, f.err)
}
