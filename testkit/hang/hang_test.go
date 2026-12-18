package hang

import (
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

// fakeTB records what Fatal does with t: how often it marks itself a
// helper (so the failure names the caller's line) and what it says.
type fakeTB struct {
	testing.TB
	helpers int
	msg     string
}

func (f *fakeTB) Helper()                           { f.helpers++ }
func (f *fakeTB) Fatalf(format string, args ...any) { f.msg = format }

// One switch: tripping it here (the unqualified names are this package,
// hang.* is Core's) shortens Core's waits too, and Bound says
// so on both sides. The only test that trips it, so it runs alone.
func TestHang_OneSwitchWithCore(t *testing.T) {
	if Full != hang.Full || AfterTrip != hang.AfterTrip {
		t.Fatalf("Full %v / AfterTrip %v, Core's %v / %v", Full, AfterTrip, hang.Full, hang.AfterTrip)
	}
	if Bound() != Full || hang.Bound() != hang.Full {
		t.Fatalf("before a trip: Bound %v here, %v in Core; want Full", Bound(), hang.Bound())
	}
	if !Poll(0, func() bool { return true }) {
		t.Fatal("Poll on a cond that holds: false")
	}
	Until(t, 0, "a cond that holds", func() bool { return true })
	f := &fakeTB{TB: t}
	Fatal(f, Full, "waiting for %s", "x")
	if f.helpers < 2 || !strings.Contains(f.msg, "nothing in") {
		t.Fatalf("Fatal through testkit: %d Helper calls (want both layers), message %q", f.helpers, f.msg)
	}
	if Bound() != AfterTrip || hang.Bound() != hang.AfterTrip {
		t.Fatalf("after Fatal: Bound %v here, %v in Core; want AfterTrip on both", Bound(), hang.Bound())
	}
}
