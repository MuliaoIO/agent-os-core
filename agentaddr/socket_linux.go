//go:build linux

package agentaddr

import (
	"path/filepath"
	"strconv"

	"github.com/MuliaoIO/agent-os-core/accounts"
)

// resolveAgentSocketPath returns the inbound socket path for the
// agent identified by a. Linux row of Agent Runtime spec §4:
// /run/user/<uid>/agent.sock.
//
// This client library runs as the *caller* (admin operator or
// gateway server), not as the agent; we don't read XDG_RUNTIME_DIR
// (that's the caller's session, not the agent's). Instead we
// re-derive the same path systemd-logind would have created for
// the agent's session.
func resolveAgentSocketPath(a accounts.Account) (string, error) {
	return filepath.Join("/run/user", strconv.Itoa(a.UID), "agent.sock"), nil
}
