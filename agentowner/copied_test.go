package agentowner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentowner/internal/seam"
)

// NotCopied's three answers: no old place is false; the old place there and
// no mark is true, the mark there false again; an old place that cannot be
// looked at is an error, not "nothing to copy".
func TestNotCopied(t *testing.T) {
	useTempDir(t)
	if got, err := NotCopied(); got || err != nil {
		t.Errorf("no old place: %v, %v", got, err)
	}
	if err := os.MkdirAll(seam.OldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := NotCopied(); !got || err != nil {
		t.Errorf("old place, no mark: %v, %v", got, err)
	}
	if err := os.WriteFile(filepath.Join(seam.Dir, seam.CopyMark), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := NotCopied(); got || err != nil {
		t.Errorf("mark there: %v, %v", got, err)
	}

	if os.Geteuid() == 0 {
		t.Skip("root looks through a mode-000 directory")
	}
	parent := filepath.Dir(seam.OldDir)
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if got, err := NotCopied(); got || err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Errorf("old place cannot be looked at: %v, %v", got, err)
	}
}

// Ask without a record: "no owner" and --set only when the copy is done or
// there was nothing to copy; not copied, or that cannot be told, says so
// and points at status, with no --set (it would write a second owner).
func TestAskNotCopied(t *testing.T) {
	useTempDir(t)
	if got := Ask("hermes"); !strings.HasPrefix(got, "It has no owner yet.") {
		t.Errorf("nothing to copy: %q", got)
	}
	if err := os.MkdirAll(seam.OldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := Ask("hermes"); got != "This machine's agent records have not been copied to the new place yet; see `agentctl agent status --all`." {
		t.Errorf("not copied: %q", got)
	}
	if err := Write("hermes", Record{Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	if got := Ask("hermes"); got != "Ask its owner, alice." {
		t.Errorf("not copied, record there: %q", got)
	}
	if err := Remove("hermes"); err != nil {
		t.Fatal(err)
	}

	if os.Geteuid() == 0 {
		t.Skip("root looks through a mode-000 directory")
	}
	parent := filepath.Dir(seam.OldDir)
	if err := os.Chmod(parent, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o755) })
	if got := Ask("hermes"); got != "This machine's agent records could not be checked; see `agentctl agent status --all`." {
		t.Errorf("cannot tell: %q", got)
	}
	// The reason is not in those words; it is what the daemon logs.
	if err := problem("hermes"); err == nil || !strings.Contains(err.Error(), "cannot tell") {
		t.Errorf("problem when it cannot tell: %v", err)
	}
}
