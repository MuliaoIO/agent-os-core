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
	t.Cleanup(func() { tripped.Store(false) })
	r := &fatalRecorder{TB: t}
	Fatal(r, Full, "no %s", "frame")
	if !tripped.Load() {
		t.Fatal("Fatal left the switch off")
	}
	if want := "no frame — nothing in 1m0s, taken as hung"; r.msg != want {
		t.Fatalf("first: %q, want %q", r.msg, want)
	}
	Fatal(r, Bound(), "no %s", "frame")
	if !strings.Contains(r.msg, "nothing in 1s, cut short") {
		t.Fatalf("after the switch: %q, want it cut short", r.msg)
	}
}
