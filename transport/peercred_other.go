//go:build !linux && !darwin

package transport

import "net"

// PeerUID is a fallback for platforms that lack SO_PEERCRED /
// LOCAL_PEERCRED.  Returns ErrPeerCredUnsupported so dispatch
// rejects message.in envelopes loudly rather than serving without
// sender attribution.  v0.1 supports linux + darwin only;
// freebsd/openbsd would each need their own helper (LOCAL_PEERCRED
// on freebsd, SO_PEERCRED via cmsg on openbsd).
func PeerUID(_ *net.UnixConn) (uint32, error) {
	return 0, ErrPeerCredUnsupported
}
