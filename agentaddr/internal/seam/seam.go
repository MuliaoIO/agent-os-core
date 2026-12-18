// Package seam holds the state agentaddr's tests swap — the name
// resolvers, the real-path allowance and the extra guarded socket roots —
// so that only agentaddr and its test helper agentaddrtest can reach it:
// Go lets nothing outside agentaddr import this package, so the
// public API carries no writable variable (CORE-SURFACE, architect 12-16).
package seam

import (
	"sync"
	"sync/atomic"
)

// ResolveAgentHome / ResolveAgentSocket replace agentaddr's user-database
// lookup of an agent's home / socket when set (nil = the real lookup).
// agentaddr.InstallOverrides sets them in production; agentaddrtest in
// tests.
var (
	ResolveAgentHome   func(name string) (string, error)
	ResolveAgentSocket func(name string) (string, error)
)

// RealPathAllowance counts the running tests that may compute the
// machine's real paths (agentaddrtest.AllowRealPathComputation).
var RealPathAllowance atomic.Int32

// ExtraRoots are socket roots a test added to the dial / listen guard
// (agentaddrtest.AddRealSocketRootForTest), under RootsMu. The default
// roots are always guarded too.
var (
	RootsMu    sync.Mutex
	ExtraRoots []string
)
