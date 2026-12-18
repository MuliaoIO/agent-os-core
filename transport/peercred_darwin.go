//go:build darwin

package transport

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// PeerUID returns the uid of the peer process connected on conn,
// derived via LOCAL_PEERCRED.  macOS exposes peer credentials at the
// SOL_LOCAL level rather than SOL_SOCKET (Linux divergence).
//
// LOCAL_PEERCRED on macOS:
//
//	getsockopt(SOL_LOCAL, LOCAL_PEERCRED) → struct xucred {version,uid,...}
//
// The pid field that Linux exposes via SO_PEERCRED is NOT available
// here (LOCAL_PEERPID exists on macOS but is a separate getsockopt
// call we don't need yet).  We only consume Uid.
func PeerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("agent: SyscallConn: %w", err)
	}

	var (
		xucred *unix.Xucred
		sysErr error
	)
	if err := raw.Control(func(fd uintptr) {
		xucred, sysErr = unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	}); err != nil {
		return 0, fmt.Errorf("agent: SyscallConn.Control: %w", err)
	}
	if sysErr != nil {
		return 0, fmt.Errorf("agent: getsockopt LOCAL_PEERCRED: %w", sysErr)
	}
	return xucred.Uid, nil
}
