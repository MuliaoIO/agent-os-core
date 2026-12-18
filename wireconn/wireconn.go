// Package wireconn reads and writes envelopes on a unix stream connection
// with the file descriptors that ride with them. It is the kernel's one
// reader of such a connection. New code reads envelopes off a unix socket
// only through a Reader.
//
// # The rule for descriptors (KIND-DESIGN 1.5 rule 11)
//
// A sender passes an envelope's descriptors (SCM_RIGHTS) in the same
// sendmsg as the envelope's FIRST byte, and says on the envelope how many
// (Envelope.FDs). The receiver reads with recvmsg, always with room for
// envelope.MaxFDsPerEnvelope descriptors, and queues what arrives; on
// decoding an envelope it takes that many — but only from the read that
// brought the envelope's first byte (Reader: pairing by read).
//
// What makes the queue exact is three properties of unix stream sockets,
// measured on macOS and Linux before this was written and pinned by
// TestKernel_FDArrivalProperties on both:
//
//  1. a descriptor never arrives before the bytes sent ahead of it;
//  2. it arrives no later than the read that returns the first byte of the
//     sendmsg it rode with;
//  3. two segments that both carry descriptors never come in one read (so
//     control room for one envelope's worth is always enough).
//
// Plain bytes may share a read with a descriptor's segment — on macOS the
// bytes after it, on Linux the bytes before it. The pairing does not care
// which: every line that starts in a read with descriptors is read whole,
// and their counts must add up to what that read brought.
//
// A read with no control buffer drops descriptors silently, on both
// platforms — which is why nothing else may Read a unix connection
// directly. These are protocol errors, after which the connection
// is closed and every held descriptor with it, before any line of that
// read is acted on: lines that claim more than their read brought
// (ErrMissingFDs) or fewer (ErrUnclaimedFDs), descriptors that came with
// no line, and a control message the kernel truncated
// (ErrTruncatedControl).
package wireconn

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// The protocol errors a Reader's reads (ReadEnvelope, ReadLine, TakeFDs,
// Close) return, for errors.Is; after one the Reader is poisoned and the
// connection is to be closed.
var (
	// ErrMissingFDs: an envelope claims more descriptors than arrived.
	ErrMissingFDs = errors.New("wireconn: envelope claims descriptors that did not arrive")
	// ErrTruncatedControl: the kernel truncated a control message (more
	// descriptors in one sendmsg than any envelope may carry).
	ErrTruncatedControl = errors.New("wireconn: control message truncated")
	// ErrUnclaimedFDs: descriptors arrived that no envelope claimed.
	ErrUnclaimedFDs = errors.New("wireconn: descriptors arrived that no envelope claimed")
	// ErrTooManyFDs: an envelope claims more than envelope.MaxFDsPerEnvelope.
	ErrTooManyFDs = fmt.Errorf("wireconn: an envelope carries at most %d descriptors", envelope.MaxFDsPerEnvelope)
	// ErrLineTooLong: a line exceeded the reader's cap.
	ErrLineTooLong = errors.New("wireconn: ndjson line exceeds cap")
)

// readChunk is the size of one recvmsg. Not tied to the line cap: a line
// grows across reads.
const readChunk = 64 << 10

// fdRead is one read that brought descriptors: the stream range [a, b) it
// returned, and what came with it.
type fdRead struct {
	a, b int64
	fds  []*os.File
}

// span is one line in Reader.buf: [s, e), e at its '\n'.
type span struct{ s, e int }

// ready is a line handed out next, with the descriptors it was given.
type ready struct {
	line  []byte
	files []*os.File
}

// Reader reads NDJSON lines off a connection and keeps the descriptors that
// arrive with them. Not safe for concurrent use: one goroutine reads.
//
// Descriptors are paired by read, not by a running count: a descriptor can
// belong only to a line whose first byte came in the same read (rules 1
// and 2), and an honest sender has at most one line with descriptors per
// read (rule 3). So for a read that brought descriptors, every line that
// starts in it is read in full before any of them is handed out; their
// declared counts (Envelope.FDs) must add up to exactly what the read
// brought, and each takes its own in order. Anything else is a protocol
// error before any of those lines is acted on. (What stays open: one
// sender putting its count on the wrong one of two lines in the same
// read — that mixes up only its own two lines.)
type Reader struct {
	conn  net.Conn
	uc    *net.UnixConn // nil when conn is not a unix socket: no descriptors
	buf   []byte        // read but not yet returned
	chunk []byte        // one recvmsg's worth, reused
	oob   []byte        // its control buffer, reused
	reads []fdRead      // reads with descriptors whose lines are not all out
	ready []ready       // lines of a checked read, in order
	err   error         // sticky read error
	fatal error         // a protocol error: nothing more is returned

	// The split of buf into lines so far (next): complete lines, where the
	// next line starts, and how far its '\n' has been looked for.
	spans       []span
	pos, search int

	// off is the stream offset of buf[0]; total how much was read.
	off, total int64
	// last is what the line handed out last came with, until TakeFDs.
	last      []*os.File
	lastTaken bool
}

// NewReader reads conn. A connection that is not a *net.UnixConn is read
// with plain reads and never yields descriptors.
func NewReader(conn net.Conn) *Reader {
	r := &Reader{conn: conn, lastTaken: true}
	if uc, ok := conn.(*net.UnixConn); ok {
		r.uc = uc
	}
	return r
}

func closeFiles(files []*os.File) {
	for _, f := range files {
		_ = f.Close()
	}
}

// poison makes err the reader's end: every descriptor it holds is closed,
// the bytes read are dropped, and every later call returns err.
func (r *Reader) poison(err error) error {
	if r.fatal == nil {
		r.fatal = err
	}
	for _, rd := range r.reads {
		closeFiles(rd.fds)
	}
	for _, l := range r.ready {
		closeFiles(l.files)
	}
	if !r.lastTaken {
		closeFiles(r.last)
	}
	r.reads, r.ready, r.last, r.lastTaken, r.buf = nil, nil, nil, true, nil
	r.spans, r.pos, r.search = nil, 0, 0
	return r.fatal
}

// fill reads once more from the connection.
func (r *Reader) fill() error {
	if r.fatal != nil {
		return r.fatal
	}
	if r.err != nil {
		return r.err
	}
	if r.chunk == nil {
		r.chunk = make([]byte, readChunk)
		r.oob = make([]byte, syscall.CmsgSpace(4*envelope.MaxFDsPerEnvelope))
	}
	chunk := r.chunk
	var n int
	var err error
	if r.uc != nil {
		var oobn, flags int
		n, oobn, flags, _, err = r.uc.ReadMsgUnix(chunk, r.oob)
		if n < 0 { // a failed recvmsg reports -1
			n = 0
		}
		a := r.total
		r.total += int64(n)
		var perr error
		if oobn > 0 {
			// Parsed even when truncated: what did arrive is in this
			// process now and must be closed.
			var fds []*os.File
			fds, perr = parseRights(r.oob[:oobn])
			if len(fds) > 0 {
				r.reads = append(r.reads, fdRead{a: a, b: r.total, fds: fds})
				if n == 0 {
					perr = errors.Join(perr, ErrUnclaimedFDs) // descriptors with no bytes
				}
			}
		}
		if flags&syscall.MSG_CTRUNC != 0 {
			// Descriptors were lost (or, on Linux, only some delivered):
			// no line read with them can be trusted, the ones complete in
			// this very read included.
			return r.poison(ErrTruncatedControl)
		}
		if perr != nil {
			return r.poison(perr)
		}
		// ReadMsgUnix does not turn a stream's end into io.EOF the way
		// Read does: nothing read, nothing wrong, is the end.
		if n == 0 && oobn == 0 && err == nil {
			err = io.EOF
		}
	} else {
		n, err = r.conn.Read(chunk)
		r.total += int64(n)
	}
	r.buf = append(r.buf, chunk[:n]...)
	if err != nil {
		r.err = err
		if n > 0 && errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	return nil
}

func parseRights(oob []byte) ([]*os.File, error) {
	msgs, err := syscall.ParseSocketControlMessage(oob)
	if err != nil {
		return nil, fmt.Errorf("wireconn: parse control message: %w", err)
	}
	var out []*os.File
	for i := range msgs {
		fds, err := syscall.ParseUnixRights(&msgs[i])
		if err != nil {
			continue // not SCM_RIGHTS (credentials): not ours
		}
		for _, fd := range fds {
			out = append(out, os.NewFile(uintptr(fd), "wireconn"))
		}
	}
	return out, nil
}

// Buffered reports whether bytes are waiting that ReadLine would return
// without touching the connection.
func (r *Reader) Buffered() int { return len(r.buf) + len(r.ready) }

// Peek waits until at least one byte can be returned (the start of the next
// line) without consuming it.
func (r *Reader) Peek() error {
	if r.fatal != nil {
		return r.fatal
	}
	for len(r.buf) == 0 && len(r.ready) == 0 {
		if err := r.fill(); err != nil {
			if r.fatal == nil && len(r.buf) > 0 {
				return nil
			}
			return err
		}
	}
	return nil
}

// fdReadAt is the read with descriptors that holds stream offset at, if any.
func (r *Reader) fdReadAt(at int64) int {
	for k, rd := range r.reads {
		if rd.a <= at && at < rd.b {
			return k
		}
	}
	return -1
}

// declaredFDs is what a line says it carries (0 for a line that is not
// JSON, or says nothing).
func declaredFDs(line []byte) int {
	var probe struct {
		FDs int `json:"fds"`
	}
	if json.Unmarshal(line, &probe) != nil {
		return 0
	}
	return probe.FDs
}

// ReadLine returns the next '\n'-terminated line without the '\n', at most
// limit bytes. A last line without '\n' before EOF is returned as is.
// io.EOF when the connection ended with nothing left. The descriptors the
// line came with are TakeFDs'.
func (r *Reader) ReadLine(limit int) ([]byte, error) {
	if r.fatal != nil {
		return nil, r.fatal
	}
	if !r.lastTaken && len(r.last) > 0 {
		// The previous line's descriptors were never claimed.
		return nil, r.poison(ErrUnclaimedFDs)
	}
	r.last, r.lastTaken = nil, true
	for {
		if len(r.ready) > 0 {
			l := r.ready[0]
			r.ready = r.ready[1:]
			r.last, r.lastTaken = l.files, false
			return l.line, nil
		}
		line, files, ok, err := r.next(limit)
		if err != nil {
			return nil, err
		}
		if ok {
			r.last, r.lastTaken = files, false
			return line, nil
		}
		if err := r.fill(); err != nil {
			if r.fatal != nil {
				return nil, r.fatal
			}
			if errors.Is(err, io.EOF) && len(r.buf) > 0 {
				continue // next takes what is left as the last line
			}
			return nil, err
		}
	}
}

// next takes the next line out of buf if it can: a line whose first byte
// came with no descriptors goes out on its own; the lines that start in a
// read with descriptors go out together, once all are complete and their
// counts add up to what the read brought. ok=false: read more.
func (r *Reader) next(limit int) ([]byte, []*os.File, bool, error) {
	atEOF := r.err != nil && errors.Is(r.err, io.EOF)
	// Split buf into complete lines, up to the first incomplete one. The
	// split is kept between calls (r.spans, r.pos, r.search), so a long
	// line growing over many reads is scanned once.
	for r.pos < len(r.buf) {
		from := max(r.search, r.pos)
		i := bytes.IndexByte(r.buf[from:], '\n')
		if i < 0 {
			r.search = len(r.buf)
			if len(r.buf)-r.pos > limit {
				return nil, nil, false, ErrLineTooLong
			}
			if atEOF {
				r.spans = append(r.spans, span{r.pos, len(r.buf)})
				r.pos = len(r.buf)
			}
			break
		}
		e := from + i
		if e-r.pos > limit {
			return nil, nil, false, ErrLineTooLong
		}
		r.spans = append(r.spans, span{r.pos, e})
		r.pos = e + 1
		// Lines past the first are needed only for a read with
		// descriptors; stop at the first unless that is the case.
		if len(r.spans) == 1 && r.fdReadAt(r.off+int64(r.spans[0].s)) < 0 {
			break
		}
	}
	spans, pos := r.spans, r.pos
	if len(spans) == 0 {
		return nil, nil, false, nil
	}
	take := func(sp span) []byte {
		return append([]byte(nil), r.buf[sp.s:sp.e]...)
	}
	consume := func(upto int) {
		if upto > len(r.buf) {
			upto = len(r.buf)
		}
		r.buf = r.buf[upto:]
		r.off += int64(upto)
		// Re-base the kept split on the new buf[0].
		var kept []span
		for _, sp := range r.spans {
			if sp.s >= upto {
				kept = append(kept, span{sp.s - upto, sp.e - upto})
			}
		}
		r.spans = kept
		r.pos = max(r.pos-upto, 0)
		r.search = max(r.search-upto, 0)
	}
	first := spans[0]
	// A read whose descriptors no line started in (all of it inside one
	// line, or after the last): they belong to no line.
	if len(r.reads) > 0 && r.reads[0].b <= r.off+int64(first.s) {
		return nil, nil, false, r.poison(ErrUnclaimedFDs)
	}
	k := r.fdReadAt(r.off + int64(first.s))
	if k < 0 {
		// Its first byte came with no descriptors: it carries none.
		line := take(first)
		consume(first.e + 1)
		return line, nil, true, nil
	}
	rd := r.reads[k]
	if k != 0 {
		// An earlier read's descriptors were left behind by its lines.
		return nil, nil, false, r.poison(ErrUnclaimedFDs)
	}
	// Every line that starts in rd must be complete before any goes out.
	var batch []span
	for _, sp := range spans {
		if r.off+int64(sp.s) < rd.b {
			batch = append(batch, sp)
		}
	}
	// A line that starts in rd after the last complete one is still
	// coming: wait for it.
	if pos < len(r.buf) && r.off+int64(pos) < rd.b {
		return nil, nil, false, nil
	}
	want := 0
	counts := make([]int, len(batch))
	for i, sp := range batch {
		n := declaredFDs(r.buf[sp.s:sp.e])
		if n < 0 || n > envelope.MaxFDsPerEnvelope {
			return nil, nil, false, r.poison(ErrTooManyFDs)
		}
		counts[i] = n
		want += n
	}
	switch {
	case want > len(rd.fds):
		return nil, nil, false, r.poison(ErrMissingFDs)
	case want < len(rd.fds):
		return nil, nil, false, r.poison(ErrUnclaimedFDs)
	}
	fds := rd.fds
	r.reads = r.reads[1:]
	for i, sp := range batch {
		r.ready = append(r.ready, ready{line: take(sp), files: fds[:counts[i]:counts[i]]})
		fds = fds[counts[i]:]
	}
	consume(batch[len(batch)-1].e + 1)
	l := r.ready[0]
	r.ready = r.ready[1:]
	return l.line, l.files, true, nil
}

// TakeFDs claims the descriptors of the line ReadLine returned last; n is
// what the line declares. The caller owns (and closes) them. n different
// from what the line came with is a protocol error (a line the reader
// counted differently: it is not the line ReadLine returned, or it does
// not decode the same) and poisons the reader: close the connection.
func (r *Reader) TakeFDs(n int) ([]*os.File, error) {
	if r.fatal != nil {
		return nil, r.fatal
	}
	if n < 0 || n > envelope.MaxFDsPerEnvelope {
		return nil, r.poison(ErrTooManyFDs)
	}
	got := r.last
	if r.lastTaken {
		got = nil
	}
	switch {
	case n > len(got):
		return nil, r.poison(ErrMissingFDs)
	case n < len(got):
		return nil, r.poison(ErrUnclaimedFDs)
	}
	r.last, r.lastTaken = nil, true
	if n == 0 {
		return nil, nil
	}
	return got, nil
}

// Close closes every descriptor nobody claimed and reports ErrUnclaimedFDs
// if there were any. It does not close the connection.
func (r *Reader) Close() error {
	held := !r.lastTaken && len(r.last) > 0
	for _, rd := range r.reads {
		held = held || len(rd.fds) > 0
	}
	for _, l := range r.ready {
		held = held || len(l.files) > 0
	}
	if !held {
		return nil
	}
	r.poison(ErrUnclaimedFDs)
	return ErrUnclaimedFDs
}

// ReadEnvelope reads one line, decodes it, and claims its descriptors. A
// line that does not decode returns the raw line and the decode error (the
// caller answers it); descriptor errors are protocol errors.
func (r *Reader) ReadEnvelope(limit int, decode func([]byte, *envelope.Envelope) error) (envelope.Envelope, []*os.File, []byte, error) {
	var env envelope.Envelope
	line, err := r.ReadLine(limit)
	if err != nil {
		return env, nil, nil, err
	}
	if err := decode(line, &env); err != nil {
		// Whatever it meant to carry, nothing may have come with it.
		if _, ferr := r.TakeFDs(0); ferr != nil {
			return env, nil, line, ferr
		}
		return env, nil, line, err
	}
	fds, err := r.TakeFDs(env.FDs)
	return env, fds, line, err
}

// Writer writes envelopes on one connection, one at a time: several
// goroutines (a reply, the items of a follow) may write on the same
// connection, and each envelope goes out whole.
//
// Every write has a deadline (WriteTimeout): a reader that stops reading
// cannot pin the writer, and with it every other answer on the
// connection. A write that fails or runs out closes the connection — a
// half-written line cannot be taken back — and every later Write fails.
type Writer struct {
	mu      sync.Mutex
	conn    net.Conn
	timeout time.Duration
	broken  error
}

// WriteTimeout is the default per-write deadline of a Writer: the same as
// a subscription frame's today (30 s).
const WriteTimeout = 30 * time.Second

// NewWriter writes on conn with WriteTimeout per write.
func NewWriter(conn net.Conn) *Writer { return &Writer{conn: conn, timeout: WriteTimeout} }

// NewWriterTimeout writes on conn with d per write (0: no deadline).
func NewWriterTimeout(conn net.Conn, d time.Duration) *Writer {
	return &Writer{conn: conn, timeout: d}
}

// Conn is the connection written to (for deadlines).
func (w *Writer) Conn() net.Conn { return w.conn }

// Write writes env as one NDJSON line, with files passed alongside. It
// sets env.FDs to len(files).
func (w *Writer) Write(env envelope.Envelope, files ...*os.File) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.broken != nil {
		return w.broken
	}
	if w.timeout > 0 {
		_ = w.conn.SetWriteDeadline(time.Now().Add(w.timeout))
	}
	err := WriteEnvelope(w.conn, env, files...)
	if err != nil {
		w.broken = err
		_ = w.conn.Close()
		return err
	}
	if w.timeout > 0 {
		// Leave no deadline behind for whoever writes on conn next.
		_ = w.conn.SetWriteDeadline(time.Time{})
	}
	return nil
}

// Line marshals env into its NDJSON line ('\n' included).
func Line(env envelope.Envelope) ([]byte, error) {
	buf, err := json.Marshal(env)
	if err != nil {
		return nil, fmt.Errorf("marshal envelope: %w", err)
	}
	return append(buf, '\n'), nil
}

// WriteEnvelope writes env with its descriptors on conn: the descriptors in
// the same sendmsg as the line's first byte, the rest of the line after.
// It sets env.FDs to len(files). Not locked: one writer per connection, or
// use a Writer.
func WriteEnvelope(conn net.Conn, env envelope.Envelope, files ...*os.File) error {
	if len(files) > envelope.MaxFDsPerEnvelope {
		return ErrTooManyFDs
	}
	env.FDs = len(files)
	line, err := Line(env)
	if err != nil {
		return err
	}
	return WriteLine(conn, line, files...)
}

// WriteLine writes one already-framed line with descriptors.
func WriteLine(conn net.Conn, line []byte, files ...*os.File) error {
	if len(files) == 0 {
		return writeAll(conn, line)
	}
	uc, ok := conn.(*net.UnixConn)
	if !ok {
		return fmt.Errorf("wireconn: passing descriptors needs a unix socket, got %T", conn)
	}
	fds := make([]int, len(files))
	for i, f := range files {
		fds[i] = int(f.Fd())
	}
	n, _, err := uc.WriteMsgUnix(line, syscall.UnixRights(fds...), nil)
	if err != nil {
		return fmt.Errorf("write envelope with descriptors: %w", err)
	}
	if n < len(line) {
		return writeAll(conn, line[n:])
	}
	return nil
}

func writeAll(conn net.Conn, b []byte) error {
	for len(b) > 0 {
		n, err := conn.Write(b)
		if err != nil {
			return fmt.Errorf("write envelope: %w", err)
		}
		b = b[n:]
	}
	return nil
}
