package rundir

import (
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
	"github.com/MuliaoIO/agent-os-core/rundir/internal/seam"
)

func recoverString(f func()) (s string) {
	defer func() { s, _ = recover().(string) }()
	f()
	return ""
}

// The real runtime roots cannot be resolved by a test unless it swapped
// the base to a temp dir or allowed real path computation.
func TestGuard_RealRuntimeBasePanicsInTests(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		if s := recoverString(func() { _, _ = For(goos, "hermes", 1001) }); !strings.Contains(s, "REAL runtime root") {
			t.Fatalf("%s: panic %q, want the real-runtime-root refusal", goos, s)
		}
	}
	t.Run("allowed", func(t *testing.T) {
		agentaddrtest.AllowRealPathComputation(t)
		if _, err := For("linux", "hermes", 1001); err != nil {
			t.Fatal(err)
		}
	})
	prevD, prevL := seam.DarwinBase, seam.LinuxBase
	seam.DarwinBase, seam.LinuxBase = t.TempDir(), t.TempDir()
	t.Cleanup(func() { seam.DarwinBase, seam.LinuxBase = prevD, prevL })
	if _, err := For("linux", "hermes", 1001); err != nil {
		t.Fatal(err)
	}
}
