package agentaddr

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"

	"github.com/MuliaoIO/agent-os-core/accounts"
	"github.com/MuliaoIO/agent-os-core/agentaddr/internal/seam"
)

// ErrNoSuchAgent is returned by SocketPath when the OS user
// database has no entry for the requested agent name.
var ErrNoSuchAgent = errors.New("agentaddr: no such agent")

// AgentHome returns the absolute home directory path for the
// named agent. Cross-platform we look up the bare agent name; the
// legacy darwin _agent_<name> prefix was dropped.
//
// NOTE: inbound attachment staging does not live in the home: socket
// authorization is the shared `agents` group and the gateway is not in
// each per-agent group, so it cannot traverse the 0770 home (it lives
// in the runtime dir instead). AgentHome is for callers that legitimately resolve
// the home itself.
func AgentHome(name string) (string, error) {
	return homeResolver()(name)
}

// homeResolver is the name → home lookup in force: the one InstallOverrides
// or a test (agentaddrtest.SwapAgentHome) put in seam, else the user
// database.
func homeResolver() func(name string) (string, error) {
	if f := seam.ResolveAgentHome; f != nil {
		return f
	}
	return realResolveAgentHome
}

// socketResolver is the name → socket lookup in force, the same way.
func socketResolver() func(name string) (string, error) {
	if f := seam.ResolveAgentSocket; f != nil {
		return f
	}
	return realResolveAgentSocket
}

// StagingOutboxDir returns the runtime-side OUTBOUND-attachment
// staging directory for the named agent: the `outbox/` sibling of the
// agent's inbound socket, i.e. <runtimeDir>/outbox/.
//
//   - Linux:  /run/user/<uid>/outbox/
//   - macOS:  /Library/AgentOS/run/<agent>/outbox/
//
// The outbound mirror of the staging inbox dir (<runtimeDir>/inbox/,
// where senders put inbound attachments). The gateway is not in each
// per-agent group, so it cannot traverse the 0770 home to READ
// `<session-dir>/outbox/`; the agent stages outbound files here (0770
// group=agents + explicit chgrp, mirroring the inbound side) and the
// gateway reads them via the shared `agents` group; home stays untouched
// and the gateway keeps ZERO dependency on agent homes.
//
// Resolution reuses the swappable socket resolver so tests that install
// a fake socket path get a matching staging dir.
func StagingOutboxDir(name string) (string, error) {
	sock, err := SocketPath(name)
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(sock), "outbox"), nil
}

func realResolveAgentHome(name string) (string, error) {
	guardRealLookup("home", name)
	a, err := lookupAgentAccount(name)
	if err != nil {
		return "", err
	}
	return a.Home, nil
}

// SocketPath maps an agent name to its inbound unix socket path
// per Agent Runtime spec §4.
//
//   - Linux:   /run/user/<uid>/agent.sock
//   - macOS:   /Library/AgentOS/run/<agent>/agent.sock (the socket
//     lives outside the agent's 0770 home so `agents` peers can traverse
//     to it; keyed by the home basename from its account record)
//
// We don't read XDG_RUNTIME_DIR: the caller (operator, gateway) is
// not the agent, so the env var points at the wrong session. We
// re-derive the path systemd-logind would have created for the
// agent's session.
func SocketPath(name string) (string, error) {
	return socketResolver()(name)
}

// realResolveAgentSocket is the production resolver. resolveAgentSocketPath
// itself is platform-specific (socket_linux.go / socket_darwin.go).
// Cross-platform we look up the bare agent name; the legacy darwin
// _agent_<name> prefix was dropped.
func realResolveAgentSocket(name string) (string, error) {
	guardRealLookup("socket", name)
	a, err := lookupAgentAccount(name)
	if err != nil {
		return "", err
	}
	return resolveAgentSocketPath(a)
}

// lookupAccount is accounts.LookupHere; a var so this package's tests can
// answer for the host's account database.
var lookupAccount = accounts.LookupHere

// lookupAgentAccount is the agent's account (accounts.LookupHere):
// ErrNoSuchAgent when there is none, any other error when the account
// database could not be read — which is not "no such agent".
func lookupAgentAccount(name string) (accounts.Account, error) {
	a, err := lookupAccount(name)
	switch {
	case errors.Is(err, accounts.ErrNoSuchAccount):
		return accounts.Account{}, ErrNoSuchAgent
	case err != nil:
		return accounts.Account{}, fmt.Errorf("agentaddr: %w", err)
	}
	return a, nil
}

// IsEACCES reports whether err is or wraps a syscall.EACCES /
// syscall.EPERM. Used by callers to map dial / stat errors to
// permission-denied semantics.
func IsEACCES(err error) bool {
	return errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM)
}

// IsTimeout walks the error chain looking for net.Error with
// Timeout()==true, plus os.ErrDeadlineExceeded for the conn
// SetDeadline path.
func IsTimeout(err error) bool {
	var nerr net.Error
	if errors.As(err, &nerr) && nerr.Timeout() {
		return true
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}
	return false
}
