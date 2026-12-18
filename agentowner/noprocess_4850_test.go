package agentowner_test

import (
	"testing"

	"github.com/MuliaoIO/agent-os-core/accounts/accountstest"
	"github.com/MuliaoIO/agent-os-core/agentowner"
)

// The daemon's real lookup of an account starts no process (#4850: a
// lookup that ran dscl made the console start listening 0.3 s late). This
// is the guard; a timing is not.
func TestSystemUser_LooksUpTheAccountInProcess(t *testing.T) {
	me := accountstest.Me(t)
	accountstest.NoProcess(t, "agentowner.System().User", func() error { _, err := agentowner.System().User(me); return err })
}
