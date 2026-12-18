package transport

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"syscall"
	"time"

	"github.com/MuliaoIO/agent-os-core/agentaddr"
)

// This file owns the SOCKET FILE half of binding a unix socket:
// path-length guard, stale-socket handling, listen, and the file's
// mode + group. It deliberately does NOT touch the parent directory.
//
// Why that split matters: two daemons now bind sockets side
// by side in the same per-user runtime directory (agent.sock and
// workflowd.sock). If both of them "normalised" the directory's owner /
// group / mode on every start they would keep overwriting each other's
// idea of what it should be. The directory belongs to whoever creates
// it (agentctl at install time, or the agent's own Bind, which still
// self-heals it on Linux where logind recreates it); every other
// process manages exactly the one file it binds.

// MaxUnixPathLen is the longest unix socket path we accept.
//
// sun_path is 104 bytes on Darwin and 108 on Linux, both including the
// NUL terminator — so 103 is the portable ceiling. One number, no
// platform branch: a path that only fits on Linux is a portability bug
// we want to hear about on the developer's machine, not in production
// on the other OS. We have paid for this three times
// with a bare "bind: invalid argument" and no path in the message.
const MaxUnixPathLen = 103

// staleProbeTimeout caps the "is somebody already listening here?"
// dial. A live listener on the same host accepts in microseconds; the
// generous ceiling only matters when the peer's accept backlog is full,
// and that case is treated as ALIVE (see probeSocketInUse), so a slow
// answer can never be mistaken for a dead socket.
const staleProbeTimeout = 1 * time.Second

// ErrSocketInUse reports that the socket path we were asked to bind
// still has a live listener behind it. Callers that opted into the
// probe get this instead of silently stealing the path.
var ErrSocketInUse = errors.New("socket already has a live listener")

// CheckSocketPathLen fails loudly, and with the actual numbers, when
// addr cannot fit in sun_path. Exported so a caller can validate a path
// it computed before doing any other setup work.
func CheckSocketPathLen(addr string) error {
	if n := len(addr); n > MaxUnixPathLen {
		return fmt.Errorf("unix socket path too long: %q is %d bytes, the limit is %d (over by %d) — shorten the runtime directory or the user name",
			addr, n, MaxUnixPathLen, n-MaxUnixPathLen)
	}
	return nil
}

// BindSocketFile binds the unix socket file at addr and applies the
// socket-file permission contract (mode 0770, group `group`; empty
// group leaves the owner's primary group). It never creates, chmods or
// chgrps the parent directory — the caller decides who owns that.
//
// probeBeforeUnlink selects how an EXISTING socket file at addr is
// treated:
//
//   - false (the agent's historic behaviour, unchanged): a socket file
//     is assumed stale, unlinked, and re-bound.
//   - true: we first dial it. A successful dial means a live instance
//     owns the path → ErrSocketInUse, and we refuse to unlink it.
//     Only a clean "connection refused" (nobody is listening) or a
//     vanished file counts as stale; any other probe outcome also
//     refuses, because "I could not prove it is dead" must not be
//     rounded down to "it is dead".
//
// A path that exists but is NOT a socket is always refused — we never
// clobber an unrelated file.
func BindSocketFile(addr, group string, probeBeforeUnlink bool, logger *log.Logger) (net.Listener, error) {
	// First, before the stat / probe / unlink below: in a test, a path
	// under a real socket root stops here, so a stale-socket cleanup can
	// never remove a live daemon's socket file.
	agentaddr.GuardUnixSocketPath(addr)
	if err := CheckSocketPathLen(addr); err != nil {
		return nil, err
	}

	if info, err := os.Stat(addr); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("refusing to bind: %s exists and is not a socket", addr)
		}
		if probeBeforeUnlink {
			if err := probeSocketInUse(addr); err != nil {
				return nil, err
			}
		}
		if err := os.Remove(addr); err != nil {
			return nil, fmt.Errorf("unlink stale socket %s: %w", addr, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("stat %s: %w", addr, err)
	}

	ln, err := agentaddr.ListenUnix(context.Background(), addr)
	if err != nil {
		return nil, fmt.Errorf("listen unix %s: %w", addr, err)
	}
	if err := secureSocket(addr, group, logger); err != nil {
		_ = ln.Close()
		_ = os.Remove(addr)
		return nil, err
	}
	return ln, nil
}

// probeSocketInUse returns nil only when the socket at addr is provably
// stale (nobody is accepting on it). Anything else — a successful dial,
// a timeout, an unexpected errno — returns an error, because the
// dangerous mistake here is one-directional: unlinking a LIVE socket
// silently steals every future connection from the running instance,
// while refusing to start when we cannot prove death costs an operator
// one clear error message.
func probeSocketInUse(addr string) error {
	conn, err := agentaddr.DialUnix(addr, staleProbeTimeout)
	if err == nil {
		_ = conn.Close()
		return fmt.Errorf("%w: %s is being served by another process; stop it before starting a new instance", ErrSocketInUse, addr)
	}
	// ECONNREFUSED: the file is there, nobody is listening → stale.
	// ENOENT: it vanished between stat and dial → also fine to bind.
	if errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return fmt.Errorf("refusing to unlink %s: probing it failed with %v, which does not prove the socket is dead — stop any running instance and retry", addr, err)
}
