// Copyright 2026 The Muliao Authors.
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package agentaddr_test

import (
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/accounts"
	"github.com/MuliaoIO/agent-os-core/agentaddr"
	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
	"github.com/MuliaoIO/agent-os-core/transport"
)

// The macOS dial path held against the bind side (transport), which
// this package cannot import from its own tests.

func answerAccount(t *testing.T, a accounts.Account) {
	t.Helper()
	agentaddrtest.AllowRealPathComputation(t)
	t.Cleanup(agentaddrtest.KeepResolvers())
	t.Cleanup(agentaddr.SwapLookupAccountForTest(func(name string) (accounts.Account, error) {
		if name == a.Name {
			return a, nil
		}
		return accounts.Account{}, accounts.ErrNoSuchAccount
	}))
}

// The agent binds where its peers dial: transport.InboundSocketPath
// (the daemon, keyed on its own $HOME) and agentaddr.SocketPath (a
// caller, keyed on the account record's home) give the same path. The
// two keep their runtime root in separate literals; this is what holds
// them together.
func TestSocketPathDarwin_DialAgreesWithBind(t *testing.T) {
	const name = "hermes"
	home := "/Library/AgentOS/agents/" + name
	answerAccount(t, accounts.Account{Name: name, UID: 631, GID: 631, Home: home})
	t.Setenv("HOME", home)
	t.Setenv("AGENT_OS_RUNTIME_DIR", "")

	bind, err := transport.InboundSocketPath()
	if err != nil {
		t.Fatalf("transport.InboundSocketPath: %v", err)
	}
	dial, err := agentaddr.SocketPath(name)
	if err != nil {
		t.Fatalf("agentaddr.SocketPath: %v", err)
	}
	if dial != bind {
		t.Errorf("dial path %q, bind path %q; want the same", dial, bind)
	}
}

// The longest name an agent may have (32 characters, NameProblem's
// pattern) still fits sun_path with room to spare, so the rule needs no
// fallback for any name agentctl lets through.
func TestSocketPathDarwin_LongestNameFitsSunPath(t *testing.T) {
	name := "a" + strings.Repeat("z", 31)
	if p := agentaddr.NameProblem(name, func(string) (int, bool) { return 0, false }, 0); p != "" {
		t.Fatalf("test name %q is not a legal agent name: %s", name, p)
	}
	answerAccount(t, accounts.Account{Name: name, UID: 641, GID: 641, Home: "/Library/AgentOS/agents/" + name})

	got, err := agentaddr.SocketPath(name)
	if err != nil {
		t.Fatalf("SocketPath: %v", err)
	}
	if want := "/Library/AgentOS/run/" + name + "/agent.sock"; got != want {
		t.Fatalf("SocketPath = %q; want %q", got, want)
	}
	if err := transport.CheckSocketPathLen(got); err != nil {
		t.Errorf("longest legal name does not fit: %v", err)
	}
}

// A home folder whose name is too long for sun_path is not shortened or
// moved somewhere else: the dial side hands the path back as it is, and
// the bind side refuses it out loud, naming the path. There is no
// fallback location on either side.
func TestSocketPathDarwin_OverLongHomeIsNotShortened(t *testing.T) {
	const name = "longhome"
	base := strings.Repeat("h", transport.MaxUnixPathLen)
	answerAccount(t, accounts.Account{Name: name, UID: 651, GID: 651, Home: "/Users/" + base})

	got, err := agentaddr.SocketPath(name)
	if err != nil {
		t.Fatalf("SocketPath: %v", err)
	}
	if want := "/Library/AgentOS/run/" + base + "/agent.sock"; got != want {
		t.Fatalf("SocketPath = %q; want the full path %q", got, want)
	}
	err = transport.CheckSocketPathLen(got)
	if err == nil {
		t.Fatalf("CheckSocketPathLen(%d bytes) = nil; want the bind side to refuse it", len(got))
	}
	if !strings.Contains(err.Error(), got) {
		t.Errorf("refusal %q does not name the path", err)
	}
}
