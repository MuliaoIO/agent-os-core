//go:build linux

package transport

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/MuliaoIO/agent-os-core/rundir"
)

// inboundSocketPath returns the path the daemon should bind, per
// Agent Runtime layout (Linux): `$XDG_RUNTIME_DIR/agent.sock`.
//
// The parent directory (/run/user/<uid>/) is created by systemd-logind
// when the user session starts (or when linger is enabled by
// `agentctl add` for system users that never log in interactively).
// The daemon does NOT create it.
//
// We don't trust XDG_RUNTIME_DIR alone: a system-tier systemd unit
// (`agent@<i>.service`) does NOT inherit it from the user logind
// session, and systemd's %U specifier resolves wrong for User=%i
// templates (it walks up to PID 1's uid). So fall back to deriving
// `/run/user/<getuid()>/` from the actual process uid when the env
// var is missing. If the directory still doesn't exist after that,
// surface rundir.ErrNoRuntimeDir so cmd/agent exits 75 (EX_TEMPFAIL) with
// the documented diagnostic.
func inboundSocketPath() (string, error) {
	dir, err := rundir.Self("")
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "agent.sock"), nil
}

// ensureRuntimeDir verifies the runtime dir exists on Linux. It is
// created and owned by systemd-logind (/run/user/<uid>/), NOT by us —
// so this only sanity-checks presence; the mode + group are applied
// afterwards by secureSocketDir (the centralized perm logic in
// socketprep.go). inboundSocketPath() already errors when the dir is
// missing, so in practice this is a cheap confirming stat.
func ensureRuntimeDir(dir string) error {
	if _, err := os.Stat(dir); err != nil {
		return fmt.Errorf("runtime dir %s: %w", dir, err)
	}
	return nil
}
