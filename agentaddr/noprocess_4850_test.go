package agentaddr_test

import (
	"testing"

	"github.com/MuliaoIO/agent-os-core/accounts/accountstest"
	"github.com/MuliaoIO/agent-os-core/agentaddr"
	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
)

// The daemon's real lookup of an account starts no process (#4850: a
// lookup that ran dscl made the console start listening 0.3 s late). This
// is the guard; a timing is not.
func TestAgentPaths_LookUpTheAccountInProcess(t *testing.T) {
	agentaddrtest.AllowRealPathComputation(t)
	me := accountstest.Me(t)
	accountstest.NoProcess(t, "agentaddr.AgentHome", func() error { _, err := agentaddr.AgentHome(me); return err })
	accountstest.NoProcess(t, "agentaddr.SocketPath", func() error { _, err := agentaddr.SocketPath(me); return err })
}
