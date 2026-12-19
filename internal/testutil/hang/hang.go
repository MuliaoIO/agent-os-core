// Package hang bounds a test's wait for something that is sure to happen:
// a frame the stream is sure to write, a line a fake agent is sure to get,
// a hand-over the code under test is sure to make.
//
// How soon such a thing happens is the host's business, not the test's. A
// bound of a few seconds on it is a statement about the machine, and a
// loaded CI host broke it with nothing wrong (12-08 on macOS: "no
// message.in reached the daemon" after 2 s, "handed on [album 0 album 1]"
// after 5 s, in a job running the acceptance suite alongside). So the bound
// here only tells a hung test from a slow one, and says so when it runs out.
//
// The cost of a long bound is paid when something really is broken: every
// wait for the thing that never comes runs to the end, and one cause hangs
// many waits (a mailbox that never delivers hung 61 in internal/console). So
// the first wait in a test binary that runs out trips a switch, and every
// later wait in the same binary gives up after AfterTrip and says that it
// did so after an earlier hang — the binary is red already, and those reds
// may be that one's echo. Worst case for a binary with a real hang: Full for
// the first wait that runs out, plus AfterTrip for each one after it.
//
// The switch stays on for the rest of the binary, -count=N rounds
// included: when hunting a flake with -count, every round after the first
// hang waits only AfterTrip, so count the rounds up to the first failure,
// not the failures.
//
// The first wait that is taken as hung also prints every goroutine's stack
// (the goroutine profile, as a panic prints it) after its failure, once per
// test binary: whether the thing never came because the code under test
// is stuck, or a fake peer is, is in those stacks, and the run on a CI
// host is usually not there to look at again. Waits cut short after it do
// not print them again.
//
// A wait that must see NOTHING happen is the other kind (its window is the
// assertion) and does not belong here.
package hang

import (
	"bytes"
	"fmt"
	"runtime/pprof"
	"sync/atomic"
	"testing"
	"time"
)

const (
	// Full is the bound until a wait in this test binary has run out. A
	// busy CI host was seen stalling a goroutine for about 7 s; this is
	// well past that.
	Full = 60 * time.Second
	// AfterTrip is the bound once one has.
	AfterTrip = time.Second
)

var (
	tripped atomic.Bool
	dumped  atomic.Bool // the goroutine stacks went out with a failure
)

// maxDump caps the stacks printed with a hang: enough for a few thousand
// goroutines, short of flooding a CI log.
const maxDump = 1 << 20

// Bound is how long a wait may last now.
func Bound() time.Duration {
	if tripped.Load() {
		return AfterTrip
	}
	return Full
}

// After is time.After(Bound()), for a select. Its case must end in Fatal
// (or call Trip).
func After() <-chan time.Time { return time.After(Bound()) }

// Trip records that a wait ran out: later waits get AfterTrip.
func Trip() { tripped.Store(true) }

// Fatal trips the switch and fails t: what never happened within the
// bound the wait had (pass it: Bound may have changed since the wait began).
func Fatal(t testing.TB, bound time.Duration, format string, args ...any) {
	t.Helper()
	Trip()
	why := "taken as hung"
	if bound < Full {
		why = "cut short: an earlier wait in this test binary hung, see the first such failure"
	}
	stacks := ""
	if bound >= Full && dumped.CompareAndSwap(false, true) {
		stacks = "\n\n" + goroutines()
	}
	t.Fatalf("%s — nothing in %v, %s%s", fmt.Sprintf(format, args...), bound, why, stacks)
}

// goroutines is every goroutine's stack now, cut at maxDump.
func goroutines() string {
	var b bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&b, 2); err != nil {
		return fmt.Sprintf("goroutine stacks: %v", err)
	}
	out := b.Bytes()
	tail := ""
	if len(out) > maxDump {
		tail = fmt.Sprintf("\n... %d more bytes of goroutine stacks not shown", len(out)-maxDump)
		out = out[:maxDump]
	}
	return "goroutine stacks when this wait was taken as hung:\n" + string(out) + tail
}

// Poll checks cond every `every` until it holds (true) or the bound runs
// out (false, and the switch is tripped).
func Poll(every time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(Bound())
	for !cond() {
		if !time.Now().Before(deadline) {
			if cond() {
				return true
			}
			Trip()
			return false
		}
		time.Sleep(every)
	}
	return true
}

// Until is Poll that fails t when the bound runs out.
func Until(t testing.TB, every time.Duration, what string, cond func() bool) {
	t.Helper()
	b := Bound()
	if !Poll(every, cond) {
		Fatal(t, b, "waiting for %s", what)
	}
}
