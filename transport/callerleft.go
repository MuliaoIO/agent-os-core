package transport

import (
	"context"
	"errors"
	"net"
	"syscall"
	"time"
)

// ErrCallerLeft is the cause of a WhileCallerWaits context ended because the
// asker closed its end of the connection: nobody is waiting for the answer.
var ErrCallerLeft = errors.New("transport: the caller hung up before the answer")

// callerPoll is how often WhileCallerWaits looks at the connection.
var callerPoll = 100 * time.Millisecond

// callerConn is the connection a request came in on, and whether bytes of a
// next request were already buffered when it was dispatched (pumpFrame).
type callerConn struct {
	conn     net.Conn
	buffered int
}

type callerConnKey struct{}

func withCallerConn(ctx context.Context, conn net.Conn, buffered int) context.Context {
	if conn == nil {
		return ctx
	}
	return context.WithValue(ctx, callerConnKey{}, &callerConn{conn: conn, buffered: buffered})
}

// WhileCallerWaits returns a context that also ends (cause ErrCallerLeft)
// when the asker of the request ctx is serving closes its connection — for
// a read whose answer nobody wants any more once the asker gave up (the
// console hangs up on session.history after its read budget, and a walk
// of a long history would otherwise run on for seconds). The returned stop
// must be called before the handler returns: it ends the watch, and the
// connection is the pump's again.
//
// Opt-in, not for every request: a handler that stores something must not
// stop halfway because its sender left (the sender asks again by id).
//
// The watch peeks at the socket (MSG_PEEK, never consuming a byte). It ends
// the context only on end-of-file; bytes waiting (a next request on the same
// connection) mean the asker is there, and the watch ends. Without a unix
// connection (a test driving the dispatcher), ctx is returned as is.
func WhileCallerWaits(ctx context.Context) (context.Context, func()) {
	cc, _ := ctx.Value(callerConnKey{}).(*callerConn)
	if cc == nil || cc.buffered > 0 {
		return ctx, func() {}
	}
	sc, ok := cc.conn.(syscall.Conn)
	if !ok {
		return ctx, func() {}
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return ctx, func() {}
	}
	wctx, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	stopped := make(chan struct{})
	poll := callerPoll
	go func() {
		defer close(stopped)
		t := time.NewTicker(poll)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-wctx.Done():
				return
			case <-t.C:
			}
			switch peekConn(raw) {
			case peerGone:
				cancel(ErrCallerLeft)
				return
			case peerSent:
				return
			}
		}
	}()
	return wctx, func() {
		close(done)
		<-stopped
		cancel(nil)
	}
}

type peekResult int

const (
	peerQuiet peekResult = iota // nothing to read: still waiting for us
	peerSent                    // bytes waiting: still there
	peerGone                    // end of file (or the socket failed)
)

func peekConn(raw syscall.RawConn) peekResult {
	res := peerQuiet
	var b [1]byte
	cerr := raw.Control(func(fd uintptr) {
		n, _, err := syscall.Recvfrom(int(fd), b[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		switch {
		case err == syscall.EAGAIN || err == syscall.EWOULDBLOCK || err == syscall.EINTR:
			res = peerQuiet
		case err != nil:
			res = peerGone
		case n == 0:
			res = peerGone
		default:
			res = peerSent
		}
	})
	if cerr != nil {
		return peerGone
	}
	return res
}
