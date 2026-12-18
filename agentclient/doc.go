// Package agentclient is the client side of an agent's inbound unix
// socket (the server side is transport): it owns "how to
// talk to that socket" and nothing else. Callers: internal/console
// (rpc.go), internal/mailbox (delivery to an agent and the mailbox
// client), internal/gateway, internal/agent and internal/agentctl (`agent send` and
// `cron trigger` hand over with RequestOnce; client.go re-exports
// ReadEnvelopeLine and ErrEnvelopeLineTooLong; the other commands dial with
// agentaddr).
//
// What lives here, by the shape of the exchange:
//
//   - Request: ask something (dial → write → read the reply → close),
//     returning the validated reply envelope; RequestLongRead gives the
//     read stage a longer budget.
//   - SendOnce (once.go): hand an envelope over exactly once and wait for
//     the answer on the same connection up to a deadline, with failures
//     that say whether the agent certainly lacks the envelope
//     (NotSentError / IsNotSent) or may have it (ErrNoAnswer). It returns
//     the ack envelope as it came: the kernel defines no ack payload, so
//     its keys are decoded by the receiver's api package (the agent's
//     api.AckFromReply). RequestOnce is the same hand-over returning the
//     reply whatever its kind.
//   - ReadEnvelopeLine (envelope.go): the NDJSON line reader, with a
//     caller-supplied byte cap.
//   - ErrAgentUnreachable / ErrTransport / ErrAgentRejected / ErrProtocol /
//     ErrEnvelopeLineTooLong: stable error sentinels callers map to their
//     own exit codes or response semantics.
//
// Agent name → socket/home resolution lives in agentaddr (Send
// consults it for its EACCES / timeout classifiers). Not here: exit-code
// policy (callers map the typed errors via errors.Is / errors.As), timeout
// policy beyond the per-stage ceilings in send.go (a ctx deadline can only
// shorten them; RequestLongRead and SendOnce take their own
// read duration or deadline), and the envelope schema (envelope).
package agentclient
