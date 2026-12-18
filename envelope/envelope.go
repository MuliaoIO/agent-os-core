// envelope.go holds the Envelope frame, the Kind enum and the per-kind
// payload structs. The package overview is in doc.go.

package envelope

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MuliaoIO/agent-os-core/ulid"
)

// SchemaVersion is the value of Envelope.V that this build emits and
// accepts. Growth that adds fields does not bump it; only an incompatible
// change does. V=2 is the version that carries correlation_id (the old
// reply_to) and the from/to Address model with unix:// socket URIs. A
// mixed-version deployment fails loudly at the version gate (the V checks
// in transport/dispatch.go and agentclient/send.go) instead of with a
// correlation_id mismatch.
const SchemaVersion = 2

// MaxEnvelopeBytes is the per-line cap for an NDJSON envelope, including the
// trailing '\n'. Longer lines are rejected as malformed.
//
// It is 64 MiB because two payloads need the headroom: agent-to-agent
// message.in tasks may carry large bodies, and dump-context replies carry a
// whole turn's wire payload (system + all messages + tools, base64 images
// included, which the fidelity contract forbids stripping; one turn can hold
// several images at Anthropic's 5 MiB raw per image, about 6.7 MiB on the
// wire). Pure-text contexts (1M tokens ≈ 4–5 MB) sit far below.
//
// It is a CAP, not an allocation size: both read paths (the daemon's
// readLineWithCap in transport/dispatch.go and the client's ReadEnvelopeLine
// in agentclient) grow their buffers lazily from a small fixed I/O
// buffer, so a ping connection does not allocate 64 MiB; only a connection
// that carries a large line pays for it.
const MaxEnvelopeBytes = 64 << 20

// TSFormat is the wire/disk timestamp layout used by Envelope.Ts, Event.Ts and
// Meta.CreatedAt: RFC3339-millisecond UTC. It equals internal/session's
// timeLayout and lives here so callers need not import session for the
// format string.
const TSFormat = "2006-01-02T15:04:05.000Z"

// Kind is what an envelope is: the kernel's sixteen and nothing else
// (KIND-DESIGN S7). Control signals (ping / pong / error) are answered
// synchronously and never enter a turn or write memory. Message data
// (message.in, ack) is turned by dispatch into session events (see
// internal/session). Everything a component answers beyond that is asked
// by name through get / do / follow (ask.go); the names, their args and
// their values belong to the component that answers them (its api
// package), not to this one. .github/ci/import-rules.py keeps this list
// to the kernel's.
type Kind string

const (
	KindPing  Kind = "ping"
	KindPong  Kind = "pong"
	KindError Kind = "error"
	KindAck   Kind = "ack"
	// KindMessageIn is the inbound text-message envelope used by gateways,
	// `agentctl agent send`, sub-agents and a letter to an owner
	// (to user:<owner>). The payload is MessagePayload (github.com/MuliaoIO/agent-os-agent/api/mailbox OwnerLetter
	// for a letter); dispatch turns it into a session `message.in` event
	// (see internal/session).
	KindMessageIn Kind = "message.in"
	// KindMessageLookup asks the receiver whether it stored the message.in
	// sent under one envelope id: the answer to "sent but not confirmed"
	// (`agentctl agent send --check`). The sender can dial the socket but
	// not read the receiver's files, and may have sent into a session it
	// cannot name (owner:<other>), so the receiver looks it up. Payload is
	// MessageLookupPayload. Pure read; answered with
	// KindMessageLookupResult.
	KindMessageLookup Kind = "message.lookup"
	// KindMessageLookupResult is the reply to KindMessageLookup. Payload
	// is MessageLookupResultPayload.
	KindMessageLookupResult Kind = "message.lookup.result"
)

// MessageLookupPayload is the request body for KindMessageLookup.
type MessageLookupPayload struct {
	// EnvelopeID is the id of the message.in envelope that was sent
	// (stored on its row as payload.source_envelope_id).
	EnvelopeID string `json:"envelope_id"`
}

// Minted is when the sender minted EnvelopeID, read from the ULID. An
// envelope_id that is not a ULID is no envelope's id: the receiver
// answers malformed (docs/wire/envelope.samples.json, message_lookup).
func (p MessageLookupPayload) Minted() (time.Time, error) {
	return ulid.Time(p.EnvelopeID)
}

// MessageLookupResultPayload is the reply body for KindMessageLookup.
// Three answers: Found (with the session and event); InFlight — the agent
// has taken the envelope and not yet written, refused or dropped it (a
// slow write, a voice message being transcribed, a message held behind a
// compaction): ask again later; neither — a definite "not stored": no
// session holds a message.in row for it and it is not on its way, so
// sending it again makes one copy. "Cannot tell yet" (a row for it may be
// half-written, the store is unreadable) is an io_error reply, never
// Found=false.
type MessageLookupResultPayload struct {
	Found     bool   `json:"found"`
	InFlight  bool   `json:"in_flight,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	EventID   string `json:"event_id,omitempty"`
}

// MaxAttachmentBytes is the most one message from the owner may carry in
// attachments, all of them together: the console's request cap, mailboxd's
// outbox upload cap and the agent's session.upload cap are all this one
// number. The other direction (an agent's send_attachments, mailboxd's inbox
// uploads) and the Telegram side stay at their own, smaller limits.
const MaxAttachmentBytes int64 = 5 << 30

// Appends reports whether a request of kind k hands the receiver something
// it stores rather than asking it something (#4355). Of the kernel's kinds
// that is message.in alone; a do that stores something says so in its name's
// NameInfo.Appends instead (ask.go).
//
// Such a request is handed over once, and writing it and waiting for the
// "stored" answer share one deadline: agentclient.SendOnce / RequestOnce. An
// answer that comes late almost always means "stored, slowly"; giving up and
// sending again risks a second copy, so a resend first asks (message.lookup)
// and reuses the envelope id. The query calls (agentclient.Request /
// RequestLongRead) refuse it.
func (k Kind) Appends() bool {
	return k == KindMessageIn
}

// IsControl reports whether k is a control-signal kind (synchronously
// answered, no turn, no memory write).
func (k Kind) IsControl() bool {
	switch k {
	case KindPing, KindPong, KindError:
		return true
	default:
		return false
	}
}

// Envelope is the on-wire structure exchanged over the inbound socket.
type Envelope struct {
	V             int    `json:"v"`
	Kind          Kind   `json:"kind"`
	ID            string `json:"id"`
	CorrelationID string `json:"correlation_id,omitempty"`
	Ts            string `json:"ts"`
	// From is the return address of THIS message: the conversation or
	// channel it came from. Who fills it:
	//   - everything the owner sends, from the console or Telegram, comes
	//     from the owner's mailboxd: {socket: the owner's mailbox.sock}, plus
	//     {channel: telegram + chat id} for a Telegram message
	//     (mailbox.BuildMessageEnvelope; the channel is the gateway's,
	//     gateway/inbound.go gatewayReplyAddress) (#4160);
	//   - `agentctl send`: the caller's own agent.sock, else its inbox, else
	//     no socket (agentadmin/send_from.go);
	//   - an agent's message / spawn: {socket: its own agent.sock, session:
	//     the sending conversation} (agent/spawn.go postToTarget);
	//   - an agent's entry in the owner's inbox (owner.inbox.deliver): the
	//     same {socket: its own agent.sock, session: the conversation that
	//     spoke}, which mailboxd keeps on the inbox entry once it has checked
	//     the socket belongs to the connecting account (#4160 AC-6); one
	//     that does not check out is left off and the entry kept
	//     (ownermail's replyAddress).
	// The receiving agent persists it on the message.in row and keeps it on
	// the turn. What reads it: From.Session — a sub-agent's parent bond, the
	// reply-owed check, the cue that tells the model which conversation to
	// `message` back to; From.Channel — the gateway's conversation → chat
	// table, Telegram merge buffering, the reply's shape decisions;
	// From.Program — which program sent it, as it says (Address.Program),
	// for what a reader shows only.
	// From.Socket is not dialed: every socket is resolved from an account
	// name (agentaddr.SocketPath; the owner's inbox by the session's owner,
	// ownermail.MailboxSocketPathForOwner), or is the daemon's own bound
	// path when it sends to itself. On the owner's line the two are one
	// address: the from.socket of a message the owner sent is the inbox the
	// agent answers that owner at. More generally (#4192) the receiving
	// agent refuses any from.socket that is not one of the connecting
	// account's own doors (its inbox, its workflowd, its agent socket) and
	// puts the message's reply address together from that account and
	// from.session / from.run (agent: inboundReplyAddress). So "answer to the
	// from" and "answer the session's owner" agree, and a turn with no
	// incoming message (a cron, a wake-up) still answers by the latter.
	// The socket path itself never enters the LLM context: routing
	// metadata, not conversation (`By` and the reply address the agent
	// derives do).
	From *Address `json:"from,omitempty"`
	// To is where THIS envelope is delivered: the socket it is written to
	// (an agent.sock, an owner's mailbox.sock). Inside the gateway the
	// Telegram sender also builds deliver envelopes whose To.Channel names
	// the chat (gateway/tgsend); those never cross a socket.
	To *Address `json:"to,omitempty"`
	// By is the sender IDENTITY — "who said it" — resolved by the
	// gateway from the [[senders]] index. Distinct from From/To
	// (pure routing): By is the ONLY address-adjacent field that enters
	// the LLM context (rendered as `[from: <display>]`) and decides
	// which session to open (by-owner/<By.ID>). Nil on the CLI path
	// (sender derived from PEERCRED) and on outbound to a channel.
	By *EnvelopeSender `json:"by,omitempty"`
	// There is no per-message `Depth` field: spawn-chain depth is a SESSION
	// property (meta.Depth), not a per-message one. The only place a depth
	// number still crosses the wire is the spawn-create seed
	// (github.com/MuliaoIO/agent-os-agent/api/agent Message.Spawn.Depth), which the receiving daemon lands in the new
	// sub-agent's meta.Depth. Ordinary message traffic carries zero depth.
	Payload json.RawMessage `json:"payload"`
	// FDs is how many file descriptors ride with this envelope (SCM_RIGHTS,
	// at most MaxFDsPerEnvelope). The sender passes them in the same
	// sendmsg as the envelope's first byte; the receiver reads every unix
	// connection with recvmsg, queues the descriptors that arrive, and on
	// decoding an envelope takes this many from the front of the queue.
	// Too few queued, a truncated control message, or descriptors left
	// unclaimed when the connection ends: a protocol error, and the
	// connection is closed (wireconn).
	FDs int `json:"fds,omitempty"`
}

// Address is a from/to routing address: where a message goes or comes back
// to. It is a discriminated union over a socket:
//
//   - Socket — a socket (unix:///abs/path). On To, the socket the envelope
//     is written to; on From, the sender's own socket (an agent's
//     agent.sock, the owner's mailbox.sock) — recorded, but no reader dials
//     it (see Envelope.From).
//   - Channel — an external channel and chat (Telegram + chat id).
//   - Session — an agent conversation (owner + label, or a pinned id), so a
//     delivery-failure notice or a `message` reply lands in the exact
//     originating conversation.
//
// Channel and Session are mutually exclusive: an address is either an
// external-channel endpoint or an agent-conversation endpoint, never both;
// neither set = just the socket. Go has no
// sum type, so the type cannot forbid both being set (struct + optional
// sub-blocks keeps JSON and persistence stable); Validate enforces it. The
// discriminant is "which sub-block is present", with no separate kind tag.
type Address struct {
	Socket  string      `json:"socket,omitempty"`
	Channel *ChannelRef `json:"channel,omitempty"`
	Session *SessionRef `json:"session,omitempty"`
	// Run names one node of a workflow run, on a workflowd socket (#4192).
	Run *RunRef `json:"run,omitempty"`
	// Program is the program that sent this message, in its own word
	// (ProgramWorkflowd, …; a third party's own name). The sender's claim:
	// a receiver records it as said, and never uses it to decide who may
	// do what — who sent it is the kernel-reported account, and where an
	// answer goes is the reply address the receiver works out. It only
	// sorts what a reader shows (US #4381's workflow card). Absent from a
	// program older than the field.
	Program string `json:"program,omitempty"`
}

// The programs of Agent OS that send messages, as they name themselves in
// Address.Program: only the one that connected, never a chain.
const (
	ProgramAgent     = "agent"
	ProgramWorkflowd = "workflowd"
	ProgramMailboxd  = "mailboxd"
	ProgramGateway   = "gateway"
	ProgramAgentctl  = "agentctl"
)

// RunRef is a workflow-node address: which run of the workflowd behind the
// socket, and which node in it. Node is opaque to everything but that
// workflowd.
type RunRef struct {
	Run  string `json:"run"`
	Node string `json:"node"`
}

// Validate enforces the channel/session mutual-exclusion invariant.
//
// Wired into the agent's inbound decode boundary
// (transport.parseAndDispatch → error{malformed}). Construction
// sites set at most one enrichment — a channel message (built by
// mailboxd from the gateway's outbox entry) stamps from.channel +
// to.socket; an agent's message stamps from.session + to.socket; the
// gateway's failure notice stamps from.channel + to.session — so a
// decode-boundary rejection always means a buggy or hostile peer, never a
// legal producer.
func (a *Address) Validate() error {
	if a == nil {
		return nil
	}
	n := 0
	for _, set := range []bool{a.Channel != nil, a.Session != nil, a.Run != nil} {
		if set {
			n++
		}
	}
	if n > 1 {
		return fmt.Errorf("address: channel, session and run are mutually exclusive")
	}
	return nil
}

// EnvelopeSender is the sender identity resolved by the gateway from the
// [[senders]] index (the `By` field).
//
// ID is resolved by the gateway from [[senders]] (channel_id → sender_id)
// and used as by.id for message.in events: the agent trusts the bus and does
// not independently verify the channel_id ↔ sender_id binding.
type EnvelopeSender struct {
	ID      string `json:"id"`      // sender.id from [[senders]]
	Display string `json:"display"` // sender.display or fallback
}

// SessionRef is an agent-conversation return address. It encodes one of two
// forms, mirroring the session-target grammar the dispatcher resolves:
//
//   - LOGICAL (attached sessions): {Owner, Label} → "owner:<Owner>" or
//     "owner:<Owner>/<Label>". It resolves through the by-owner default or
//     named symlink, so a default session FOLLOWS the owner's /new rotation:
//     a reply lands wherever the owner is now looking.
//   - PINNED (detached sessions): {ID} → "session:<ID>". A detached
//     sub-agent or cron session has no by-owner symlink pointing at it, so a
//     logical owner:<id> would drift to the owner's default; the physical id
//     pins the reply to the exact conversation (nested sub-agent reply-back,
//     detached-session failure notice).
//
// Owner is kept even in the pinned form so a consumer that needs the
// session's identity (e.g. the gateway failure notice's By) still has it;
// Target() prefers ID for routing. Call Target() rather than building the
// string by hand, so the logical/pinned choice lives in one place.
type SessionRef struct {
	Owner string `json:"owner,omitempty"`
	Label string `json:"label,omitempty"`
	ID    string `json:"id,omitempty"` // pinned session id (detached); wins over Owner/Label
}

// Target renders the SessionRef as a session-target string that the
// dispatcher's ResolveTargetSessionID understands: "session:<ID>" when
// pinned (detached), else "owner:<Owner>[/Label]". It returns "" for a nil
// ref or one with neither ID nor Owner.
func (r *SessionRef) Target() string {
	if r == nil {
		return ""
	}
	if r.ID != "" {
		return "session:" + r.ID
	}
	if r.Owner == "" {
		return ""
	}
	t := "owner:" + r.Owner
	if r.Label != "" {
		t += "/" + r.Label
	}
	return t
}

// SessionRefFromAddress parses a session's frozen return address
// (session.Meta.Address) back into a SessionRef, the inverse of Target().
// It is the single reader that turns the persisted address into the routing
// struct downstream consumers use (.Target() for the wire form, .Owner for
// the owner segment). Forms:
//   - "session:<id>"        → {ID: id}            (detached, pinned)
//   - "owner:<id>"          → {Owner: id}         (attached default)
//   - "owner:<id>/<label>"  → {Owner: id, Label}  (attached named)
//   - "" (no frozen address) → {} (Target()=="" → no stamp)
//
// The owner/label split cuts on the FIRST '/', the convention
// resolveSendTarget and session.ResolveTargetSessionID use (owner ids never
// contain '/'; labels are validated), so it round-trips Target() exactly.
func SessionRefFromAddress(addr string) *SessionRef {
	if id, ok := strings.CutPrefix(addr, "session:"); ok {
		return &SessionRef{ID: id}
	}
	if rest, ok := strings.CutPrefix(addr, "owner:"); ok {
		owner, label, _ := strings.Cut(rest, "/")
		return &SessionRef{Owner: owner, Label: label}
	}
	return &SessionRef{}
}

// ChannelRef references one external channel + chat. One
// shape shared by inbound provenance, Address.Channel (forward hint),
// and the session-bound channel list — no double-struct drift.
type ChannelRef struct {
	Channel   string `json:"channel"`
	ChannelID string `json:"channel_id"`
}

// MarshalAddress serialises a from/to address into the opaque
// json.RawMessage persisted onto the message.in event. nil in
// ⇒ nil out. Marshal of this tiny struct cannot realistically fail; on
// the impossible error it degrades to nil rather than failing dispatch.
func MarshalAddress(a *Address) json.RawMessage {
	if a == nil {
		return nil
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return nil
	}
	return raw
}

// SocketURI wraps an absolute unix socket path as a unix:// URI. path must
// be absolute (leading '/'), yielding the canonical three-slash form
// unix:///abs/path.
func SocketURI(path string) string {
	return "unix://" + path
}

// SocketPathFromURI extracts the filesystem socket path from a
// unix:// Target URI. The unix:// scheme is a hard contract: a bare
// path (no scheme) is an illegal Target, not a tolerated input — all
// Targets are minted via SocketURI. Non-unix schemes (future tcp://)
// are likewise rejected; this build only dials local unix sockets.
func SocketPathFromURI(uri string) (string, error) {
	if p, ok := strings.CutPrefix(uri, "unix://"); ok {
		return p, nil
	}
	return "", fmt.Errorf("target %q: unsupported socket URI (want unix:///abs/path)", uri)
}

// MessagePayload is the kernel's view of a `message.in` envelope's payload:
// what every door reads in a letter (text, attachments, data) and how it
// is delivered (a letter, or a state). A door adds its own fields after
// these (github.com/MuliaoIO/agent-os-agent/api/agent Message); a reader that knows only these
// ignores the rest.
//
// Text is the message body, UTF-8. Attachments reference files the sender
// staged in the receiver's staging directory (github.com/MuliaoIO/agent-os-agent/api/mailbox/inboxstage).
// Optional fields are omitted on the wire when empty.
type MessagePayload struct {
	Text        string              `json:"text"`
	Attachments []MessageAttachment `json:"attachments,omitempty"`
	// Data is a JSON object the sender attaches next to the text (#4192):
	// carried as the sender's exact bytes — key order and number spelling
	// included — onto the message.in row and into the model's view. Nothing
	// on the way decodes it; the message layer neither reads nor checks
	// what is in it. The sending side (the message tool, the owner's
	// outbox) checks it is an object and within MaxDataBytes.
	Data json.RawMessage `json:"data,omitempty"`
	// Delivery says how the message is delivered: DeliveryLetter (empty
	// on the wire) is a letter — acked, stored, de-duplicated by envelope
	// id; DeliveryState is a state (typing, a draft, the thinking so far):
	// no ack, nothing stored, dropped when it cannot be sent, and the
	// receiver keeps only the latest one per sender and StateKey.
	Delivery Delivery `json:"delivery,omitempty"`
	// StateKey (state only) is what the state is about, inside the
	// sender: a newer state with the same key replaces the older one.
	StateKey string `json:"state_key,omitempty"`
	// State (state only) is the state itself, the whole of it (never a
	// delta), in the shape of the receiver's api.
	State json.RawMessage `json:"state,omitempty"`
	// StateTTLMs (state only): the receiver drops the state when nothing
	// newer for the key comes within this many milliseconds, and drops all
	// of a sender's states when its connection closes.
	StateTTLMs int `json:"state_ttl_ms,omitempty"`
}

// PongPayload is the response body for a successful ping.
type PongPayload struct {
	Pid      int    `json:"pid"`
	UptimeMs int64  `json:"uptime_ms"`
	Seq      uint64 `json:"seq"`
	// OwnerInboxUncertain: replies to the owner's inbox this agent
	// process recorded as uncertain since it started (written, no answer,
	// never written again; internal/agent/owner_inbox_queue.go case 3).
	OwnerInboxUncertain int64 `json:"owner_inbox_uncertain,omitempty"`
	// OwnerInboxWrongDoor: replies to the owner's inbox this agent process
	// did not deliver since it started because another account's process
	// answered on the inbox socket (nothing written; #4192 AC-5).
	OwnerInboxWrongDoor int64 `json:"owner_inbox_wrong_door,omitempty"`
}

// ErrorPayload is the response body when the agent rejects an envelope.
type ErrorPayload struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	// Class says what the asker does about it (ClassOf(Code) when sent);
	// a reader that does not know Code acts on Class (EffectiveClass).
	Class ErrorClass `json:"class,omitempty"`
	// Supported lists the versions the receiver answers, on an
	// unsupported_version answer to a get / do / follow.
	Supported []int `json:"supported,omitempty"`
}

// ErrorCode is the machine-readable error classifier in an error envelope.
type ErrorCode string

const (
	// ErrMalformed — envelope JSON failed to parse, line exceeded
	// MaxEnvelopeBytes, or field-level validation failed.
	ErrMalformed ErrorCode = "malformed"
	// ErrUnknownKind — kind value not implemented in this build.
	ErrUnknownKind ErrorCode = "unknown_kind"
	// ErrUnsupportedVersion — Envelope.V is not SchemaVersion.
	ErrUnsupportedVersion ErrorCode = "unsupported_version"
	// ErrPayloadTooLarge — line length exceeded MaxEnvelopeBytes.
	ErrPayloadTooLarge ErrorCode = "payload_too_large"
	// ErrInternal — handler panic or unexpected runtime error.
	ErrInternal ErrorCode = "internal"
	// ErrIOError means a backing storage operation failed (mkdir / write /
	// fsync). message.in dispatch uses it to distinguish "the envelope was fine
	// but the disk wasn't" from internal logic errors.
	ErrIOError ErrorCode = "io_error"
	// ErrNotFound — what the envelope is addressed to does not exist (no
	// such run, node or account).
	ErrNotFound ErrorCode = "not_found"
	// ErrForbidden — the sender may not do this; e.g. a from.socket that is
	// not the sending account's own socket (#4192 AC-13).
	ErrForbidden ErrorCode = "forbidden"
)

// MaxDataBytes caps MessagePayload.Data / mailbox api OwnerLetter.Data (#4192
// AC-14): a bigger table goes as an attachment.
const MaxDataBytes = 16 * 1024

// HasData reports whether a message carries data: a JSON null (or nothing
// but whitespace) is the same as no data at all, so a message that sent
// "data": null reads exactly like one that sent none (#4192 AC-16).
func HasData(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	return len(t) > 0 && !bytes.Equal(t, []byte("null"))
}

// CheckData says why raw cannot be a message's data (#4192 AC-14), or nil:
// it must be one JSON object of at most MaxDataBytes. Only the shape is
// checked — what is in it is the sender's and the receiver's business.
// Every place that takes data from outside checks it with this (the
// message tool, mailboxd's submit), so the rule and its wording are one.
func CheckData(raw json.RawMessage) error {
	raw = bytes.TrimSpace(raw)
	if !json.Valid(raw) {
		return errors.New("data is not valid JSON")
	}
	if raw[0] != '{' {
		kind := "a number"
		switch raw[0] {
		case '[':
			kind = "an array"
		case '"':
			kind = "a string"
		case 't', 'f':
			kind = "a boolean"
		case 'n':
			kind = "null"
		}
		return fmt.Errorf("data must be a JSON object (got %s)", kind)
	}
	if len(raw) > MaxDataBytes {
		return fmt.Errorf("data is %d bytes, over the %d KB limit; send it as a file in attachments instead", len(raw), MaxDataBytes/1024)
	}
	return nil
}

// errorMessageMaxLen caps the human-readable message field: single line, at
// most 256 chars.
const errorMessageMaxLen = 256

// NewErrorEnvelope builds an `error` envelope, optionally pointing
// correlation_id at the originating request id.  When the originating
// envelope failed to parse to the point where its id is unknowable,
// pass correlationID = "".
func NewErrorEnvelope(correlationID string, code ErrorCode, message string) Envelope {
	if len(message) > errorMessageMaxLen {
		message = message[:errorMessageMaxLen]
	}
	// Strip embedded newlines so a malformed message can't break
	// NDJSON framing on the response side.
	message = strings.ReplaceAll(message, "\n", " ")
	message = strings.ReplaceAll(message, "\r", " ")
	payload, _ := json.Marshal(ErrorPayload{Code: code, Message: message, Class: ClassOf(code)})
	return Envelope{
		V:             SchemaVersion,
		Kind:          KindError,
		ID:            ulid.MustNew(),
		CorrelationID: correlationID,
		Ts:            NowUTC(),
		Payload:       payload,
	}
}

// NowUTC returns RFC3339 UTC at millisecond precision, in the TSFormat
// layout.
func NowUTC() string {
	return time.Now().UTC().Format(TSFormat)
}

// MustNewULID forwards to ulid.MustNew; it is kept so envelope.go
// and control.go read the same way they did before the generator moved out.
func MustNewULID() string { return ulid.MustNew() }
