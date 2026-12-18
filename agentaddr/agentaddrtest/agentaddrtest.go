// Package agentaddrtest is what a test uses to point agentaddr somewhere
// other than the machine's real agents: swap the name → home and name →
// socket resolvers, allow computing (never dialing) a real path to check
// its spelling, and add a temp dir to the socket guard's roots. Only Go
// code in the test's own process reaches them. Not parallel-safe
// (package variables).
package agentaddrtest

import (
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentaddr/internal/seam"
)

// SwapResolver replaces the agent name → socket path resolver and
// returns a restore function.
//
//	defer agentaddrtest.SwapResolver(fakeFn)()
func SwapResolver(fn func(name string) (string, error)) (restore func()) {
	prev := seam.ResolveAgentSocket
	seam.ResolveAgentSocket = fn
	return func() { seam.ResolveAgentSocket = prev }
}

// SwapAgentHome replaces the agent name → home directory resolver and
// returns a restore function.
//
//	defer agentaddrtest.SwapAgentHome(fakeFn)()
func SwapAgentHome(fn func(name string) (string, error)) (restore func()) {
	prev := seam.ResolveAgentHome
	seam.ResolveAgentHome = fn
	return func() { seam.ResolveAgentHome = prev }
}

// AllowRealPathComputation lets the calling test compute the machine's
// real agent / runtime paths (to check their spelling) until it ends.
// It never allows dialing or listening on them. Panics outside a test.
func AllowRealPathComputation(t testing.TB) {
	t.Helper()
	if !testing.Testing() {
		panic("agentaddrtest.AllowRealPathComputation called outside a test")
	}
	seam.RealPathAllowance.Add(1)
	t.Cleanup(func() { seam.RealPathAllowance.Add(-1) })
}

// AddRealSocketRootForTest makes the dial/listen guard ALSO treat root
// as a real socket root until t ends — for testing the guard itself
// (and the order of a caller's checks) against a temp dir. It only
// adds: the default roots stay guarded whatever a test does, so this
// can never switch the guard off.
func AddRealSocketRootForTest(t testing.TB, root string) {
	t.Helper()
	seam.RootsMu.Lock()
	seam.ExtraRoots = append(seam.ExtraRoots, root)
	seam.RootsMu.Unlock()
	t.Cleanup(func() {
		seam.RootsMu.Lock()
		defer seam.RootsMu.Unlock()
		for i, r := range seam.ExtraRoots {
			if r == root {
				seam.ExtraRoots = append(seam.ExtraRoots[:i:i], seam.ExtraRoots[i+1:]...)
				break
			}
		}
	})
}

// KeepResolvers snapshots both resolvers as they are now and returns a
// function that puts them back: for a test of something that installs
// its own (agentaddr.InstallOverrides). Deprecated: #4647 — it goes with
// InstallOverrides.
func KeepResolvers() (restore func()) {
	sock, home := seam.ResolveAgentSocket, seam.ResolveAgentHome
	return func() { seam.ResolveAgentSocket, seam.ResolveAgentHome = sock, home }
}
