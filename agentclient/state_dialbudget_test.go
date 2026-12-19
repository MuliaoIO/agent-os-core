package agentclient

import (
	"os"
	"testing"

	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

// TestMain: every StateSender in these tests dials a receiver this process
// is serving (or a path with nothing there, which fails at once). How long
// a dial to it takes is the host's business, so StateDialBudget, the one
// real-time bound in StateSender, gets the bound of a wait instead. With
// the 200 ms default, a host that stalled the dialing goroutine past it
// failed that dial; on the tests' own clock the redial then waits out a
// backoff no Send reaches, and a test waiting for the next open was taken
// as hung. No test here is about StateDialBudget; the dial's own timeout
// and its one retry are dial_test.go's, through its hooks.
func TestMain(m *testing.M) {
	StateDialBudget = hang.Full
	os.Exit(m.Run())
}
