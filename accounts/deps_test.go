package accounts

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Core: whatever opens a door for itself can afford it. The standard
// library only.
func TestRepo_Accounts_ImportsOnlyStdlib(t *testing.T) {
	const self = "github.com/MuliaoIO/agent-os-core/accounts"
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
			if p != self {
				t.Errorf("GOOS=%s: accounts depends on %s; it may use only the standard library", goos, p)
			}
		}
		if seen == 0 {
			t.Fatalf("GOOS=%s: go list printed no packages; expected at least accounts itself", goos)
		}
	}
}
