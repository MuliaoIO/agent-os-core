package transport

// InboundSocketPath is the public wrapper over the platform-specific
// inboundSocketPath().  cmd/agent uses this to resolve where to bind;
// future agentctl ping will use the same name from a sibling
// helper (it has to derive the path from a TARGET agent's user, not
// the calling process's $HOME, so the two paths intentionally diverge).
func InboundSocketPath() (string, error) {
	return inboundSocketPath()
}
