// Package seam holds where agentowner looks for the agent registry and
// how it judges each level, as variables, so that only agentowner and its
// test helper agentownertest can repoint them: Go lets nothing outside
// agentowner import this package, so the public API carries no
// writable variable (CORE-SURFACE, architect 12-16).
package seam

import (
	"io/fs"
	"os"
	"os/user"
	"runtime"
	"syscall"
)

// CopyMark is the file the package's install leaves in the registry once
// it has copied the records from the old place (packaging/scripts/
// postinst*.sh). Its name starts with a dot: no agent.
const CopyMark = ".copied-from-agentctl"

// Dir is the registry (agentowner.Dir), OldDir the place records were kept
// before #4496 (agentowner.OldDir).
var (
	Dir    = DefaultDir(runtime.GOOS)
	OldDir = OldDirFor(runtime.GOOS)
)

// DefaultDir is the registry's place on goos, "" where it has none.
func DefaultDir(goos string) string {
	switch goos {
	case "darwin":
		return "/Library/AgentOS/registry/agents"
	case "linux":
		return "/var/lib/agent-os/registry/agents"
	case "freebsd", "openbsd", "netbsd", "dragonfly":
		// Where BSDs keep system state.
		return "/var/db/agent-os/registry/agents"
	}
	return ""
}

// OldDirFor is the pre-#4496 place on goos, "" where there was none.
func OldDirFor(goos string) string {
	switch goos {
	case "darwin":
		return "/Library/AgentOS/agentctl/agents"
	case "linux":
		return "/var/lib/agentctl/agents"
	}
	return ""
}

// OwnedByRoot reports whether fi is owned by uid 0. A variable so tests,
// which do not run as root, can stand in for it.
var OwnedByRoot = func(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Uid == 0
}

// Lstat is how each level of the registry is looked at. A variable so
// tests can stand in for the levels above their temp dir (/tmp is
// writable by everyone).
var Lstat = os.Lstat

// User, Group and GroupIDs are the system's directory (agentowner.System):
// the directory service on macOS, /etc/passwd and /etc/group on Linux.
var (
	User     = user.Lookup
	Group    = user.LookupGroup
	GroupIDs = (*user.User).GroupIds
)
