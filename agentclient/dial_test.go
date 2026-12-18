package agentclient

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

// dial_test.go — #2253: a client that stalls on its own must not burn its
// dial budget before it dials, and a dial timeout is retried once.
//
// The stall is a sleep at the two seams in dialAgent, longer than the
// real 500 ms budget (unchanged here). The listener never accepts: a unix
// connect doesn't need accept(), so a dial that succeeds proves the budget,
// not the server, decided the outcome.

const stall = 600 * time.Millisecond

// withHooks installs the seams for one test and counts dial attempts.
func withHooks(t *testing.T, afterStat func(), beforeDial func(attempt int)) *atomic.Int32 {
	t.Helper()
	return withFailingHooks(t, afterStat, func(n int, _ time.Time) error { beforeDial(n); return nil })
}

// withFailingHooks is withHooks for a test that fails attempts by construction
// (the hook returns the error the attempt ends with) and may look at the
// deadline the attempt would dial with.
func withFailingHooks(t *testing.T, afterStat func(), beforeDial func(attempt int, deadline time.Time) error) *atomic.Int32 {
	t.Helper()
	var attempts atomic.Int32
	oldA, oldB := testHookAfterStat, testHookBeforeDial
	testHookAfterStat = afterStat
	testHookBeforeDial = func(n int, deadline time.Time) error {
		attempts.Add(1)
		return beforeDial(n, deadline)
	}
	t.Cleanup(func() { testHookAfterStat, testHookBeforeDial = oldA, oldB })
	return &attempts
}

// aStall is what a dial that ran out of its budget returns; a test hands it
// back from the hook instead of sleeping, so the attempt fails the same way
// without any clock deciding.
var aStall = &net.DNSError{Err: "i/o timeout", IsTimeout: true}

// Half 1: the budget starts after the stat. A stall between the stat and
// the dial setup costs nothing: the first attempt connects.
//
// Judged by the deadline, not by a clock racing it: a budget that starts
// after the stall ends a whole budget after the stall's end; one counted
// from before the stall ends earlier. The budget is widened so the real
// dial — a listening unix socket — cannot be decided by a starved host.
func TestDial_StallAfterStatDoesNotEatTheBudget(t *testing.T) {
	sock, _ := rawListener(t)
	prev := defaultDialTimeout
	defaultDialTimeout = 30 * time.Second
	t.Cleanup(func() { defaultDialTimeout = prev })
	var stallEnd, deadline time.Time
	attempts := withFailingHooks(t, func() { time.Sleep(stall); stallEnd = time.Now() }, func(n int, d time.Time) error {
		if n == 1 {
			deadline = d
		}
		return nil
	})
	conn, err := dialAgent(context.Background(), sock)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn.Close()
	if n := attempts.Load(); n != 1 {
		t.Errorf("connected on attempt %d, want 1", n)
	}
	if deadline.Before(stallEnd.Add(defaultDialTimeout)) {
		t.Errorf("first dial deadline %v is less than a budget (%v) after the stall ended (%v): the stat stall ate the first budget",
			deadline, defaultDialTimeout, stallEnd)
	}
}

// Half 2: an attempt that eats its whole budget (between computing the
// deadline and the connect) is retried once, and the retry dials with a FRESH
// budget.
//
// No clock anywhere: the first attempt is failed by construction (the hook
// returns the timeout the attempt would have ended with), and the budget is
// widened so the second attempt's real dial — a unix connect to a listening
// socket — cannot be decided by a starved host. The old shape slept 600 ms
// against a real 500 ms budget and then needed the second dial to land inside
// another 500 ms; under -race on a loaded runner it did not, and the test
// reported "timed out twice" (CI 12-06, #3441).
//
// The fresh-budget property is asserted from the deadlines themselves: the
// second attempt's deadline is its own, not the first one's leftover.
func TestDial_TimeoutFromOwnStallIsRetriedOnce(t *testing.T) {
	sock, _ := rawListener(t)
	prev := defaultDialTimeout
	defaultDialTimeout = 30 * time.Second // not a clock to race: the retry's dial is a healthy socket
	t.Cleanup(func() { defaultDialTimeout = prev })

	var deadlines []time.Time
	attempts := withFailingHooks(t, func() {}, func(n int, deadline time.Time) error {
		deadlines = append(deadlines, deadline)
		if n == 1 {
			return aStall
		}
		return nil
	})
	conn, err := dialAgent(context.Background(), sock)
	if err != nil {
		t.Fatalf("dial after one stalled attempt: %v", err)
	}
	conn.Close()
	if n := attempts.Load(); n != 2 {
		t.Fatalf("attempts = %d, want 2", n)
	}
	if len(deadlines) != 2 || !deadlines[1].After(deadlines[0]) {
		t.Fatalf("deadlines %v: the retry did not get its own budget", deadlines)
	}
}

// Only once: two stalled attempts give the not-sent transport error, which
// says nothing was sent, and is not "unreachable".
func TestDial_TwoTimeoutsAreATransportErrorSayingNothingWasSent(t *testing.T) {
	sock, _ := rawListener(t)
	attempts := withHooks(t, func() {}, func(int) { time.Sleep(stall) })
	_, err := dialAgent(context.Background(), sock)
	if !errors.Is(err, ErrTransport) || errors.Is(err, ErrAgentUnreachable) {
		t.Fatalf("err %v, want ErrTransport and not unreachable", err)
	}
	if !strings.Contains(err.Error(), "nothing was sent") {
		t.Errorf("err %q should say nothing was sent", err)
	}
	if n := attempts.Load(); n != 2 {
		t.Errorf("attempts = %d, want exactly 2", n)
	}
}

// The caller's own deadline is an answer, not a stall: no retry once the
// ctx has expired.
func TestDial_ExpiredCallerContextIsNotRetried(t *testing.T) {
	sock, _ := rawListener(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	// Wait for the deadline to actually fire, not for wall time. The retry
	// rule is "ctx.Err() != nil" (send.go), and the deadline's callback runs
	// in its own goroutine: on a saturated host the sleeper can be scheduled
	// before that goroutine runs, the check then sees a live ctx and dials
	// once more — 2 attempts with nothing wrong (red on CI 12-05, macOS,
	// host load 48/79/74).
	attempts := withHooks(t, func() {}, func(int) {
		bound := hang.Bound()
		select {
		case <-ctx.Done():
		case <-time.After(bound):
			hang.Fatal(t, bound, "waiting for the caller's 100ms deadline to fire")
		}
	})
	if _, err := dialAgent(ctx, sock); err == nil {
		t.Fatal("dial succeeded past the caller's deadline")
	}
	if n := attempts.Load(); n != 1 {
		t.Errorf("attempts = %d, want 1 (no retry once the caller's ctx is done)", n)
	}
}

// Only a timeout is retried. A socket file whose listener is gone refuses
// the connect at once: that is "unreachable", answered by one attempt, not
// a stall worth another.
func TestDial_RefusedIsNotRetried(t *testing.T) {
	sock, l := rawListener(t)
	l.(*net.UnixListener).SetUnlinkOnClose(false) // keep the file: stat passes, connect is refused
	_ = l.Close()
	attempts := withHooks(t, func() {}, func(int) {})
	_, err := dialAgent(context.Background(), sock)
	if !errors.Is(err, ErrAgentUnreachable) {
		t.Fatalf("err %v, want unreachable", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Errorf("attempts = %d, want 1: only a timeout is retried", n)
	}
}

// WithDialTimeout sets each attempt's dial budget; without it the default
// stays; a ctx deadline still caps it. Judged by the deadlines handed to
// the dial, not by a clock: each is compared with the moment right before
// the call (a budget can only push it later than that) and an hour is far
// past anything a stalled host adds.
func TestDial_WithDialTimeout_SetsTheBudget(t *testing.T) {
	sock, _ := rawListener(t)
	var deadline time.Time
	withFailingHooks(t, func() {}, func(_ int, d time.Time) error { deadline = d; return nil })
	dial := func(ctx context.Context) time.Time {
		t.Helper()
		conn, err := dialAgent(ctx, sock)
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		conn.Close()
		return deadline
	}

	before := time.Now()
	if d := dial(WithDialTimeout(context.Background(), time.Hour)); d.Before(before.Add(time.Hour)) {
		t.Errorf("deadline %v with an hour's budget: less than an hour after %v", d, before)
	}
	if d := dial(context.Background()); !d.Before(time.Now().Add(defaultDialTimeout + time.Nanosecond)) {
		t.Errorf("deadline %v with no option: past the default budget %v", d, defaultDialTimeout)
	}
	if d := dial(WithDialTimeout(context.Background(), 0)); !d.Before(time.Now().Add(defaultDialTimeout + time.Nanosecond)) {
		t.Errorf("deadline %v with a zero budget: want the default %v", d, defaultDialTimeout)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(time.Minute))
	defer cancel()
	want, _ := ctx.Deadline()
	if d := dial(WithDialTimeout(ctx, time.Hour)); !d.Equal(want) {
		t.Errorf("deadline %v, want the ctx's %v: the ctx deadline caps the budget", d, want)
	}
}
