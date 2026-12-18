//go:build darwin

package rundir

import (
	"errors"
	"os"
	"path/filepath"
)

// agentRuntimeName derives the agent name that keys its runtime subdir.
// Both the daemon (here) and the client resolver (agentaddr) key
// off the home dir's basename so the two never diverge: the #301 invariant
// pins home = <base>/<name>, so basename(home) == the agent name ==
// account name, without a CGO-dependent os/user lookup (pure-Go os/user
// can't resolve macOS Directory Services reliably — see socketprep.go).
func agentRuntimeName(home string) string {
	return filepath.Base(home)
}

// Self returns THIS process's runtime directory — the one
// holding the sockets of whichever user it runs as.
//
// user is the OPTIONAL explicit identity:
//
//   - "" (what the agent daemon passes): derive it the way the agent
//     always has, from the home directory's basename. Unchanged.
//   - a name (what workflowd passes): use it verbatim. Its service unit
//     hands the identity in, so it never has to infer who it is — an
//     account whose home folder name differs from its login name (a
//     renamed or network macOS account) still lands on the directory the
//     installer provisioned.
//
// One function, one layout; the caller decides whether it knows its own
// name. $HOME failure → ErrNoRuntimeDir, mapped to exit 75 by cmd/agent.
func Self(user string) (string, error) {
	// Test/self override seam: when AGENT_OS_RUNTIME_DIR is set the daemon
	// binds inside $AGENT_OS_RUNTIME_DIR. Production macOS never sets it
	// (launchd provides HOME only) so this only fires in the cmd/agent
	// integration harness, which pins a private, writable runtime dir per
	// scenario (the shared /Library/AgentOS/run needs root + can't isolate
	// per-test). It is a DEDICATED var, not XDG_RUNTIME_DIR: the isolated
	// acceptance driver sets XDG_RUNTIME_DIR (for bash-jobs) but still wants
	// the socket at the shared root, so the two must not be conflated. The
	// client resolver never reads env (it isn't the agent), so this override
	// is only usable when caller==agent (the test dials the path directly).
	if rt := os.Getenv("AGENT_OS_RUNTIME_DIR"); rt != "" {
		return rt, nil
	}
	if user == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", ErrNoRuntimeDir
		}
		user = agentRuntimeName(home)
	}
	if user == "" || user == "." || user == string(filepath.Separator) {
		return "", ErrNoRuntimeDir
	}
	dir, err := For("darwin", user, 0)
	if err != nil {
		return "", ErrNoRuntimeDir
	}
	return dir, nil
}

// ErrNoRuntimeDir is what Self returns when it cannot place this
// process's runtime directory; it mirrors the Linux one so cmd/agent can
// map it to exit 75 uniformly across platforms.
var ErrNoRuntimeDir = errors.New("cannot resolve $HOME")
