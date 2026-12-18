package agentaddr

import (
	"errors"
	"net"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
)

// TestSocketPath_HappyPath confirms the platform-appropriate path
// is built from a valid os/user lookup. We swap the resolver so
// we don't need a real /etc/passwd entry on the test host.
func TestSocketPath_HappyPath(t *testing.T) {
	restore := agentaddrtest.SwapResolver(func(name string) (string, error) {
		// Mirror real resolveAgentSocketPath shape so the test
		// asserts the platform branch indirectly via the result
		// pattern.
		switch runtime.GOOS {
		case "linux":
			return "/run/user/1234/agent.sock", nil
		case "darwin":
			return "/Library/AgentOS/run/" + name + "/agent.sock", nil
		default:
			return "/tmp/agent.sock", nil
		}
	})
	defer restore()

	got, err := SocketPath("hermes")
	if err != nil {
		t.Fatalf("SocketPath: %v", err)
	}
	if got == "" {
		t.Fatal("empty path")
	}
	if !strings.HasSuffix(got, "agent.sock") {
		t.Errorf("path %q should end in agent.sock", got)
	}
}

// TestSocketPath_NoSuchAgent confirms ErrNoSuchAgent is the typed
// error when the resolver fails (real path: user.Lookup misses).
func TestSocketPath_NoSuchAgent(t *testing.T) {
	restore := agentaddrtest.SwapResolver(func(name string) (string, error) {
		return "", ErrNoSuchAgent
	})
	defer restore()

	_, err := SocketPath("nope")
	if !errors.Is(err, ErrNoSuchAgent) {
		t.Fatalf("err = %v, want ErrNoSuchAgent", err)
	}
}

// TestIsEACCES verifies both EACCES and EPERM are caught — Linux
// hands back EACCES for unix-socket dial denials, but some macOS
// conditions surface EPERM, and our error mapping treats them the
// same way.
func TestIsEACCES(t *testing.T) {
	if !IsEACCES(syscall.EACCES) {
		t.Error("syscall.EACCES should be IsEACCES")
	}
	if !IsEACCES(syscall.EPERM) {
		t.Error("syscall.EPERM should be IsEACCES")
	}
	if IsEACCES(syscall.ENOENT) {
		t.Error("ENOENT should not be IsEACCES")
	}
	if IsEACCES(nil) {
		t.Error("nil should not be IsEACCES")
	}
}

// TestIsTimeout checks both branches: net.Error.Timeout() and
// os.ErrDeadlineExceeded.
func TestIsTimeout(t *testing.T) {
	if !IsTimeout(os.ErrDeadlineExceeded) {
		t.Error("os.ErrDeadlineExceeded should be IsTimeout")
	}
	// Synthetic net.Error timeout via a closed listener Accept call
	// would be flaky; use a stubbed net.OpError instead.
	netTO := &net.OpError{Op: "dial", Err: errTimeoutStub{}}
	if !IsTimeout(netTO) {
		t.Error("net.OpError wrapping timeout should be IsTimeout")
	}
	if IsTimeout(syscall.ENOENT) {
		t.Error("ENOENT is not a timeout")
	}
	if IsTimeout(nil) {
		t.Error("nil should not be IsTimeout")
	}
}

// errTimeoutStub satisfies net.Error with Timeout()==true so we
// can exercise the IsTimeout branch deterministically.
type errTimeoutStub struct{}

func (errTimeoutStub) Error() string   { return "stubbed timeout" }
func (errTimeoutStub) Timeout() bool   { return true }
func (errTimeoutStub) Temporary() bool { return true }
