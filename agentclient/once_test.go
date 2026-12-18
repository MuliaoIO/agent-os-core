package agentclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// SendOnce: one envelope, one connection, one wait. Each failure says
// whether the agent can have the envelope (once.go).

func ackFor(req envelope.Envelope) envelope.Envelope {
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindAck, ID: envelope.MustNewULID(),
		Ts: envelope.NowUTC(), CorrelationID: req.ID, Payload: json.RawMessage(ackBody)}
}

// rawListener: a socket whose connections the test handles itself.
func rawListener(t *testing.T) (string, net.Listener) {
	t.Helper()
	sock := shortTempSock(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return sock, l
}

// holdConn: an agent that accepts one connection and keeps it open, reading
// and answering nothing, until release is called (or the test ends). A sender
// that returns while it holds the connection returned for its own reason (the
// deadline, the cancel), not because the agent went away; accepted is closed
// once the connection is in.
func holdConn(t *testing.T, l net.Listener) (accepted <-chan struct{}, release func()) {
	t.Helper()
	in, out := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release = func() { once.Do(func() { close(out) }) }
	t.Cleanup(release)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		close(in)
		<-out
	}()
	return in, release
}

// hangBound: the `until` of a test whose subject is not the deadline, and the
// hang detector of sendResult. The deadline starts before the envelope is
// encoded and the dial is made, so a short one is run out by a loaded host
// alone and the send ends as "not sent" (#3882): a test whose subject IS the
// deadline makes its own conditions (requestOnConn with writeFree /
// firstByteFree) instead of racing a short `until`.
const hangBound = 30 * time.Second

// sendResult runs SendOnce on its own goroutine and waits for it; the wait is
// only a hang detector (a sender that does not give up at its deadline or its
// cancel), far longer than any deadline used here, never part of what a test asserts.
func sendResult(t *testing.T, release func(), send func() error) (returned time.Time, err error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- send() }()
	select {
	case err = <-done:
		return time.Now(), err
	case <-time.After(hangBound):
		release()
		t.Fatalf("SendOnce still waiting after %s: it did not give up at its deadline or its cancel", hangBound)
		return time.Time{}, nil
	}
}

func TestSendOnce_Answered(t *testing.T) {
	sock, stop := startFakeAgent(t, ackFor)
	defer stop()
	ack, err := SendOnce(context.Background(), sock, makeEnvelope(), time.Now().Add(hangBound))
	if err != nil || string(ack.Payload) != ackBody {
		t.Fatalf("ack %+v err %v", ack, err)
	}
}

// A late answer (past the 2.5 s an ordinary Send waits) arrives on the
// same connection.
func TestSendOnce_LateAnswer_SameConnection(t *testing.T) {
	sock, stop := startFakeAgent(t, func(req envelope.Envelope) envelope.Envelope {
		time.Sleep(3 * time.Second)
		return ackFor(req)
	})
	defer stop()
	if _, err := SendOnce(context.Background(), sock, makeEnvelope(), time.Now().Add(hangBound)); err != nil {
		t.Fatalf("err %v", err)
	}
}

// Row: no socket → not sent.
func TestSendOnce_NoSocket_NotSent(t *testing.T) {
	_, err := SendOnce(context.Background(), shortTempSock(t), makeEnvelope(), time.Now().Add(time.Second))
	if !IsNotSent(err) || !errors.Is(err, ErrAgentUnreachable) {
		t.Fatalf("err %v, want not sent + unreachable", err)
	}
}

// Row: a socket file nobody listens on (connection refused) → not sent.
func TestSendOnce_StaleSocket_NotSent(t *testing.T) {
	sock := shortTempSock(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()
	_, err = SendOnce(context.Background(), sock, makeEnvelope(), time.Now().Add(time.Second))
	if !IsNotSent(err) || !errors.Is(err, ErrAgentUnreachable) {
		t.Fatalf("err %v, want not sent + unreachable", err)
	}
}

// Row: the dial does not complete in its budget → not sent. Made by a
// budget that is already over, not by filling the listen queue: what a
// full queue does differs by platform and version (Linux fails the connect
// at once with EAGAIN, which Go reports as a timeout — measured for #2253;
// macOS 15 refuses at once, macOS 26 completes the connect and the sender
// waits for the answer).
func TestSendOnce_DialNotCompleted_NotSent(t *testing.T) {
	sock, _ := rawListener(t)
	old := defaultDialTimeout
	defaultDialTimeout = -time.Second
	t.Cleanup(func() { defaultDialTimeout = old })
	_, err := SendOnce(context.Background(), sock, makeEnvelope(), time.Now().Add(time.Second))
	if !IsNotSent(err) || errors.Is(err, ErrAgentUnreachable) {
		t.Fatalf("err %v, want not sent (dial timed out, not unreachable)", err)
	}
}

// fakeConn: a net.Conn whose Write is scripted.
type fakeConn struct {
	net.Conn
	n   int
	err error
}

func (c *fakeConn) Write(b []byte) (int, error)        { return c.n, c.err }
func (c *fakeConn) SetWriteDeadline(time.Time) error   { return nil }
func (c *fakeConn) SetReadDeadline(time.Time) error    { return nil }
func (c *fakeConn) Close() error                       { return nil }
func (c *fakeConn) SetDeadline(t time.Time) error      { return nil }
func (c *fakeConn) Read(b []byte) (int, error)         { return 0, errors.New("unused") }
func (c *fakeConn) LocalAddr() net.Addr                { return nil }
func (c *fakeConn) RemoteAddr() net.Addr               { return nil }
func (c *fakeConn) setWrite(n int, err error) net.Conn { c.n, c.err = n, err; return c }

// Row: the write fails before one byte went out → not sent.
func TestWriteOnce_NothingWritten_NotSent(t *testing.T) {
	err := writeOnce(context.Background(), (&fakeConn{}).setWrite(0, syscall.EPIPE), []byte("{}\n"), time.Now().Add(time.Second))
	if !IsNotSent(err) || !errors.Is(err, ErrTransport) {
		t.Fatalf("err %v, want not sent", err)
	}
}

// Row: the write fails after part of the frame went out → NOT "not
// sent": the agent reads a line at EOF even without its newline.
func TestWriteOnce_PartWritten_MayHaveArrived(t *testing.T) {
	buf := []byte(`{"v":2}` + "\n")
	err := writeOnce(context.Background(), (&fakeConn{}).setWrite(len(buf)-1, syscall.EPIPE), buf, time.Now().Add(time.Second))
	if err == nil || IsNotSent(err) || !errors.Is(err, ErrTransport) || !strings.Contains(err.Error(), "of 8 bytes written") {
		t.Fatalf("err %v, want a transport error that is not \"not sent\"", err)
	}
}

// The premise of that row: a reader takes a line whose newline never
// came (ReadEnvelopeLine at EOF).
func TestReadEnvelopeLine_TakesALineWithoutItsNewlineAtEOF(t *testing.T) {
	line, err := ReadEnvelopeLine(strings.NewReader(`{"v":2}`), 1024)
	if err != nil || string(line) != `{"v":2}` {
		t.Fatalf("line %q err %v", line, err)
	}
}

// Row: written, no answer by the deadline → ErrNoAnswer (not "not sent").
// The agent holds the connection and never answers, so what ends the wait can
// only be the deadline; and it must not end before it. The envelope goes out
// whenever the write starts (writeFree): this row is the wait, not the write.
func TestSendOnce_NoAnswerByDeadline(t *testing.T) {
	sock, l := rawListener(t)
	accepted, release := holdConn(t, l)
	conn := dialRaw(t, sock)
	<-accepted
	env := makeEnvelope()
	until := time.Now().Add(400 * time.Millisecond)
	returned, err := sendResult(t, release, func() error {
		_, err := requestOnConn(context.Background(), writeFree{conn}, wire(t, env), env.ID, until)
		return err
	})
	if !errors.Is(err, ErrNoAnswer) || !errors.Is(err, ErrTransport) || IsNotSent(err) {
		t.Fatalf("err %v, want no answer", err)
	}
	if returned.Before(until) {
		t.Fatalf("returned %s before the deadline", until.Sub(returned))
	}
}

// Row: written, the agent closes without answering → a transport error,
// neither "not sent" nor "no answer".
func TestSendOnce_ClosedWithoutAnswer(t *testing.T) {
	sock, l := rawListener(t)
	go func() {
		c, err := l.Accept()
		if err == nil {
			_, _ = bufio.NewReader(c).ReadString('\n')
			_ = c.Close()
		}
	}()
	_, err := SendOnce(context.Background(), sock, makeEnvelope(), time.Now().Add(hangBound))
	if !errors.Is(err, ErrTransport) || errors.Is(err, ErrNoAnswer) || IsNotSent(err) {
		t.Fatalf("err %v", err)
	}
}

// Row: a reply that is not an envelope → ErrProtocol.
func TestSendOnce_ReplyDoesNotParse(t *testing.T) {
	sock, l := rawListener(t)
	go func() {
		c, err := l.Accept()
		if err == nil {
			defer c.Close()
			_, _ = bufio.NewReader(c).ReadString('\n')
			_, _ = c.Write([]byte("not json\n"))
		}
	}()
	_, err := SendOnce(context.Background(), sock, makeEnvelope(), time.Now().Add(hangBound))
	if !errors.Is(err, ErrProtocol) || IsNotSent(err) {
		t.Fatalf("err %v, want protocol", err)
	}
}

// Row: an error envelope → *AgentRejectedError with the agent's code.
func TestSendOnce_AgentErrorReply(t *testing.T) {
	sock, stop := startFakeAgent(t, func(req envelope.Envelope) envelope.Envelope {
		return envelope.NewErrorEnvelope(req.ID, envelope.ErrIOError, "fsync failed")
	})
	defer stop()
	_, err := SendOnce(context.Background(), sock, makeEnvelope(), time.Now().Add(hangBound))
	var rej *AgentRejectedError
	if !errors.As(err, &rej) || rej.Code != envelope.ErrIOError {
		t.Fatalf("err %v", err)
	}
}

// Cancelling ctx ends the wait, and is not "no answer". The agent holds the
// connection and the deadline is an hour off, so only the cancel can end it
// (a cancel that did not would show as the hang detector firing).
func TestSendOnce_CancelEndsTheWait(t *testing.T) {
	sock, l := rawListener(t)
	accepted, release := holdConn(t, l)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-accepted
		cancel()
	}()
	_, err := sendResult(t, release, func() error {
		_, err := SendOnce(ctx, sock, makeEnvelope(), time.Now().Add(time.Hour))
		return err
	})
	if err == nil || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("err %v, want the cancel (not no-answer)", err)
	}
}

// Why the wait is on one connection and giving up does not take the
// envelope back: written, the sender gives up and closes, and an agent
// that accepts only then still reads the whole envelope. Written however
// late the write starts (writeFree): what is tested is what the agent
// finds after the sender left.
func TestSendOnce_GivenUp_AgentStillReadsTheEnvelope(t *testing.T) {
	sock, l := rawListener(t)
	env := makeEnvelope()
	conn := dialRaw(t, sock)
	_, err := requestOnConn(context.Background(), writeFree{conn}, wire(t, env), env.ID, time.Now().Add(200*time.Millisecond))
	if !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("err %v, want no answer", err)
	}
	_ = conn.Close()
	c, err := l.Accept() // the "agent" resumes after the sender left
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	line, err := ReadEnvelopeLine(c, envelope.MaxEnvelopeBytes)
	var got envelope.Envelope
	if err != nil || json.Unmarshal(line, &got) != nil || got.ID != env.ID {
		t.Fatalf("read %q err %v, want the envelope", line, err)
	}
}

// An envelope larger than the socket's send buffer, to an agent that
// does not read for a while (stopped, busy): the write waits for it,
// and the agent gets the whole envelope once and answers. A short write
// budget would cut the frame — the agent drops it, the sender records
// "may have arrived" (macOS's buffer is about 8 KB, so any long message).
func TestSendOnce_LargerThanTheBuffer_AgentReadsLate(t *testing.T) {
	sock, l := rawListener(t)
	text := strings.Repeat("长", 1<<20) // 3 MB: above the send buffer on every platform
	body, _ := json.Marshal(envelope.MessagePayload{Text: text})
	env := makeEnvelope()
	env.Payload = body
	got := make(chan int, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			got <- -1
			return
		}
		defer c.Close()
		time.Sleep(2500 * time.Millisecond) // not reading: the buffer fills
		line, err := ReadEnvelopeLine(c, envelope.MaxEnvelopeBytes)
		var req envelope.Envelope
		if err != nil || json.Unmarshal(line, &req) != nil {
			got <- -1
			return
		}
		var p envelope.MessagePayload
		_ = json.Unmarshal(req.Payload, &p)
		got <- len(p.Text)
		b, _ := json.Marshal(ackFor(req))
		_, _ = c.Write(append(b, '\n'))
	}()
	ack, err := SendOnce(context.Background(), sock, env, time.Now().Add(hangBound))
	if err != nil || string(ack.Payload) != ackBody {
		t.Fatalf("ack %+v err %v, want the answer after the agent read it all", ack, err)
	}
	if n := <-got; n != len(text) {
		t.Fatalf("agent read a text of %d bytes, want %d", n, len(text))
	}
}

// The same large envelope to an agent that never reads it: the deadline
// comes while the write is still waiting. That is "no answer by the
// deadline" (ErrNoAnswer), exactly as if the envelope had gone out in
// full and stayed unanswered — not "the connection ended" — and also cut
// off, with what went out in the text. Part of the frame goes out however
// late the write starts (firstByteFree); the rest meets a real write
// timeout at `until`.
func TestSendOnce_LargerThanTheBuffer_NeverRead_NoAnswer(t *testing.T) {
	sock, l := rawListener(t)
	accepted, release := holdConn(t, l)
	conn := dialRaw(t, sock)
	<-accepted
	env := makeEnvelope()
	env.Payload, _ = json.Marshal(envelope.MessagePayload{Text: strings.Repeat("长", 1<<20)})
	buf := wire(t, env)
	until := time.Now().Add(300 * time.Millisecond)
	returned, err := sendResult(t, release, func() error {
		_, err := requestOnConn(context.Background(), &firstByteFree{Conn: conn}, buf, env.ID, until)
		return err
	})
	if !errors.Is(err, ErrNoAnswer) || !errors.Is(err, ErrTransport) || IsNotSent(err) || !IsCutOff(err) {
		t.Fatalf("err %v, want no answer by the deadline, cut off, not NotSent", err)
	}
	if !strings.Contains(err.Error(), "bytes written by the deadline") {
		t.Fatalf("err = %v; want how much went out", err)
	}
	if returned.Before(until) {
		t.Fatalf("gave up %s before the deadline", until.Sub(returned))
	}
}

// Part of a large envelope written, then the agent closes the
// connection (killed, or it dropped the frame): the connection ended —
// may or may not, not "no answer by the deadline".
func TestSendOnce_LargerThanTheBuffer_ClosedMidWrite_NotNoAnswer(t *testing.T) {
	sock, l := rawListener(t)
	env := makeEnvelope()
	env.Payload, _ = json.Marshal(envelope.MessagePayload{Text: strings.Repeat("长", 1<<20)})
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		// Close once part of the frame has arrived, not after a sleep: a
		// close before the first byte is a write of nothing ("not sent").
		_, _ = c.Read(make([]byte, 1))
		_ = c.Close()
	}()
	_, err := SendOnce(context.Background(), sock, env, time.Now().Add(hangBound))
	if err == nil || errors.Is(err, ErrNoAnswer) || IsNotSent(err) {
		t.Fatalf("err %v, want the connection ending (neither no-answer nor not-sent)", err)
	}
}

// dialRaw: a connection to sock that the test made itself, so a test of
// the hand-over (requestOnConn) starts its deadline after the dial.
func dialRaw(t *testing.T, sock string) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// wire: env as SendOnce puts it on the wire.
func wire(t *testing.T, env envelope.Envelope) []byte {
	t.Helper()
	b, err := encodeEnvelope(env)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// writeFree: a connection whose writes ignore the write deadline, so a
// frame that fits the socket buffer is all written however late the write
// starts. For tests of the wait for the answer, not of the write.
type writeFree struct{ net.Conn }

func (writeFree) SetWriteDeadline(time.Time) error { return nil }

// firstByteFree: the first byte of a write goes out with no deadline and
// the rest under the deadline the sender set. "Part of the frame went out
// before the deadline" then holds by construction, not because the write
// happened to start in time; the rest meets a real write timeout against
// an agent that reads nothing.
type firstByteFree struct {
	net.Conn
	deadline time.Time
}

func (c *firstByteFree) SetWriteDeadline(t time.Time) error { c.deadline = t; return nil }

func (c *firstByteFree) Write(b []byte) (int, error) {
	if err := c.Conn.SetWriteDeadline(time.Time{}); err != nil {
		return 0, err
	}
	n, err := c.Conn.Write(b[:1])
	if err != nil || len(b) == 1 {
		return n, err
	}
	if err := c.Conn.SetWriteDeadline(c.deadline); err != nil {
		return n, err
	}
	m, err := c.Conn.Write(b[1:])
	return n + m, err
}
