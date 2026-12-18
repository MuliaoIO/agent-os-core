package transport

import (
	"context"
	"encoding/json"
	"net"
	"path/filepath"
	"sync"
	"testing"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// firstRequests (#3792): a request that waits for earlier connections
// (WaitEarlier) is not answered while a connection accepted before it has
// not had its first request taken.

type barrierRig struct {
	addr        string
	mu          sync.Mutex
	seen        []string // ids of the "A" requests dispatched (pings)
	lookupWaits chan struct{}
	release     chan struct{} // a submit's dispatch holds until this closes
}

func (r *barrierRig) dispatch(ctx context.Context, in envelope.Envelope) (envelope.Envelope, bool) {
	answer := func(payload any) (envelope.Envelope, bool) {
		b, _ := json.Marshal(payload)
		return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPong, ID: envelope.MustNewULID(),
			Ts: envelope.NowUTC(), CorrelationID: in.ID, Payload: b}, true
	}
	switch in.Kind {
	case envelope.KindMessageLookup:
		Taken(ctx)
		r.lookupWaits <- struct{}{}
		if err := WaitEarlier(ctx); err != nil {
			return envelope.NewErrorEnvelope(in.ID, envelope.ErrInternal, err.Error()), true
		}
		r.mu.Lock()
		n := len(r.seen)
		r.mu.Unlock()
		return answer(map[string]int{"seen": n})
	case envelope.KindMessageIn: // taken early, answered late
		r.mu.Lock()
		r.seen = append(r.seen, in.ID)
		r.mu.Unlock()
		Taken(ctx)
		<-r.release
		return answer(nil)
	default: // ping: taken when dispatch returns
		r.mu.Lock()
		r.seen = append(r.seen, in.ID)
		r.mu.Unlock()
		return answer(nil)
	}
}

func startBarrierRig(t *testing.T) *barrierRig {
	t.Helper()
	r := &barrierRig{addr: filepath.Join(drainSockDir(t), "s.sock"), lookupWaits: make(chan struct{}, 4), release: make(chan struct{})}
	l, err := Bind(r.addr, r.dispatch, nil, WithFirstRequests())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = l.Serve(ctx); close(done) }()
	t.Cleanup(func() {
		select {
		case <-r.release:
		default:
			close(r.release)
		}
		cancel()
		<-done
	})
	return r
}

func lookupEnv() envelope.Envelope {
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindMessageLookup, ID: envelope.MustNewULID(), Ts: envelope.NowUTC()}
}

func seenIn(t *testing.T, a envelope.Envelope) int {
	t.Helper()
	var p map[string]int
	if err := json.Unmarshal(a.Payload, &p); err != nil {
		t.Fatalf("answer %+v: %v", a, err)
	}
	return p["seen"]
}

// A connection made before the lookup, whose request is written only
// after the lookup is already waiting: the lookup's answer counts it.
func TestFirstRequests_LookupWaitsForAnEarlierConnectionsRequest(t *testing.T) {
	r := startBarrierRig(t)
	a, err := net.Dial("unix", r.addr) // connected, nothing written yet: its request is still to come
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	l := sendRaw(t, r.addr, lookupEnv())
	defer l.Close()
	<-r.lookupWaits
	b, _ := json.Marshal(pingEnv())
	if _, err := a.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	ans, err := readAnswer(l)
	if err != nil {
		t.Fatalf("lookup: %v", err)
	}
	if n := seenIn(t, ans); n != 1 {
		t.Fatalf("the lookup answered having seen %d requests, want the earlier connection's 1", n)
	}
}

// An earlier connection that ends without a request does not hold the
// lookup.
func TestFirstRequests_EarlierConnectionEndingReleasesTheLookup(t *testing.T) {
	r := startBarrierRig(t)
	a, err := net.Dial("unix", r.addr)
	if err != nil {
		t.Fatal(err)
	}
	l := sendRaw(t, r.addr, lookupEnv())
	defer l.Close()
	<-r.lookupWaits
	a.Close()
	ans, err := readAnswer(l)
	if err != nil {
		t.Fatalf("lookup after the earlier connection ended: %v", err)
	}
	if n := seenIn(t, ans); n != 0 {
		t.Fatalf("seen %d", n)
	}
}

// Taken lets the lookup go while the earlier request is still being
// answered: the dispatcher says when what the lookup needs is in place.
func TestFirstRequests_TakenReleasesBeforeTheAnswer(t *testing.T) {
	r := startBarrierRig(t)
	sub := envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindMessageIn, ID: envelope.MustNewULID(), Ts: envelope.NowUTC()}
	a := sendRaw(t, r.addr, sub)
	defer a.Close()
	l := sendRaw(t, r.addr, lookupEnv())
	defer l.Close()
	<-r.lookupWaits
	// the submit's dispatch is held (r.release) — Taken alone must let the lookup answer
	ans, err := readAnswer(l)
	if err != nil {
		t.Fatalf("lookup not answered while the earlier submit, taken, is still being answered: %v", err)
	}
	if n := seenIn(t, ans); n != 1 {
		t.Fatalf("seen %d, want the submit", n)
	}
}

// A listener without firstRequests: WaitEarlier does not wait.
func TestFirstRequests_NotTrackedDoesNotWait(t *testing.T) {
	if err := WaitEarlier(context.Background()); err != nil {
		t.Fatal(err)
	}
	Taken(context.Background()) // no-op
}
