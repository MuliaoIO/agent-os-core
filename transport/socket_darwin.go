//go:build darwin

package transport

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/MuliaoIO/agent-os-core/rundir"
)

// darwinRuntimeBase is the shared runtime root that holds every agent's
// inbound socket, one `<agent>/` subdir each. It lives OUTSIDE the
// per-agent home on purpose: macOS has no /run/user/<uid>, and a socket
// buried behind the agent's 0770 home would be unreachable to an
// `agents`-group peer (in the socket's group, yet blocked traversing the
// private home), breaking agent↔agent dialing. A world-traversable shared
// root fixes that and keeps the home 0770 invariant untouched, like the
// Linux socket in /run/user/<uid>.
//
//	/Library/AgentOS/run                 2775 root:agents  (world-x traverse,
//	                                                        agents self-heal)
//	/Library/AgentOS/run/<agent>         0750 <agent>:<group>  (secureSocketDir)
//	/Library/AgentOS/run/<agent>/agent.sock 0770 <agent>:<group> (secureSocket)
//
// It is under the persistent install tree (NOT /var/run, which macOS wipes
// on reboot), so agentctl provisions the base once. The literal lives in
// rundir (DarwinBase), shared with every caller that names
// this directory.

// inboundSocketPath returns the path the daemon should bind, per Agent
// Runtime layout (macOS): /Library/AgentOS/run/<agent>/agent.sock.
//
// The agent passes no explicit name: it keeps deriving from $HOME,
// exactly as before, held up by the #301 invariant (home = <base>/<name>).
func inboundSocketPath() (string, error) {
	dir, err := rundir.Self("")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "agent.sock"), nil
}

// ensureRuntimeDir creates the agent's runtime subdir
// (/Library/AgentOS/run/<agent>). Unlike Linux — where systemd-logind
// provides /run/user/<uid>/ — macOS has no runtime-dir manager, so we
// mkdir it ourselves. The shared base (/Library/AgentOS/run) is provisioned
// 2775 root:agents by agentctl (create) + packaging postinst; because the
// agent user is a member of `agents`, it can create its own leaf subdir
// here on every start (self-heal, incl. after an upgrade that predates this
// layout). The mode + group are (re)applied afterwards by secureSocketDir
// (the centralized perm logic in socketprep.go); we mkdir at
// socketDirMode so the dir is never briefly world-visible between create
// and secure.
//
// Idempotent: MkdirAll succeeds on an existing dir. If the shared base is
// missing (never provisioned) MkdirAll fails under the root-owned parent —
// surfaced as a bind error, not a silent mis-bind.
func ensureRuntimeDir(dir string) error {
	if err := os.MkdirAll(dir, socketDirMode); err != nil {
		return fmt.Errorf("mkdir socket parent %s: %w", dir, err)
	}
	return nil
}
