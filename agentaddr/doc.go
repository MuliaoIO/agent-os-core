// Package agentaddr owns "agent name → address": it resolves an agent
// name to its inbound unix socket path, home directory and attachment
// staging directories, and nothing else. It imports only the standard
// library and internal/accounts (Core) so ANY layer can import it; internal/agent uses it to resolve a
// peer's inbound socket for agent↔agent delegation.
//
// What lives here:
//
//   - SocketPath: agent name →
//     /run/user/<uid>/agent.sock (Linux) or
//     /Library/AgentOS/run/<agent>/agent.sock (macOS), from the
//     agent's account (accounts.LookupHere). The caller (operator, gateway, an agent daemon resolving a
//     peer) is not the agent, so we re-derive the path systemd-logind
//     would have created rather than reading XDG_RUNTIME_DIR.
//   - AgentHome: agent name → home directory.
//   - StagingOutboxDir: the runtime-side directory (<runtime dir>/outbox/)
//     where the agent stages outbound attachment bytes for the gateway to
//     read.
//   - InstallOverrides / PathOverride: let the gateway.toml [[agents]]
//     table pin explicit home / socket paths ahead of the passwd
//     default.
//   - ErrNoSuchAgent: typed sentinel for "no account by that name"
//     (an account database that cannot be read is another error).
//   - IsEACCES / IsTimeout: socket-error classifiers callers map to
//     permission-denied / transport-timeout semantics.
//   - DialUnix / ListenUnix / GuardUnixSocketPath (unixsock.go,
//     testguard.go): the one place every unix-socket dial and bind in
//     the module goes through, so a test process that reaches a real
//     machine's agents, owners' mailboxes or gateway panics.
//   - agentaddrtest: test-only resolver substitution and guard knobs.
//
// What does NOT live here: how to dial / frame / send an envelope
// (agentclient), the envelope schema (envelope), or
// any exit-code / timeout policy (each caller owns its own).
package agentaddr
