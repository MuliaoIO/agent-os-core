// Package userdirs is the agent-os layout inside an account's home that
// more than one program shares: where the state and configuration trees
// start, and the log directory every service of the account writes to
// (the agent's gateway and mailboxd, the console, the workflow daemon).
//
// Each program reads these from a home it is given — its own, or, for
// agentctl, another account's — never from that account's environment
// ($XDG_STATE_HOME etc.), so whoever computes the path for someone else
// lands on the same directory as the program itself. A program's own
// subdirectory under the state tree (gateway/, workflow/, …) belongs to
// that program, not here.
//
// Core, standard library only (deps_test.go): every component needs it.
package userdirs

import "path/filepath"

const (
	// ConfigSubdir is the path from a home to the agent-os configuration
	// tree (the XDG config base, then agent-os).
	ConfigSubdir = ".config/agent-os"

	// StateSubdir is the path from a home to the agent-os state tree (the
	// XDG state base, then agent-os).
	StateSubdir = ".local/state/agent-os"
)

// LogDirIn is the agent-os log directory of an account whose home is home.
func LogDirIn(home string) string { return filepath.Join(home, StateSubdir, "logs") }
