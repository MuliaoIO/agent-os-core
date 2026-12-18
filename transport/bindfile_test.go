package transport

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/socketpath"
)

// The socket-file half of binding (bindfile.go) is where two daemons
// sharing one runtime directory can hurt each other, so both branches of
// the stale-socket decision are pinned here, plus the path-length guard.

func TestCheckSocketPathLen_RejectsWithNumbers(t *testing.T) {
	long := "/tmp/" + strings.Repeat("x", MaxUnixPathLen) + "/s.sock"
	err := CheckSocketPathLen(long)
	if err == nil {
		t.Fatalf("CheckSocketPathLen(%d bytes) = nil, want error", len(long))
	}
	msg := err.Error()
	// The message has to be actionable: which path, how long, by how much.
	for _, want := range []string{long, "too long"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q missing %q", msg, want)
		}
	}
	if !strings.Contains(msg, "over by") {
		t.Errorf("error %q does not say by how much it overshoots", msg)
	}
}

func TestCheckSocketPathLen_AcceptsAtLimit(t *testing.T) {
	at := "/" + strings.Repeat("y", MaxUnixPathLen-1)
	if err := CheckSocketPathLen(at); err != nil {
		t.Fatalf("path of exactly %d bytes rejected: %v", len(at), err)
	}
}

func TestBindSocketFile_RefusesOverLongPath(t *testing.T) {
	dir := socketpath.TempSockDir(t)
	long := filepath.Join(dir, strings.Repeat("n", MaxUnixPathLen))
	if _, err := BindSocketFile(long, "", false, nil); err == nil {
		t.Fatal("BindSocketFile accepted an over-long path")
	} else if !strings.Contains(err.Error(), "too long") {
		t.Fatalf("error = %v, want the explicit length guard", err)
	}
}

// Probe ON + a LIVE listener → refuse. This is the case that makes the
// option worth having: unlinking here would silently steal every future
// connection from the running instance.
func TestBindSocketFile_ProbeRefusesLiveSocket(t *testing.T) {
	addr := socketpath.TempSock(t, "live.sock")
	first, err := BindSocketFile(addr, "", true, nil)
	if err != nil {
		t.Fatalf("first bind: %v", err)
	}
	defer first.Close()
	// Something must be accepting for the probe's dial to succeed.
	go func() {
		for {
			c, err := first.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	_, err = BindSocketFile(addr, "", true, nil)
	if err == nil {
		t.Fatal("second bind succeeded — it stole a live socket")
	}
	if !errors.Is(err, ErrSocketInUse) {
		t.Fatalf("err = %v, want ErrSocketInUse", err)
	}
	// The live socket must still be usable by its owner afterwards.
	c, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatalf("live socket no longer dialable after refused bind: %v", err)
	}
	_ = c.Close()
}

// Probe ON + a STALE socket file (nobody listening) → unlink and bind.
// A crashed instance must not lock the path forever.
func TestBindSocketFile_ProbeRebindsStaleSocket(t *testing.T) {
	addr := socketpath.TempSock(t, "stale.sock")
	first, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatalf("prepare stale socket: %v", err)
	}
	// Close the listener but leave the file behind — exactly what a
	// SIGKILLed daemon leaves.
	first.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = first.Close()
	if _, err := os.Stat(addr); err != nil {
		t.Fatalf("stale socket file missing: %v", err)
	}

	ln, err := BindSocketFile(addr, "", true, nil)
	if err != nil {
		t.Fatalf("bind over stale socket: %v", err)
	}
	defer ln.Close()
}

// Probe OFF is the agent's historic behaviour and must stay exactly
// that: an existing socket file is unlinked and re-bound, no dial.
func TestBindSocketFile_WithoutProbeRebindsExistingSocket(t *testing.T) {
	addr := socketpath.TempSock(t, "legacy.sock")
	first, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatalf("first listen: %v", err)
	}
	defer first.Close()

	ln, err := BindSocketFile(addr, "", false, nil)
	if err != nil {
		t.Fatalf("default (no probe) bind over an existing socket failed: %v", err)
	}
	defer ln.Close()
}

func TestBindSocketFile_RefusesNonSocketFile(t *testing.T) {
	addr := socketpath.TempSock(t, "regular")
	if err := os.WriteFile(addr, []byte("not a socket"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := BindSocketFile(addr, "", true, nil); err == nil {
		t.Fatal("bound over a regular file")
	}
	if _, err := os.Stat(addr); err != nil {
		t.Fatalf("the unrelated file was removed: %v", err)
	}
}

// THE lock on "the agent's default never changes": drive the entry point
// the agent actually calls — Bind() with no options — against a path
// that has a LIVE listener on it, and require the historic outcome
// (take it over). Asserting the staleProbe field instead would keep
// passing if someone flipped the default or passed the wrong argument
// through to BindSocketFile.
func TestBind_DefaultTakesOverALiveSocket(t *testing.T) {
	addr := socketpath.TempSock(t, "agent.sock")
	first, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatalf("first listen: %v", err)
	}
	defer first.Close()
	go func() {
		for {
			c, err := first.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	// Prove the socket is genuinely live before we test the takeover,
	// so a passing test can't be an artefact of a dead listener.
	probe, err := net.DialTimeout("unix", addr, hang.Bound())
	if err != nil {
		t.Fatalf("fixture socket is not live: %v", err)
	}
	_ = probe.Close()

	l, err := Bind(addr, func(context.Context, envelope.Envelope) (envelope.Envelope, bool) {
		return envelope.Envelope{}, false
	}, nil)
	if err != nil {
		t.Fatalf("Bind with no options refused a live socket — the agent's default behaviour changed: %v", err)
	}
	defer l.Close()
}

// WithStaleSocketProbe is opt-in: a Listener built without it keeps the
// old assume-stale behaviour, which is what the agent relies on.
func TestWithStaleSocketProbe_IsOptIn(t *testing.T) {
	var off, on Listener
	WithSocketGroup("agents")(&off) // unrelated option: leaves staleProbe alone
	if off.staleProbe {
		t.Error("staleProbe defaulted to true")
	}
	WithStaleSocketProbe()(&on)
	if !on.staleProbe {
		t.Error("WithStaleSocketProbe did not enable the probe")
	}
}
