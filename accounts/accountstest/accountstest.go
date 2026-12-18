// Package accountstest lets a test check that a daemon's lookup of an
// account starts no process.
//
// A daemon asks for accounts on its request paths (an agent's socket,
// whether someone may manage an agent, an owner's mailbox); a lookup there
// that starts dscl / getent costs ~20 ms each time, and once made the
// console start listening 0.3 s late (#4850). Timing that is not a test:
// counting the processes is.
package accountstest

import (
	"os/user"
	"testing"

	"github.com/MuliaoIO/agent-os-core/accounts"
)

// Me is the account the test runs as: a name every lookup can find.
func Me(t testing.TB) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Skipf("no name for this process's uid: %v", err)
	}
	return u.Username
}

// NoProcess runs hot, a daemon's real lookup of an account (not a stand-in),
// and fails the test, naming what, if it started a process through package
// accounts or did not succeed. Not for parallel tests: a lookup running
// beside it would be counted too.
func NoProcess(t testing.TB, what string, hot func() error) {
	t.Helper()
	before := accounts.ProcessesStarted()
	err := hot()
	if n := accounts.ProcessesStarted() - before; n != 0 {
		t.Errorf("%s started %d process(es) to look up an account; a daemon's path must use accounts.LookupHere (in process), not LookupRecord / Lookup", what, n)
	}
	if err != nil {
		t.Errorf("%s: %v", what, err)
	}
}
