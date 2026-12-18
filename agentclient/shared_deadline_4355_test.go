package agentclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// #4355 AC-1: writing a request and reading its answer share the caller's
// budget. A request larger than the socket buffers (8 KB on macOS) is only
// taken in as the server reads it; a server that pauses before reading the
// rest must not cut the request in half while the caller is still willing to
// wait for the answer. Before, the write had its own fixed 1 s: the 60 KB
// inbox delivery of the 12-13 release run failed exactly so ("write (32768
// of 60125 bytes written) … i/o timeout").
// The request is 1 MB, past the send buffer on Linux too (about 200 KB for a
// unix socket there; 8 KB on macOS), so it guards on both.
func TestRequestLongRead_BigRequestToAServerThatPausesIsWrittenWhole(t *testing.T) {
	dir, err := os.MkdirTemp("", "sd")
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
	got := make(chan int, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReaderSize(c, 4096)
		if _, err := r.Peek(1); err != nil {
			return
		}
		// sleep-ok: the pause under test — past the 1 s the write used to
		// have, far short of the 30 s the caller gives the call
		time.Sleep(1500 * time.Millisecond)
		line, err := r.ReadBytes('\n')
		if err != nil {
			return
		}
		got <- len(line)
		var req envelope.Envelope
		if json.Unmarshal(line, &req) != nil {
			return
		}
		resp, _ := json.Marshal(envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPong,
			ID: envelope.MustNewULID(), CorrelationID: req.ID, Ts: envelope.NowUTC()})
		_, _ = c.Write(append(resp, '\n'))
	}()

	body, _ := json.Marshal(map[string]string{"text": strings.Repeat("x", 1<<20)})
	env := envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPing, ID: envelope.MustNewULID(), Ts: envelope.NowUTC(), Payload: body}
	resp, err := RequestLongRead(context.Background(), addr, env, 30*time.Second)
	if err != nil {
		t.Fatalf("a 1 MB request to a server that paused 1.5 s before reading the rest: %v", err)
	}
	if resp.Kind != envelope.KindPong {
		t.Fatalf("reply kind %s, want pong", resp.Kind)
	}
	if n := <-got; n < 1<<20 {
		t.Fatalf("the server read a %d-byte request, want the whole 1 MB", n)
	}
}

// #4355 AC-2: a kind the receiver stores (envelope.Kind.Appends) is refused
// by the query calls before anything is dialed — it goes through SendOnce /
// RequestOnce. The address does not exist: a call that dialed would say the
// agent is unreachable instead.
func TestQueryCalls_RefuseAKindThatIsHandedOver(t *testing.T) {
	addr := shortTempSock(t) // nothing listens there
	env := envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindMessageIn, ID: envelope.MustNewULID(), Ts: envelope.NowUTC()}
	calls := map[string]func() error{
		"Request":         func() error { _, err := Request(context.Background(), addr, env); return err },
		"RequestLongRead": func() error { _, err := RequestLongRead(context.Background(), addr, env, time.Second); return err },
	}
	for name, call := range calls {
		err := call()
		if !errors.Is(err, ErrHandOverKind) || !IsNotSent(err) {
			t.Errorf("%s(message.in): err = %v, want ErrHandOverKind, not sent", name, err)
		}
	}
	// a query kind still goes out (and finds nobody there)
	ping := env
	ping.Kind = envelope.KindPing
	if _, err := Request(context.Background(), addr, ping); errors.Is(err, ErrHandOverKind) || !errors.Is(err, ErrAgentUnreachable) {
		t.Errorf("Request(ping): err = %v, want ErrAgentUnreachable", err)
	}
}
