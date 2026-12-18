package agentaddr

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
)

// TestStagingOutboxDir_IsSocketOutboxSibling confirms StagingOutboxDir
// returns the `outbox/` sibling of the agent's inbound socket, i.e.
// <runtimeDir>/outbox — in the runtime dir (agents-group reachable), NOT
// the per-agent 0770 home.
func TestStagingOutboxDir_IsSocketOutboxSibling(t *testing.T) {
	restore := agentaddrtest.SwapResolver(func(name string) (string, error) {
		return "/Library/AgentOS/run/" + name + "/agent.sock", nil
	})
	defer restore()

	got, err := StagingOutboxDir("hermes")
	if err != nil {
		t.Fatalf("StagingOutboxDir: %v", err)
	}
	want := "/Library/AgentOS/run/hermes/outbox"
	if got != want {
		t.Errorf("StagingOutboxDir = %q, want %q", got, want)
	}
	// It must be the socket's sibling: same parent dir, named outbox.
	sock, _ := SocketPath("hermes")
	if filepath.Dir(got) != filepath.Dir(sock) {
		t.Errorf("staging %q and socket %q should share a parent dir", got, sock)
	}
}

// TestStagingOutboxDir_LinuxShape mirrors the Linux socket layout
// (/run/user/<uid>/agent.sock → /run/user/<uid>/outbox).
func TestStagingOutboxDir_LinuxShape(t *testing.T) {
	restore := agentaddrtest.SwapResolver(func(name string) (string, error) {
		return "/run/user/1234/agent.sock", nil
	})
	defer restore()

	got, err := StagingOutboxDir("hermes")
	if err != nil {
		t.Fatalf("StagingOutboxDir: %v", err)
	}
	if got != "/run/user/1234/outbox" {
		t.Errorf("StagingOutboxDir = %q, want /run/user/1234/outbox", got)
	}
}

// TestStagingOutboxDir_ResolverError propagates the socket resolver's
// error verbatim (e.g. ErrNoSuchAgent) so gateway callers surface it.
func TestStagingOutboxDir_ResolverError(t *testing.T) {
	restore := agentaddrtest.SwapResolver(func(name string) (string, error) {
		return "", ErrNoSuchAgent
	})
	defer restore()

	if _, err := StagingOutboxDir("ghost"); !errors.Is(err, ErrNoSuchAgent) {
		t.Errorf("err = %v, want ErrNoSuchAgent", err)
	}
}
