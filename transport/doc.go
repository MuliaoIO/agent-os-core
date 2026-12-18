// Package transport is the agent daemon's unix-socket layer, in both
// directions, and nothing above it. It has no session or turn logic and
// knows nothing about the LLM: callers inject behavior. (The sender it
// carries is peer.SenderEndpoint, from the leaf package peer.)
//
// Inbound: the agent's inbound socket (directory from rundir,
// path in socket_{linux,darwin}.go). Bind(addr, DispatchFunc, logger, ...BindOption)
// returns a *Listener; Serve accepts connections, identifies the peer by
// PEERCRED (WithSender / SenderFromCtx carry it in ctx), reads NDJSON
// envelope.Envelope lines (dispatch.go: parse, version gate) and calls the
// DispatchFunc; get / do / follow go to the name registry given to WithAsk.
//
// Target names a channel a conversation is bound to (target.go). Nothing is
// sent to a channel from here: what an agent says to its owner goes into the
// owner's inbox (internal/agent's owner_inbox_*.go), and the gateway sends it
// on.
//
//	Accept loop + framing  listen.go (Bind/Listener) · dispatch.go
//	Peer identity          peercred*.go · sender_ctx.go
//	Socket files + perms   bindfile.go · socket*.go · socketprep.go
//	Channel names          target.go
//	Descriptor passing     connreply.go
//	Readiness              sdnotify.go (systemd NOTIFY_SOCKET)
//
// Callers include: cmd/agent binds the agent's socket with srv.Dispatch;
// internal/mailbox and internal/ownermail Bind their own sockets with the
// same listener (and use SenderFromCtx, WriteEnvelope);
// cmd/workflowd uses the socket-file and readiness helpers (BindSocketFile,
// CheckSocketPathLen, ChgrpToGroup, NotifyReady); internal/agent uses
// SenderFromCtx and Target, among others. Where a user's runtime
// directory is (the socket's parent) is rundir's, not this
// package's.
package transport
