//go:build linux

package transport

import (
	"fmt"
	"net"

	"golang.org/x/sys/unix"
)

// PeerUID returns the uid of the peer process connected on conn,
// derived via SO_PEERCRED.  Linux exposes the credentials of the
// process that called connect(); for AF_UNIX SOCK_STREAM this is
// stable for the life of the connection.
//
// SO_PEERCRED is the Linux-native peercred path:
//
//	getsockopt(SOL_SOCKET, SO_PEERCRED) → struct ucred {pid,uid,gid}
//
// We only consume Uid; pid is kernel-attested but not stable enough
// to tie to a long-running session (peer can fork/exec), and gid is
// redundant with the agent group ACL enforced by the socket dir.
func PeerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("agent: SyscallConn: %w", err)
	}

	var (
		ucred  *unix.Ucred
		sysErr error
	)
	if err := raw.Control(func(fd uintptr) {
		ucred, sysErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, fmt.Errorf("agent: SyscallConn.Control: %w", err)
	}
	if sysErr != nil {
		return 0, fmt.Errorf("agent: getsockopt SO_PEERCRED: %w", sysErr)
	}
	return ucred.Uid, nil
}
