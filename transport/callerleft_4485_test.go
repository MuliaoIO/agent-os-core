package transport

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

// #4485: a read whose asker hung up stops (WhileCallerWaits).

func fastCallerPoll(t *testing.T) {
	t.Helper()
	old := callerPoll
	callerPoll = 5 * time.Millisecond
	t.Cleanup(func() { callerPoll = old })
}

// watching dispatch: hands the test the context WhileCallerWaits gave the
// request, and answers once the test releases it (or the context ends).
type watching struct {
	got     chan context.Context
	release chan struct{}
}

func (w *watching) dispatch(ctx context.Context, in envelope.Envelope) (envelope.Envelope, bool) {
	wctx, stop := WhileCallerWaits(ctx)
	defer stop()
	w.got <- wctx
	select {
	case <-w.release:
	case <-wctx.Done():
	}
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPong, ID: envelope.MustNewULID(), Ts: envelope.NowUTC(), CorrelationID: in.ID}, true
}

func serveWatching(t *testing.T) (string, *watching) {
	t.Helper()
	fastCallerPoll(t)
	addr := filepath.Join(drainSockDir(t), "a.sock")
	w := &watching{got: make(chan context.Context, 1), release: make(chan struct{})}
	l, err := Bind(addr, w.dispatch, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- l.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return addr, w
}

func takeCtx(t *testing.T, w *watching) context.Context {
	t.Helper()
	bound := hang.Bound()
	select {
	case c := <-w.got:
		return c
	case <-hang.After():
		hang.Fatal(t, bound, "the dispatcher to take the request")
	}
	return nil
}

// The asker sends a request and hangs up: the handler's context ends, and
// says why.
func TestWhileCallerWaits_EndsWhenTheAskerHangsUp(t *testing.T) {
	addr, w := serveWatching(t)
	c := sendRaw(t, addr, pingEnv())
	wctx := takeCtx(t, w)
	_ = c.Close()
	bound := hang.Bound()
	select {
	case <-wctx.Done():
	case <-hang.After():
		hang.Fatal(t, bound, "the handler's context to end after the asker hung up")
	}
	if cause := context.Cause(wctx); !errors.Is(cause, ErrCallerLeft) {
		t.Fatalf("cause %v, want ErrCallerLeft", cause)
	}
}

// An asker still waiting: the context stays open across many looks at the
// connection, and the answer reaches it.
func TestWhileCallerWaits_StaysWhileTheAskerWaits(t *testing.T) {
	addr, w := serveWatching(t)
	env := pingEnv()
	c := sendRaw(t, addr, env)
	defer c.Close()
	wctx := takeCtx(t, w)
	time.Sleep(20 * callerPoll) // many polls
	if err := wctx.Err(); err != nil {
		t.Fatalf("context ended while the asker waits: %v (cause %v)", err, context.Cause(wctx))
	}
	close(w.release)
	got, err := readAnswer(c)
	if err != nil || got.CorrelationID != env.ID {
		t.Fatalf("answer %+v err %v", got, err)
	}
}

// The look never takes a byte: what the asker sent next is still there to
// be read, and the watch does not end the context for it.
func TestWhileCallerWaits_PeekLeavesTheBytes(t *testing.T) {
	fastCallerPoll(t)
	a, b := unixPair(t)
	ctx := withCallerConn(context.Background(), a, 0)
	wctx, stop := WhileCallerWaits(ctx)
	if _, err := b.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * callerPoll)
	stop()
	if cause := context.Cause(wctx); errors.Is(cause, ErrCallerLeft) {
		t.Fatalf("bytes waiting taken as a hang-up")
	}
	buf := make([]byte, 1)
	_ = a.SetReadDeadline(time.Now().Add(hang.Bound()))
	if n, err := a.Read(buf); n != 1 || buf[0] != 'x' {
		t.Fatalf("read %d %q %v: the peek took the byte", n, buf[:n], err)
	}
}

// Bytes of a next request already buffered by the pump: the asker is there,
// nothing is watched.
func TestWhileCallerWaits_BufferedNextRequestIsNotWatched(t *testing.T) {
	a, _ := unixPair(t)
	ctx := withCallerConn(context.Background(), a, 5)
	wctx, stop := WhileCallerWaits(ctx)
	defer stop()
	if wctx != ctx {
		t.Fatal("watched a connection with a next request buffered")
	}
}

func unixPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	addr := filepath.Join(drainSockDir(t), "p.sock")
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	b, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	a, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	return a, b
}
