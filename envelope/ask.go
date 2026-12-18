package envelope

// ask.go — the three ways of asking (get / do / follow), the names a
// component answers to, and the rules every answer follows. This is the
// kernel's half of "one kind per way of asking": the envelope kind says HOW
// something is asked; WHAT is asked is a name in the payload, and names
// belong to the component that answers them (its api package), never to
// this package. Design: KIND-DESIGN (S7), sections 1.1–1.5.
//
//	get     → get.result      take a state or a piece of data, by name
//	do      → do.result       carry out an operation, by name
//	follow  → follow.ok, follow.item…, follow.end
//	          (follow.ack from the reader: "processed up to here";
//	           follow.end from the reader: cancel)
//
// Every request gets an answer: the result, or an error envelope whose
// payload names the code and its class (ErrorPayload). A follow always
// ends with follow.end; a connection that drops without one is a lost
// connection, not an end.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
)

const (
	// KindGet asks for a state or a piece of data by name. Payload GetPayload.
	KindGet Kind = "get"
	// KindGetResult answers KindGet. Payload GetResultPayload.
	KindGetResult Kind = "get.result"
	// KindDo asks the receiver to carry out an operation by name. Payload
	// DoPayload.
	KindDo Kind = "do"
	// KindDoResult answers KindDo. Payload DoResultPayload.
	KindDoResult Kind = "do.result"
	// KindFollow starts reading a stream by name: what is there from the
	// cursor on, then what comes. Payload FollowPayload.
	KindFollow Kind = "follow"
	// KindFollowOK accepts a follow and says what was granted. Payload
	// FollowOKPayload.
	KindFollowOK Kind = "follow.ok"
	// KindFollowItem is one item of a follow. Payload FollowItemPayload.
	KindFollowItem Kind = "follow.item"
	// KindFollowEnd ends a follow. From the provider it is the end (always
	// sent); from the reader it cancels, and the provider answers with its
	// own follow.end{reason:"closed"}. Payload FollowEndPayload.
	KindFollowEnd Kind = "follow.end"
	// KindFollowAck is the reader's "processed up to here" on a stream
	// that does not drop (the consumer's cursor). Payload FollowAckPayload.
	// No answer.
	KindFollowAck Kind = "follow.ack"
)

// KernelKinds returns every kind the kernel defines: the letter (message.in
// and its lookup, ack, error, ping / pong) and the three ways of asking. A
// kind outside this list is not the kernel's; once the move is done (S7f),
// no envelope carries one. Nothing in this repository reads it: it is for
// a third-party program that wants the kernel's kinds as a list (to check
// or route what it reads). Each call returns a fresh copy: the caller may
// change it.
func KernelKinds() []Kind { return slices.Clone(kernelKinds) }

var kernelKinds = []Kind{
	KindMessageIn, KindMessageLookup, KindMessageLookupResult,
	KindAck, KindError, KindPing, KindPong,
	KindGet, KindGetResult,
	KindDo, KindDoResult,
	KindFollow, KindFollowOK, KindFollowItem, KindFollowEnd, KindFollowAck,
}

// IsAsk reports whether k is one of the requests a name registry answers
// (get, do, follow) or one of the reader's follow controls (follow.ack,
// follow.end).
func (k Kind) IsAsk() bool {
	switch k {
	case KindGet, KindDo, KindFollow, KindFollowAck, KindFollowEnd:
		return true
	}
	return false
}

// MaxFDsPerEnvelope caps Envelope.FDs. A receiver reads every unix
// connection with recvmsg and a control buffer room for this many
// descriptors; an envelope that says it carries more is refused
// (ErrMalformed) and the connection closed.
const MaxFDsPerEnvelope = 4

// GetPayload is the body of a get: which name, which version of it (the
// asker picks one inside the range the receiver's names list gives), and
// the arguments.
type GetPayload struct {
	Name string          `json:"name"`
	V    int             `json:"v"`
	Args json.RawMessage `json:"args,omitempty"`
}

// GetResultPayload answers a get. Value's shape is the name's (its
// component's api documents it). A value that comes with bytes (a file,
// an attachment) carries a descriptor on the envelope (Envelope.FDs) and
// describes it in Value as {"fd": FDInfo}.
type GetResultPayload struct {
	Name  string          `json:"name"`
	V     int             `json:"v"`
	Value json.RawMessage `json:"value,omitempty"`
}

// DoPayload is the body of a do. A do that brings bytes in (an upload)
// carries the descriptor on the request envelope (Envelope.FDs).
type DoPayload struct {
	Name string          `json:"name"`
	V    int             `json:"v"`
	Args json.RawMessage `json:"args,omitempty"`
}

// DoResultPayload answers a do.
type DoResultPayload struct {
	Name   string          `json:"name"`
	V      int             `json:"v"`
	Result json.RawMessage `json:"result,omitempty"`
}

// FDInfo describes the bytes behind a descriptor a value carries.
type FDInfo struct {
	Name string `json:"name,omitempty"`
	Mime string `json:"mime,omitempty"`
	Size int64  `json:"size"`
}

// FollowPayload starts a follow.
//
// From is the provider's own resume position, opaque to the reader: what
// it got on the last follow.item (Cursor) or follow.end. Empty = from the
// start. With Limit 0 the follow reads what is there and then keeps
// reading what comes; Limit > 0 with UntilEnd reads at most Limit items up
// to the current end and then ends (reason caught_up).
type FollowPayload struct {
	Name     string          `json:"name"`
	V        int             `json:"v"`
	Args     json.RawMessage `json:"args,omitempty"`
	From     string          `json:"from,omitempty"`
	Limit    int             `json:"limit,omitempty"`
	UntilEnd bool            `json:"until_end,omitempty"`
}

// FollowOKPayload accepts a follow and echoes what the provider granted:
// the version, whether the stream may drop items, the arguments in force,
// and the cursor it starts from. Value, in the name's shape, says what the
// provider tells the reader about the start (e.g. "no position kept for
// you, reading from the end").
type FollowOKPayload struct {
	Start string          `json:"start"`
	V     int             `json:"v"`
	Lossy bool            `json:"lossy,omitempty"`
	Args  json.RawMessage `json:"args,omitempty"`
	Value json.RawMessage `json:"value,omitempty"`
}

// FollowItemPayload is one item. Cursor is the position after this item.
// Gap (only on a stream that may drop) says items were dropped before this
// one. A follow.item never carries a descriptor.
type FollowItemPayload struct {
	Cursor string          `json:"cursor"`
	Item   json.RawMessage `json:"item"`
	Gap    bool            `json:"gap,omitempty"`
}

// Why a follow ended (FollowEndPayload.Reason).
const (
	// FollowCaughtUp: a bounded follow (UntilEnd) reached the end.
	FollowCaughtUp = "caught_up"
	// FollowGap: the provider cannot confirm the stream continues from the
	// cursor given (unknown cursor, rotated away; on a follow that drops,
	// a reader too far behind).
	// Earliest is where it can go on from; FirstID is the id of the first
	// item from there, to page back from (a get, not a follow).
	FollowGap = "gap"
	// FollowClosed: cancelled by the reader, or the provider is stopping.
	FollowClosed = "closed"
	// FollowError: the provider failed; Code says how.
	FollowError = "error"
)

// FollowEndPayload ends a follow (or, from the reader, cancels it).
type FollowEndPayload struct {
	Reason   string    `json:"reason"`
	Cursor   string    `json:"cursor,omitempty"`
	Earliest string    `json:"earliest,omitempty"`
	FirstID  string    `json:"first_id,omitempty"`
	Code     ErrorCode `json:"code,omitempty"`
	Message  string    `json:"message,omitempty"`
}

// FollowAckPayload is the reader's consumer cursor on a stream that does
// not drop. Acking the same cursor twice, or an older one, changes nothing.
type FollowAckPayload struct {
	Cursor string `json:"cursor"`
}

// How a name is asked (NameInfo.How).
const (
	HowGet    = "get"
	HowDo     = "do"
	HowFollow = "follow"
)

// Who may ask a name (NameInfo.Who), by the kernel's "may manage" rule
// (agentowner): the account's owner, an account that manages it, or any
// peer that can reach the socket.
const (
	WhoOwner   = "owner"
	WhoManager = "manager"
	WhoPeer    = "peer"
)

// NameNames is the one name every registry answers: the list of the names
// it answers, filtered by who asks. So "not in names" does not mean "does
// not exist".
const NameNames = "names"

// NameInfo is one line of a names answer.
type NameInfo struct {
	Name string `json:"name"`
	How  string `json:"how"`
	// V lists the versions answered.
	V []int `json:"v"`
	// Who is the narrowest asker the name is open to.
	Who string `json:"who"`
	// Appends (do only): the receiver stores something — hand it over
	// once; to resend, look up first and reuse the envelope id. False: a
	// setting of a value, safe to retry.
	Appends bool `json:"appends,omitempty"`
	// Lossy (follow only): items may be dropped (marked gap); a stream
	// that does not drop takes follow.ack instead.
	Lossy bool `json:"lossy,omitempty"`
	// Queue (follow that does not drop): the window — how many items the
	// provider sends ahead of the reader's follow.ack; with it full, the
	// provider waits for the next ack (the follow ends only when cancelled
	// or its connection ends).
	Queue int `json:"queue,omitempty"`
}

// Clone returns a copy of n that shares no memory with it (V is copied
// too), so a component can hand out its names without letting the caller
// edit them. A field added to NameInfo that holds a slice, map or pointer
// must be copied here; TestNameInfoClone_SharesNothing goes red until it
// is.
func (n NameInfo) Clone() NameInfo {
	n.V = slices.Clone(n.V)
	return n
}

// NamesValue is the value of a get "names".
type NamesValue struct {
	Names []NameInfo `json:"names"`
	// Hash identifies this list, so a reader can cache it.
	Hash string `json:"hash"`
}

// NewNamesValue sorts names by name and computes the hash over them.
func NewNamesValue(names []NameInfo) NamesValue {
	out := append([]NameInfo(nil), names...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	raw, _ := json.Marshal(out)
	sum := sha256.Sum256(raw)
	return NamesValue{Names: out, Hash: hex.EncodeToString(sum[:8])}
}

// Find returns the line for name.
func (v NamesValue) Find(name string) (NameInfo, bool) {
	for _, n := range v.Names {
		if n.Name == name {
			return n, true
		}
	}
	return NameInfo{}, false
}

// Supports reports whether version ver of the name is answered.
func (n NameInfo) Supports(ver int) bool {
	for _, v := range n.V {
		if v == ver {
			return true
		}
	}
	return false
}

// Error codes of the three ways of asking (ErrorPayload.Code), next to the
// envelope-level ones. Every code has a class (ClassOf).
const (
	// ErrUnknownName — the receiver answers no such name (or not to you;
	// names is filtered by who asks).
	ErrUnknownName ErrorCode = "unknown_name"
	// ErrBadArgs — args the name does not take, or values it cannot use.
	ErrBadArgs ErrorCode = "bad_args"
	// ErrNotPermitted — the asker may not ask this name.
	ErrNotPermitted ErrorCode = "not_permitted"
	// ErrUnavailable — cannot answer now (starting, stopping, busy).
	ErrUnavailable ErrorCode = "unavailable"
	// ErrCancelled — the request was cancelled before it was answered.
	ErrCancelled ErrorCode = "cancelled"
	// ErrTimeout — the receiver gave up on its own deadline.
	ErrTimeout ErrorCode = "timeout"
	// ErrNoSpace — not enough room on the receiver's disk for what was
	// asked; retry once space is freed (or with less).
	ErrNoSpace ErrorCode = "no_space"
)

// ErrorClass says what an asker does about an error, so a reader that
// does not know a code still knows what to do.
type ErrorClass string

const (
	// ClassCancel: do not retry.
	ClassCancel ErrorClass = "cancel"
	// ClassModify: retry only with changed arguments.
	ClassModify ErrorClass = "modify"
	// ClassAuth: not permitted.
	ClassAuth ErrorClass = "auth"
	// ClassWait: retry after a while.
	ClassWait ErrorClass = "wait"
)

// errorClasses is the one table of codes and their classes.
var errorClasses = map[ErrorCode]ErrorClass{
	ErrMalformed:          ClassModify,
	ErrUnknownKind:        ClassCancel,
	ErrUnsupportedVersion: ClassModify,
	ErrPayloadTooLarge:    ClassModify,
	ErrInternal:           ClassCancel,
	ErrIOError:            ClassWait,
	ErrNotFound:           ClassCancel,
	ErrForbidden:          ClassAuth,
	ErrUnknownName:        ClassCancel,
	ErrBadArgs:            ClassModify,
	ErrNotPermitted:       ClassAuth,
	ErrUnavailable:        ClassWait,
	ErrCancelled:          ClassCancel,
	ErrTimeout:            ClassWait,
	ErrNoSpace:            ClassWait,
}

// ClassOf is the class of code; a code this build does not know is
// ClassCancel.
func ClassOf(code ErrorCode) ErrorClass {
	if c, ok := errorClasses[code]; ok {
		return c
	}
	return ClassCancel
}

// EffectiveClass is how a reader acts on the error: the class it was sent with,
// else the class of its code, else ClassCancel (a class this build does
// not know is ClassCancel too).
func (p ErrorPayload) EffectiveClass() ErrorClass {
	switch p.Class {
	case ClassCancel, ClassModify, ClassAuth, ClassWait:
		return p.Class
	case "":
		return ClassOf(p.Code)
	}
	return ClassCancel
}

// NewUnsupportedVersionEnvelope answers a get / do / follow whose v the
// receiver does not answer, with the versions it does.
func NewUnsupportedVersionEnvelope(correlationID, name string, asked int, supported []int) Envelope {
	env := NewErrorEnvelope(correlationID, ErrUnsupportedVersion,
		fmt.Sprintf("%s v%d is not answered here", name, asked))
	var p ErrorPayload
	_ = json.Unmarshal(env.Payload, &p)
	p.Supported = append([]int(nil), supported...)
	env.Payload, _ = json.Marshal(p)
	return env
}

// Delivery is how a message.in is delivered (MessagePayload.Delivery).
type Delivery string

const (
	// DeliveryLetter is the default: acked, stored, de-duplicated by
	// envelope id. Written as an absent field.
	DeliveryLetter Delivery = ""
	// DeliveryState is a state: sent on one long connection the sender
	// only writes to (no ack), each write with a short deadline; a write
	// that does not go out is dropped and the sender redials with backoff.
	// When states are throttled the last one always goes out. A reader
	// that comes later gets the current state first.
	DeliveryState Delivery = "state"
)
