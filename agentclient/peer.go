package agentclient

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/MuliaoIO/agent-os-core/transport"
)

// peer.go — "who is on the other end" for a connection this client opens
// (#4192 AC-5). The receiving side of every door reads the connecting
// account from the kernel (transport.PeerUID on an accepted connection);
// this is the same question from the dialing side: once connected, and
// before a single byte is written, the kernel says which uid listens on
// that socket. A caller that knows who it means to reach says so with
// WithPeerUID; a dial to anyone else is closed unwritten.
//
// Why the kernel's word and not the socket file's owner: a stat and a
// connect are two lookups of one path, and the path can change between
// them (a rename, a symlink swapped in by whoever may write the
// directory). The connection is what the bytes go down, and its peer
// credential is fixed when the other end called listen — so checking the
// connection itself leaves nothing to swap.

type peerUIDKey struct{}

// WithPeerUID returns a ctx whose dials (every request this package makes)
// accept the connection only if the kernel reports uid on its other end:
// checked right after connect, before anything is written. A mismatch, or
// a platform that cannot say, closes the connection unwritten and fails
// with ErrWrongPeer. Without it a dial checks nothing, as before.
func WithPeerUID(ctx context.Context, uid uint32) context.Context {
	return context.WithValue(ctx, peerUIDKey{}, uid)
}

// ErrWrongPeer: the connection's other end is not the account the caller
// meant to reach (or the kernel would not say who it is). Nothing was
// written on it.
var ErrWrongPeer = errors.New("agentclient: the other end of the connection is not the expected account")

// peerUIDOf is the kernel's uid for conn's other end; a var so a test can
// play a listener of another account (one test process has one uid).
var peerUIDOf = func(conn net.Conn) (uint32, error) {
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, errors.New("not a unix connection")
	}
	return transport.PeerUID(uc)
}

// CheckPeer reports whether conn's other end is uid, by the kernel's word.
// It reads nothing from and writes nothing to conn. For a caller that dials
// by some other path than this package's requests (WithPeerUID covers those).
func CheckPeer(conn net.Conn, addr string, uid uint32) error {
	got, err := peerUIDOf(conn)
	if err != nil {
		return fmt.Errorf("%w: connected to %s but cannot tell which account listens there: %v; nothing was sent", ErrWrongPeer, addr, err)
	}
	if got != uid {
		return fmt.Errorf("%w: %s is answered by uid %d, not uid %d; nothing was sent", ErrWrongPeer, addr, got, uid)
	}
	return nil
}

// checkDialedPeer is dialAgent's last step: when ctx names a uid, conn must
// be that uid's, or it is closed before the caller can write on it.
func checkDialedPeer(ctx context.Context, conn net.Conn, addr string) (net.Conn, error) {
	want, ok := ctx.Value(peerUIDKey{}).(uint32)
	if !ok {
		return conn, nil
	}
	if err := CheckPeer(conn, addr, want); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}
