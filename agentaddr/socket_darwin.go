//go:build darwin

package agentaddr

import (
	"fmt"
	"path/filepath"

	"github.com/MuliaoIO/agent-os-core/accounts"
)

// darwinRuntimeBase mirrors transport.darwinRuntimeBase —
// the shared runtime root holding each agent's inbound socket under a
// `<agent>/` subdir. Duplicated (not imported) to keep the agent's
// packages out of this one. Both sides key the subdir off the home dir's
// basename so the daemon (which binds) and this resolver (which dials)
// always agree.
const darwinRuntimeBase = "/Library/AgentOS/run"

// resolveAgentSocketPath returns the inbound socket path for the agent
// identified by a. macOS row of Agent Runtime spec §4:
// /Library/AgentOS/run/<agent>/agent.sock.
//
// The socket lives OUTSIDE the agent's 0770 home: inside it, `agents`-group
// peers who aren't the agent could not traverse in to reach it. We key
// the subdir off the home basename — basename(home) == the agent name —
// matching the daemon's inboundSocketPath so bind and dial agree.
// A record with no home names no socket.
func resolveAgentSocketPath(a accounts.Account) (string, error) {
	if a.Home == "" {
		return "", fmt.Errorf("agentaddr: account %q has no home directory in its record", a.Name)
	}
	return filepath.Join(darwinRuntimeBase, filepath.Base(a.Home), "agent.sock"), nil
}
