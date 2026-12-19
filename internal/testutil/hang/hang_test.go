package hang

import (
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// A wait that runs out takes the full bound and shortens every later one;
// a wait whose thing happens returns at once and trips nothing.
func TestPoll_FirstRunsOutAtFull_LaterOnesAtAfterTrip(t *testing.T) {
	tripped.Store(false)
	t.Cleanup(func() { tripped.Store(false) })
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if !Poll(time.Millisecond, func() bool { return time.Since(start) >= time.Second }) {
			t.Fatal("a wait whose condition came true after 1 s gave up")
		}
		if tripped.Load() {
			t.Fatal("a wait that succeeded tripped the switch")
		}
		start = time.Now()
		if Poll(time.Millisecond, func() bool { return false }) {
			t.Fatal("a condition that never holds was reported as holding")
		}
		if got := time.Since(start); got != Full {
			t.Fatalf("first wait gave up after %v, want %v", got, Full)
		}
		if Bound() != AfterTrip {
			t.Fatalf("bound after a wait ran out = %v, want %v", Bound(), AfterTrip)
		}
		start = time.Now()
		<-After()
		if got := time.Since(start); got != AfterTrip {
			t.Fatalf("later wait gave up after %v, want %v", got, AfterTrip)
		}
	})
}

// fatalRecorder is a testing.TB whose Fatalf only records.
type fatalRecorder struct {
	testing.TB
	msg string
}

func (r *fatalRecorder) Helper()                      {}
func (r *fatalRecorder) Fatalf(f string, args ...any) { r.msg = fmt.Sprintf(f, args...) }

// Fatal turns the switch on (a select that ran out reports through it, not
// through Poll), and says which bound ran out and why.
func TestFatal_TripsAndSaysWhy(t *testing.T) {
	tripped.Store(false)
	dumped.Store(false)
	t.Cleanup(func() { tripped.Store(false); dumped.Store(false) })
	r := &fatalRecorder{TB: t}
	Fatal(r, Full, "no %s", "frame")
	if !tripped.Load() {
		t.Fatal("Fatal left the switch off")
	}
	if want := "no frame — nothing in 1m0s, taken as hung\n\n"; !strings.HasPrefix(r.msg, want) {
		t.Fatalf("first: %q, want it to start %q", firstLine(r.msg), want)
	}
	Fatal(r, Bound(), "no %s", "frame")
	if !strings.Contains(r.msg, "nothing in 1s, cut short") {
		t.Fatalf("after the switch: %q, want it cut short", r.msg)
	}
	if strings.Contains(r.msg, "goroutine") {
		t.Fatalf("a wait cut short printed the stacks again: %q", firstLine(r.msg))
	}
}

// The first hang prints every goroutine's stack after its message — the
// waiting test's and the one it waited on — and only the first: another
// wait at the full bound (a parallel test) does not print them again.
func TestFatal_FirstHangPrintsGoroutinesOnce(t *testing.T) {
	tripped.Store(false)
	dumped.Store(false)
	t.Cleanup(func() { tripped.Store(false); dumped.Store(false) })
	ready, stuck := make(chan struct{}), make(chan struct{})
	defer close(stuck)
	go stuckPeer(ready, stuck)
	<-ready // in stuckPeer now: its frame is on its stack

	r := &fatalRecorder{TB: t}
	Fatal(r, Full, "no %s", "frame")
	for _, want := range []string{
		"goroutine stacks when this wait was taken as hung:",
		"hang.TestFatal_FirstHangPrintsGoroutinesOnce",
		"hang.stuckPeer",
	} {
		if !strings.Contains(r.msg, want) {
			t.Errorf("first hang: no %q in what it printed:\n%s", want, r.msg)
		}
	}
	Fatal(r, Full, "no %s", "line")
	if strings.Contains(r.msg, "goroutine stacks") {
		t.Errorf("a second wait at the full bound printed the stacks again: %q", firstLine(r.msg))
	}
}

// stuckPeer stands for what a hung test waits on: it says it is running,
// then blocks.
func stuckPeer(ready chan<- struct{}, stuck <-chan struct{}) {
	close(ready)
	<-stuck
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}
