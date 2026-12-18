package agentclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// shortTempSock mirrors agentctl's pattern for AF_UNIX paths:
// macOS sun_path caps at 104 chars, default t.TempDir() under
// /var/folders is too tight on CI runners, so anchor under /tmp.
func shortTempSock(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "agentclient-send-*")
	if err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "agent.sock")
}

// fakeAgent listens on a unix socket and serves a single envelope
// according to the configured replyFn. Returns the socket path
// and a stop function. Each connection is one-shot.
type fakeAgent struct {
	t        *testing.T
	listener net.Listener
	replyFn  func(req envelope.Envelope) envelope.Envelope
	wg       sync.WaitGroup
}

func startFakeAgent(t *testing.T, replyFn func(req envelope.Envelope) envelope.Envelope) (string, func()) {
	t.Helper()
	sock := shortTempSock(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	fa := &fakeAgent{t: t, listener: l, replyFn: replyFn}
	fa.wg.Add(1)
	go fa.serve()
	return sock, func() {
		_ = l.Close()
		fa.wg.Wait()
	}
}

func (fa *fakeAgent) serve() {
	defer fa.wg.Done()
	for {
		conn, err := fa.listener.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer c.Close()
			line, err := bufio.NewReader(c).ReadString('\n')
			if err != nil {
				return
			}
			var req envelope.Envelope
			if err := json.Unmarshal([]byte(strings.TrimSpace(line)), &req); err != nil {
				fa.t.Errorf("fakeAgent: unmarshal req: %v", err)
				return
			}
			resp := fa.replyFn(req)
			body, err := json.Marshal(resp)
			if err != nil {
				fa.t.Errorf("fakeAgent: marshal resp: %v", err)
				return
			}
			body = append(body, '\n')
			_, _ = c.Write(body)
		}(conn)
	}
}

// makeEnvelope builds a message.in envelope for testing.
// sendAck is Request plus "the reply is an ack": the request machinery
// (dial, write, read, reply checks) and the ack check SendOnce uses, on
// a kind that may be asked.
func sendAck(ctx context.Context, addr string, env envelope.Envelope) (envelope.Envelope, error) {
	resp, err := Request(ctx, addr, env)
	if err != nil {
		return resp, err
	}
	return ackReply(resp)
}

// ackBody: an ack payload. The kernel defines none; agentclient hands it
// back as it came, so the tests use one no receiver writes.
const ackBody = `{"stored":"somewhere"}`

func makeEnvelope() envelope.Envelope {
	body, _ := json.Marshal(envelope.MessagePayload{Text: "hi"})
	return envelope.Envelope{
		V:       envelope.SchemaVersion,
		Kind:    envelope.KindMessageLookup,
		ID:      envelope.MustNewULID(),
		Ts:      envelope.NowUTC(),
		Payload: body,
	}
}

// TestRequestAck_HappyPath verifies the per-envelope short-connection
// flow: dial → write → read ack → close, returning the ack envelope with
// its payload as the receiver wrote it.
func TestRequestAck_HappyPath(t *testing.T) {
	sock, stop := startFakeAgent(t, func(req envelope.Envelope) envelope.Envelope {
		return envelope.Envelope{
			V: envelope.SchemaVersion, Kind: envelope.KindAck,
			ID: envelope.MustNewULID(), CorrelationID: req.ID,
			Ts: envelope.NowUTC(), Payload: json.RawMessage(ackBody),
		}
	})
	defer stop()

	got, err := sendAck(context.Background(), sock, makeEnvelope())
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got.Kind != envelope.KindAck || string(got.Payload) != ackBody {
		t.Errorf("got %s %s, want the ack with payload %s", got.Kind, got.Payload, ackBody)
	}
}

// TestRequestAck_AgentReturnsError verifies an `error` envelope from the
// agent surfaces as *AgentRejectedError that errors.Is matches
// ErrAgentRejected, and the original code/message survive on the
// typed wrapper.
func TestRequestAck_AgentReturnsError(t *testing.T) {
	sock, stop := startFakeAgent(t, func(req envelope.Envelope) envelope.Envelope {
		errPayload := envelope.ErrorPayload{
			Code:    envelope.ErrIOError,
			Message: "disk full",
		}
		body, _ := json.Marshal(errPayload)
		return envelope.Envelope{
			V: envelope.SchemaVersion, Kind: envelope.KindError,
			ID: envelope.MustNewULID(), CorrelationID: req.ID,
			Ts: envelope.NowUTC(), Payload: body,
		}
	})
	defer stop()

	_, err := sendAck(context.Background(), sock, makeEnvelope())
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !errors.Is(err, ErrAgentRejected) {
		t.Errorf("err should be ErrAgentRejected, got %v", err)
	}
	var rej *AgentRejectedError
	if !errors.As(err, &rej) {
		t.Fatalf("err should errors.As *AgentRejectedError, got %T", err)
	}
	if rej.Code != envelope.ErrIOError {
		t.Errorf("code = %s, want io_error", rej.Code)
	}
	if rej.Message != "disk full" {
		t.Errorf("message = %q, want %q", rej.Message, "disk full")
	}
}

// TestRequestAck_SocketDoesNotExist verifies stat-before-dial: a missing
// socket file surfaces ErrAgentUnreachable rather than a vague
// network error.
func TestRequestAck_SocketDoesNotExist(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "nope.sock")
	_, err := sendAck(context.Background(), missing, makeEnvelope())
	if !errors.Is(err, ErrAgentUnreachable) {
		t.Fatalf("err = %v, want ErrAgentUnreachable", err)
	}
}

// TestRequestAck_StaleSocket verifies the "ECONNREFUSED on a stat'd path"
// case: file exists but no process listening. agentctl mapped this
// to "not running"; agentclient mirrors with ErrAgentUnreachable.
func TestRequestAck_StaleSocket(t *testing.T) {
	sock := shortTempSock(t)
	// Touch the path without listening on it.
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := sendAck(context.Background(), sock, makeEnvelope())
	if !errors.Is(err, ErrAgentUnreachable) {
		t.Fatalf("err = %v, want ErrAgentUnreachable", err)
	}
}

// TestRequestAck_ProtocolReplyToMismatch verifies a reply whose correlation_id
// doesn't thread back to the request id is rejected as ErrProtocol.
// Without this fence a buggy or crossed-wire fake could publish an
// ack on someone else's envelope.
func TestRequestAck_ProtocolReplyToMismatch(t *testing.T) {
	sock, stop := startFakeAgent(t, func(req envelope.Envelope) envelope.Envelope {
		body := json.RawMessage(ackBody)
		return envelope.Envelope{
			V: envelope.SchemaVersion, Kind: envelope.KindAck,
			ID: envelope.MustNewULID(),
			// Wrong correlation_id.
			CorrelationID: "not-the-original",
			Ts:            envelope.NowUTC(), Payload: body,
		}
	})
	defer stop()

	_, err := sendAck(context.Background(), sock, makeEnvelope())
	if !errors.Is(err, ErrProtocol) {
		t.Fatalf("err = %v, want ErrProtocol", err)
	}
}

// TestRequestAck_ProtocolNotAnAck verifies a valid reply of another kind
// where an ack is due fails as ErrProtocol. What the ack's payload must
// say is the receiver's api (the agent's api.AckFromReply), not checked
// here.
func TestRequestAck_ProtocolNotAnAck(t *testing.T) {
	sock, stop := startFakeAgent(t, func(req envelope.Envelope) envelope.Envelope {
		body, _ := json.Marshal(envelope.PongPayload{Pid: 1})
		return envelope.Envelope{
			V: envelope.SchemaVersion, Kind: envelope.KindPong,
			ID: envelope.MustNewULID(), CorrelationID: req.ID,
			Ts: envelope.NowUTC(), Payload: body,
		}
	})
	defer stop()

	_, err := sendAck(context.Background(), sock, makeEnvelope())
	if !errors.Is(err, ErrProtocol) {
		t.Fatalf("err = %v, want ErrProtocol", err)
	}
}

// TestRequestAck_ContextCancelDuringDial verifies a context that's already
// cancelled aborts before reaching the agent. Even with a working
// socket, the dial should fail because the context is dead.
func TestRequestAck_ContextCancelDuringDial(t *testing.T) {
	sock, stop := startFakeAgent(t, func(req envelope.Envelope) envelope.Envelope {
		body := json.RawMessage(ackBody)
		return envelope.Envelope{
			V: envelope.SchemaVersion, Kind: envelope.KindAck,
			ID: envelope.MustNewULID(), CorrelationID: req.ID,
			Ts: envelope.NowUTC(), Payload: body,
		}
	})
	defer stop()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel before dial

	_, err := sendAck(ctx, sock, makeEnvelope())
	if err == nil {
		t.Fatal("expected error after ctx cancel, got nil")
	}
	// Either ErrTransport (DialContext picked up the cancelled
	// ctx) or ErrAgentUnreachable (race lost to dial succeeding
	// then write failing) — both are valid; what we MUST NOT see
	// is a clean ack.
	if errors.Is(err, ErrAgentRejected) {
		t.Errorf("ctx cancel should not produce an agent ack: %v", err)
	}
}

// TestRequestAck_ReadTimeout verifies a slow agent (no reply) surfaces
// as ErrTransport rather than hanging forever. The fake never replies and
// holds the connection until the test ends, so only the read budget can
// end the read: ErrNoAnswer says it did, and a read without a budget
// never returns (hang reports that).
func TestRequestAck_ReadTimeout(t *testing.T) {
	sock := shortTempSock(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		// Read the request but never reply.
		_, _ = bufio.NewReader(c).ReadString('\n')
		<-hold
		_ = c.Close()
	}()

	// Shorten read budget for a deterministic test.
	prevRead := defaultReadTimeout
	defaultReadTimeout = 200 * time.Millisecond
	defer func() { defaultReadTimeout = prevRead }()

	errc := make(chan error, 1)
	go func() {
		_, err := sendAck(context.Background(), sock, makeEnvelope())
		errc <- err
	}()
	bound := hang.Bound()
	select {
	case err = <-errc:
	case <-time.After(bound):
		hang.Fatal(t, bound, "waiting for Send to give up at its 200ms read budget")
	}
	if !errors.Is(err, ErrTransport) || !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("err = %v, want ErrTransport + ErrNoAnswer (the read budget ended it)", err)
	}
}

// TestRequestAck_UnsupportedReplyVersion verifies an envelope with the
// wrong v field is rejected as ErrProtocol.
func TestRequestAck_UnsupportedReplyVersion(t *testing.T) {
	sock, stop := startFakeAgent(t, func(req envelope.Envelope) envelope.Envelope {
		body := json.RawMessage(ackBody)
		return envelope.Envelope{
			V: 999, Kind: envelope.KindAck, // wrong version
			ID: envelope.MustNewULID(), CorrelationID: req.ID,
			Ts: envelope.NowUTC(), Payload: body,
		}
	})
	defer stop()

	_, err := sendAck(context.Background(), sock, makeEnvelope())
	if !errors.Is(err, ErrProtocol) {
		t.Fatalf("err = %v, want ErrProtocol", err)
	}
}

// longReadServer accepts one connection, reads the request line, then
// does what act says with the connection.
func longReadServer(t *testing.T, act func(net.Conn)) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "lr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	addr := filepath.Join(dir, "s.sock")
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		buf := make([]byte, 4096)
		_, _ = c.Read(buf)
		act(c)
	}()
	return addr
}

func longReadEnv() envelope.Envelope {
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPing, ID: envelope.MustNewULID(), Ts: envelope.NowUTC()}
}

// RequestLongRead (#1958): a server that dies while the client waits
// closes the connection, and the client finds out at once — a transport
// error, not a wait for the full read budget.
func TestRequestLongRead_ServerDiesMidWait_TransportErrorAtOnce(t *testing.T) {
	addr := longReadServer(t, func(c net.Conn) {
		time.Sleep(200 * time.Millisecond)
		_ = c.Close()
	})
	// A client that did not notice the close would wait out the 30 s
	// budget and say ErrNoAnswer; one that noticed says it was closed.
	_, err := RequestLongRead(context.Background(), addr, longReadEnv(), 30*time.Second)
	if !errors.Is(err, ErrTransport) || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("err = %v, want ErrTransport from the closed connection, not ErrNoAnswer from the budget", err)
	}
}

// Cancelling ctx (no deadline involved) ends a waiting read.
func TestRequestLongRead_CancelEndsTheWait(t *testing.T) {
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	addr := longReadServer(t, func(c net.Conn) { <-hold; _ = c.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	// The server holds on past the 30 s budget: a read the cancel did not
	// end runs into the budget and says ErrNoAnswer. (Cancel ends the read
	// by closing the connection; were it done by moving the read deadline,
	// it too would say ErrNoAnswer and this check would have to change.)
	_, err := RequestLongRead(ctx, addr, longReadEnv(), 30*time.Second)
	if err == nil {
		t.Fatal("RequestLongRead returned no error after cancel")
	}
	if errors.Is(err, ErrNoAnswer) {
		t.Fatalf("err = %v: the read ran into its budget, the cancel did not end it", err)
	}
}

// The read budget is the cap: a server that never answers is given up
// on after it, not after the usual 2.5s.
func TestRequestLongRead_BudgetIsTheCap(t *testing.T) {
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	addr := longReadServer(t, func(c net.Conn) { <-hold; _ = c.Close() })
	start := time.Now()
	errc := make(chan error, 1)
	go func() {
		_, err := RequestLongRead(context.Background(), addr, longReadEnv(), 3500*time.Millisecond)
		errc <- err
	}()
	var err error
	bound := hang.Bound()
	select {
	case err = <-errc:
	case <-time.After(bound):
		hang.Fatal(t, bound, "waiting for RequestLongRead to give up at its 3.5s budget")
	}
	// The floor: a deadline never fires early, so a return before 3 s is
	// the usual 2.5 s limit, not this budget. The ceiling is still a clock
	// (a read that outlives its budget but comes back is not a hang): kept
	// wide, far past any stall seen on CI, until the read deadline can be
	// asserted through a seam the way the dial's is.
	if el := time.Since(start); !errors.Is(err, ErrNoAnswer) || el < 3*time.Second || el > 20*time.Second {
		t.Fatalf("err = %v after %s, want ErrNoAnswer at the 3.5s budget", err, el)
	}
}

// A request whose reply does not come before the read budget says
// ErrNoAnswer (with ErrTransport): the console tells an agent that does not
// answer, which a second read would wait on for the whole limit again,
// from one that is gone (#3784). A connection the agent closes is not that.
func TestRequest_NoAnswerIsErrNoAnswer(t *testing.T) {
	hold := make(chan struct{})
	t.Cleanup(func() { close(hold) })
	addr := longReadServer(t, func(c net.Conn) { <-hold; _ = c.Close() })
	_, err := RequestLongRead(context.Background(), addr, longReadEnv(), 100*time.Millisecond)
	if !errors.Is(err, ErrTransport) || !errors.Is(err, ErrNoAnswer) {
		t.Fatalf("err = %v, want ErrTransport and ErrNoAnswer", err)
	}

	gone := longReadServer(t, func(c net.Conn) { _ = c.Close() })
	_, err = RequestLongRead(context.Background(), gone, longReadEnv(), 30*time.Second)
	if !errors.Is(err, ErrTransport) || errors.Is(err, ErrNoAnswer) {
		t.Fatalf("closed connection: err = %v, want ErrTransport without ErrNoAnswer", err)
	}
}
