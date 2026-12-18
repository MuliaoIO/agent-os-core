// Package envelope owns the agent wire contract:
// the NDJSON Envelope frame, the Kind enum (the kernel's sixteen kinds and
// no other: TestRepo_EnvelopeDeclaresOnlyKernelKinds), their payloads
// (MessagePayload, ErrorPayload, the get / do / follow ones in
// ask.go, ...), the Address / SessionRef / ChannelRef routing types, and the
// attachment schema. A component's own args and values are defined in its
// api package (github.com/MuliaoIO/agent-os-agent/api/agent: the session row, live frames and the
// like), not here.
//
// It is the shared dependency for everything that speaks the agent socket
// protocol — the agent daemon (internal/agent), the gateway
// (internal/gateway), channel adapters (internal/channels), mailboxd
// (internal/mailbox), and the client library (agentclient)
// — so wire consumers depend on the contract, not on the daemon.
//
// This package sits near the bottom of the dependency graph: it imports
// only ulid.
// Nothing here may import internal/agent, internal/session or
// internal/llm (turning attachments into model input is internal/history's).
package envelope
