// Package agentownertest points the agent registry (agentowner) at a temp
// dir for a test: tests do not run as root, and the levels above a temp dir
// are not root-only (/tmp is writable by everyone), so both stand-ins of
// the package — OwnedByRoot and Lstat — are set, and put back when the
// test ends. No command-line flag, environment variable or setting reaches
// them: only Go code in the test's own process.
package agentownertest

import (
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/agentowner/internal/seam"
)

// Use makes <temp>/registry/agents the registry, mode 0755, and returns it.
// The old place (agentowner.OldDir()) is <temp>/agentctl/agents, not there: on
// a host that has one, every "not copied yet" answer would name it; a test
// about that state makes it.
// Files in it count as root's; the levels above <temp> count as root's
// directories that only root may write. Everything at and under <temp> is
// judged by its real mode, so a test that makes a level group-writable sees
// the registry refused. Not parallel-safe (package variables).
func Use(t testing.TB) string {
	t.Helper()
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(top, 0o755); err != nil {
		t.Fatal(err)
	}
	prevDir, prevOld, prevRoot, prevLstat := seam.Dir, seam.OldDir, seam.OwnedByRoot, seam.Lstat
	seam.Dir = filepath.Join(top, "registry", "agents")
	seam.OldDir = filepath.Join(top, "agentctl", "agents")
	seam.OwnedByRoot = func(fs.FileInfo) bool { return true }
	seam.Lstat = func(p string) (fs.FileInfo, error) {
		if p == "/" || strings.HasPrefix(top, strings.TrimSuffix(p, "/")+"/") {
			return rootDir(filepath.Base(p)), nil
		}
		return os.Lstat(p)
	}
	t.Cleanup(func() {
		seam.Dir, seam.OldDir, seam.OwnedByRoot, seam.Lstat = prevDir, prevOld, prevRoot, prevLstat
	})
	for _, d := range []string{filepath.Dir(seam.Dir), seam.Dir} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return seam.Dir
}

// CopyMark is the file the package's install leaves in the registry
// once it has copied the records from the old place: a test that wants
// the copied state writes it.
const CopyMark = seam.CopyMark

// SwapDir points only the registry at dir (no stand-ins for the levels
// above it); restore puts it back.
func SwapDir(dir string) (restore func()) {
	prev := seam.Dir
	seam.Dir = dir
	return func() { seam.Dir = prev }
}

// SwapOwnedByRoot replaces the "owned by root" judgement; restore puts
// it back.
func SwapOwnedByRoot(fn func(fs.FileInfo) bool) (restore func()) {
	prev := seam.OwnedByRoot
	seam.OwnedByRoot = fn
	return func() { seam.OwnedByRoot = prev }
}

// SwapUser makes the system's directory (agentowner.System) look accounts
// up with fn; restore puts the real lookup back.
func SwapUser(fn func(name string) (*user.User, error)) (restore func()) {
	prev := seam.User
	seam.User = fn
	return func() { seam.User = prev }
}

// rootDir is a level above the temp dir, as Use's Lstat shows it.
type rootDir string

func (d rootDir) Name() string     { return string(d) }
func (rootDir) Size() int64        { return 0 }
func (rootDir) Mode() fs.FileMode  { return fs.ModeDir | 0o755 }
func (rootDir) ModTime() time.Time { return time.Time{} }
func (rootDir) IsDir() bool        { return true }
func (rootDir) Sys() any           { return nil }
