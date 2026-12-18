package ask

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
	"github.com/MuliaoIO/agent-os-core/wireconn"
)

type roleKey struct{}

func withRole(ctx context.Context, r Role) context.Context {
	return context.WithValue(ctx, roleKey{}, r)
}

func testRegistry() *Registry {
	return New(func(ctx context.Context) Role {
		r, _ := ctx.Value(roleKey{}).(Role)
		return r
	})
}

func request(kind envelope.Kind, payload any) envelope.Envelope {
	raw, _ := json.Marshal(payload)
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: kind, ID: envelope.MustNewULID(), Ts: envelope.NowUTC(), Payload: raw}
}

func errorOf(t *testing.T, env envelope.Envelope) envelope.ErrorPayload {
	t.Helper()
	if env.Kind != envelope.KindError {
		t.Fatalf("kind = %s, want error (payload %s)", env.Kind, env.Payload)
	}
	var p envelope.ErrorPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestServe_EveryRefusalIsAnAnswer(t *testing.T) {
	r := testRegistry()
	r.Get(envelope.NameInfo{Name: "thing.status", V: []int{1, 2}, Who: envelope.WhoOwner},
		func(ctx context.Context, c Call) (Answer, error) {
			var a struct {
				ID string `json:"id"`
			}
			if err := c.DecodeArgs(&a); err != nil {
				return Answer{}, err
			}
			return Answer{Value: map[string]string{"id": a.ID}}, nil
		})
	r.Do(envelope.NameInfo{Name: "thing.fail", V: []int{1}, Who: envelope.WhoPeer},
		func(ctx context.Context, c Call) (Answer, error) {
			return Answer{}, Errorf(envelope.ErrNotFound, "no such thing")
		})
	r.Do(envelope.NameInfo{Name: "thing.panic", V: []int{1}, Who: envelope.WhoPeer},
		func(ctx context.Context, c Call) (Answer, error) { panic("boom") })
	owner := withRole(context.Background(), RoleOwner)
	peer := withRole(context.Background(), RolePeer)

	cases := []struct {
		name  string
		ctx   context.Context
		env   envelope.Envelope
		code  envelope.ErrorCode
		class envelope.ErrorClass
	}{
		{"unknown name", owner, request(envelope.KindGet, envelope.GetPayload{Name: "nope", V: 1}), envelope.ErrUnknownName, envelope.ClassCancel},
		{"asked the wrong way", owner, request(envelope.KindDo, envelope.DoPayload{Name: "thing.status", V: 1}), envelope.ErrUnknownName, envelope.ClassCancel},
		{"not open to a peer", peer, request(envelope.KindGet, envelope.GetPayload{Name: "thing.status", V: 1}), envelope.ErrNotPermitted, envelope.ClassAuth},
		{"version not answered", owner, request(envelope.KindGet, envelope.GetPayload{Name: "thing.status", V: 3}), envelope.ErrUnsupportedVersion, envelope.ClassModify},
		{"unknown arg", owner, request(envelope.KindGet, envelope.GetPayload{Name: "thing.status", V: 1, Args: json.RawMessage(`{"idd":"x"}`)}), envelope.ErrBadArgs, envelope.ClassModify},
		{"handler's own code", peer, request(envelope.KindDo, envelope.DoPayload{Name: "thing.fail", V: 1}), envelope.ErrNotFound, envelope.ClassCancel},
		{"handler panics", peer, request(envelope.KindDo, envelope.DoPayload{Name: "thing.panic", V: 1}), envelope.ErrInternal, envelope.ClassCancel},
		{"no name", owner, request(envelope.KindGet, map[string]any{"v": 1}), envelope.ErrMalformed, envelope.ClassModify},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := r.Serve(tc.ctx, tc.env, nil)
			if out.CorrelationID != tc.env.ID {
				t.Fatalf("correlation_id = %q, want %q", out.CorrelationID, tc.env.ID)
			}
			p := errorOf(t, out)
			if p.Code != tc.code || p.Class != tc.class {
				t.Fatalf("got %s/%s (%s), want %s/%s", p.Code, p.Class, p.Message, tc.code, tc.class)
			}
			if tc.code == envelope.ErrUnsupportedVersion && (len(p.Supported) != 2 || p.Supported[0] != 1 || p.Supported[1] != 2) {
				t.Fatalf("supported = %v, want [1 2]", p.Supported)
			}
		})
	}

	out, _ := r.Serve(owner, request(envelope.KindGet, envelope.GetPayload{Name: "thing.status", V: 2, Args: json.RawMessage(`{"id":"x"}`)}), nil)
	var res envelope.GetResultPayload
	if out.Kind != envelope.KindGetResult || json.Unmarshal(out.Payload, &res) != nil || res.Name != "thing.status" || res.V != 2 || string(res.Value) != `{"id":"x"}` {
		t.Fatalf("answer = %s %s", out.Kind, out.Payload)
	}
}

func TestNames_FilteredByWhoAsks(t *testing.T) {
	r := testRegistry()
	nop := func(ctx context.Context, c Call) (Answer, error) { return Answer{}, nil }
	r.Get(envelope.NameInfo{Name: "a.owner", V: []int{1}, Who: envelope.WhoOwner}, nop)
	r.Get(envelope.NameInfo{Name: "b.manager", V: []int{1}, Who: envelope.WhoManager}, nop)
	r.Do(envelope.NameInfo{Name: "c.peer", V: []int{1}, Who: envelope.WhoPeer, Appends: true}, nop)
	names := func(role Role) []string {
		out, _ := r.Serve(withRole(context.Background(), role), request(envelope.KindGet, envelope.GetPayload{Name: "names", V: 1}), nil)
		var res envelope.GetResultPayload
		_ = json.Unmarshal(out.Payload, &res)
		var v envelope.NamesValue
		if err := json.Unmarshal(res.Value, &v); err != nil || v.Hash == "" {
			t.Fatalf("names value %s: %v", res.Value, err)
		}
		var ns []string
		for _, n := range v.Names {
			ns = append(ns, n.Name+"/"+n.How)
		}
		return ns
	}
	if got := names(RolePeer); len(got) != 2 || got[0] != "c.peer/do" || got[1] != "names/get" {
		t.Fatalf("peer sees %v", got)
	}
	if got := names(RoleOwner); len(got) != 4 {
		t.Fatalf("owner sees %v", got)
	}
	if info, _ := r.Info("c.peer"); !info.Appends {
		t.Fatal("appends lost")
	}
}

func TestServe_AnswerCarriesDescriptors(t *testing.T) {
	r := testRegistry()
	r.Get(envelope.NameInfo{Name: "file", V: []int{1}, Who: envelope.WhoPeer},
		func(ctx context.Context, c Call) (Answer, error) {
			f, err := os.Open(os.DevNull)
			if err != nil {
				return Answer{}, err
			}
			return Answer{Value: map[string]any{"fd": envelope.FDInfo{Name: "null", Size: 0}}, Files: []*os.File{f}}, nil
		})
	out, files := r.Serve(context.Background(), request(envelope.KindGet, envelope.GetPayload{Name: "file", V: 1}), nil)
	if out.Kind != envelope.KindGetResult || len(files) != 1 {
		t.Fatalf("got %s with %d files", out.Kind, len(files))
	}
	files[0].Close()
}

// pair returns a Conn serving r on one end of a socket pair, and a reader
// and writer for the asker's end.
func pair(t *testing.T, r *Registry) (*Conn, *wireconn.Reader, net.Conn) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	conn := func(fd int) net.Conn {
		f := os.NewFile(uintptr(fd), "s")
		c, err := net.FileConn(f)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	srv, cli := conn(fds[0]), conn(fds[1])
	return r.NewConn(wireconn.NewWriter(srv)), wireconn.NewReader(cli), cli
}

func next(t *testing.T, rd *wireconn.Reader, conn net.Conn) envelope.Envelope {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	line, err := rd.ReadLine(envelope.MaxEnvelopeBytes)
	if err != nil {
		t.Fatal(err)
	}
	var env envelope.Envelope
	if err := json.Unmarshal(line, &env); err != nil {
		t.Fatal(err)
	}
	return env
}

func TestFollow_ItemsThenEnd(t *testing.T) {
	r := testRegistry()
	r.Follow(envelope.NameInfo{Name: "rows", V: []int{1}, Who: envelope.WhoPeer, Queue: 10},
		func(ctx context.Context, c Call, f envelope.FollowPayload, s *Stream) error {
			if err := s.OK(f.From, nil); err != nil {
				return err
			}
			for _, cur := range []string{"1", "2"} {
				if err := s.Item(cur, map[string]string{"row": cur}); err != nil {
					return err
				}
			}
			return nil
		}, nil)
	c, rd, conn := pair(t, r)
	req := request(envelope.KindFollow, envelope.FollowPayload{Name: "rows", V: 1, Limit: 2, UntilEnd: true})
	if err := c.Handle(context.Background(), context.Background(), req, nil); err != nil {
		t.Fatal(err)
	}
	var kinds []envelope.Kind
	for {
		env := next(t, rd, conn)
		if env.CorrelationID != req.ID {
			t.Fatalf("correlation_id %q, want %q", env.CorrelationID, req.ID)
		}
		kinds = append(kinds, env.Kind)
		if env.Kind == envelope.KindFollowEnd {
			var p envelope.FollowEndPayload
			_ = json.Unmarshal(env.Payload, &p)
			if p.Reason != envelope.FollowCaughtUp || p.Cursor != "2" {
				t.Fatalf("end = %+v", p)
			}
			break
		}
	}
	want := []envelope.Kind{envelope.KindFollowOK, envelope.KindFollowItem, envelope.KindFollowItem, envelope.KindFollowEnd}
	if len(kinds) != len(want) {
		t.Fatalf("kinds = %v", kinds)
	}
	c.Close()
}

func TestFollow_CancelEndsClosed(t *testing.T) {
	r := testRegistry()
	r.Follow(envelope.NameInfo{Name: "live", V: []int{1}, Who: envelope.WhoPeer, Lossy: true},
		func(ctx context.Context, c Call, f envelope.FollowPayload, s *Stream) error {
			if err := s.OK("", nil); err != nil {
				return err
			}
			<-ctx.Done()
			return nil
		}, nil)
	c, rd, conn := pair(t, r)
	req := request(envelope.KindFollow, envelope.FollowPayload{Name: "live", V: 1})
	_ = c.Handle(context.Background(), context.Background(), req, nil)
	if env := next(t, rd, conn); env.Kind != envelope.KindFollowOK {
		t.Fatalf("first = %s", env.Kind)
	}
	cancel := request(envelope.KindFollowEnd, envelope.FollowEndPayload{Reason: envelope.FollowClosed})
	cancel.CorrelationID = req.ID
	_ = c.Handle(context.Background(), context.Background(), cancel, nil)
	env := next(t, rd, conn)
	var p envelope.FollowEndPayload
	_ = json.Unmarshal(env.Payload, &p)
	if env.Kind != envelope.KindFollowEnd || p.Reason != envelope.FollowClosed {
		t.Fatalf("got %s %+v, want follow.end closed", env.Kind, p)
	}
	c.Close()
	if c.Active() != 0 {
		t.Fatal("follow still open")
	}
}

// followCursor is the cursor of a follow.item (or follow.end) envelope.
func followCursor(t *testing.T, env envelope.Envelope) string {
	t.Helper()
	var p struct {
		Cursor string `json:"cursor"`
	}
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p.Cursor
}

// stallLogs makes a full window log at once and hands the lines over.
func stallLogs(t *testing.T, r *Registry) <-chan string {
	t.Helper()
	lines := make(chan string, 64)
	r.SetLogf(func(f string, a ...any) {
		select {
		case lines <- fmt.Sprintf(f, a...):
		default:
		}
	}, time.Millisecond)
	return lines
}

func waitLog(t *testing.T, lines <-chan string, part string) string {
	t.Helper()
	deadline := hang.After()
	for {
		select {
		case l := <-lines:
			if strings.Contains(l, part) {
				return l
			}
		case <-deadline:
			hang.Fatal(t, hang.Bound(), "waiting for a log line with %q", part)
		}
	}
}

func ack(t *testing.T, c *Conn, id, cursor string) {
	t.Helper()
	a := request(envelope.KindFollowAck, envelope.FollowAckPayload{Cursor: cursor})
	a.CorrelationID = id
	if err := c.Handle(context.Background(), context.Background(), a, nil); err != nil {
		t.Fatal(err)
	}
}

// A follow that does not drop, its window (Queue) full: the next item
// waits for the reader's ack — no gap, however far behind the reader is —
// and goes out once it comes. A reader stalled is logged with where it
// stands, and again when it acks.
func TestFollow_FullWindowWaitsForTheReadersAck(t *testing.T) {
	r := testRegistry()
	logs := stallLogs(t, r)
	r.Follow(envelope.NameInfo{Name: "box", V: []int{1}, Who: envelope.WhoPeer, Queue: 2},
		func(ctx context.Context, c Call, f envelope.FollowPayload, s *Stream) error {
			if err := s.OK("0", nil); err != nil {
				return err
			}
			for _, cur := range []string{"1", "2", "3", "4"} {
				if err := s.Item(cur, cur); err != nil {
					return err
				}
			}
			return nil
		}, nil)
	c, rd, conn := pair(t, r)
	defer c.Close()
	req := request(envelope.KindFollow, envelope.FollowPayload{Name: "box", V: 1})
	_ = c.Handle(context.Background(), context.Background(), req, nil)
	if env := next(t, rd, conn); env.Kind != envelope.KindFollowOK {
		t.Fatalf("first = %s", env.Kind)
	}
	for _, want := range []string{"1", "2"} {
		env := next(t, rd, conn)
		if env.Kind != envelope.KindFollowItem || followCursor(t, env) != want {
			t.Fatalf("got %s at %q, want item %s", env.Kind, followCursor(t, env), want)
		}
	}
	// item 3 waits: the window of 2 is full and nothing is acked
	if l := waitLog(t, logs, "waiting for the reader"); !strings.Contains(l, `2 item(s) sent and not acked`) || !strings.Contains(l, `last acked "0"`) {
		t.Errorf("stall line = %q", l)
	}
	ack(t, c, req.ID, "1")
	if env := next(t, rd, conn); env.Kind != envelope.KindFollowItem || followCursor(t, env) != "3" {
		t.Fatalf("after the ack of 1: %s at %q, want item 3", env.Kind, followCursor(t, env))
	}
	if l := waitLog(t, logs, "acked again"); !strings.Contains(l, `past "1"`) {
		t.Errorf("resume line = %q", l)
	}
	ack(t, c, req.ID, "2")
	ack(t, c, req.ID, "3")
	if env := next(t, rd, conn); env.Kind != envelope.KindFollowItem || followCursor(t, env) != "4" {
		t.Fatalf("%s at %q, want item 4", env.Kind, followCursor(t, env))
	}
	env := next(t, rd, conn)
	var p envelope.FollowEndPayload
	_ = json.Unmarshal(env.Payload, &p)
	if env.Kind != envelope.KindFollowEnd || p.Reason != envelope.FollowCaughtUp || p.Cursor != "4" {
		t.Fatalf("got %s %+v, want follow.end caught_up at 4", env.Kind, p)
	}
}

// An item waiting on a full window ends with the follow: the reader's
// cancel, or the connection closing — never by a timer of its own.
func TestFollow_WaitingItemEndsWithTheFollow(t *testing.T) {
	for _, how := range []string{"cancel", "close"} {
		t.Run(how, func(t *testing.T) {
			r := testRegistry()
			logs := stallLogs(t, r)
			returned := make(chan error, 1)
			r.Follow(envelope.NameInfo{Name: "box", V: []int{1}, Who: envelope.WhoPeer, Queue: 1},
				func(ctx context.Context, c Call, f envelope.FollowPayload, s *Stream) error {
					for _, cur := range []string{"1", "2"} {
						if err := s.Item(cur, cur); err != nil {
							returned <- err
							return err
						}
					}
					returned <- nil
					return nil
				}, nil)
			c, rd, conn := pair(t, r)
			req := request(envelope.KindFollow, envelope.FollowPayload{Name: "box", V: 1})
			_ = c.Handle(context.Background(), context.Background(), req, nil)
			next(t, rd, conn) // ok
			next(t, rd, conn) // item 1
			waitLog(t, logs, "waiting for the reader")
			closed := make(chan struct{})
			if how == "cancel" {
				end := request(envelope.KindFollowEnd, envelope.FollowEndPayload{Reason: envelope.FollowClosed})
				end.CorrelationID = req.ID
				_ = c.Handle(context.Background(), context.Background(), end, nil)
				env := next(t, rd, conn)
				var p envelope.FollowEndPayload
				_ = json.Unmarshal(env.Payload, &p)
				if env.Kind != envelope.KindFollowEnd || p.Reason != envelope.FollowClosed {
					t.Fatalf("got %s %+v, want follow.end closed", env.Kind, p)
				}
				close(closed)
			} else {
				go func() { c.Close(); close(closed) }()
			}
			select {
			case err := <-returned:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("Item returned %v, want the follow's context error", err)
				}
			case <-hang.After():
				hang.Fatal(t, hang.Bound(), "waiting for the waiting Item to return")
			}
			select {
			case <-closed:
			case <-hang.After():
				hang.Fatal(t, hang.Bound(), "waiting for the follow to end")
			}
			c.Close()
			if c.Active() != 0 {
				t.Fatal("follow still open")
			}
		})
	}
}

func TestFollow_RefusedBeforeStartIsAnErrorAnswer(t *testing.T) {
	r := testRegistry()
	r.Follow(envelope.NameInfo{Name: "x", V: []int{1}, Who: envelope.WhoPeer, Lossy: true},
		func(ctx context.Context, c Call, f envelope.FollowPayload, s *Stream) error {
			return Errorf(envelope.ErrBadArgs, "no")
		}, nil)
	c, rd, conn := pair(t, r)
	req := request(envelope.KindFollow, envelope.FollowPayload{Name: "x", V: 1})
	_ = c.Handle(context.Background(), context.Background(), req, nil)
	if p := errorOf(t, next(t, rd, conn)); p.Code != envelope.ErrBadArgs {
		t.Fatalf("code %s", p.Code)
	}
	unknown := request(envelope.KindFollow, envelope.FollowPayload{Name: "nope", V: 1})
	_ = c.Handle(context.Background(), context.Background(), unknown, nil)
	if p := errorOf(t, next(t, rd, conn)); p.Code != envelope.ErrUnknownName {
		t.Fatalf("code %s", p.Code)
	}
	c.Close()
}

func TestErrorf(t *testing.T) {
	var ae *Error
	if !errors.As(error(Errorf(envelope.ErrBadArgs, "x %d", 1)), &ae) || ae.Message != "x 1" {
		t.Fatal(ae)
	}
}
