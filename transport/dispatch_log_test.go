package transport

import (
	"bytes"
	"context"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// An answer the asker no longer waits for (it gave up and hung up) is
// logged with how long it took. Without this line a request answered
// too late left no trace: the reply line is written only after a
// successful write (the 11-29 console pings that timed out at 2 s).
func TestPumpFrame_AnswerNobodyWaitsForIsLogged(t *testing.T) {
	addr := filepath.Join(drainSockDir(t), "a.sock")
	taken := make(chan struct{})
	hungUp := make(chan struct{})
	dispatch := func(ctx context.Context, in envelope.Envelope) (envelope.Envelope, bool) {
		close(taken)
		// A unix socket's close is synchronous: once the asker's Close
		// has returned, a write to its peer fails (EPIPE).
		<-hungUp
		return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPong, ID: envelope.MustNewULID(),
			Ts: envelope.NowUTC(), CorrelationID: in.ID}, true
	}
	var logs syncBuf
	l, err := Bind(addr, dispatch, log.New(&logs, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = l.Serve(ctx) }()

	env := pingEnv()
	c := sendRaw(t, addr, env)
	bound := hang.Bound()
	select {
	case <-taken:
	case <-hang.After():
		hang.Fatal(t, bound, "the dispatcher to take the request")
	}
	_ = c.Close()
	close(hungUp)

	// The reply line is written once, after the write: wait for it, then
	// look at what it says.
	var reply string
	hang.Until(t, 20*time.Millisecond, "the reply line for "+env.ID, func() bool {
		for _, line := range strings.Split(logs.String(), "\n") {
			if strings.HasPrefix(line, "reply ") && strings.Contains(line, "correlation_id="+env.ID) {
				reply = line
				return true
			}
		}
		return false
	})
	if !strings.Contains(reply, "not delivered") || !strings.Contains(reply, "elapsed_ms=") {
		t.Fatalf("reply line %q, want \"not delivered\" with elapsed_ms; log:\n%s", reply, logs.String())
	}
}
