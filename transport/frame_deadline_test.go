package transport

import (
	"context"
	"net"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// A connection that has started a frame and then stalls is closed at the
// in-frame deadline the listener was bound with — at that instant, not
// before, and not at the 5 s default.
//
// The end-to-end test over a real socket (internal/agent listen_test.go,
// TestServeInFrameTimeoutCutsSlowClient) can only say the connection was
// closed before its hang bound: a WithReadDeadline that went unapplied
// falls back to the 5 s default, which closes it as well (#3747). Here the
// listener comes from Bind with the option, its connection handler runs on
// a net.Pipe inside a synctest bubble, and the close is read off the fake
// clock: still open 1 ns before the deadline, closed at it.
func TestHandleConn_StalledFrameClosedAtTheBoundReadDeadline(t *testing.T) {
	const readDeadline = 100 * time.Millisecond
	l, err := Bind(drainSockDir(t)+"/a.sock", func(context.Context, envelope.Envelope) (envelope.Envelope, bool) {
		t.Error("a frame that never ended was dispatched")
		return envelope.Envelope{}, false
	}, nil, WithReadDeadline(readDeadline), WithIdleTimeout(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })

	synctest.Test(t, func(t *testing.T) {
		client, server := net.Pipe()
		defer client.Close()
		ctx := t.Context()
		handled := make(chan struct{})
		go func() {
			l.handleConn(ctx, ctx, server, false)
			close(handled)
		}()

		// one byte of a frame, then nothing: the idle wait ends and the
		// in-frame deadline is set now (the fake clock stands still while
		// the handler runs)
		if _, err := client.Write([]byte("{")); err != nil {
			t.Fatal(err)
		}
		closed := make(chan struct{})
		go func() {
			_, _ = client.Read(make([]byte, 1)) // ends when the server side closes
			close(closed)
		}()

		time.Sleep(readDeadline - time.Nanosecond)
		synctest.Wait()
		select {
		case <-closed:
			t.Fatalf("closed before the in-frame deadline (%v)", readDeadline)
		default:
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		select {
		case <-closed:
		default:
			t.Fatalf("still open at the in-frame deadline (%v) the listener was bound with", readDeadline)
		}
		<-handled
	})
}
