// Package ask is the answering side of the three ways of asking (get, do,
// follow): a table of "name → handler" a component fills, which answers
// names from that table, checks the version and who asks, and turns every
// failure into an answer — so no request is ever left hanging. A component
// (the agent, mailboxd) registers its names; the transport hands it every
// get / do / follow / follow.ack / follow.end that arrives.
//
// The kernel knows the three ways of asking and the rules every name
// follows; it knows no name but "names". Design: KIND-DESIGN (S7) 1.1–1.5.
package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/wireconn"
)

// Role is who is asking, by the kernel's "may manage" rule. A name is open
// to its NameInfo.Who and everyone above it.
type Role int

const (
	RolePeer Role = iota
	RoleManager
	RoleOwner
)

func roleOfWho(who string) Role {
	switch who {
	case envelope.WhoOwner:
		return RoleOwner
	case envelope.WhoManager:
		return RoleManager
	}
	return RolePeer
}

// Error is a failure a handler answers with: a code from envelope's table
// and a line for a person. Any other error a handler returns is answered
// as envelope.ErrInternal.
type Error struct {
	Code    envelope.ErrorCode
	Message string
}

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

// Errorf builds an *Error.
func Errorf(code envelope.ErrorCode, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Call is one get / do / follow as its handler sees it.
type Call struct {
	// Env is the request envelope (its ID is the id to de-duplicate a do
	// that appends by, together with the asking account).
	Env  envelope.Envelope
	Name string
	V    int
	Args json.RawMessage
	// Files are the descriptors that came with the request. The handler
	// owns them and closes them.
	Files []*os.File
	Role  Role
}

// DecodeArgs decodes the call's args into v, refusing a field v does not
// have (bad_args): an asker that sends an argument this build does not
// know must hear so, not have it silently ignored.
func (c Call) DecodeArgs(v any) error {
	raw := bytes.TrimSpace(c.Args)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		raw = []byte("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return Errorf(envelope.ErrBadArgs, "%s args: %v", c.Name, err)
	}
	return nil
}

// Answer is what a get or a do answers with: a value (marshalled to JSON;
// a json.RawMessage goes as is) and descriptors to pass alongside.
type Answer struct {
	Value any
	Files []*os.File
}

// GetFunc answers a get.
type GetFunc func(ctx context.Context, c Call) (Answer, error)

// DoFunc carries out a do. A do whose name appends must de-duplicate by
// (asking account, envelope id) and answer message.lookup for it.
type DoFunc func(ctx context.Context, c Call) (Answer, error)

// FollowFunc runs one follow: it sends items on s until it is done (return
// nil: the end is s.End's, or caught_up if it never called End), the ctx
// is cancelled (the reader cancelled or the connection is gone: closed),
// or it fails (an *Error: follow.end{reason:"error"}). It may call
// s.Gap to end with a gap.
type FollowFunc func(ctx context.Context, c Call, f envelope.FollowPayload, s *Stream) error

type entry struct {
	info   envelope.NameInfo
	get    GetFunc
	do     DoFunc
	follow FollowFunc
	onAck  func(ctx context.Context, c Call, cursor string)
}

// Registry is one component's table of names.
type Registry struct {
	mu      sync.RWMutex
	entries map[string]*entry
	roleOf  func(ctx context.Context) Role
	refusal func(ctx context.Context, info envelope.NameInfo) string
	logf    func(format string, args ...any)
	// stallAfter: how long a full window waits before it is logged
	stallAfter time.Duration
}

// defaultStallLog is how long a follow's full window waits for the
// reader's ack before the registry logs it (SetLogf).
const defaultStallLog = 30 * time.Second

// SetLogf sets where the registry says what an operator may need to see:
// a follow whose reader has not acked for stallAfter (0 =
// defaultStallLog) with its window full — which follow, how many items
// wait for an ack and the last one acked — and the reader acking again.
// Unset: nothing is said.
func (r *Registry) SetLogf(fn func(format string, args ...any), stallAfter time.Duration) {
	if stallAfter <= 0 {
		stallAfter = defaultStallLog
	}
	r.mu.Lock()
	r.logf, r.stallAfter = fn, stallAfter
	r.mu.Unlock()
}

func (r *Registry) log(format string, args ...any) {
	r.mu.RLock()
	fn := r.logf
	r.mu.RUnlock()
	if fn != nil {
		fn(format, args...)
	}
}

func (r *Registry) stallLog() time.Duration {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.stallAfter <= 0 {
		return defaultStallLog
	}
	return r.stallAfter
}

// SetRefusal sets what a not_permitted answer says: fn gets the asker's
// context and the name refused, and returns the line a person reads (who
// to ask instead). Unset, or fn returning "": "<name> is open to <who>".
func (r *Registry) SetRefusal(fn func(ctx context.Context, info envelope.NameInfo) string) {
	r.mu.Lock()
	r.refusal = fn
	r.mu.Unlock()
}

// New makes an empty registry; roleOf says who is asking, from the
// request's context (the transport puts the peer's account there).
func New(roleOf func(ctx context.Context) Role) *Registry {
	return &Registry{entries: map[string]*entry{}, roleOf: roleOf}
}

func (r *Registry) add(e *entry) {
	if e.info.Name == "" || e.info.Name == envelope.NameNames {
		panic("ask: bad name " + e.info.Name)
	}
	if len(e.info.V) == 0 {
		panic("ask: " + e.info.Name + " answers no version")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.entries[e.info.Name]; dup {
		panic("ask: " + e.info.Name + " registered twice")
	}
	r.entries[e.info.Name] = e
}

// Get registers a get.
func (r *Registry) Get(info envelope.NameInfo, fn GetFunc) {
	info.How = envelope.HowGet
	info.Appends, info.Lossy, info.Queue = false, false, 0
	r.add(&entry{info: info, get: fn})
}

// Do registers a do. info.Appends must say whether it stores something.
func (r *Registry) Do(info envelope.NameInfo, fn DoFunc) {
	info.How = envelope.HowDo
	info.Lossy, info.Queue = false, 0
	r.add(&entry{info: info, do: fn})
}

// Follow registers a follow. A follow that does not drop (Lossy false)
// must give info.Queue > 0, its window: how many items may be sent ahead
// of the reader's follow.ack (Stream.Item waits while the window is
// full). onAck (may be nil) hears the reader's follow.ack cursors.
func (r *Registry) Follow(info envelope.NameInfo, fn FollowFunc, onAck func(ctx context.Context, c Call, cursor string)) {
	info.How = envelope.HowFollow
	info.Appends = false
	if !info.Lossy && info.Queue <= 0 {
		panic("ask: follow " + info.Name + " does not drop and has no window (Queue)")
	}
	r.add(&entry{info: info, follow: fn, onAck: onAck})
}

// Info returns the line of a registered name.
func (r *Registry) Info(name string) (envelope.NameInfo, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[name]
	if !ok {
		return envelope.NameInfo{}, false
	}
	return e.info, true
}

// Names is the names answer for role: the names open to it.
func (r *Registry) Names(role Role) envelope.NamesValue {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []envelope.NameInfo
	for _, e := range r.entries {
		if role >= roleOfWho(e.info.Who) {
			out = append(out, e.info)
		}
	}
	out = append(out, envelope.NameInfo{Name: envelope.NameNames, How: envelope.HowGet, V: []int{1}, Who: envelope.WhoPeer})
	return envelope.NewNamesValue(out)
}

// All lists every registered line (for a component's golden names list).
func (r *Registry) All() []envelope.NameInfo {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]envelope.NameInfo, 0, len(r.entries))
	for _, e := range r.entries {
		out = append(out, e.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// lookup finds the entry for a request and checks how, who and version, in
// that order: a name not here, or asked the wrong way, is unknown_name; a
// name not open to the asker is not_permitted (names leaves it out of that
// asker's list, but an asker that names it is told why it is refused); a
// version not answered is unsupported_version with the ones that are.
func (r *Registry) lookup(ctx context.Context, role Role, how, name string, v int, id string) (*entry, *envelope.Envelope) {
	r.mu.RLock()
	e, ok := r.entries[name]
	refusal := r.refusal
	r.mu.RUnlock()
	if !ok || e.info.How != how {
		env := envelope.NewErrorEnvelope(id, envelope.ErrUnknownName, fmt.Sprintf("no %s %q here", how, name))
		return nil, &env
	}
	if role < roleOfWho(e.info.Who) {
		msg := ""
		if refusal != nil {
			msg = refusal(ctx, e.info)
		}
		if msg == "" {
			msg = fmt.Sprintf("%s is open to %s", name, e.info.Who)
		}
		env := envelope.NewErrorEnvelope(id, envelope.ErrNotPermitted, msg)
		return nil, &env
	}
	if !e.info.Supports(v) {
		env := envelope.NewUnsupportedVersionEnvelope(id, name, v, e.info.V)
		return nil, &env
	}
	return e, nil
}

func errorAnswer(id string, err error) envelope.Envelope {
	var ae *Error
	if errors.As(err, &ae) {
		return envelope.NewErrorEnvelope(id, ae.Code, ae.Message)
	}
	return envelope.NewErrorEnvelope(id, envelope.ErrInternal, err.Error())
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// reply builds a result envelope answering id.
func reply(kind envelope.Kind, id string, payload any) (envelope.Envelope, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return envelope.Envelope{}, err
	}
	return envelope.Envelope{
		V: envelope.SchemaVersion, Kind: kind, ID: envelope.MustNewULID(),
		CorrelationID: id, Ts: envelope.NowUTC(), Payload: raw,
	}, nil
}

func marshalValue(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	if raw, ok := v.(json.RawMessage); ok {
		return raw, nil
	}
	return json.Marshal(v)
}

// Serve answers one get or do: the answer envelope and the descriptors to
// pass with it (the caller writes them and then closes the files). The
// request's own files are handed to the handler, or closed when the
// request is refused before it.
func (r *Registry) Serve(ctx context.Context, env envelope.Envelope, files []*os.File) (envelope.Envelope, []*os.File) {
	role := r.roleOf(ctx)
	var p envelope.GetPayload // get and do share the shape
	if err := json.Unmarshal(env.Payload, &p); err != nil || p.Name == "" {
		closeFiles(files)
		return envelope.NewErrorEnvelope(env.ID, envelope.ErrMalformed, fmt.Sprintf("%s payload: want {name, v, args}", env.Kind)), nil
	}
	if env.Kind == envelope.KindGet && p.Name == envelope.NameNames {
		closeFiles(files)
		if p.V != 1 {
			return envelope.NewUnsupportedVersionEnvelope(env.ID, p.Name, p.V, []int{1}), nil
		}
		val, _ := json.Marshal(r.Names(role))
		out, _ := reply(envelope.KindGetResult, env.ID, envelope.GetResultPayload{Name: p.Name, V: 1, Value: val})
		return out, nil
	}
	how, resultKind := envelope.HowGet, envelope.KindGetResult
	if env.Kind == envelope.KindDo {
		how, resultKind = envelope.HowDo, envelope.KindDoResult
	} else if env.Kind != envelope.KindGet {
		closeFiles(files)
		return envelope.NewErrorEnvelope(env.ID, envelope.ErrUnknownKind, string(env.Kind)), nil
	}
	e, refusal := r.lookup(ctx, role, how, p.Name, p.V, env.ID)
	if refusal != nil {
		closeFiles(files)
		return *refusal, nil
	}
	call := Call{Env: env, Name: p.Name, V: p.V, Args: p.Args, Files: files, Role: role}
	var ans Answer
	var err error
	func() {
		defer func() {
			if rec := recover(); rec != nil {
				err = fmt.Errorf("%s panicked: %v", p.Name, rec)
				closeFiles(files) // the handler never got to own them
			}
		}()
		if how == envelope.HowGet {
			ans, err = e.get(ctx, call)
		} else {
			ans, err = e.do(ctx, call)
		}
	}()
	if err != nil {
		closeFiles(ans.Files)
		return errorAnswer(env.ID, err), nil
	}
	val, err := marshalValue(ans.Value)
	if err != nil {
		closeFiles(ans.Files)
		return envelope.NewErrorEnvelope(env.ID, envelope.ErrInternal, "marshal answer: "+err.Error()), nil
	}
	var out envelope.Envelope
	if how == envelope.HowGet {
		out, err = reply(resultKind, env.ID, envelope.GetResultPayload{Name: p.Name, V: p.V, Value: val})
	} else {
		out, err = reply(resultKind, env.ID, envelope.DoResultPayload{Name: p.Name, V: p.V, Result: val})
	}
	if err != nil {
		closeFiles(ans.Files)
		return envelope.NewErrorEnvelope(env.ID, envelope.ErrInternal, err.Error()), nil
	}
	return out, ans.Files
}

// Conn is the follows open on one connection. The transport makes one per
// connection that carries an ask, and closes it when the connection ends.
type Conn struct {
	reg *Registry
	w   *wireconn.Writer

	mu      sync.Mutex
	follows map[string]*Stream // by the follow envelope's id
	wg      sync.WaitGroup
	// OnIdle, when set, is called when the last open follow ends (the
	// transport re-arms its idle deadline).
	OnIdle func()
	// gone is closed when the connection ends (Close): ConnGone.
	gone     chan struct{}
	goneOnce sync.Once
	// holds: what answers handed out for later on this connection and
	// is not let go yet (HoldConn); counted as active, like follows
	holds int
}

// NewConn serves follows for r on the connection w writes to.
func (r *Registry) NewConn(w *wireconn.Writer) *Conn {
	return &Conn{reg: r, w: w, follows: map[string]*Stream{}, gone: make(chan struct{})}
}

type connKey struct{}

// ConnGone is closed once the connection a get or do came on has ended;
// nil for a call that came on none. What an answer hands out for the
// asker to use next on the same connection (a file to write, then claim)
// can be let go of then, and not on a timer.
func ConnGone(ctx context.Context) <-chan struct{} {
	if c, _ := ctx.Value(connKey{}).(*Conn); c != nil {
		return c.gone
	}
	return nil
}

// HoldConn keeps the connection a get or do came on active until release
// is called (once; later calls do nothing): while something handed out
// on it waits for the asker's next request — a file being written, to
// be claimed — the connection is not ended for being quiet, as it is not
// while a follow is open. ok=false for a call that came on none.
func HoldConn(ctx context.Context) (release func(), ok bool) {
	c, _ := ctx.Value(connKey{}).(*Conn)
	if c == nil {
		return func() {}, false
	}
	c.mu.Lock()
	c.holds++
	c.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			c.holds--
			idle := len(c.follows) == 0 && c.holds == 0
			onIdle := c.OnIdle
			c.mu.Unlock()
			if idle && onIdle != nil {
				onIdle()
			}
		})
	}, true
}

// Active is how many follows are open, plus what is held (HoldConn).
func (c *Conn) Active() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.follows) + c.holds
}

// Handle takes one ask envelope (env.Kind.IsAsk()) off the connection:
// a get / do is answered under dctx (written here), a follow starts in its
// own goroutine under ctx, a follow.ack / follow.end goes to its follow.
// It returns an error only when writing fails. ctx is the listener's (a
// follow ends at a stop); dctx outlives it by the drain, so a get or do
// taken just before a stop is still answered (the transport's rule for
// every ordinary request).
func (c *Conn) Handle(ctx, dctx context.Context, env envelope.Envelope, files []*os.File) error {
	switch env.Kind {
	case envelope.KindGet, envelope.KindDo:
		out, outFiles := c.reg.Serve(context.WithValue(dctx, connKey{}, c), env, files)
		err := c.w.Write(out, outFiles...)
		closeFiles(outFiles)
		return err
	case envelope.KindFollow:
		return c.startFollow(ctx, env, files)
	case envelope.KindFollowAck:
		closeFiles(files)
		var p envelope.FollowAckPayload
		_ = json.Unmarshal(env.Payload, &p)
		c.mu.Lock()
		s := c.follows[env.CorrelationID]
		c.mu.Unlock()
		if s != nil {
			s.ack(ctx, p.Cursor)
		}
		return nil // a follow.ack has no answer
	case envelope.KindFollowEnd:
		closeFiles(files)
		c.mu.Lock()
		s := c.follows[env.CorrelationID]
		c.mu.Unlock()
		if s != nil {
			s.mu.Lock()
			s.cancelled = true
			s.mu.Unlock()
			s.cancel()
		}
		// A cancel for a follow that is gone (it ended on its own, and
		// its end is on the way): nothing to answer.
		return nil
	}
	closeFiles(files)
	return c.w.Write(envelope.NewErrorEnvelope(env.ID, envelope.ErrUnknownKind, string(env.Kind)))
}

func (c *Conn) startFollow(ctx context.Context, env envelope.Envelope, files []*os.File) error {
	closeFiles(files) // a follow takes no descriptors
	role := c.reg.roleOf(ctx)
	var p envelope.FollowPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil || p.Name == "" {
		return c.w.Write(envelope.NewErrorEnvelope(env.ID, envelope.ErrMalformed, "follow payload: want {name, v, args, from}"))
	}
	e, refusal := c.reg.lookup(ctx, role, envelope.HowFollow, p.Name, p.V, env.ID)
	if refusal != nil {
		return c.w.Write(*refusal)
	}
	fctx, cancel := context.WithCancel(ctx)
	s := &Stream{conn: c, id: env.ID, info: e.info, ctx: fctx, cancel: cancel, entry: e, room: make(chan struct{}, 1)}
	s.call = Call{Env: env, Name: p.Name, V: p.V, Args: p.Args, Role: role}
	c.mu.Lock()
	if _, dup := c.follows[env.ID]; dup {
		c.mu.Unlock()
		cancel()
		return c.w.Write(envelope.NewErrorEnvelope(env.ID, envelope.ErrMalformed, "a follow with this id is already open"))
	}
	c.follows[env.ID] = s
	c.mu.Unlock()
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		defer cancel()
		var err error
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("%s panicked: %v", p.Name, rec)
				}
			}()
			err = e.follow(fctx, s.call, p, s)
		}()
		s.finish(fctx, err)
		c.mu.Lock()
		delete(c.follows, env.ID)
		idle := len(c.follows) == 0 && c.holds == 0
		onIdle := c.OnIdle
		c.mu.Unlock()
		if idle && onIdle != nil {
			onIdle()
		}
	}()
	return nil
}

// Close cancels every open follow and waits for them to end (each sends
// its follow.end{closed} if the connection still takes it).
func (c *Conn) Close() {
	c.goneOnce.Do(func() { close(c.gone) })
	c.mu.Lock()
	for _, s := range c.follows {
		s.cancel()
	}
	c.mu.Unlock()
	c.wg.Wait()
}

// Stream is one open follow, as its FollowFunc sends on it.
type Stream struct {
	conn   *Conn
	id     string
	info   envelope.NameInfo
	entry  *entry
	call   Call
	ctx    context.Context // the follow's: ends when it is cancelled or its connection ends
	cancel context.CancelFunc
	// room is signalled when an ack frees part of a full window
	room chan struct{}

	mu        sync.Mutex
	started   bool
	ended     bool
	cursor    string
	unacked   []string // cursors sent, not yet acked (a follow that does not drop)
	acked     string   // the last cursor the reader acked (or the start)
	cancelled bool
	end       *envelope.FollowEndPayload
	gapNext   bool
}

func (s *Stream) write(kind envelope.Kind, payload any) error {
	env, err := reply(kind, s.id, payload)
	if err != nil {
		return err
	}
	return s.conn.w.Write(env)
}

// OK accepts the follow: start is the cursor it starts from; args are the
// arguments in force (nil: as asked). It must come before the first item;
// Item sends it on its own if the handler did not.
func (s *Stream) OK(start string, args json.RawMessage) error {
	return s.OKValue(start, args, nil)
}

// OKValue is OK with a value in the name's shape: what the provider tells
// the reader about where it starts.
func (s *Stream) OKValue(start string, args json.RawMessage, value any) error {
	raw, err := marshalValue(value)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return nil
	}
	s.started = true
	s.cursor = start
	s.acked = start
	s.mu.Unlock()
	if args == nil {
		args = s.call.Args
	}
	return s.write(envelope.KindFollowOK, envelope.FollowOKPayload{Start: start, V: s.call.V, Lossy: s.info.Lossy, Args: args, Value: raw})
}

// Item sends one item; cursor is the position after it. On a follow that
// drops, call Dropped before it to mark that items were dropped. On a
// follow that does not drop, Queue items sent and not acked is a full
// window: Item waits for the reader's next follow.ack, however long — a
// reader working through what it has is not one to give up on, and the
// socket's buffer is not what holds the provider back. The wait ends with
// the follow (cancelled, its connection gone, the provider stopping):
// Item returns the follow context's error. Nothing is held while it
// waits. A reader that has not acked for a while is logged (where it
// stands), once, and again when it acks (SetLogf).
func (s *Stream) Item(cursor string, item any) error {
	if err := s.OK("", nil); err != nil {
		return err
	}
	raw, err := marshalValue(item)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if !s.info.Lossy && len(s.unacked) >= s.info.Queue {
		s.mu.Unlock()
		if err := s.waitForRoom(); err != nil {
			return err
		}
		s.mu.Lock()
	}
	gap := s.gapNext
	s.gapNext = false
	s.cursor = cursor
	if !s.info.Lossy {
		s.unacked = append(s.unacked, cursor)
	}
	s.mu.Unlock()
	return s.write(envelope.KindFollowItem, envelope.FollowItemPayload{Cursor: cursor, Item: raw, Gap: gap})
}

// Dropped marks the next item of a follow that drops as coming after a gap.
func (s *Stream) Dropped() {
	s.mu.Lock()
	s.gapNext = true
	s.mu.Unlock()
}

// waitForRoom waits until the window has room (an ack) or the follow ends.
func (s *Stream) waitForRoom() error {
	stallLogAfter := s.conn.reg.stallLog()
	stall := time.NewTimer(stallLogAfter)
	defer stall.Stop()
	var logged time.Time
	for {
		s.mu.Lock()
		full := len(s.unacked) >= s.info.Queue
		acked, unacked := s.acked, len(s.unacked)
		s.mu.Unlock()
		if !full {
			if !logged.IsZero() {
				s.conn.reg.log("ask: %s follow %s: the reader acked again (waited %s); going on past %q",
					s.call.Name, s.id, (time.Since(logged) + stallLogAfter).Round(time.Second), acked)
			}
			return nil
		}
		select {
		case <-s.room:
		case <-s.ctx.Done():
			return s.ctx.Err()
		case <-stall.C:
			logged = time.Now()
			s.conn.reg.log("ask: %s follow %s: waiting for the reader for %s: %d item(s) sent and not acked (the window), last acked %q",
				s.call.Name, s.id, stallLogAfter, unacked, acked)
		}
	}
}

// End sets how the follow ends when its FollowFunc returns nil (default:
// caught_up at the last cursor).
func (s *Stream) End(p envelope.FollowEndPayload) {
	s.mu.Lock()
	s.end = &p
	s.mu.Unlock()
}

// Gap ends the follow with a gap: earliest is where the provider can go on
// from, firstID the id of the first item there.
func (s *Stream) Gap(earliest, firstID string) {
	s.End(envelope.FollowEndPayload{Reason: envelope.FollowGap, Earliest: earliest, FirstID: firstID})
}

func (s *Stream) ack(ctx context.Context, cursor string) {
	s.mu.Lock()
	for i, c := range s.unacked {
		if c == cursor {
			s.unacked = s.unacked[i+1:]
			s.acked = cursor
			break
		}
	}
	s.mu.Unlock()
	select {
	case s.room <- struct{}{}:
	default:
	}
	if s.entry.onAck != nil {
		s.entry.onAck(ctx, s.call, cursor)
	}
}

// finish sends the follow's end, always exactly once.
func (s *Stream) finish(ctx context.Context, err error) {
	s.mu.Lock()
	if s.ended {
		s.mu.Unlock()
		return
	}
	s.ended = true
	end := envelope.FollowEndPayload{Reason: envelope.FollowCaughtUp, Cursor: s.cursor}
	switch {
	case err != nil && ctx.Err() == nil:
		var ae *Error
		end = envelope.FollowEndPayload{Reason: envelope.FollowError, Cursor: s.cursor, Code: envelope.ErrInternal, Message: err.Error()}
		if errors.As(err, &ae) {
			end.Code, end.Message = ae.Code, ae.Message
		}
	case s.cancelled || ctx.Err() != nil:
		end = envelope.FollowEndPayload{Reason: envelope.FollowClosed, Cursor: s.cursor}
	case s.end != nil:
		end = *s.end
		if end.Cursor == "" {
			end.Cursor = s.cursor
		}
	}
	started := s.started
	s.mu.Unlock()
	if !started && end.Reason == envelope.FollowError {
		// Refused before it started: an error answer, like a get.
		_ = s.conn.w.Write(envelope.NewErrorEnvelope(s.id, end.Code, end.Message))
		return
	}
	_ = s.write(envelope.KindFollowEnd, end)
}
