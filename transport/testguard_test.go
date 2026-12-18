package transport

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
)

func recoverString(f func()) (s string) {
	defer func() { s, _ = recover().(string) }()
	f()
	return ""
}

// Binding over a stale socket file under a real root: the guard stops it
// BEFORE the stale file is removed — never "refused, but the file is
// already gone". The "real root" is a temp dir here (the only way to
// put a file under one in a test).
func TestGuard_BindStopsBeforeRemovingTheStaleSocket(t *testing.T) {
	root, err := os.MkdirTemp("", "rr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	addr := filepath.Join(root, "agent.sock")
	ln, err := net.Listen("unix", addr) // a stale socket file: bound, then closed without unlinking
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()

	agentaddrtest.AddRealSocketRootForTest(t, root)
	for _, probe := range []bool{false, true} {
		s := recoverString(func() { _, _ = BindSocketFile(addr, "", probe, nil) })
		if !strings.Contains(s, "REAL socket") {
			t.Fatalf("probe=%v: panic %q, want the real-socket refusal", probe, s)
		}
		if fi, err := os.Lstat(addr); err != nil || fi.Mode()&os.ModeSocket == 0 {
			t.Fatalf("probe=%v: the stale socket file is gone or changed (%v) — it was removed before the guard", probe, err)
		}
	}
}
