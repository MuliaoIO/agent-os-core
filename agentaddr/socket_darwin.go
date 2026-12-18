//go:build darwin

package agentaddr

import (
	"os/user"
	"path/filepath"
)

// darwinRuntimeBase mirrors transport.darwinRuntimeBase —
// the shared runtime root holding each agent's inbound socket under a
// `<agent>/` subdir. Duplicated (not imported) to keep this leaf package
// dependency-free. Both sides key the subdir off the home dir's
// basename so the daemon (which binds) and this resolver (which dials)
// always agree.
const darwinRuntimeBase = "/Library/AgentOS/run"

// resolveAgentSocketPath returns the inbound socket path for the agent
// identified by u. macOS row of Agent Runtime spec §4:
// /Library/AgentOS/run/<agent>/agent.sock.
//
// The socket lives OUTSIDE the agent's 0770 home: inside it, `agents`-group
// peers who aren't the agent could not traverse in to reach it. We key
// the subdir off the home basename — basename(home) == the agent name —
// matching the daemon's inboundSocketPath so bind and dial agree.
func resolveAgentSocketPath(u *user.User) string {
	name := filepath.Base(u.HomeDir)
	return filepath.Join(darwinRuntimeBase, name, "agent.sock")
}
