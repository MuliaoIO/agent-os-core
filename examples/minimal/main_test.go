package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/ask"
	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
	"github.com/MuliaoIO/agent-os-core/transport"
)

// The example is run as what it is, a program: built once, then exec'd
// against a door the test serves.
var minimalBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "minimal-bin-*")
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkdir temp:", err)
		os.Exit(1)
	}
	minimalBin = filepath.Join(dir, "minimal")
	if out, err := exec.Command("go", "build", "-o", minimalBin, ".").CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build the example: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// shortDir is a fresh directory under /tmp: the AF_UNIX path limit (104
// bytes on macOS) is too short for the per-test temp dirs of CI runners.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "minimal-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// door serves a fake agent door on a real transport listener, as
// agentclient's tests do: names from an ask registry, a pong for a ping
// and an ack for a letter. ackFor says which envelope id the ack names
// (nil: the letter's own). letters gets each letter the door took.
func door(t *testing.T, ackFor func(envelope.Envelope) string) (addr string, letters <-chan envelope.Envelope) {
	t.Helper()
	addr = filepath.Join(shortDir(t), "agent.sock")
	reg := ask.New(func(context.Context) ask.Role { return ask.RolePeer })
	got := make(chan envelope.Envelope, 1)
	dispatch := func(ctx context.Context, in envelope.Envelope) (envelope.Envelope, bool) {
		reply := envelope.Envelope{V: envelope.SchemaVersion, ID: envelope.MustNewULID(), CorrelationID: in.ID, Ts: envelope.NowUTC()}
		switch in.Kind {
		case envelope.KindPing:
			reply.Kind = envelope.KindPong
			reply.Payload, _ = json.Marshal(envelope.PongPayload{Pid: 4242})
		case envelope.KindMessageIn:
			got <- in
			reply.Kind = envelope.KindAck
			reply.Payload = json.RawMessage(`{}`) // the ack's keys are the agent's; the example reads none
			if ackFor != nil {
				reply.CorrelationID = ackFor(in)
			}
		default:
			return envelope.NewErrorEnvelope(in.ID, envelope.ErrUnknownKind, string(in.Kind)), true
		}
		return reply, true
	}
	l, err := transport.Bind(addr, dispatch, nil, transport.WithAsk(reg))
	if err != nil {
		t.Fatalf("bind: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = l.Serve(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		_ = l.Close()
		<-done
	})
	return addr, got
}

func runMinimal(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hang.Bound())
	defer cancel()
	cmd := exec.CommandContext(ctx, minimalBin, args...)
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	if ctx.Err() != nil {
		hang.Fatal(t, hang.Bound(), "the example did not finish; stdout:\n%s\nstderr:\n%s", o.String(), e.String())
	}
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatalf("run the example: %v", err)
	}
	return o.String(), e.String(), cmd.ProcessState.ExitCode()
}

func me(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return u.Username
}

func TestMinimal_PingNamesLetterAndItsAck(t *testing.T) {
	addr, letters := door(t, nil)
	stdout, stderr, code := runMinimal(t, "-agent", me(t), "-door", addr, "-text", "hi")
	if code != 0 {
		t.Fatalf("exit %d, want 0; stdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	var in envelope.Envelope
	select {
	case in = <-letters:
	default:
		t.Fatalf("the door got no letter; stdout:\n%s", stdout)
	}
	if in.From == nil || in.From.Socket != "" || in.From.Session == nil || in.From.Session.ID == "" {
		t.Fatalf("letter from = %+v: want a session mark and no socket", in.From)
	}
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	want := []string{
		"ping: pong from pid 4242",
		"names: 1 (hash ",
		"sent: " + in.ID + " from session:" + in.From.Session.ID,
		fmt.Sprintf("ack: correlation_id %s, from %s (uid %d)", in.ID, me(t), os.Getuid()),
	}
	if len(lines) != len(want) {
		t.Fatalf("stdout has %d lines, want %d:\n%s", len(lines), len(want), stdout)
	}
	for i, w := range want {
		if !strings.HasPrefix(lines[i], w) {
			t.Errorf("line %d = %q, want it to start with %q", i+1, lines[i], w)
		}
	}
}

func TestMinimal_AckOfAnotherLetterIsRefused(t *testing.T) {
	addr, _ := door(t, func(envelope.Envelope) string { return envelope.MustNewULID() })
	stdout, stderr, code := runMinimal(t, "-agent", me(t), "-door", addr)
	if code != 65 { // sysexits.EX_DATAERR
		t.Fatalf("exit %d, want 65; stdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, "ack:") || !strings.Contains(stderr, "correlation_id") {
		t.Errorf("stdout %q, stderr %q: want no ack line and the mismatch said", stdout, stderr)
	}
}

func TestMinimal_NoDoorIsUnavailable(t *testing.T) {
	missing := filepath.Join(shortDir(t), "agent.sock")
	stdout, stderr, code := runMinimal(t, "-agent", me(t), "-door", missing)
	if code != 69 { // sysexits.EX_UNAVAILABLE
		t.Fatalf("exit %d, want 69; stdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if stdout != "" || !strings.Contains(stderr, "minimal: ping "+missing) {
		t.Errorf("stdout %q, stderr %q: want nothing printed and the ping's failure said", stdout, stderr)
	}
}
