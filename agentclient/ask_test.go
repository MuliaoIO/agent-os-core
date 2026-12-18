package agentclient

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/ask"
	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/transport"
	"github.com/MuliaoIO/agent-os-core/wireconn"
)

// askServer binds a real transport listener answering names from reg.
func askServer(t *testing.T, reg *ask.Registry) string {
	t.Helper()
	addr := shortTempSock(t)
	l, err := transport.Bind(addr, nil, nil, transport.WithAsk(reg))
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
	return addr
}

func peerRegistry() *ask.Registry {
	return ask.New(func(context.Context) ask.Role { return ask.RolePeer })
}

func TestAsk_GetDoNamesOverTheSocket(t *testing.T) {
	reg := peerRegistry()
	reg.Get(envelope.NameInfo{Name: "echo", V: []int{1}, Who: envelope.WhoPeer},
		func(ctx context.Context, c ask.Call) (ask.Answer, error) {
			var a struct {
				Say string `json:"say"`
			}
			if err := c.DecodeArgs(&a); err != nil {
				return ask.Answer{}, err
			}
			return ask.Answer{Value: map[string]string{"said": a.Say}}, nil
		})
	// A get whose value comes with bytes: a file with known content.
	content := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(content, []byte("bytes behind a descriptor"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg.Get(envelope.NameInfo{Name: "file", V: []int{1}, Who: envelope.WhoPeer},
		func(ctx context.Context, c ask.Call) (ask.Answer, error) {
			f, err := os.Open(content)
			if err != nil {
				return ask.Answer{}, err
			}
			return ask.Answer{Value: map[string]any{"fd": envelope.FDInfo{Name: "f.txt", Size: 25}}, Files: []*os.File{f}}, nil
		})
	// A do that takes bytes in (an upload): reads them through the descriptor.
	reg.Do(envelope.NameInfo{Name: "upload", V: []int{1}, Who: envelope.WhoPeer, Appends: true},
		func(ctx context.Context, c ask.Call) (ask.Answer, error) {
			if len(c.Files) != 1 {
				return ask.Answer{}, ask.Errorf(envelope.ErrBadArgs, "want one file, got %d", len(c.Files))
			}
			defer c.Files[0].Close()
			b, err := io.ReadAll(c.Files[0])
			if err != nil {
				return ask.Answer{}, err
			}
			return ask.Answer{Value: map[string]any{"got": string(b), "id": c.Env.ID}}, nil
		})
	addr := askServer(t, reg)
	ctx := context.Background()

	names, err := Names(ctx, addr)
	if err != nil {
		t.Fatal(err)
	}
	if info, ok := names.Find("upload"); !ok || !info.Appends || info.How != envelope.HowDo {
		t.Fatalf("names = %+v", names)
	}

	a, err := Get(ctx, addr, GetCall{Name: "echo", V: 1, Args: map[string]string{"say": "hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if string(a.Value) != `{"said":"hi"}` || len(a.Files) != 0 {
		t.Fatalf("echo = %s, %d files", a.Value, len(a.Files))
	}

	a, err = Get(ctx, addr, GetCall{Name: "file", V: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Files) != 1 {
		t.Fatalf("file came with %d descriptors", len(a.Files))
	}
	b, _ := io.ReadAll(a.Files[0])
	a.Close()
	if string(b) != "bytes behind a descriptor" {
		t.Fatalf("read %q through the descriptor", b)
	}

	up, err := os.Open(content)
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	a, err = Do(ctx, addr, DoCall{Name: "upload", V: 1, Files: []*os.File{up}, Appends: true, ID: "01JF00000000000000000UPLD1", Until: time.Now().Add(10 * time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Got, ID string }
	_ = a.Decode(&got)
	if got.Got != "bytes behind a descriptor" || got.ID != "01JF00000000000000000UPLD1" {
		t.Fatalf("upload answered %s", a.Value)
	}

	// A hand-over with no deadline is refused before anything is dialed.
	if _, err := Do(ctx, addr, DoCall{Name: "upload", V: 1, Appends: true}); !IsNotSent(err) || !errors.Is(err, ErrHandOverKind) {
		t.Fatalf("err = %v, want not sent / ErrHandOverKind", err)
	}

	// A refusal comes back typed, with its class.
	_, err = Get(ctx, addr, GetCall{Name: "nope", V: 1})
	var rej *AgentRejectedError
	if !errors.As(err, &rej) || rej.Code != envelope.ErrUnknownName || rej.RejectedClass() != envelope.ClassCancel {
		t.Fatalf("err = %v", err)
	}
}

func TestAsk_FollowItemsAckAndCancel(t *testing.T) {
	reg := peerRegistry()
	acked := make(chan string, 8)
	reg.Follow(envelope.NameInfo{Name: "rows", V: []int{1}, Who: envelope.WhoPeer, Queue: 100},
		func(ctx context.Context, c ask.Call, f envelope.FollowPayload, s *ask.Stream) error {
			if err := s.OK("0", nil); err != nil {
				return err
			}
			for _, cur := range []string{"1", "2", "3"} {
				if err := s.Item(cur, map[string]string{"n": cur}); err != nil {
					return err
				}
			}
			<-ctx.Done() // then keep following until cancelled
			return nil
		}, func(ctx context.Context, c ask.Call, cursor string) { acked <- cursor })
	addr := askServer(t, reg)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	f, err := StartFollow(ctx, addr, FollowCall{Name: "rows", V: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.OK.Start != "0" || f.OK.V != 1 || f.OK.Lossy {
		t.Fatalf("ok = %+v", f.OK)
	}
	var curs []string
	for it := range f.Items {
		curs = append(curs, it.Cursor)
		if len(curs) == 3 {
			break
		}
	}
	if strings.Join(curs, ",") != "1,2,3" {
		t.Fatalf("cursors %v", curs)
	}
	if err := f.Ack("3"); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-acked:
		if c != "3" {
			t.Fatalf("acked %q", c)
		}
	case <-ctx.Done():
		t.Fatal("ack never reached the provider")
	}
	if err := f.Cancel(); err != nil {
		t.Fatal(err)
	}
	end, err := f.Wait()
	if err != nil || end.Reason != envelope.FollowClosed || end.Cursor != "3" {
		t.Fatalf("end = %+v, %v", end, err)
	}
}

// A get / do on the same connection as an open follow is answered while
// the follow runs (the reader goes on reading the connection).
func TestAsk_FollowAndGetShareAConnection(t *testing.T) {
	reg := peerRegistry()
	reg.Get(envelope.NameInfo{Name: "ping", V: []int{1}, Who: envelope.WhoPeer},
		func(ctx context.Context, c ask.Call) (ask.Answer, error) { return ask.Answer{Value: "pong"}, nil })
	reg.Follow(envelope.NameInfo{Name: "quiet", V: []int{1}, Who: envelope.WhoPeer, Lossy: true},
		func(ctx context.Context, c ask.Call, f envelope.FollowPayload, s *ask.Stream) error {
			_ = s.OK("", nil)
			<-ctx.Done()
			return nil
		}, nil)
	addr := askServer(t, reg)
	conn, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	write := func(kind envelope.Kind, p any) envelope.Envelope {
		env, _ := newEnvelope(kind, "", p)
		b, _ := json.Marshal(env)
		if _, err := conn.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
		return env
	}
	r := bufio.NewReader(conn)
	read := func() envelope.Envelope {
		line, err := r.ReadBytes('\n')
		if err != nil {
			t.Fatal(err)
		}
		var env envelope.Envelope
		_ = json.Unmarshal(line, &env)
		return env
	}
	fl := write(envelope.KindFollow, envelope.FollowPayload{Name: "quiet", V: 1})
	if env := read(); env.Kind != envelope.KindFollowOK || env.CorrelationID != fl.ID {
		t.Fatalf("got %s", env.Kind)
	}
	g := write(envelope.KindGet, envelope.GetPayload{Name: "ping", V: 1})
	if env := read(); env.Kind != envelope.KindGetResult || env.CorrelationID != g.ID {
		t.Fatalf("got %s for %s", env.Kind, env.CorrelationID)
	}
	// Any other kind is refused while a follow is open (it could take the
	// connection over and write beside the follow).
	p := write(envelope.KindPing, struct{}{})
	env := read()
	var e envelope.ErrorPayload
	_ = json.Unmarshal(env.Payload, &e)
	if env.Kind != envelope.KindError || env.CorrelationID != p.ID || e.Code != envelope.ErrUnavailable {
		t.Fatalf("ping beside a follow: %s %s", env.Kind, env.Payload)
	}
}

// A Client asks several times on one connection.
func TestClient_SeveralAsksOnOneConnection(t *testing.T) {
	reg := peerRegistry()
	conns := make(chan uint64, 4)
	reg.Get(envelope.NameInfo{Name: "conn", V: []int{1}, Who: envelope.WhoPeer},
		func(ctx context.Context, c ask.Call) (ask.Answer, error) {
			conns <- transport.ConnID(ctx)
			return ask.Answer{Value: "ok"}, nil
		})
	addr := askServer(t, reg)
	ctx := context.Background()
	c, err := Dial(ctx, addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := 0; i < 3; i++ {
		if _, err := c.Get(ctx, GetCall{Name: "conn", V: 1}); err != nil {
			t.Fatal(err)
		}
	}
	a, b, d := <-conns, <-conns, <-conns
	if a == 0 || a != b || b != d {
		t.Fatalf("connections %d %d %d, want one", a, b, d)
	}
}

func openWith(t *testing.T, content string) *os.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), content)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// A frame the transport refuses (v=99) that carries a descriptor, then a
// valid do with its own: the do gets its own file, the refused frame's is
// closed with it (found by rev-s7a).
func TestAsk_RefusedFrameDoesNotLeaveItsDescriptor(t *testing.T) {
	reg := peerRegistry()
	reg.Do(envelope.NameInfo{Name: "upload", V: []int{1}, Who: envelope.WhoPeer},
		func(ctx context.Context, c ask.Call) (ask.Answer, error) {
			var got []string
			for _, f := range c.Files {
				b, _ := io.ReadAll(f)
				got = append(got, string(b))
				f.Close()
			}
			return ask.Answer{Value: got}, nil
		})
	addr := askServer(t, reg)
	c, err := net.Dial("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	payload, _ := json.Marshal(envelope.DoPayload{Name: "upload", V: 1})
	bad := envelope.Envelope{V: 99, Kind: envelope.KindDo, ID: "BAD", Ts: envelope.NowUTC(), Payload: payload}
	good := envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindDo, ID: "GOOD", Ts: envelope.NowUTC(), Payload: payload}
	if err := wireconn.WriteEnvelope(c, bad, openWith(t, "from-the-refused-frame")); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	if l, _ := r.ReadString('\n'); !strings.Contains(l, `"unsupported_version"`) {
		t.Fatalf("refused frame answered %s", l)
	}
	if err := wireconn.WriteEnvelope(c, good, openWith(t, "from-the-good-frame")); err != nil {
		t.Fatal(err)
	}
	l, err := r.ReadString('\n')
	if err != nil || !strings.Contains(l, `["from-the-good-frame"]`) {
		t.Fatalf("good do answered %s (%v)", l, err)
	}
}
