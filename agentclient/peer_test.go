package agentclient

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

// WithPeerUID (#4192 AC-5): the other end of a dialed connection is held to
// a uid by the kernel's word, after connect and before the first write.
// One test process has one uid, so "another account" is this uid + 1: the
// kernel still reports the real listener (this process), and the check
// has to turn it down.

// countingListener accepts connections on sock and reports, per
// connection, how many bytes arrived before the other side closed it.
func countingListener(t *testing.T, sock string) <-chan int64 {
	t.Helper()
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	got := make(chan int64, 8)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(hang.Bound()))
				n, _ := io.Copy(io.Discard, c)
				got <- n
			}()
		}
	}()
	return got
}

func bytesArrived(t *testing.T, got <-chan int64) int64 {
	t.Helper()
	select {
	case n := <-got:
		return n
	case <-time.After(hang.Bound()):
		hang.Fatal(t, hang.Bound(), "the listener never saw the connection end")
		return -1
	}
}

func letter() envelope.Envelope {
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindMessageIn, ID: envelope.MustNewULID(), Ts: envelope.NowUTC(), Payload: []byte(`{"text":"hi"}`)}
}

// The dialing side's peer credential is the listener's: what the whole
// check rests on, on whichever platform this runs (getpeereid /
// LOCAL_PEERCRED on macOS, SO_PEERCRED on Linux).
func TestPeerUID_DialSideReadsTheListenersUID(t *testing.T) {
	sock := shortTempSock(t)
	_ = countingListener(t, sock)
	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	got, err := peerUIDOf(conn)
	if err != nil {
		t.Fatalf("peer uid: %v", err)
	}
	if want := uint32(os.Getuid()); got != want {
		t.Fatalf("dial side reads uid %d, want the listener's %d", got, want)
	}
}

func TestWithPeerUID_TheExpectedAccountIsWrittenTo(t *testing.T) {
	sock, l := rawListener(t)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		line, err := ReadEnvelopeLine(c, envelope.MaxEnvelopeBytes)
		if err != nil {
			return
		}
		var req envelope.Envelope
		_ = json.Unmarshal(line, &req)
		b, _ := json.Marshal(ackFor(req))
		_, _ = c.Write(append(b, '\n'))
	}()
	ctx := WithPeerUID(context.Background(), uint32(os.Getuid()))
	if _, err := SendOnce(ctx, sock, letter(), time.Now().Add(hang.Bound())); err != nil {
		t.Fatalf("send to the expected account: %v", err)
	}
}

func TestWithPeerUID_AnotherAccountGetsNotAByte(t *testing.T) {
	other := uint32(os.Getuid()) + 1
	for name, send := range map[string]func(ctx context.Context, sock string) error{
		"SendOnce": func(ctx context.Context, sock string) error {
			_, err := SendOnce(ctx, sock, letter(), time.Now().Add(hang.Bound()))
			return err
		},
		"Do": func(ctx context.Context, sock string) error {
			_, err := Do(ctx, sock, DoCall{Name: "session.upload", V: 1, Until: time.Now().Add(hang.Bound())})
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			sock := shortTempSock(t)
			got := countingListener(t, sock)
			err := send(WithPeerUID(context.Background(), other), sock)
			if !errors.Is(err, ErrWrongPeer) {
				t.Fatalf("err = %v, want ErrWrongPeer", err)
			}
			if !IsNotSent(err) {
				t.Errorf("err = %v: want it marked not sent", err)
			}
			if n := bytesArrived(t, got); n != 0 {
				t.Fatalf("%d bytes reached the other account, want none", n)
			}
		})
	}
}

// A path that is a symlink to someone else's socket: the connection goes
// where the link points, and the check is on the connection — nothing is
// written.
func TestWithPeerUID_SymlinkToAnotherAccountsSocketGetsNotAByte(t *testing.T) {
	sock := shortTempSock(t)
	got := countingListener(t, sock)
	link := filepath.Join(filepath.Dir(sock), "link.sock")
	if err := os.Symlink(sock, link); err != nil {
		t.Fatal(err)
	}
	_, err := SendOnce(WithPeerUID(context.Background(), uint32(os.Getuid())+1), link, letter(), time.Now().Add(hang.Bound()))
	if !errors.Is(err, ErrWrongPeer) {
		t.Fatalf("err = %v, want ErrWrongPeer", err)
	}
	if n := bytesArrived(t, got); n != 0 {
		t.Fatalf("%d bytes reached the socket behind the symlink, want none", n)
	}
}

// Without WithPeerUID nothing is checked: today's behaviour.
func TestWithPeerUID_AbsentChecksNothing(t *testing.T) {
	prev := peerUIDOf
	peerUIDOf = func(net.Conn) (uint32, error) { t.Error("peer uid read without WithPeerUID"); return 0, nil }
	t.Cleanup(func() { peerUIDOf = prev })
	sock := shortTempSock(t)
	got := countingListener(t, sock)
	conn, err := dialAgent(context.Background(), sock)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	_ = bytesArrived(t, got)
}
