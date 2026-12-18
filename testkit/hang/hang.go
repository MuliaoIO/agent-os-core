// Package hang bounds a test's wait for something that is sure to happen:
// a frame a stream is sure to write, a line a fake peer is sure to get, a
// hand-over the code under test is sure to make. The bound only tells a
// hung test from a slow one; how and why is the doc of Core's
// internal/testutil/hang, which this package hands on to tests outside
// Core: one implementation, one switch per test binary (a wait that runs
// out here shortens the later ones there too, and the other way round).
//
// For tests only: import it from _test.go files.
package hang

import (
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

const (
	// Full is the bound until a wait in this test binary has run out.
	Full = hang.Full
	// AfterTrip is the bound once one has.
	AfterTrip = hang.AfterTrip
)

// Bound is how long a wait may last now.
func Bound() time.Duration { return hang.Bound() }

// After is time.After(Bound()), for a select. Its case must end in Fatal
// (or call Trip).
func After() <-chan time.Time { return hang.After() }

// Trip records that a wait ran out: later waits get AfterTrip.
func Trip() { hang.Trip() }

// Fatal trips the switch and fails t: what never happened within the
// bound the wait had (pass it: Bound may have changed since the wait began).
func Fatal(t testing.TB, bound time.Duration, format string, args ...any) {
	t.Helper()
	hang.Fatal(t, bound, format, args...)
}

// Poll checks cond every `every` until it holds (true) or the bound runs
// out (false, and the switch is tripped).
func Poll(every time.Duration, cond func() bool) bool { return hang.Poll(every, cond) }

// Until is Poll that fails t when the bound runs out.
func Until(t testing.TB, every time.Duration, what string, cond func() bool) {
	t.Helper()
	hang.Until(t, every, what, cond)
}
