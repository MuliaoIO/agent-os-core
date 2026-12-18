// Package rundir is where a user's agent-os runtime directory lives —
// the directory holding that user's sockets (agent.sock, workflowd.sock,
// mailbox.sock), so the place every unix:// address on this host points
// into. One implementation, shared by every daemon that binds a socket in
// it and by whatever computes the directory for another user (agentctl,
// the console, the owner's mailbox).
//
// Two daemons now bind here — the agent (agent.sock) and the workflow
// daemon (workflowd.sock) — and a third caller (agentctl) has to compute
// the same directory for OTHER users at install/status time. Writing
// that layout twice is how the installer ends up provisioning one path
// while the daemon binds another, and every diagnosis printed afterwards
// is confidently wrong. So the layout lives here, once.
//
//	macOS: <DarwinBase()>/<user>   (no per-uid runtime dir exists)
//	Linux: /run/user/<uid>         (systemd-logind's, keyed on uid)
//
// The rule is part of how addresses resolve, so it sits with the
// address packages and not with any one daemon.
package rundir
