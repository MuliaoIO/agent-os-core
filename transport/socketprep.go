package transport

import (
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/MuliaoIO/agent-os-core/fsgroup"
)

// Socket permission contract (replaces ADR-0011's per-agent
// authorization axis). Centralized here so the mode constants AND the
// group-ownership logic live in ONE place, instead of scattered across
// listen.go's Bind and the per-platform socket_{linux,darwin}.go files.
// The platform files now own only what genuinely differs by OS (socket
// path + runtime-dir creation); everything about "who may dial this
// socket" is decided here.
const (
	// socketDirMode is the runtime-dir mode: owner rwx + group r-x.
	// Group members need +x (search) to traverse into the dir and
	// reach the socket; no group read (they can't enumerate the dir).
	socketDirMode os.FileMode = 0o750
	// socketMode is the inbound socket mode: owner + group rw, world
	// nothing. Combined with the socket's group, this is the DAC gate
	// for agent↔agent dialing.
	socketMode os.FileMode = 0o770
	// stagingDirMode is the inbound-attachment staging dir mode:
	// owner rwx + group rwx, world nothing. Unlike the runtime
	// dir (0750, group traverse-only), the gateway must WRITE staged
	// attachments here, so the `agents` group needs +w.
	//
	// No setgid: it would not help. The attachments are renamed INTO
	// this dir from the channel staging area, and renamed-in files keep
	// their source (gateway) group regardless of a setgid parent — so
	// the agent (an `agents` member, NOT in the gateway group) still
	// couldn't read them. The gateway therefore chgrps what it stages
	// to the staging dir's group EXPLICITLY (relocateAttachments), which
	// covers both the dir and the files on every platform. That also
	// sidesteps macOS dropping a setgid bit set by a non-root owner
	// whose primary gid differs from the dir's group.
	stagingDirMode os.FileMode = 0o770
)

// secureSocketDir applies the runtime-dir half of the socket contract:
// mode socketDirMode + group ownership = `group`. The chmod is essential
// (a failure returns an error and fails the bind); the chgrp is
// best-effort (see chgrpToGroup). On Linux the runtime dir is recreated
// by systemd-logind at 0700 group=primary on every user-manager recycle,
// so this MUST run on every bind — which it does (Bind calls it each
// startup). Re-applying at bind self-heals.
func secureSocketDir(dir, group string, logger *log.Logger) error {
	if err := os.Chmod(dir, socketDirMode); err != nil {
		return fmt.Errorf("chmod runtime dir %s: %w", dir, err)
	}
	chgrpToGroup(dir, group, "runtime dir", logger)
	return nil
}

// secureStagingDir provisions the staging inbox dir (where senders write
// attachments before the daemon promotes them): <runtimeDir>/inbox/, created group-writable (stagingDirMode)
// with group ownership = `group` so the gateway (an `agents` member)
// can write staged attachments while the per-agent 0770 home stays
// untouched. Mirrors secureSocketDir's create-then-secure shape and,
// like it, runs on every bind so the dir self-heals after logind
// recycles /run/user/<uid> on Linux. The explicit chmod after MkdirAll
// is required because MkdirAll masks the mode by umask; the chgrp is
// best-effort (chgrpToGroup). No setgid — the gateway chgrps what it
// stages explicitly (relocateAttachments), see stagingDirMode.
// Returns the staging dir path so the caller can record it.
func secureStagingDir(runtimeDir, group string, logger *log.Logger) (string, error) {
	return secureStagingSubdir(runtimeDir, "inbox", group, logger)
}

// secureOutboxDir provisions the staging outbox dir (agentaddr.
// StagingOutboxDir, for attachments the agent sends out):
// <runtimeDir>/outbox/, the outbound mirror of
// secureStagingDir. The AGENT writes per-envelope subdirs here at
// message.out time (drainOutboxAttachments) and the gateway READS
// them via the shared `agents` group — the reverse data direction of
// the staging inbox dir, same permission model (0770 group=`group`, self-healing on
// every bind, explicit chgrp because no setgid).
func secureOutboxDir(runtimeDir, group string, logger *log.Logger) (string, error) {
	return secureStagingSubdir(runtimeDir, "outbox", group, logger)
}

// secureStagingSubdir is the shared create-then-secure body for the
// runtime staging children (inbox/outbox). Mirrors secureSocketDir's
// shape; the explicit chmod after MkdirAll is required because MkdirAll
// masks the mode by umask; the chgrp is best-effort (chgrpToGroup).
func secureStagingSubdir(runtimeDir, sub, group string, logger *log.Logger) (string, error) {
	staging := filepath.Join(runtimeDir, sub)
	if err := os.MkdirAll(staging, 0o770); err != nil {
		return "", fmt.Errorf("mkdir %s staging %s: %w", sub, staging, err)
	}
	if err := os.Chmod(staging, stagingDirMode); err != nil {
		return "", fmt.Errorf("chmod %#o %s staging %s: %w", stagingDirMode, sub, staging, err)
	}
	chgrpToGroup(staging, group, sub+" staging dir", logger)
	return staging, nil
}

// ChgrpToGroup is the exported form of chgrpToGroup for callers
// outside the transport package (the agent loop chgrps each
// staged outbound envelope dir + file to the shared `agents` group so
// the gateway can read them). Same best-effort semantics: failure is
// logged, never fatal — the delivery then fails loudly downstream at
// the gateway's open, pointing at the group provisioning gap.
func ChgrpToGroup(path, group, what string, logger *log.Logger) {
	chgrpToGroup(path, group, what, logger)
}

// secureSocket applies the socket-file half of the contract: mode
// socketMode + group ownership = `group`. Same essential-chmod /
// best-effort-chgrp split as secureSocketDir.
func secureSocket(path, group string, logger *log.Logger) error {
	if err := os.Chmod(path, socketMode); err != nil {
		return fmt.Errorf("chmod %#o %s: %w", socketMode, path, err)
	}
	chgrpToGroup(path, group, "socket", logger)
	return nil
}

// chgrpToGroup sets `path`'s group to `group` via fsgroup.Chgrp (which
// shells out to chgrp(1) — see that package for why a CGO-free binary
// cannot resolve the group name itself).
//
// Best-effort by design: a missing or unjoinable group is logged and
// swallowed rather than bricking startup. The socket still binds; it is
// simply dialable only by its owner until the group is provisioned —
// the migration-lockstep window ("create the group before rolling
// the new binary"). group=="" is a deliberate no-op (legacy callers /
// tests that don't opt into a shared group keep the owner-primary group).
func chgrpToGroup(path, group, what string, logger *log.Logger) {
	if err := fsgroup.Chgrp(path, group); err != nil {
		logWarnf(logger, "socket authz: chgrp %s of %s (%s) failed (%v); %s stays owner-group — only the owner can dial until group %q exists and this agent joins it (see #1112)",
			group, what, path, err, what, group)
	}
}

// logWarnf writes a warning line when a logger is present; nil = discard
// (mirrors the Listener.Logger nil-means-discard convention).
func logWarnf(logger *log.Logger, format string, args ...any) {
	if logger != nil {
		logger.Printf(format, args...)
	}
}
