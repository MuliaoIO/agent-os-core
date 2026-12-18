package transport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

// A stop drains (Serve): the socket file goes first, then what is
// already queued is taken and answered, and a request being answered
// finishes — so a sender never has a request silently dropped.

func drainSockDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "drn-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func pingEnv() envelope.Envelope {
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPing, ID: envelope.MustNewULID(), Ts: envelope.NowUTC()}
}

// answering dispatch: records what it answered, after `hold` — or,
// when release is set, once the test closes it. taken (when set) gets
// one send per request the dispatcher has in hand.
type recorder struct {
	mu      sync.Mutex
	ids     []string
	hold    time.Duration
	release chan struct{}
	taken   chan struct{}
}

func (r *recorder) dispatch(ctx context.Context, in envelope.Envelope) (envelope.Envelope, bool) {
	if r.taken != nil {
		r.taken <- struct{}{}
	}
	wait := r.release
	if wait == nil {
		wait = make(chan struct{})
		time.AfterFunc(r.hold, func() { close(wait) })
	}
	select {
	case <-wait:
	case <-ctx.Done():
		return envelope.NewErrorEnvelope(in.ID, envelope.ErrInternal, "cancelled"), true
	}
	r.mu.Lock()
	r.ids = append(r.ids, in.ID)
	r.mu.Unlock()
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPong, ID: envelope.MustNewULID(), Ts: envelope.NowUTC(), CorrelationID: in.ID}, true
}

func (r *recorder) count() int { r.mu.Lock(); defer r.mu.Unlock(); return len(r.ids) }

func sendRaw(t *testing.T, addr string, env envelope.Envelope) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(env)
	if _, err := c.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	return c
}

// readAnswer reads the one answer the listener is sure to write. Its
// read deadline only tells a hung listener from a slow one.
func readAnswer(c net.Conn) (envelope.Envelope, error) {
	bound := hang.Bound()
	_ = c.SetReadDeadline(time.Now().Add(bound))
	line, err := bufio.NewReader(c).ReadBytes('\n')
	var out envelope.Envelope
	if err != nil {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			hang.Trip()
			err = fmt.Errorf("no answer in %v, taken as hung: %w", bound, err)
		}
		return out, err
	}
	return out, json.Unmarshal(line, &out)
}

// waitTaken waits for the dispatcher to have a request in hand.
func waitTaken(t *testing.T, r *recorder) {
	t.Helper()
	bound := hang.Bound()
	select {
	case <-r.taken:
	case <-hang.After():
		hang.Fatal(t, bound, "the dispatcher to take the request")
	}
}

// waitServe waits for Serve to return.
func waitServe(t *testing.T, done <-chan error, what string) {
	t.Helper()
	bound := hang.Bound()
	select {
	case <-done:
	case <-hang.After():
		hang.Fatal(t, bound, "%s", what)
	}
}

// N requests queued in the kernel before the stop (not yet accepted):
// every one is taken, answered, and its sender gets the answer.
func TestServeStop_QueuedRequestsAllAnswered(t *testing.T) {
	addr := filepath.Join(drainSockDir(t), "a.sock")
	rec := &recorder{hold: 20 * time.Millisecond}
	l, err := Bind(addr, rec.dispatch, nil)
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	conns := make([]net.Conn, n)
	envs := make([]envelope.Envelope, n)
	for i := range conns { // queued: nothing accepts yet
		envs[i] = pingEnv()
		conns[i] = sendRaw(t, addr, envs[i])
		defer conns[i].Close()
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // the stop comes before the first accept
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx) }()
	for i, c := range conns {
		got, err := readAnswer(c)
		if err != nil || got.CorrelationID != envs[i].ID {
			t.Fatalf("request %d: answer %+v err %v", i, got, err)
		}
	}
	waitServe(t, done, "Serve to return after the drain")
	if rec.count() != n {
		t.Fatalf("answered %d, want %d", rec.count(), n)
	}
}

// Once the stop begins the socket file is gone: a new dial finds no
// socket ("not running" — a sender knows it was not delivered), while a
// request already in hand is still answered.
func TestServeStop_SocketFileGoneFirst_InFlightAnswered(t *testing.T) {
	addr := filepath.Join(drainSockDir(t), "a.sock")
	// in hand until the test lets it go; the drain outlasts the test
	rec := &recorder{release: make(chan struct{}), taken: make(chan struct{}, 1)}
	l, err := Bind(addr, rec.dispatch, nil, withDrainGrace(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx) }()
	env := pingEnv()
	c := sendRaw(t, addr, env)
	defer c.Close()
	waitTaken(t, rec) // being answered
	cancel()
	hang.Until(t, 5*time.Millisecond, "a dial during the drain to find no socket file", func() bool {
		d, dialErr := net.Dial("unix", addr)
		if d != nil {
			_ = d.Close()
		}
		return dialErr != nil && (errors.Is(dialErr, syscall.ENOENT) || os.IsNotExist(dialErr))
	})
	close(rec.release)
	got, err := readAnswer(c)
	if err != nil || got.CorrelationID != env.ID || got.Kind != envelope.KindPong {
		t.Fatalf("in-flight request: %+v %v, want its pong", got, err)
	}
	<-done
}

// An idle connection (no request under way) is closed at once: the stop
// does not wait out the drain for it. Judged by order, not by time: the
// idle connection is closed while another request is still in hand and
// the drain (an hour) is still going.
func TestServeStop_IdleConnectionClosedAtOnce(t *testing.T) {
	addr := filepath.Join(drainSockDir(t), "a.sock")
	held := pingEnv()
	taken := make(chan struct{}, 1)
	release := make(chan struct{})
	dispatch := func(ctx context.Context, in envelope.Envelope) (envelope.Envelope, bool) {
		if in.ID == held.ID {
			taken <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return envelope.NewErrorEnvelope(in.ID, envelope.ErrInternal, "cancelled"), true
			}
		}
		return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPong, ID: envelope.MustNewULID(), Ts: envelope.NowUTC(), CorrelationID: in.ID}, true
	}
	// The idle timeout, too, is longer than the waits below: at its
	// default (60 s, the hang bound) the listener would close the idle
	// connection on its own and pass the EOF check for a stop that does
	// wait out the drain.
	l, err := Bind(addr, dispatch, nil, withDrainGrace(time.Hour), WithIdleTimeout(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx) }()
	var releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	defer letGo()

	idle := sendRaw(t, addr, pingEnv())
	defer idle.Close()
	r := bufio.NewReader(idle)
	bound := hang.Bound()
	_ = idle.SetReadDeadline(time.Now().Add(bound))
	if _, err := r.ReadBytes('\n'); err != nil { // accepted, answered: now idle between requests
		t.Fatal(err)
	}
	busy := sendRaw(t, addr, held)
	defer busy.Close()
	bound = hang.Bound()
	select {
	case <-taken:
	case <-hang.After():
		hang.Fatal(t, bound, "the dispatcher to take the held request")
	}

	cancel()
	bound = hang.Bound()
	_ = idle.SetReadDeadline(time.Now().Add(bound))
	if b, err := r.ReadBytes('\n'); !errors.Is(err, io.EOF) {
		if errors.Is(err, os.ErrDeadlineExceeded) {
			hang.Fatal(t, bound, "the idle connection to be closed at the stop (does it wait out the drain?)")
		}
		t.Fatalf("idle connection at the stop: read %q, %v; want it closed (EOF)", b, err)
	}
	select {
	case <-done:
		t.Fatal("Serve returned while a request was still in hand: the drain did not wait for it")
	default:
	}
	letGo()
	if got, err := readAnswer(busy); err != nil || got.CorrelationID != held.ID {
		t.Fatalf("the held request after the release: %+v %v, want its pong", got, err)
	}
	waitServe(t, done, "Serve to return once the held request was answered")
}

// The drain is bounded: an answer that does not come within drainGrace
// is given up (its handler sees its context end) and Serve returns.
func TestServeStop_DrainBounded(t *testing.T) {
	addr := filepath.Join(drainSockDir(t), "a.sock")
	rec := &recorder{hold: time.Hour, taken: make(chan struct{}, 1)}
	l, err := Bind(addr, rec.dispatch, nil, withDrainGrace(400*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx) }()
	c := sendRaw(t, addr, pingEnv())
	defer c.Close()
	waitTaken(t, rec)
	start := time.Now()
	cancel()
	waitServe(t, done, "Serve to return once the drain ran out")
	if el := time.Since(start); el < 300*time.Millisecond {
		t.Fatalf("returned after %s, before the drain ran out", el)
	}
}

// Before the stop nothing changes: requests are answered, the
// connection stays open for the next one.
func TestServe_Unchanged_BeforeStop(t *testing.T) {
	addr := filepath.Join(drainSockDir(t), "a.sock")
	rec := &recorder{}
	l, err := Bind(addr, rec.dispatch, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = l.Serve(ctx) }()
	var answered atomic.Int32
	c, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r := bufio.NewReader(c)
	for i := 0; i < 3; i++ {
		b, _ := json.Marshal(pingEnv())
		_, _ = c.Write(append(b, '\n'))
		_ = c.SetReadDeadline(time.Now().Add(hang.Bound()))
		if _, err := r.ReadBytes('\n'); err != nil {
			t.Fatalf("answer %d: %v", i, err)
		}
		answered.Add(1)
	}
	if answered.Load() != 3 {
		t.Fatal("not every request answered")
	}
}

// A successor that binds the same path during the drain (a new instance,
// or mailboxd taking the inbox over from the console) keeps its socket
// file: the stopping listener removed the path once, at the start, and
// neither its close nor Close removes it again.
func TestServeStop_SuccessorKeepsItsSocketFile(t *testing.T) {
	addr := filepath.Join(drainSockDir(t), "a.sock")
	old, err := Bind(addr, (&recorder{}).dispatch, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- old.Serve(ctx) }()
	cancel()
	hang.Until(t, time.Millisecond, "the stopping listener to remove its socket file", func() bool {
		_, err := os.Stat(addr)
		return os.IsNotExist(err)
	})
	next, err := Bind(addr, (&recorder{}).dispatch, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	<-done
	_ = old.Close()
	if _, err := os.Stat(addr); err != nil {
		t.Fatalf("the successor's socket file is gone: %v", err)
	}
	nctx, ncancel := context.WithCancel(context.Background())
	defer ncancel()
	go func() { _ = next.Serve(nctx) }()
	c := sendRaw(t, addr, pingEnv())
	defer c.Close()
	if _, err := readAnswer(c); err != nil {
		t.Fatalf("the successor does not answer: %v", err)
	}
}
