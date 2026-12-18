package rundir

import (
	"fmt"
	"path/filepath"

	"github.com/MuliaoIO/agent-os-core/rundir/internal/seam"
)

// DarwinBase is the shared macOS runtime root that holds every
// user's runtime subdir, OUTSIDE their 0770 home: a peer in the
// socket's group must be able to traverse to the socket, and the home
// blocks that.
//
// It is under the persistent install tree (NOT /var/run, which macOS
// wipes on reboot), so agentctl provisions the base once and it survives
// reboots. A test points it at a temp dir with rundirtest.
func DarwinBase() string { return seam.DarwinBase }

// The Linux root is systemd-logind's (/run/user): real production never
// creates it itself (logind always has, before any daemon starts); For
// only computes the path under it. A test points it at a temp dir with
// rundirtest.

// For returns the runtime directory for an ARBITRARY user on
// an arbitrary platform — the pure layout function, no process state, no
// environment. agentctl uses it to reason about another user; the
// per-platform Self below feeds it this process's own facts.
//
// user is required on macOS (the directory is keyed on the name); uid is
// required on Linux (it is keyed on the uid, because systemd-logind owns
// the directory and names it that way).
func For(goos, user string, uid int) (string, error) {
	switch goos {
	case "darwin":
		if user == "" {
			return "", fmt.Errorf("runtime dir: no user name given for darwin")
		}
		guardRealBase(seam.DarwinBase)
		return filepath.Join(seam.DarwinBase, user), nil
	case "linux":
		if uid < 0 {
			return "", fmt.Errorf("runtime dir: no uid given for user %q on linux", user)
		}
		guardRealBase(seam.LinuxBase)
		return filepath.Join(seam.LinuxBase, fmt.Sprintf("%d", uid)), nil
	default:
		return "", fmt.Errorf("runtime dir: unsupported platform %q", goos)
	}
}
