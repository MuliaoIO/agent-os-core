package agentclient

import (
	"errors"
	"fmt"
	"github.com/MuliaoIO/agent-os-core/envelope"
)

// Send error sentinels. Callers
// (CLI / gateway) decide their own exit codes / response semantics
// via errors.Is / errors.As.
var (
	// ErrAgentUnreachable means we could not establish a connection
	// to the agent's inbound socket: file missing, ECONNREFUSED on
	// a stat'd path (stale socket), or EACCES on dial.
	ErrAgentUnreachable = errors.New("agentclient: agent unreachable")

	// ErrTransport covers in-flight network failures: write broken
	// pipe, read timeout, mid-stream EOF before a complete line
	// arrived. The peer was reachable but the conversation broke.
	ErrTransport = errors.New("agentclient: transport error")

	// ErrProtocol means the wire frame parsed but violated the
	// envelope contract: wrong schema version, wrong reply kind,
	// correlation_id mismatch.
	ErrProtocol = errors.New("agentclient: protocol error")

	// ErrHandOverKind: a kind the receiver stores (envelope.Kind.Appends)
	// was passed to a query call. Nothing was sent. It goes through SendOnce /
	// RequestOnce. Do returns it, inside a NotSentError, for a name that
	// hands something over and has no Until.
	ErrHandOverKind = errors.New("agentclient: this kind is handed over, not asked")
)

// AgentRejectedError wraps an `error` envelope returned by the
// agent. Distinct from ErrAgentRejected (sentinel) so callers can
// errors.As to pull the original code/message out without losing
// the typed match.
type AgentRejectedError struct {
	Code    envelope.ErrorCode
	Message string
	// Class is the class the error came with (empty from a sender older
	// than classes); RejectedClass says how to act on it either way.
	Class envelope.ErrorClass
}

// ErrAgentRejected is the sentinel match for AgentRejectedError —
// callers can `errors.Is(err, agentclient.ErrAgentRejected)` to
// branch on "agent said no" without caring which code.
var ErrAgentRejected = errors.New("agentclient: agent rejected envelope")

func (e *AgentRejectedError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("agentclient: agent rejected: %s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("agentclient: agent rejected: %s", e.Code)
}

// Is reports whether target is the ErrAgentRejected sentinel, so
// errors.Is(rejectedErr, ErrAgentRejected) returns true regardless
// of which code the agent returned.
func (e *AgentRejectedError) Is(target error) bool {
	return target == ErrAgentRejected
}
