// Package sysexits exposes the BSD/Linux sysexits.h exit codes used by
// cmd/agent, cmd/mailboxd, cmd/workflowd and internal/agentctl.
//
// Source: man 3 sysexits (FreeBSD origin, Linux /usr/include/sysexits.h
// partial inheritance).  The Go standard library does not export these,
// so we keep them in one place to avoid drift between the daemons and the
// agentctl client paths.
package sysexits

const (
	// EX_USAGE — command line usage error.
	EX_USAGE = 64
	// EX_DATAERR — input data error (malformed envelope, bad JSON).
	EX_DATAERR = 65
	// EX_UNAVAILABLE — service unavailable (no such agent / not running).
	EX_UNAVAILABLE = 69
	// EX_SOFTWARE — internal software error (agent returned error envelope).
	EX_SOFTWARE = 70
	// EX_IOERR — input/output error (disk write failed, ENOSPC, etc.).
	// Used by `agentctl send` when the agent reports an io_error
	// envelope (session.Open / Append failed).
	EX_IOERR = 74
	// EX_TEMPFAIL — temporary failure; user is invited to retry.
	EX_TEMPFAIL = 75
	// EX_NOPERM — permission denied (dial EACCES — not in agent group).
	EX_NOPERM = 77
	// EX_CONFIG — configuration error (identity file missing/unreadable/empty).
	EX_CONFIG = 78
)
