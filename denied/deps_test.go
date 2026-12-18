package denied

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Core, and the lowest of it: whatever dials a door can afford it. The
// standard library, golang.org/x/sys/unix (darwin reads the process's
// credential through it) and Core's accounts (the group-add command is
// defined once, there), nothing else.
func TestRepo_Denied_ImportsOnlyStdlibUnixAccounts(t *testing.T) {
	const self = "github.com/MuliaoIO/agent-os-core/denied"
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
			if p == self || p == "github.com/MuliaoIO/agent-os-core/accounts" || strings.HasPrefix(p, "golang.org/x/sys/") {
				continue
			}
			t.Errorf("GOOS=%s: denied depends on %s; it may use only the standard library, golang.org/x/sys/unix and accounts", goos, p)
		}
		if seen == 0 {
			t.Fatalf("GOOS=%s: go list printed no packages; expected at least denied itself", goos)
		}
	}
}
