package agentowner

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentowner/internal/seam"
)

// The real stat, as root (in a guest, `sudo go test`): a registry under a
// root-owned directory made at / passes every level; making one level
// group-writable, or giving the file to another account, makes it
// unreadable. Skipped unless run as root.
func TestRegistryRealStatAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: run in a guest with sudo")
	}
	top, err := os.MkdirTemp("/", "agentowner-registry-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(top) })
	if top, err = filepath.EvalSymlinks(top); err != nil {
		t.Fatal(err)
	}
	chmod(t, top, 0o755)
	prev := seam.Dir
	seam.Dir = filepath.Join(top, "registry", "agents")
	t.Cleanup(func() { seam.Dir = prev })
	me, err := user.Current() // root
	if err != nil {
		t.Fatal(err)
	}
	if err := Write(me.Username, Record{UID: 0, HasUID: true}); err != nil {
		t.Fatal(err)
	}
	if got, err := System().Agents(); err != nil || strings.Join(got, ",") != me.Username {
		t.Fatalf("Agents = %q, %v; want %s", got, err, me.Username)
	}

	chmod(t, filepath.Join(top, "registry"), 0o775)
	if _, err := System().Agents(); err == nil || !strings.Contains(err.Error(), "every level from / down") {
		t.Errorf("a group-writable level: Agents = %v; want unreadable", err)
	}
	chmod(t, filepath.Join(top, "registry"), 0o755)

	if err := os.Chown(Path(me.Username), 1, -1); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(me.Username); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a record not root's: Read = %v; want unreadable", err)
	}
}
