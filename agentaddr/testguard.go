// Copyright 2026 The Muliao Authors.
// SPDX-License-Identifier: Apache-2.0

package agentaddr

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentaddr/internal/seam"
)

// Test guards: a test process (testing.Testing(); false in every built
// binary, so all of this is a no-op in production) must never reach the
// machine's REAL agents, owners' mailboxes or gateway. (Once, a mutated
// gateway test resolved the live "hermes" agent, dialed it and changed
// where its replies go.)
//
// Two layers, guarded differently:
//
//   - COMPUTING a real path — the user-database lookups here and
//     rundir.For's real roots — panics unless the test has
//     called agentaddrtest.AllowRealPathComputation. A test that only checks how a
//     production path is spelled needs that and nothing more.
//   - DIALING or LISTENING on a socket under a real socket root
//     (DialUnix / ListenUnix / GuardUnixSocketPath below, which every
//     unix-socket dial and bind in the module goes through) ALWAYS
//     panics in a test. Nothing switches it off: no test needs to talk
//     to the machine's real daemons, and this is the line a mutated
//     test that lost the first layer still hits.
//
// Panics, not errors: the callers treat a resolution or delivery
// failure as an ordinary outcome and move on, so an error would be
// swallowed and the test would pass.

// RealPathComputationAllowed reports whether a test has called
// agentaddrtest.AllowRealPathComputation (for rundir's runtime-root guard).
func RealPathComputationAllowed() bool { return seam.RealPathAllowance.Load() > 0 }

// guardRealLookup: the user-database lookups, in a test that has not
// allowed real path computation.
func guardRealLookup(what, name string) {
	if !testing.Testing() || RealPathComputationAllowed() {
		return
	}
	panic(fmt.Sprintf("agentaddr: a test looked up agent %q's real %s through the system user database — "+
		"use agentaddrtest.SwapResolver / SwapAgentHome to point it at a temp dir "+
		"(or agentaddrtest.AllowRealPathComputation(t) in a test that only checks the production path's spelling)", name, what))
}

// defaultRealSocketRoots: where live daemons' sockets are on a real
// machine — agents' and owners' runtime dirs and the gateway's.
var defaultRealSocketRoots = []string{
	"/Library/AgentOS/run/", // darwin runtime root
	"/run/user/",            // linux runtime root
	"/var/run/agent-os/",    // darwin system sockets
	"/run/agent-os/",        // linux system sockets
	"/private/var/run/agent-os/",
}

// The roots a test added (agentaddrtest.AddRealSocketRootForTest) are
// in seam.ExtraRoots; the defaults are always checked too.
var (
	defaultRootDirsOnce sync.Once
	defaultRootDirs     []os.FileInfo // the default roots that exist on this machine
)

// GuardUnixSocketPath panics when a TEST process is about to dial,
// bind, or remove a socket file at path under a real socket root. No
// allowance switches it off. No-op in a built binary. Callers that
// remove a stale socket before binding call it FIRST, before any stat
// or unlink.
//
// "Under a root" is decided twice:
//
//  1. By name, with no filesystem access: the path cleaned and made
//     absolute ("/run//user/…", "/Library/./AgentOS/…", "/tmp/../run/…",
//     a relative path) against the roots' names. The usual case — a
//     real path spelled plainly — is refused here, without the guard
//     touching it.
//  2. By identity, for a path whose name is not under a root: every
//     directory on the way to it, as the kernel resolves it (the
//     unclean spelling kept, so "x/.." means what open(2) means), is
//     stat'ed and compared with the root directories (os.SameFile —
//     device and inode). Symlinks ("/var/run" → "/run", a temp-dir
//     link into a root), macOS firmlinks
//     ("/System/Volumes/Data/Library/…"), /proc/self/root/… and bind
//     mounts all land on the same directory, whatever the name. A
//     socket path that is itself a symlink is followed too.
func GuardUnixSocketPath(path string) {
	if !testing.Testing() {
		return
	}
	seam.RootsMu.Lock()
	extras := append([]string(nil), seam.ExtraRoots...)
	seam.RootsMu.Unlock()
	names := append(append([]string(nil), defaultRealSocketRoots...), extras...)

	if underByName(path, names) {
		refuseRealSocket(path)
	}
	dirs := append([]os.FileInfo(nil), defaultRoots()...)
	for _, r := range extras {
		if fi, err := os.Stat(r); err == nil && fi.IsDir() {
			dirs = append(dirs, fi)
		}
	}
	targets := []string{absNoClean(path)}
	if r, err := filepath.EvalSymlinks(path); err == nil { // the socket file itself a link
		if underByName(r, names) {
			refuseRealSocket(path)
		}
		targets = append(targets, r)
	}
	for _, t := range targets {
		for _, dir := range ancestorsNoClean(t) {
			fi, err := os.Stat(dir)
			if err != nil {
				continue
			}
			for _, root := range dirs {
				if os.SameFile(fi, root) {
					refuseRealSocket(path)
				}
			}
		}
	}
}

func refuseRealSocket(path string) {
	panic(fmt.Sprintf("agentaddr: a test is about to dial / bind / remove %s, a REAL socket on this machine — "+
		"point it at a socket in a temp dir", path))
}

func underByName(path string, roots []string) bool {
	p := path
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(p)
	for _, root := range roots {
		if strings.HasPrefix(p, strings.TrimSuffix(filepath.Clean(root), "/")+"/") {
			return true
		}
	}
	return false
}

func defaultRoots() []os.FileInfo {
	defaultRootDirsOnce.Do(func() {
		for _, r := range defaultRealSocketRoots {
			if fi, err := os.Stat(r); err == nil && fi.IsDir() {
				defaultRootDirs = append(defaultRootDirs, fi)
			}
		}
	})
	return defaultRootDirs
}

// absNoClean makes path absolute WITHOUT cleaning it: "a/../b" must
// keep its ".." for the kernel to resolve (through a symlinked "a" it
// is not the same as "b").
func absNoClean(path string) string {
	if strings.HasPrefix(path, "/") {
		return path
	}
	if wd, err := os.Getwd(); err == nil {
		return wd + "/" + path
	}
	return path
}

// ancestorsNoClean: "/a/b/../c/x.sock" → "/a/b/../c", "/a/b/..", "/a/b",
// "/a" — each prefix ending at a separator, uncleaned.
func ancestorsNoClean(p string) []string {
	var out []string
	for i := len(p) - 1; i > 0; i-- {
		if p[i] == '/' && p[i-1] != '/' {
			out = append(out, p[:i])
		}
	}
	return out
}
