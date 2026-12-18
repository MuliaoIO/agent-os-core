package agentaddr

import (
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
)

// fakeOverride is a minimal PathOverride for InstallOverrides tests.
type fakeOverride struct {
	home   map[string]string
	socket map[string]string
}

func (f fakeOverride) Home(name string) (string, bool) {
	v, ok := f.home[name]
	return v, ok
}
func (f fakeOverride) Socket(name string) (string, bool) {
	v, ok := f.socket[name]
	return v, ok
}

// TestInstallOverrides_PinAndFallback confirms pinned names resolve to
// the override, unpinned names (and unpinned fields) fall through to
// the prior resolver, and restore() reinstates the prior resolvers.
func TestInstallOverrides_PinAndFallback(t *testing.T) {
	restoreSock := agentaddrtest.SwapResolver(func(name string) (string, error) {
		return "/passwd/" + name + ".sock", nil
	})
	defer restoreSock()
	restoreHome := agentaddrtest.SwapAgentHome(func(name string) (string, error) {
		return "/passwd/" + name, nil
	})
	defer restoreHome()

	src := fakeOverride{
		home:   map[string]string{"hermes": "/w1/home"},
		socket: map[string]string{"hermes": "/w1/agent.sock"},
	}
	restore := InstallOverrides(src)

	if got, _ := SocketPath("hermes"); got != "/w1/agent.sock" {
		t.Errorf("SocketPath(hermes) = %q, want /w1/agent.sock", got)
	}
	if got, _ := AgentHome("hermes"); got != "/w1/home" {
		t.Errorf("AgentHome(hermes) = %q, want /w1/home", got)
	}
	// Unlisted falls back.
	if got, _ := AgentHome("mozi"); got != "/passwd/mozi" {
		t.Errorf("AgentHome(mozi) = %q, want passwd fallback", got)
	}

	restore()
	if got, _ := SocketPath("hermes"); got != "/passwd/hermes.sock" {
		t.Errorf("after restore SocketPath(hermes) = %q, want passwd stub", got)
	}
	if got, _ := AgentHome("hermes"); got != "/passwd/hermes" {
		t.Errorf("after restore AgentHome(hermes) = %q, want passwd stub", got)
	}
}
