package transport

import (
	"context"
	"sync"
)

// firstRequests is, for one listener, the connections whose first request
// has not been taken yet, in the order they were accepted (WithFirstRequests).
//
// It exists for an answer that must not be given while a request that
// reached the socket ahead of it is still waiting to be read: mailboxd's
// lookup, whose "no such entry" a client takes to mean "not saved" (#3792).
// A submit written in full sits in the connection's buffer until mailboxd
// reads it — after a stall, possibly after a later lookup's connection was
// accepted. Connections are accepted in the order they were made, so a
// lookup that waits for every connection accepted before its own
// (WaitEarlier) cannot miss a request that was written before it was asked.
//
// A connection's first request counts as taken when the dispatcher says so
// (Taken), when the dispatcher returns, or when the connection ends
// without one.
type firstRequests struct {
	mu      sync.Mutex
	next    uint64
	pending map[uint64]struct{}
	// changed is closed (and replaced) whenever a connection leaves pending.
	changed chan struct{}
}

// newFirstRequests returns an empty tracker.
func newFirstRequests() *firstRequests {
	return &firstRequests{pending: map[uint64]struct{}{}, changed: make(chan struct{})}
}

// WithFirstRequests tracks the listener's connections, so that a lookup
// can wait for the requests of connections accepted before its own
// (WaitEarlier).
func WithFirstRequests() BindOption {
	f := newFirstRequests()
	return func(l *Listener) { l.firstReqs = f }
}

// firstTicket is one accepted connection's place in a firstRequests.
type firstTicket struct {
	f    *firstRequests
	seq  uint64
	once sync.Once
}

// enter records a connection just accepted.
func (f *firstRequests) enter() *firstTicket {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	f.pending[f.next] = struct{}{}
	return &firstTicket{f: f, seq: f.next}
}

// take marks the ticket's first request taken. Idempotent; nil-safe.
func (t *firstTicket) take() {
	if t == nil {
		return
	}
	t.once.Do(func() {
		t.f.mu.Lock()
		delete(t.f.pending, t.seq)
		close(t.f.changed)
		t.f.changed = make(chan struct{})
		t.f.mu.Unlock()
	})
}

type firstTicketKey struct{}

func withFirstTicket(ctx context.Context, t *firstTicket) context.Context {
	if t == nil {
		return ctx
	}
	return context.WithValue(ctx, firstTicketKey{}, t)
}

func firstTicketFrom(ctx context.Context) *firstTicket {
	t, _ := ctx.Value(firstTicketKey{}).(*firstTicket)
	return t
}

// Taken tells the listener that the request ctx's connection is serving
// has been taken: whatever WaitEarlier waits for has been made visible
// (mailboxd: the submit's id is registered). A no-op on a listener without
// firstRequests, and after the first call.
func Taken(ctx context.Context) { firstTicketFrom(ctx).take() }

// WaitEarlier blocks until every connection accepted before ctx's own has
// had its first request taken, or has ended. It returns ctx's error if ctx
// ends first, and nil at once on a listener without firstRequests.
func WaitEarlier(ctx context.Context) error {
	t := firstTicketFrom(ctx)
	if t == nil {
		return nil
	}
	for {
		t.f.mu.Lock()
		earlier := false
		for seq := range t.f.pending {
			if seq < t.seq {
				earlier = true
				break
			}
		}
		changed := t.f.changed
		t.f.mu.Unlock()
		if !earlier {
			return nil
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
