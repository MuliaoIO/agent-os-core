package transport

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MuliaoIO/agent-os-core/ask"
	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/wireconn"
)

// maxLineCap returns the per-envelope line cap, defaulting to
// MaxEnvelopeBytes when unset (a Listener built directly in a test
// without Bind leaves maxLine == 0).
func (l *Listener) maxLineCap() int {
	if l.maxLine <= 0 {
		return envelope.MaxEnvelopeBytes
	}
	return l.maxLine
}

// Listener owns the inbound unix socket: bind, accept loop,
// graceful drain.
type Listener struct {
	// Addr is the bound socket path (resolved via inboundSocketPath).
	Addr string
	// Logger receives access-log lines (one per envelope in/out)
	// and dispatcher diagnostics.  Nil means discard.
	Logger *log.Logger
	// Dispatch handles a parsed envelope and returns a response
	// envelope (or nil + ok=false to signal "no reply").
	Dispatch DispatchFunc

	// readDeadline / idleTimeout — per-connection timeouts.
	//
	// Two distinct windows on the same conn:
	//
	//   - idleTimeout: how long to wait for the NEXT envelope to start
	//     after the previous one finished.  Long-lived gateway conns
	//     (Telegram channel adapter) sit idle here for
	//     minutes between user messages, so this must be generous.
	//   - readDeadline: how long ONE envelope is allowed to take from
	//     first byte to terminating '\n'.  Slow-client guard.
	//
	// Set at Bind time via WithReadDeadline / WithIdleTimeout; defaults
	// 5s / 60s match the production values.
	readDeadline time.Duration
	idleTimeout  time.Duration

	// maxLine is the per-envelope line-length cap enforced by
	// readLineWithCap. Defaults to MaxEnvelopeBytes; overridable via
	// WithMaxLine so oversize-boundary tests can exercise rejection with
	// a tiny cap instead of streaming a full MaxEnvelopeBytes (64 MiB)
	// of junk — which is prohibitively slow under -race.
	maxLine int

	// socketGroup is the OS group to chgrp the runtime dir + socket to.
	// Empty = leave the owner's primary
	// group (legacy behavior / tests). Set via WithSocketGroup; cmd/agent
	// passes config.Socket.ResolvedGroup() (default "agents").
	socketGroup string

	// staleProbe opts into dialing an existing socket file before
	// unlinking it (see BindSocketFile). Default false = the agent's
	// historic behaviour: an existing socket file is assumed stale.
	staleProbe bool

	// userLookup overrides the passwd / NSS lookup senderFromConnWith
	// performs on inbound PEERCRED uids. Nil = os/user.LookupId
	// (production). Test seam (WithUserLookup): integration tests stub
	// the lookup instead of mutating package state, keeping the
	// package free of monkeypatch globals.
	userLookup func(string) (*user.User, error)

	// drainGrace / drainAccept: how a stop ends (Serve). drainAccept is
	// how long the listen queue is emptied after the socket file is
	// removed; drainGrace bounds the whole drain — a request already
	// being answered, or taken from the queue, gets until then to finish
	// and send its answer. Defaults defaultDrainGrace / defaultDrainAccept;
	// withDrainGrace / WithDrainAccept override them (tests).
	drainGrace  time.Duration
	drainAccept time.Duration
	// unlinked: the socket file was removed at the start of a stop.
	// From then on the path may belong to a successor (a new instance,
	// or a mailboxd taking the path over), so nothing here removes it
	// again — not Close, not the listener's own close.
	unlinked atomic.Bool

	// writeTimeout bounds one write on a connection (WithWriteTimeout).
	writeTimeout time.Duration

	// states takes message.in with delivery "state" (WithStates); nil =
	// they go to Dispatch like any message.in.
	states StateHandler

	// ask answers get / do / follow from a component's names (WithAsk);
	// nil = those kinds go to Dispatch like any other.
	ask *ask.Registry

	// firstReqs: the connections whose first request is not taken yet
	// (WithFirstRequests); nil = not tracked.
	firstReqs *firstRequests

	ln net.Listener
	wg sync.WaitGroup
}

// defaultDrainGrace / defaultDrainAccept: see Listener.drainGrace.
// 3 s is far above what recording a message takes (milliseconds) and
// leaves room inside the service managers' stop budget (systemd
// TimeoutStopSec=10s; launchd kills a job without ExitTimeOut about 5 s
// after bootout, #1966) for what the process does after Serve returns.
var (
	defaultDrainGrace  = 3 * time.Second
	defaultDrainAccept = 200 * time.Millisecond
)

// withDrainGrace overrides defaultDrainGrace (tests).
func withDrainGrace(d time.Duration) BindOption {
	return func(l *Listener) { l.drainGrace = d }
}

// WithDrainAccept overrides defaultDrainAccept. Tests only: production
// never passes it. The default 200 ms is how long the listen queue must
// stay empty after the socket file is removed, so a connection queued
// just before the unlink is still accepted and answered rather than cut
// (see Serve). A test rig whose requests are all answered before it stops
// has nothing queued then, and passes a few ms so every stop does not
// wait out the 200 ms.
func WithDrainAccept(d time.Duration) BindOption {
	return func(l *Listener) { l.drainAccept = d }
}

// BindOption customises Listener configuration at Bind time.  See
// WithReadDeadline / WithIdleTimeout.
type BindOption func(*Listener)

// WithUserLookup overrides the passwd / NSS lookup applied to inbound
// PEERCRED uids (default os/user.LookupId). Our daemons never set it;
// tests do, to stand in for the user database.
func WithUserLookup(lookup func(string) (*user.User, error)) BindOption {
	return func(l *Listener) { l.userLookup = lookup }
}

// WithReadDeadline overrides the per-envelope slow-client read
// deadline (the in-frame window: first byte → terminating '\n').
// Default: 5 * time.Second.
func WithReadDeadline(d time.Duration) BindOption {
	return func(l *Listener) { l.readDeadline = d }
}

// WithIdleTimeout overrides the between-envelope idle window (how
// long a conn may sit between frames before the listener closes it).
// Default: 60 * time.Second.
func WithIdleTimeout(d time.Duration) BindOption {
	return func(l *Listener) { l.idleTimeout = d }
}

// WithAsk answers get / do / follow (and the reader's follow.ack /
// follow.end) from reg: the names the component registered there.
func WithAsk(reg *ask.Registry) BindOption {
	return func(l *Listener) { l.ask = reg }
}

// WithWriteTimeout sets how long one write on a connection may take
// (default wireconn.WriteTimeout): a reader that stops reading — of an
// answer or of a follow's items — is cut off after it. A component whose
// readers today get a shorter limit keeps it here.
func WithWriteTimeout(d time.Duration) BindOption {
	return func(l *Listener) { l.writeTimeout = d }
}

// WithMaxLine overrides the per-envelope line-length cap (default
// MaxEnvelopeBytes). Our daemons keep the default; tests use it to let the
// oversize rejection path be exercised with a small cap instead of streaming
// 64 MiB.
func WithMaxLine(n int) BindOption {
	return func(l *Listener) { l.maxLine = n }
}

// WithSocketGroup sets the OS group that owns the runtime dir + bound
// socket. Any process in this group can dial the agent — it is
// the DAC authorization axis for agent↔agent + gateway→agent inbound.
// Empty string leaves the owner's primary group (legacy / test default).
// chgrp is best-effort (see socketprep.go): a missing group warns and
// carries on rather than failing the bind.
func WithSocketGroup(group string) BindOption {
	return func(l *Listener) { l.socketGroup = group }
}

// WithStaleSocketProbe makes Bind DIAL an existing socket file before
// unlinking it: a live listener means another instance already owns the
// path, and Bind fails with ErrSocketInUse instead of stealing it.
//
// Opt-in on purpose. The agent's default stays byte-for-byte what it
// was — assume-stale-and-rebind — because the agent is supervised as a
// singleton per user and a probe would add a dial to every start. The
// second daemon in that same runtime directory (workflowd) turns it on:
// two daemons sharing one directory is exactly the situation where
// "unlink whatever is there" silently hijacks a running process.
func WithStaleSocketProbe() BindOption {
	return func(l *Listener) { l.staleProbe = true }
}

// DispatchFunc is the callback the listener invokes for every parsed
// envelope.  Returning ok=false means "no response on the wire" (used
// for fire-and-forget data kinds in future BLs).
type DispatchFunc func(ctx context.Context, in envelope.Envelope) (out envelope.Envelope, ok bool)

// Bind binds the unix socket at addr at mode 0770 and prepares the
// listener.  Caller must run Serve to enter the accept loop.
//
// Contract:
//   - parent dir is the platform's runtime dir (Linux: /run/user/<uid>/,
//     macOS: /Library/AgentOS/run/<agent>/ — outside the home) —
//     see socket_*.go.
//   - if addr already exists and is a socket, it is unlinked and re-bound
//     (handles "previous instance crashed without cleanup").
//   - if addr exists but is not a socket, Bind fails — refusing to
//     clobber an unrelated file.
//
// Optional BindOption values (WithReadDeadline / WithIdleTimeout) tune
// the per-conn deadline windows; omit them to use defaults.
func Bind(addr string, dispatch DispatchFunc, logger *log.Logger, opts ...BindOption) (*Listener, error) {
	l := &Listener{
		Addr:         addr,
		Logger:       logger,
		Dispatch:     dispatch,
		readDeadline: 5 * time.Second,
		idleTimeout:  60 * time.Second,
		writeTimeout: wireconn.WriteTimeout,
		maxLine:      envelope.MaxEnvelopeBytes,
		drainGrace:   defaultDrainGrace,
		drainAccept:  defaultDrainAccept,
	}
	// Apply options first so socketGroup (and any future perm knob) is
	// known before we touch the filesystem.
	for _, opt := range opts {
		opt(l)
	}

	// Runtime dir: ensure it exists (platform-specific: mkdir on macOS,
	// logind-provided on Linux), then apply the centralized mode+group
	// contract (socketprep.go). Both run every bind so the perms
	// self-heal after logind recycles the dir on Linux.
	dir := filepath.Dir(addr)
	if err := ensureRuntimeDir(dir); err != nil {
		return nil, err
	}
	if err := secureSocketDir(dir, l.socketGroup, logger); err != nil {
		return nil, err
	}
	// Provision the staging inbox dir alongside the
	// socket. Runs every bind so it self-heals after logind
	// recycles /run/user/<uid> on Linux, same as secureSocketDir.
	// Best-effort: a staging failure must not brick the socket bind
	// (text-only inbound never touches staging); it is logged and the
	// agent falls back to no media inbound until the next bind heals it.
	if _, err := secureStagingDir(dir, l.socketGroup, logger); err != nil {
		logWarnf(logger, "inbox staging: provision %s failed (%v); media inbound will fail until healed", filepath.Join(dir, "inbox"), err)
	}
	// Outbound mirror: <runtimeDir>/outbox, where the loop
	// stages outbound attachments for the gateway to READ via the
	// shared `agents` group (the 0770 home is not gateway-traversable).
	// Same self-heal + best-effort contract as the staging inbox dir.
	if _, err := secureOutboxDir(dir, l.socketGroup, logger); err != nil {
		logWarnf(logger, "outbox staging: provision %s failed (%v); media outbound will fail until healed", filepath.Join(dir, "outbox"), err)
	}

	// Socket FILE half: stale-socket handling, listen, mode + group.
	// Shared with the other daemons that bind in this directory
	// (bindfile.go) so there is exactly one implementation of "what do
	// we do about a socket file that is already there".
	ln, err := BindSocketFile(addr, l.socketGroup, l.staleProbe, logger)
	if err != nil {
		return nil, err
	}
	// The socket file is removed by Close or at the start of a stop
	// (Serve) — never again by the listener's own close, by which time
	// the path may be a successor's.
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
	l.ln = ln
	return l, nil
}

// Serve runs the accept loop until ctx is cancelled or the underlying
// listener is closed.  Each connection is handled in its own goroutine
// (goroutine-per-conn).
//
// A stop (ctx cancelled) drains instead of dropping (so the sender never
// has to re-deliver blindly). A sender cannot tell "my request sat in the
// listen queue and was thrown away" from "it was read and acted on, the
// answer was lost" — both are EOF on macOS — so it would have to record
// the request as maybe-received. In three steps:
//
//  1. The socket file is removed: from now on a dial finds no socket,
//     which a sender knows means "not delivered".
//  2. The listen queue is emptied (accept until it has been empty for
//     drainAccept): requests already queued are taken and answered.
//  3. The listener is closed, and Serve returns once every handler has.
//
// A request being answered — taken before the stop, or from the queue —
// may finish within drainGrace; an idle connection (between requests,
// or a stream: session.subscribe) is closed at once, as before.
func (l *Listener) Serve(ctx context.Context) error {
	// dctx: what an answer in progress runs under; it outlives ctx by
	// drainGrace.
	dctx, cancelDrain := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelDrain()
	stopping := make(chan struct{})
	go func() {
		<-ctx.Done()
		if l.unlinked.CompareAndSwap(false, true) {
			_ = os.Remove(l.Addr)
		}
		time.AfterFunc(l.drainGrace, cancelDrain)
		if ul, ok := l.ln.(*net.UnixListener); ok {
			_ = ul.SetDeadline(time.Now().Add(l.drainAccept))
		} else {
			_ = l.ln.Close()
		}
		close(stopping)
	}()

	for {
		conn, err := l.ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				<-stoppingOrNow(ctx, stopping)
				_ = l.ln.Close()
				// Wait for outstanding handlers to finish — drain.
				l.wg.Wait()
				return nil
			}
			l.logf("accept error: %v", err)
			continue
		}
		queued := ctx.Err() != nil
		if queued {
			// taken from the queue during the drain: keep emptying it
			if ul, ok := l.ln.(*net.UnixListener); ok {
				_ = ul.SetDeadline(time.Now().Add(l.drainAccept))
			}
		}
		var tk *firstTicket
		if l.firstReqs != nil {
			tk = l.firstReqs.enter() // here, in accept order
		}
		l.wg.Add(1)
		go func(c net.Conn) {
			defer l.wg.Done()
			defer tk.take()
			l.handleConn(withFirstTicket(ctx, tk), withFirstTicket(dctx, tk), c, queued)
		}(conn)
	}
}

// stoppingOrNow: the drain set-up has run (when the stop came from
// ctx), or at once (the listener was closed directly).
func stoppingOrNow(ctx context.Context, stopping chan struct{}) <-chan struct{} {
	if ctx.Err() != nil {
		return stopping
	}
	now := make(chan struct{})
	close(now)
	return now
}

// Close closes the listener immediately and removes the socket file.
// Outstanding handlers are NOT awaited (use Serve's ctx-cancel +
// return for graceful drain instead).
func (l *Listener) Close() error {
	err := l.ln.Close()
	if l.unlinked.CompareAndSwap(false, true) {
		_ = os.Remove(l.Addr)
	}
	return err
}

// handleConn pumps NDJSON envelopes off conn until it closes, times
// out, or ctx is cancelled.  Per-frame parsing + dispatch lives in
// dispatch.go.
//
// One wireconn.Reader is held for the whole connection so trailing bytes
// of frame N+1 already read with frame N's '\n' — and the descriptors
// that came with them — aren't lost between dispatch calls.
//
// Two deadline windows are layered on the conn:
//
//  1. Idle: starting state and between frames.  Set right before we
//     wait for the next byte; expires after l.idleTimeout (default 60s).
//  2. In-frame: once the first byte of a frame has been read, the
//     deadline tightens to l.readDeadline (default 5s) so a slow client
//     can't pin a goroutine mid-envelope.
//
// Peek is the boundary: if bytes are already buffered (frame N+1
// arrived in frame N's read syscall), Peek doesn't trigger an
// underlying read so the deadline doesn't matter; if bytes are NOT
// buffered, Peek blocks under the idle deadline.
// ctx is the listener's (cancelled at a stop); dctx outlives it by the
// drain (Serve). queued: taken from the listen queue during the drain —
// its first request is answered before the connection is closed.
func (l *Listener) handleConn(ctx, dctx context.Context, conn net.Conn, queued bool) {
	defer conn.Close()

	// PEERCRED: derive sender from the kernel's record of who
	// connect()ed.  AF_UNIX only — net.Listen("unix", ...) returns
	// *net.UnixConn so the type assertion is safe in production.
	// Tests that drive the dispatcher directly (dispatch_test.go)
	// stamp ctx themselves and skip this path.
	//
	// PEERCRED / getpwuid failure is fatal for the
	// conn — we close without serving any envelope, so the peer
	// gets a clean EOF rather than a stale ping/pong over an
	// unauthenticated channel.  control.go's ping handler doesn't
	// need sender today, but holding the line is cheaper than
	// reasoning about which kinds are allowed without sender ctx
	// later.
	if uc, ok := conn.(*net.UnixConn); ok {
		lookup := l.userLookup
		if lookup == nil {
			lookup = user.LookupId
		}
		sender, err := senderFromConnWith(uc, lookup)
		if err != nil {
			l.logf("reject conn: peercred: %v", err)
			return
		}
		ctx = WithSender(ctx, sender)
		dctx = WithSender(dctx, sender)
	}

	// Close the conn when ctx is cancelled so any pending read OR
	// write unblocks immediately and the handler returns.  Closing
	// (rather than just setting a past read deadline) guarantees the
	// per-iteration SetReadDeadline calls below can't accidentally
	// extend the deadline past a cancellation.  Tied to handleConn's
	// lifetime via done so we don't leak this goroutine.
	//
	// At a stop, a request whose bytes have started to arrive (or a
	// queued connection's first one) is answered first: the close waits
	// until that answer is written, or until the drain ends.
	done := make(chan struct{})
	defer close(done)
	var answering atomic.Bool
	id := nextConnID.Add(1)
	ctx, dctx = withConnID(ctx, id), withConnID(dctx, id)
	answering.Store(queued)
	answered := make(chan struct{}, 1)
	go func() {
		select {
		case <-ctx.Done():
		case <-done:
			return
		}
		for answering.Load() {
			select {
			case <-answered:
			case <-dctx.Done():
				_ = conn.Close()
				return
			case <-done:
				return
			}
		}
		_ = conn.Close()
	}()

	// One reader for the whole connection: it reads with recvmsg and
	// queues the descriptors that arrive, so nothing is lost between
	// frames (wireconn). Its I/O chunk is fixed and decoupled from the
	// line cap (#1042): a line grows across reads.
	reader := wireconn.NewReader(conn)
	w := wireconn.NewWriterTimeout(conn, l.writeTimeout)
	defer func() {
		if err := reader.Close(); err != nil {
			l.logf("conn closed with a protocol error: %v", err)
		}
	}()
	var ac *ask.Conn
	var deadlineMu sync.Mutex
	if l.ask != nil {
		ac = l.ask.NewConn(w)
		// While a follow is open the reader may say nothing for a long
		// time; the idle window starts again when the last one ends. The
		// lock keeps that re-arm and the loop's own setting in order.
		ac.OnIdle = func() {
			deadlineMu.Lock()
			_ = conn.SetReadDeadline(time.Now().Add(l.idleTimeout))
			deadlineMu.Unlock()
		}
		defer ac.Close()
	}
	var stateConn bool
	defer func() {
		if stateConn {
			l.states.ConnClosed(ctx)
		}
	}()
	for {
		// (1) Idle window: wait for the NEXT envelope to start. No
		//     limit while follows are open on this connection, nor on a
		//     sender's state connection.
		deadlineMu.Lock()
		idle := time.Now().Add(l.idleTimeout)
		if (ac != nil && ac.Active() > 0) || stateConn {
			idle = time.Time{}
		}
		err := conn.SetReadDeadline(idle)
		deadlineMu.Unlock()
		if err != nil {
			l.logf("set idle deadline: %v", err)
			return
		}
		if err := reader.Peek(); err != nil {
			// EOF / idle timeout / ctx-cancel close — session done.
			return
		}
		answering.Store(true)
		// (2) In-frame window: now that bytes are arriving, the slow-
		//     client guard kicks in for THIS envelope.
		if err := conn.SetReadDeadline(time.Now().Add(l.readDeadline)); err != nil {
			l.logf("set read deadline: %v", err)
			return
		}
		more, isState, err := pumpFrame(ctx, dctx, reader, w, conn, l, ac)
		stateConn = stateConn || isState
		Taken(ctx) // the first request is through, whatever the dispatcher said
		answering.Store(false)
		select {
		case answered <- struct{}{}:
		default:
		}
		if err != nil {
			return
		}
		if !more {
			return
		}
	}
}

func (l *Listener) logf(format string, args ...any) {
	if l.Logger == nil {
		return
	}
	l.Logger.Printf(format, args...)
}
