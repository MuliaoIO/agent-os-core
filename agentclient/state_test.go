package agentclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
	"github.com/MuliaoIO/agent-os-core/transport"
	"github.com/MuliaoIO/agent-os-core/wireconn"
)

// stateReceiver listens on a socket and answers the sender's opening
// `get names` as told: "ok", "unknown" (one that predates states:
// unknown_kind), "refuse" (another error), or "silent" (never answers).
// After ok it records every line.
type stateReceiver struct {
	t      *testing.T
	addr   string
	ln     net.Listener
	answer string

	mu     sync.Mutex
	opens  []envelope.Envelope // each connection's first line
	lines  []envelope.Envelope
	raw    [][]byte
	conns  []net.Conn
	closed bool
}

func newStateReceiver(t *testing.T, answer string) *stateReceiver {
	t.Helper()
	return newStateReceiverAt(t, shortTempSock(t), answer)
}

func newStateReceiverAt(t *testing.T, addr, answer string) *stateReceiver {
	t.Helper()
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	r := &stateReceiver{t: t, addr: addr, ln: ln, answer: answer}
	go r.serve()
	t.Cleanup(r.close)
	return r
}

func (r *stateReceiver) serve() {
	for {
		c, err := r.ln.Accept()
		if err != nil {
			return
		}
		r.mu.Lock()
		r.conns = append(r.conns, c)
		r.mu.Unlock()
		go r.handle(c)
	}
}

func (r *stateReceiver) handle(c net.Conn) {
	br := bufio.NewReader(c)
	first, err := br.ReadBytes('\n')
	if err != nil {
		return
	}
	var req envelope.Envelope
	_ = json.Unmarshal(first, &req)
	r.mu.Lock()
	r.opens = append(r.opens, req)
	r.mu.Unlock()
	var get envelope.GetPayload
	_ = json.Unmarshal(req.Payload, &get)
	if req.Kind != envelope.KindGet || get.Name != envelope.NameNames {
		_ = transport.WriteEnvelope(c, envelope.NewErrorEnvelope(req.ID, envelope.ErrMalformed, "first line is not get names"))
		_ = c.Close()
		return
	}
	switch r.answer {
	case "unknown":
		_ = transport.WriteEnvelope(c, envelope.NewErrorEnvelope(req.ID, envelope.ErrUnknownKind, `unknown kind "get"`))
		_ = c.Close()
		return
	case "refuse":
		_ = transport.WriteEnvelope(c, envelope.NewErrorEnvelope(req.ID, envelope.ErrUnavailable, "not now"))
		_ = c.Close()
		return
	case "silent":
		return
	}
	value, _ := json.Marshal(envelope.NamesValue{})
	result, _ := json.Marshal(envelope.GetResultPayload{Name: envelope.NameNames, V: 1, Value: value})
	_ = transport.WriteEnvelope(c, envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindGetResult, ID: "x", CorrelationID: req.ID, Payload: result})
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return
		}
		var env envelope.Envelope
		_ = json.Unmarshal(line, &env)
		r.mu.Lock()
		r.lines = append(r.lines, env)
		r.raw = append(r.raw, line)
		r.mu.Unlock()
	}
}

func (r *stateReceiver) close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	conns := r.conns
	r.mu.Unlock()
	_ = r.ln.Close()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (r *stateReceiver) states() []envelope.Envelope {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.lines)
}

func (r *stateReceiver) opened() []envelope.Envelope {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.opens)
}

// aClock is a settable clock an hour ahead of real time: the deadlines a
// Send takes from it are an hour away and only stop a hang, while the
// waits between dials move only when the test moves it.
type aClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *aClock { return &aClock{t: time.Now().Add(time.Hour)} }

func (c *aClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }

func (c *aClock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

// A connection opens with one `get names`, then carries the states and
// nothing else, all on it.
func TestStateSender_OpensWithNamesThenOnlyWrites(t *testing.T) {
	rx := newStateReceiver(t, "ok")
	s := NewStateSender(rx.addr, nil, WithClock(newClock().now))
	defer s.Close()
	for i := 1; i <= 5; i++ {
		if err := s.Send("k", json.RawMessage(fmt.Sprintf(`{"n":%d}`, i)), time.Second); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	hang.Until(t, time.Millisecond, "5 states", func() bool { return len(rx.states()) == 5 })
	opens := rx.opened()
	if len(opens) != 1 || opens[0].Kind != envelope.KindGet {
		t.Fatalf("opens %+v, want one get names", opens)
	}
	for i, env := range rx.states() {
		var p envelope.MessagePayload
		_ = json.Unmarshal(env.Payload, &p)
		if want := fmt.Sprintf(`{"n":%d}`, i+1); env.Kind != envelope.KindMessageIn || string(p.State) != want {
			t.Fatalf("state %d = %s %s", i, env.Kind, env.Payload)
		}
	}
}

// One that answers names with unknown_kind predates states: it is not
// dialed again for StateUnknownWait, and then it is.
func TestStateSender_UnknownKindWaitsBeforeAskingAgain(t *testing.T) {
	rx := newStateReceiver(t, "unknown")
	clock := newClock()
	var heard []string
	s := NewStateSender(rx.addr, nil, WithClock(clock.now), WithOnState(func(st string, err error) { heard = append(heard, st) }))
	defer s.Close()
	if err := s.Send("k", json.RawMessage(`{}`), time.Second); err == nil || !strings.Contains(err.Error(), "unknown_kind") {
		t.Fatalf("first send = %v, want the unknown_kind refusal", err)
	}
	clock.add(StateUnknownWait - time.Second)
	if err := s.Send("k", json.RawMessage(`{}`), time.Second); !errors.Is(err, ErrStateWaiting) {
		t.Fatalf("send inside the wait = %v, want ErrStateWaiting", err)
	}
	if n := len(rx.opened()); n != 1 {
		t.Fatalf("%d opens inside the wait, want 1", n)
	}
	clock.add(time.Second)
	_ = s.Send("k", json.RawMessage(`{}`), time.Second)
	hang.Until(t, time.Millisecond, "the second open", func() bool { return len(rx.opened()) == 2 })
	if !slices.Equal(heard, []string{StateNotTaken}) {
		t.Fatalf("heard %q, want only %q (no change the second time)", heard, StateNotTaken)
	}
}

// Any other answer to names is a failure like a dial's: the backoff, not
// the long wait.
func TestStateSender_OtherRefusalIsTheBackoff(t *testing.T) {
	rx := newStateReceiver(t, "refuse")
	clock := newClock()
	s := NewStateSender(rx.addr, nil, WithClock(clock.now))
	defer s.Close()
	if err := s.Send("k", json.RawMessage(`{}`), time.Second); err == nil {
		t.Fatal("a refused names opened the connection")
	}
	clock.add(StateRedialMin)
	_ = s.Send("k", json.RawMessage(`{}`), time.Second)
	hang.Until(t, time.Millisecond, "the second open", func() bool { return len(rx.opened()) == 2 })
}

// recBackoff records how it is used.
type recBackoff struct {
	waits  []time.Duration
	i      int
	resets int
}

func (b *recBackoff) Next() time.Duration { w := b.waits[min(b.i, len(b.waits)-1)]; b.i++; return w }
func (b *recBackoff) Reset()              { b.i = 0; b.resets++ }

// WithRedial's waits are the waits between dials, and a connection that
// opens resets them.
func TestStateSender_RedialIsTheGivenBackoff(t *testing.T) {
	addr := shortTempSock(t) // nobody there yet
	clock := newClock()
	start := clock.now()
	var dials []time.Duration
	b := &recBackoff{waits: []time.Duration{3 * time.Second, 7 * time.Second}}
	s := NewStateSender("", nil, WithClock(clock.now), WithRedial(b),
		WithResolve(func() (string, error) { dials = append(dials, clock.now().Sub(start)); return addr, nil }))
	defer s.Close()
	for clock.now().Sub(start) < 20*time.Second {
		_ = s.Send("k", json.RawMessage(`{}`), time.Second)
		clock.add(time.Second)
	}
	if want := []time.Duration{0, 3 * time.Second, 10 * time.Second, 17 * time.Second}; !slices.Equal(dials, want) {
		t.Fatalf("dials at %v, want %v", dials, want)
	}
	newStateReceiverAt(t, addr, "ok")
	for b.resets == 0 && clock.now().Sub(start) < 40*time.Second {
		_ = s.Send("k", json.RawMessage(`{}`), time.Second)
		clock.add(time.Second)
	}
	if b.resets != 1 {
		t.Fatalf("resets %d after connecting, want 1", b.resets)
	}
}

// Two Sends share one connection: when it breaks, both writes fail, and
// only the first failure counts — one wait, one change heard. Once a new
// connection is up, a late failure on the old one changes nothing.
func TestStateSender_FailureOfAConnectionCountsOnce(t *testing.T) {
	rx := newStateReceiver(t, "ok")
	clock := newClock()
	b := &recBackoff{waits: []time.Duration{time.Second}}
	var heard []string
	s := NewStateSender(rx.addr, nil, WithClock(clock.now), WithRedial(b),
		WithOnState(func(st string, err error) { heard = append(heard, st) }))
	defer s.Close()
	if err := s.Send("k", json.RawMessage(`{}`), time.Second); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	first := s.conn
	s.mu.Unlock()
	broken := errors.New("broken pipe")
	s.fail(first, broken) // the first of the two writes on it
	s.fail(first, broken) // the second
	if b.i != 1 {
		t.Fatalf("the backoff moved on %d times for one broken connection, want 1", b.i)
	}
	clock.add(time.Second)
	if err := s.Send("k", json.RawMessage(`{}`), time.Second); err != nil {
		t.Fatalf("send after the wait: %v", err)
	}
	s.mu.Lock()
	second := s.conn
	s.mu.Unlock()
	s.fail(first, broken) // late, on the old connection
	s.mu.Lock()
	cur := s.conn
	s.mu.Unlock()
	if cur != second || b.i != 0 {
		t.Fatalf("a late failure of the old connection dropped the new one (current %v, backoff at %d)", cur == second, b.i)
	}
	if want := []string{StateConnected, StateUnreachable, StateConnected}; !slices.Equal(heard, want) {
		t.Fatalf("heard %q, want %q", heard, want)
	}
}

// signalConn reports (on inWrite) that a Write has been entered, then does it.
type signalConn struct {
	net.Conn
	inWrite chan struct{}
}

func (c *signalConn) Write(b []byte) (int, error) {
	select {
	case c.inWrite <- struct{}{}:
	default:
	}
	return c.Conn.Write(b)
}

// Close while a Send is blocked writing to a receiver that stopped reading:
// the Send returns at once without reporting the receiver unreachable, and
// no Send after Close dials again — not even once the backoff is over. The
// clock is an hour ahead, so the blocked write's deadline is an hour away and
// only Close can end it.
func TestStateSender_CloseDuringABlockedSend(t *testing.T) {
	rx := newStateReceiver(t, "ok")
	clock := newClock()
	var mu sync.Mutex
	var heard []string
	s := NewStateSender(rx.addr, nil, WithClock(clock.now), WithOnState(func(st string, err error) {
		mu.Lock()
		heard = append(heard, st)
		mu.Unlock()
	}))
	if err := s.Send("k", json.RawMessage(`{"n":1}`), time.Second); err != nil {
		t.Fatal(err)
	}
	// the open connection, swapped for the pipe's end whose other end is never read
	blocked, unread := net.Pipe()
	defer unread.Close()
	inWrite := make(chan struct{}, 1)
	s.mu.Lock()
	_ = s.conn.Close()
	s.conn = &signalConn{Conn: blocked, inWrite: inWrite}
	s.mu.Unlock()

	sendErr := make(chan error, 1)
	go func() { sendErr <- s.Send("k", json.RawMessage(`{"n":2}`), time.Second) }()
	bound := hang.Bound()
	select {
	case <-inWrite:
	case <-hang.After():
		hang.Fatal(t, bound, "the Send to reach its write")
	}
	_ = s.Close()
	bound = hang.Bound()
	select {
	case err := <-sendErr:
		if err == nil {
			t.Fatal("a Send blocked on the connection returned nil after Close")
		}
	case <-hang.After():
		hang.Fatal(t, bound, "a Send blocked on the connection to return after Close")
	}
	clock.add(StateRedialMax + time.Second)
	if err := s.Send("k", json.RawMessage(`{"n":3}`), time.Second); !errors.Is(err, ErrStateClosed) {
		t.Fatalf("a Send after Close = %v, want ErrStateClosed", err)
	}
	if n := len(rx.opened()); n != 1 {
		t.Fatalf("%d opens, want 1: a Send after Close dialed again", n)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(heard, []string{StateConnected}) {
		t.Fatalf("heard %q, want only connected: closing is not the receiver failing", heard)
	}
}

// What a caller measures with StateEnvelope + wireconn.Line is the length
// of the line Send writes for the same state: the receiver gets exactly
// that many bytes (agent/live trims its frames by it).
func TestStateSender_MeasuredLengthIsTheLineWritten(t *testing.T) {
	rx := newStateReceiver(t, "ok")
	from := &envelope.Address{Socket: "unix:///x.sock"}
	s := NewStateSender(rx.addr, from, WithClock(newClock().now))
	defer s.Close()
	states := []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"text":"` + strings.Repeat("字", 3000) + `"}`)}
	var want []int
	for _, st := range states {
		env, err := StateEnvelope(from, "01SESSION", st, 15*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		line, err := wireconn.Line(env)
		if err != nil {
			t.Fatal(err)
		}
		want = append(want, len(line))
		if err := s.Send("01SESSION", st, 15*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	hang.Until(t, time.Millisecond, "the states", func() bool { return len(rx.states()) == len(states) })
	rx.mu.Lock()
	defer rx.mu.Unlock()
	for i, l := range rx.raw {
		if len(l) != want[i] {
			t.Fatalf("state %d: %d bytes on the wire, measured %d", i, len(l), want[i])
		}
	}
}

func TestStateSender_WritesStatesAndDropsWhenDown(t *testing.T) {
	rx := newStateReceiver(t, "ok")
	addr := rx.addr
	s := NewStateSender(addr, nil)
	defer s.Close()
	if err := s.Send("01SESSION", json.RawMessage(`{"typing":true}`), 15*time.Second); err != nil {
		t.Fatal(err)
	}
	hang.Until(t, time.Millisecond, "a state to arrive", func() bool { return len(rx.states()) == 1 })
	{
		env := rx.states()[0]
		var p envelope.MessagePayload
		_ = json.Unmarshal(env.Payload, &p)
		if env.Kind != envelope.KindMessageIn || p.Delivery != envelope.DeliveryState || p.StateKey != "01SESSION" || string(p.State) != `{"typing":true}` || p.StateTTLMs != 15000 {
			t.Fatalf("state = %s %s", env.Kind, env.Payload)
		}
	}
	rx.close()
	_ = os.Remove(addr)
	// Down: the state is dropped, and the sender backs off.
	if err := s.Send("01SESSION", json.RawMessage(`{}`), time.Second); err == nil {
		t.Fatal("send to a missing socket did not fail")
	}
	if err := s.Send("01SESSION", json.RawMessage(`{}`), time.Second); !errors.Is(err, ErrStateWaiting) {
		t.Fatalf("second send = %v, want ErrStateWaiting", err)
	}
}

type fakeStates struct {
	got    chan envelope.MessagePayload
	closed chan uint64
	conns  chan uint64
}

func (f *fakeStates) State(ctx context.Context, env envelope.Envelope, p envelope.MessagePayload) {
	f.conns <- transport.ConnID(ctx)
	f.got <- p
}
func (f *fakeStates) ConnClosed(ctx context.Context) { f.closed <- transport.ConnID(ctx) }

// States reach the receiver's state handler unanswered, on one connection
// that outlives the idle window, and its end is reported once.
func TestStateSender_ToAListener(t *testing.T) {
	fs := &fakeStates{got: make(chan envelope.MessagePayload, 4), closed: make(chan uint64, 4), conns: make(chan uint64, 4)}
	addr := shortTempSock(t)
	// the names it opens with are the registry's (every door has one)
	l, err := transport.Bind(addr, func(ctx context.Context, in envelope.Envelope) (envelope.Envelope, bool) {
		t.Errorf("state reached Dispatch: %s", in.Payload)
		return envelope.Envelope{}, false
	}, nil, transport.WithStates(fs), transport.WithAsk(peerRegistry()), transport.WithIdleTimeout(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = l.Serve(ctx); close(done) }()
	defer func() { cancel(); _ = l.Close(); <-done }()

	s := NewStateSender(addr, nil)
	wait := func() envelope.MessagePayload {
		select {
		case p := <-fs.got:
			return p
		case <-hang.After():
			hang.Fatal(t, hang.Bound(), "a state to arrive")
		}
		return envelope.MessagePayload{}
	}
	if err := s.Send("k1", json.RawMessage(`{"n":1}`), time.Second); err != nil {
		t.Fatal(err)
	}
	if p := wait(); string(p.State) != `{"n":1}` || p.StateKey != "k1" {
		t.Fatalf("got %+v", p)
	}
	id1 := <-fs.conns
	// Quiet for longer than the idle window: the state connection stays.
	time.Sleep(200 * time.Millisecond)
	if err := s.Send("k1", json.RawMessage(`{"n":2}`), time.Second); err != nil {
		t.Fatal(err)
	}
	if p := wait(); string(p.State) != `{"n":2}` {
		t.Fatalf("got %+v", p)
	}
	if id2 := <-fs.conns; id2 != id1 {
		t.Fatalf("second state on connection %d, first on %d: the idle window closed it", id2, id1)
	}
	s.Close()
	select {
	case id := <-fs.closed:
		if id != id1 {
			t.Fatalf("closed %d, want %d", id, id1)
		}
	case <-hang.After():
		hang.Fatal(t, hang.Bound(), "ConnClosed")
	}
}
