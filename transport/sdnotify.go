// sdnotify.go is a zero-dependency sd_notify shim — a replacement for
// coreos/go-systemd's daemon.SdNotify.  We don't need the full
// barrier API (only READY=1) and pulling go-systemd in just for one
// call balloons go.sum.
//
// Wire protocol: write the literal string `READY=1` to the
// AF_UNIX SOCK_DGRAM socket whose path is in NOTIFY_SOCKET.  See
// `man sd_notify(3)` and freedesktop.org systemd protocol docs.

package transport

import (
	"errors"
	"os"

	"github.com/MuliaoIO/agent-os-core/agentaddr"
)

// notifySocketEnv is the well-known systemd env-var name; isolated
// here so tests can swap it under t.Setenv.
const notifySocketEnv = "NOTIFY_SOCKET"

// NotifyReady tells systemd the daemon has reached its ready state.
// When run outside systemd (NOTIFY_SOCKET unset, e.g. `go run`,
// integration tests, dev launchctl), NotifyReady silently noops and
// returns nil — agent main keeps the same boot path.
//
// When NOTIFY_SOCKET is set, NotifyReady dials the socket and writes
// `READY=1`.  Failures (dial / write errors) are returned to the
// caller; main.go logs them but does NOT fatal — being unable to
// notify systemd is operator-noisy but not a reason to refuse to
// serve the inbound socket we already bound.
func NotifyReady() error {
	sock := os.Getenv(notifySocketEnv)
	if sock == "" {
		return nil
	}
	return notifyRaw(sock, "READY=1")
}

// notifyRaw is the unexported workhorse, exposed via this name so
// tests can drive arbitrary payloads and confirm the on-the-wire
// bytes match.  systemd treats the socket as SOCK_DGRAM with no
// length-prefix; one Write = one notification.
func notifyRaw(sock, payload string) error {
	if sock == "" {
		return errors.New("agent: empty NOTIFY_SOCKET")
	}
	conn, err := agentaddr.DialUnixgram(sock)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.Write([]byte(payload)); err != nil {
		return err
	}
	return nil
}
