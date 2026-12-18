package svcunits

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// svcunits is Core: agentctl and the console both read it, so it reaches
// into neither, nor anything else of this module — the standard library
// only. Both platforms: a file built only on one of them must not slip by.
func TestRepo_Svcunits_ImportsOnlyStdlib(t *testing.T) {
	const self = "github.com/MuliaoIO/agent-os-core/svcunits"
	for _, goos := range []string{"darwin", "linux"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", self)
		cmd.Env = append(os.Environ(), "GOOS="+goos)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("GOOS=%s go list: %v\n%s", goos, err, out)
		}
		var seen int
		for _, p := range strings.Fields(string(out)) {
			seen++
			if p != self {
				t.Errorf("GOOS=%s: svcunits depends on %s; it may use only the standard library", goos, p)
			}
		}
		if seen == 0 {
			t.Fatalf("GOOS=%s: go list printed no packages; expected at least svcunits itself", goos)
		}
	}
}
