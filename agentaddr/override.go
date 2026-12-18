package agentaddr

import "github.com/MuliaoIO/agent-os-core/agentaddr/internal/seam"

// PathOverride and InstallOverrides are deprecated: #4647. They are the
// test seam that lets the acceptance harness pin agents' paths
// (gateway.toml [[agents]]), not part of the kernel, and go when that
// seam does.
//
// PathOverride supplies optional explicit home / socket pins for an
// agent name, consulted before the passwd-based default resolvers.
// A pin returns (path, true); (_, false) means "fall back to passwd
// for this field". The gateway.toml [[agents]] table — represented by
// gateway/config.AgentOverrideIndex — implements this interface, so
// both the gateway process and `agentctl status` install the SAME
// override source and resolve agent paths through one code path.
type PathOverride interface {
	// Home returns the pinned home dir and true, or ("", false) to
	// fall back to the passwd-derived home.
	Home(name string) (string, bool)
	// Socket returns the pinned inbound socket path and true, or
	// ("", false) to fall back to the passwd-derived socket.
	Socket(name string) (string, bool)
}

// InstallOverrides (deprecated: #4647, see PathOverride) wraps the
// socket and home resolvers so they
// consult src before the previous (passwd-based) resolver. For any
// name absent from src — or a field src leaves unpinned — the wrapped
// resolver falls through to the prior implementation, so the
// no-override path is byte-identical to passwd lookup.
//
// Returns a restore func that reinstates the prior resolvers (test
// use). Production callers install once at startup and never restore.
//
// Both the gateway main and `agentctl status` call this with the same
// gateway.toml [[agents]] index, so the two resolve through one path:
// agentctl status reads home through AgentHome (this package) exactly
// like the gateway does.
func InstallOverrides(src PathOverride) (restore func()) {
	prevSocketSet, prevSocket := seam.ResolveAgentSocket, socketResolver()
	seam.ResolveAgentSocket = func(name string) (string, error) {
		if s, ok := src.Socket(name); ok {
			return s, nil
		}
		return prevSocket(name)
	}

	prevHomeSet, prevHome := seam.ResolveAgentHome, homeResolver()
	seam.ResolveAgentHome = func(name string) (string, error) {
		if h, ok := src.Home(name); ok {
			return h, nil
		}
		return prevHome(name)
	}

	return func() {
		seam.ResolveAgentSocket = prevSocketSet
		seam.ResolveAgentHome = prevHomeSet
	}
}
