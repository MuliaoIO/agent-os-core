package rundir

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
	"github.com/MuliaoIO/agent-os-core/rundir/internal/seam"
)

// One layout, used by the agent daemon, the workflow daemon and
// agentctl. These pin the shape so a second copy can't quietly appear.
func TestFor(t *testing.T) {
	agentaddrtest.AllowRealPathComputation(t) // checks the production paths' spelling; nothing is touched
	prev := seam.DarwinBase
	seam.DarwinBase = "/Library/AgentOS/run"
	t.Cleanup(func() { seam.DarwinBase = prev })

	if got, err := For("darwin", "hermes", 0); err != nil || got != "/Library/AgentOS/run/hermes" {
		t.Errorf("darwin = %q, %v", got, err)
	}
	if got, err := For("linux", "hermes", 501); err != nil || got != "/run/user/501" {
		t.Errorf("linux = %q, %v", got, err)
	}
	if _, err := For("darwin", "", 501); err == nil {
		t.Error("darwin accepted an empty user name")
	}
	if _, err := For("linux", "hermes", -1); err == nil {
		t.Error("linux accepted a missing uid")
	}
	if _, err := For("plan9", "hermes", 501); err == nil {
		t.Error("unsupported platform accepted")
	}
}

// The optional explicit identity is the whole point of sharing this
// resolver: the agent passes nothing and keeps deriving from $HOME; a
// caller whose unit told it who it is passes that name and never
// derives. Both land in the same directory layout.
func TestSelf_ExplicitUserWins(t *testing.T) {
	agentaddrtest.AllowRealPathComputation(t) // computes production paths for messages/assertions; nothing there is touched
	base := t.TempDir()
	prev := seam.DarwinBase
	seam.DarwinBase = base
	t.Cleanup(func() { seam.DarwinBase = prev })
	// The env override short-circuits everything; make sure it is unset
	// so we exercise the identity path.
	t.Setenv("AGENT_OS_RUNTIME_DIR", "")
	t.Setenv("XDG_RUNTIME_DIR", "")

	dir, err := Self("someone-else")
	if err != nil {
		t.Skipf("runtime dir not resolvable in this environment: %v", err)
	}
	switch {
	case strings.HasPrefix(dir, base):
		// darwin: keyed on the name we handed in
		if got := filepath.Base(dir); got != "someone-else" {
			t.Errorf("explicit user ignored: dir = %q", dir)
		}
	case strings.HasPrefix(dir, "/run/user/"):
		// linux: keyed on the uid; the name is accepted and unused
	default:
		t.Errorf("unexpected runtime dir %q", dir)
	}
}
