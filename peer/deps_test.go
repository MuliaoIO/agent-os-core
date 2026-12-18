package peer

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// peer is in the core (PLAN §2.2 A: how a peer's identity is read is part
// of transport's client half), so it may depend on the standard library
// and other packages of this module only — every program that speaks
// Agent OS builds it in. Both platforms, so a file built on one of them
// only does not slip by.
func TestRepo_Peer_ImportsOnlyStdlibAndCore(t *testing.T) {
	const module = "github.com/MuliaoIO/agent-os-core/"
	const self = module + "peer"
	for _, goos := range []string{"darwin", "linux"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", self)
		cmd.Env = append(os.Environ(), "GOOS="+goos)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("GOOS=%s go list: %v\n%s", goos, err, out)
		}
		seen := 0
		for _, p := range strings.Fields(string(out)) {
			seen++
			if !strings.HasPrefix(p, module) {
				t.Errorf("GOOS=%s: peer depends on %s; a core package may use only the standard library and core packages", goos, p)
			}
		}
		if seen == 0 {
			t.Fatalf("GOOS=%s: go list printed no packages; expected at least peer itself", goos)
		}
	}
}
