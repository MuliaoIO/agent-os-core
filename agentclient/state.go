package agentclient

// state.go — sending states (message.in with delivery "state"): typing, a
// draft, the thinking so far. KIND-DESIGN 1.5 rules 10 and 12.
//
// One long connection per address. It opens with one `get names` and
// waits for its answer: a receiver that answers names takes states (every
// door answers names, ask); one that answers unknown_kind
// predates them, and is asked again after StateUnknownWait. What the names
// say is not looked at: names are filtered by who asks, so "not listed" is
// not "not taken". After that the connection is only written, one state
// per line, each within StateWriteBudget, and never read. Every failure
// drops the state in hand and closes the connection; the next Send after
// the backoff dials again, and the state it carries is the whole of what
// it describes anyway. Closing the connection is how the receiver learns
// to drop what it holds from it. Throttling (and sending the last state of
// a burst) is the sender's: see agent/live.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/wireconn"
)

// StateWriteBudget is how long one state may take to write.
var StateWriteBudget = 200 * time.Millisecond

// StateDialBudget is how long dialing for states may take, the stat and
// both of dialAgent's attempts together (they share it: a second attempt
// is only made while it lasts).
var StateDialBudget = 200 * time.Millisecond

// StateAnswerBudget is how long the `get names` that opens a connection may
// take, written and answered.
var StateAnswerBudget = time.Second

// StateUnknownWait: the receiver answered names with unknown_kind (one that
// predates states); it is asked again after this long.
var StateUnknownWait = 5 * time.Minute

// stateAnswerMax caps the names answer read when connecting.
const stateAnswerMax = 1 << 20

// ErrStateWaiting: no connection, and it is not yet time to dial again;
// the state was dropped.
var ErrStateWaiting = errors.New("agentclient: state connection backing off")

// ErrStateClosed: the sender was closed; it dials no more.
var ErrStateClosed = errors.New("agentclient: state sender closed")

// StateRedialMin / StateRedialMax bound the default wait before dialing
// again after a failure (WithRedial replaces it): it doubles from the first
// to the second, and starts over once a connection opens.
var (
	StateRedialMin = time.Second
	StateRedialMax = 5 * time.Second
)

// What a StateSender's connection is, as WithOnState hears it.
const (
	StateConnected   = "connected"
	StateNotTaken    = "not taken"   // the receiver answered names with unknown_kind
	StateUnreachable = "unreachable" // anything else that failed
)

// StateBackoff is the wait before dialing again: Next after each failure,
// Reset once a connection opens. Called with the sender's lock held, one
// call at a time.
type StateBackoff interface {
	Next() time.Duration
	Reset()
}

// StateOption configures a StateSender.
type StateOption func(*StateSender)

// WithRedial replaces the default wait between dials (StateRedialMin
// doubling up to StateRedialMax), e.g. with the receiver's own promise.
func WithRedial(b StateBackoff) StateOption { return func(s *StateSender) { s.wait = b } }

// WithResolve has each dial ask resolve for the address instead of using
// the one given; a failure counts as unreachable.
func WithResolve(resolve func() (string, error)) StateOption {
	return func(s *StateSender) { s.resolve = resolve }
}

// WithOnState hears each change of the connection (StateConnected,
// StateNotTaken, StateUnreachable; err says why, nil when connected), never
// one call per state sent. Called with the sender's lock held: it must not
// call back into the sender.
func WithOnState(on func(state string, err error)) StateOption {
	return func(s *StateSender) { s.onState = on }
}

// WithPeerUIDOf holds every connection to the uid uidOf names, asked at
// each dial: checked right after connect, before the first frame
// (WithPeerUID). An error from uidOf counts as unreachable.
func WithPeerUIDOf(uidOf func() (uint32, error)) StateOption {
	return func(s *StateSender) { s.peerUID = uidOf }
}

// WithClock replaces the clock the waits and deadlines are taken from.
func WithClock(now func() time.Time) StateOption { return func(s *StateSender) { s.now = now } }

// StateSender sends states to one address. Safe for concurrent use.
type StateSender struct {
	from    *envelope.Address
	resolve func() (string, error)
	now     func() time.Time
	onState func(state string, err error)
	peerUID func() (uint32, error) // nil: no check (WithPeerUIDOf)

	dialMu  sync.Mutex // one dial at a time
	mu      sync.Mutex // guards the fields below; never held across I/O
	conn    net.Conn
	retryAt time.Time
	wait    StateBackoff
	state   string // the last state onState heard
	closed  bool
}

// NewStateSender sends states to addr; from (may be nil) is stamped on
// every envelope.
func NewStateSender(addr string, from *envelope.Address, opts ...StateOption) *StateSender {
	s := &StateSender{
		from:    from,
		resolve: func() (string, error) { return addr, nil },
		now:     time.Now,
	}
	for _, o := range opts {
		o(s)
	}
	if s.wait == nil {
		s.wait = &doubling{min: StateRedialMin, max: StateRedialMax}
	}
	return s
}

// doubling is the default StateBackoff.
type doubling struct{ min, max, next time.Duration }

func (b *doubling) Next() time.Duration {
	if b.next <= 0 {
		b.next = b.min
	}
	w := b.next
	b.next = min(b.next*2, b.max)
	return w
}

func (b *doubling) Reset() { b.next = 0 }

// StateEnvelope builds the message.in that carries one state. It is what
// Send writes (with wireconn.Line), so a caller that must know the size of
// a state on the wire measures it with the same two calls.
func StateEnvelope(from *envelope.Address, key string, state json.RawMessage, ttl time.Duration) (envelope.Envelope, error) {
	p := envelope.MessagePayload{
		Delivery:   envelope.DeliveryState,
		StateKey:   key,
		State:      state,
		StateTTLMs: int(ttl / time.Millisecond),
	}
	env, err := newEnvelope(envelope.KindMessageIn, "", p)
	env.From = from
	return env, err
}

// Send sends one state, or drops it: an error says it was dropped (the
// connection is down and backing off, the receiver does not take states,
// the sender is closed, or the write failed).
func (s *StateSender) Send(key string, state json.RawMessage, ttl time.Duration) error {
	env, err := StateEnvelope(s.from, key, state, ttl)
	if err != nil {
		return err
	}
	line, err := wireconn.Line(env)
	if err != nil {
		return err
	}
	conn, err := s.connection()
	if err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(s.now().Add(StateWriteBudget))
	if _, err := conn.Write(line); err != nil {
		s.fail(conn, fmt.Errorf("write: %w", err))
		return err
	}
	return nil
}

// current says what Send finds without dialing: the connection, or why
// there is none to use (closed, or still waiting); both nil = time to dial.
func (s *StateSender) current() (net.Conn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return nil, ErrStateClosed
	case s.conn != nil:
		return s.conn, nil
	case s.now().Before(s.retryAt):
		return nil, ErrStateWaiting
	}
	return nil, nil
}

func (s *StateSender) connection() (net.Conn, error) {
	if conn, err := s.current(); conn != nil || err != nil {
		return conn, err
	}
	s.dialMu.Lock()
	defer s.dialMu.Unlock()
	// Another Send may have dialed (or failed) while this one waited.
	if conn, err := s.current(); conn != nil || err != nil {
		return conn, err
	}
	return s.open()
}

// open dials and does the one exchange the connection has.
func (s *StateSender) open() (net.Conn, error) {
	addr, err := s.resolve()
	if err != nil {
		s.fail(nil, err)
		return nil, err
	}
	ctx := context.Background()
	if s.peerUID != nil {
		uid, err := s.peerUID()
		if err != nil {
			s.fail(nil, err)
			return nil, err
		}
		ctx = WithPeerUID(ctx, uid)
	}
	ctx, cancel := context.WithTimeout(ctx, StateDialBudget)
	conn, err := dialAgent(ctx, addr)
	cancel()
	if err != nil {
		s.fail(nil, err)
		return nil, err
	}
	refuse := func(err error) (net.Conn, error) {
		_ = conn.Close()
		s.fail(nil, err)
		return nil, err
	}
	req, err := newEnvelope(envelope.KindGet, "", envelope.GetPayload{Name: envelope.NameNames, V: 1})
	if err != nil {
		return refuse(err)
	}
	line, err := wireconn.Line(req)
	if err != nil {
		return refuse(err)
	}
	_ = conn.SetDeadline(s.now().Add(StateAnswerBudget))
	if _, err := conn.Write(line); err != nil {
		return refuse(err)
	}
	// the one read this connection has, through the kernel's reader; the
	// receiver writes nothing after it
	r := wireconn.NewReader(conn)
	answer, err := r.ReadLine(stateAnswerMax)
	_ = r.Close()
	if err != nil {
		return refuse(fmt.Errorf("no answer to get names: %w", err))
	}
	var env envelope.Envelope
	if err := json.Unmarshal(answer, &env); err != nil {
		return refuse(fmt.Errorf("unreadable answer: %w", err))
	}
	if env.Kind != envelope.KindGetResult {
		var p envelope.ErrorPayload
		_ = json.Unmarshal(env.Payload, &p)
		err := fmt.Errorf("get names refused: %s %s", p.Code, p.Message)
		if p.Code != envelope.ErrUnknownKind {
			return refuse(err)
		}
		_ = conn.Close()
		s.mu.Lock()
		s.retryAt = s.now().Add(StateUnknownWait)
		s.noteLocked(StateNotTaken, err)
		s.mu.Unlock()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		_ = conn.Close()
		return nil, ErrStateClosed
	}
	s.conn, s.retryAt = conn, time.Time{}
	s.wait.Reset()
	s.noteLocked(StateConnected, nil)
	return conn, nil
}

// fail closes conn (nil: there was none, the dial or the opening failed)
// and schedules the next dial. A conn that is no longer the current one was
// already failed by another Send sharing it, or replaced by a newer one: its
// late failure neither pushes the backoff on again nor reports a connection
// that is up as unreachable.
func (s *StateSender) fail(conn net.Conn, err error) {
	if conn != nil {
		_ = conn.Close()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if conn != nil {
		if s.conn != conn {
			return
		}
		s.conn = nil
	}
	if s.closed {
		return // the failure is Close's own doing, not the receiver's
	}
	s.retryAt = s.now().Add(s.wait.Next())
	s.noteLocked(StateUnreachable, err)
}

// noteLocked tells onState of a change of the connection; s.mu is held.
func (s *StateSender) noteLocked(state string, err error) {
	if s.state == state {
		return
	}
	s.state = state
	if s.onState != nil {
		s.onState(state, err)
	}
}

// Close closes the connection (the receiver drops every state it holds
// from this sender), and the sender dials no more: a Send blocked on the
// connection returns at once, and every Send after it returns
// ErrStateClosed.
func (s *StateSender) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.conn == nil {
		return nil
	}
	err := s.conn.Close()
	s.conn = nil
	return err
}
