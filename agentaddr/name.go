package agentaddr

import (
	"fmt"
	"regexp"
	"runtime"

	"github.com/MuliaoIO/agent-os-core/accounts"
)

// An agent's name is the account it runs as and the first part of its
// address, so what may name an agent is decided here, once: agentctl and
// the agent's own admin command (`agent admin`) both ask NameProblem.

// nameRE enforces Unix login-name rules. Linux's `useradd` is looser
// (NAME_REGEX in /etc/adduser.conf varies), but obviously bad input is
// refused early, with a clean message, rather than by useradd with a less
// helpful one.
//
// Pattern: starts with a lowercase letter; up to 31 more chars from
// [a-z0-9_-]; total max 32. This matches what useradd accepts on
// Debian/Ubuntu defaults.
var nameRE = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// reservedNames must not name an agent. They matter even on systems where
// uid<1000 detection isn't reliable (chroot/container/macOS dev runs); the
// system-user check in NameProblem catches the rest.
var reservedNames = map[string]bool{
	"gateway": true, // the gateway program and its service labels; an agent by that name reads as one
	"agents":  true, // primary group; not a user but reserving the name avoids confusion
	"root":    true, // never a sane agent identity, and dangerous to typo into useradd
	// In the address grammar (address) these are kind prefixes:
	// "user:<account>" is a person's inbox, "workflow:<account>:…" a
	// workflow node. An agent by either name could not be told apart.
	"user":     true,
	"workflow": true,
}

// LooksLikeName reports whether s has the shape of an agent name (the
// login-name pattern only; NameProblem is the whole check).
func LooksLikeName(s string) bool { return nameRE.MatchString(s) }

// NameProblem returns "" when name may name an agent, otherwise the
// reason, ready to show a person. Two stages:
//
//  1. Syntactic: the login-name pattern.
//  2. Semantic: not a reserved name, and not an existing system user
//     (lookupUID finds it with a uid below systemUIDCutoff).
//
// The semantic stage is best effort: a name the lookup does not know
// passes. "" is no name at all, and passes; whether one is required is the
// caller's to say.
func NameProblem(name string, lookupUID func(string) (int, bool), systemUIDCutoff int) string {
	if name == "" {
		return ""
	}
	if !nameRE.MatchString(name) {
		return fmt.Sprintf("invalid agent name %q; must match [a-z][a-z0-9_-]{0,31}", name)
	}
	reserved := fmt.Sprintf("reserved name %q; agent identifiers must not collide with the agent-os platform users (gateway/agents/root) or any existing system user", name)
	if reservedNames[name] {
		return reserved
	}
	if uid, ok := lookupUID(name); ok && uid < systemUIDCutoff {
		return reserved
	}
	return ""
}

// SystemUIDCutoff is the uid below which an account is a system user
// that no agent may take the name of. On Linux (Debian/Ubuntu) this is
// 1000 per /etc/adduser.conf.
//
// On macOS the uid check is off (0): macOS system daemons use
// `_`-prefixed names (_spotlight, _www, …), which the pattern already
// refuses, and agent-os's own uid pool there (400–499) would collide
// with any non-zero cutoff.
func SystemUIDCutoff() int {
	if runtime.GOOS == "darwin" {
		return 0
	}
	return 1000
}

// LookupUID resolves an account name to its uid; false when it does not
// resolve.
//
// Deprecated: use accounts.LookupHere (or accounts.LookupRecord right
// after creating an account); they tell "no such account" from "could not
// read". To be removed (MuliaoIO/agent-os#4886).
func LookupUID(name string) (int, bool) {
	a, err := accounts.LookupHere(name)
	if err != nil {
		return 0, false
	}
	return a.UID, true
}
