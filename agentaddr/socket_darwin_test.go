// Copyright 2026 The Muliao Authors.
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package agentaddr

import (
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/accounts"
	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
)

// The macOS socket path rule, through the production resolver
// (SocketPath → realResolveAgentSocket → resolveAgentSocketPath) with
// only the account record supplied by the test:
// /Library/AgentOS/run/<basename of the record's home>/agent.sock.

// answerAccounts makes the account lookup return recs[name], or
// ErrNoSuchAccount for a name not in recs.
func answerAccounts(t *testing.T, recs map[string]accounts.Account) {
	t.Helper()
	agentaddrtest.AllowRealPathComputation(t)
	restore := agentaddrtest.KeepResolvers()
	t.Cleanup(restore)
	prev := lookupAccount
	t.Cleanup(func() { lookupAccount = prev })
	lookupAccount = func(name string) (accounts.Account, error) {
		if a, ok := recs[name]; ok {
			return a, nil
		}
		return accounts.Account{}, accounts.ErrNoSuchAccount
	}
}

// The subdir is keyed on the home folder's basename, taken verbatim:
// not the login name, not escaped, not shortened. The daemon keys its
// own bind path the same way (rundir.Self), which is why a renamed
// account whose home folder kept the old name is dialed at the old
// name.
func TestSocketPathDarwin_KeyedOnTheHomeBasename(t *testing.T) {
	cases := []struct {
		name, home, want string
	}{
		{"hermes", "/Library/AgentOS/agents/hermes", "/Library/AgentOS/run/hermes/agent.sock"},
		{"slash", "/Library/AgentOS/agents/slash/", "/Library/AgentOS/run/slash/agent.sock"},
		{"renamed", "/Users/renamed-old", "/Library/AgentOS/run/renamed-old/agent.sock"},
		{"spaced", "/Users/Spaced Name", "/Library/AgentOS/run/Spaced Name/agent.sock"},
		{"accent", "/Users/zoë", "/Library/AgentOS/run/zoë/agent.sock"},
	}
	recs := map[string]accounts.Account{}
	for i, c := range cases {
		recs[c.name] = accounts.Account{Name: c.name, UID: 601 + i, GID: 601 + i, Home: c.home}
	}
	answerAccounts(t, recs)

	for _, c := range cases {
		got, err := SocketPath(c.name)
		if err != nil {
			t.Errorf("SocketPath(%q) with home %q: %v", c.name, c.home, err)
			continue
		}
		if got != c.want {
			t.Errorf("SocketPath(%q) with home %q = %q; want %q", c.name, c.home, got, c.want)
		}
	}
}

// Two agents are dialed at two paths: the rule keys on each one's own
// record, so a second agent never lands on the first one's socket.
func TestSocketPathDarwin_TwoAgentsTwoPaths(t *testing.T) {
	answerAccounts(t, map[string]accounts.Account{
		"alpha": {Name: "alpha", UID: 611, GID: 611, Home: "/Library/AgentOS/agents/alpha"},
		"beta":  {Name: "beta", UID: 612, GID: 612, Home: "/Library/AgentOS/agents/beta"},
	})
	a, errA := SocketPath("alpha")
	b, errB := SocketPath("beta")
	if errA != nil || errB != nil {
		t.Fatalf("SocketPath: alpha %v, beta %v", errA, errB)
	}
	if a == b {
		t.Fatalf("alpha and beta share socket path %q", a)
	}
	if a != "/Library/AgentOS/run/alpha/agent.sock" || b != "/Library/AgentOS/run/beta/agent.sock" {
		t.Errorf("alpha = %q, beta = %q", a, b)
	}
}

// A record with no home names no socket: an error that names the
// account, not a path under the bare runtime root.
func TestSocketPathDarwin_NoHomeIsAnError(t *testing.T) {
	answerAccounts(t, map[string]accounts.Account{
		"homeless": {Name: "homeless", UID: 621, GID: 621},
	})
	got, err := SocketPath("homeless")
	if err == nil {
		t.Fatalf("SocketPath with no home = %q, nil; want an error", got)
	}
	if got != "" {
		t.Errorf("path = %q alongside the error; want none", got)
	}
	if !strings.Contains(err.Error(), `"homeless"`) || !strings.Contains(err.Error(), "no home") {
		t.Errorf("err = %q; want it to name the account and say it has no home", err)
	}
}
