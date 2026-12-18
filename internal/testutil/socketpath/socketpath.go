// Package socketpath provides a TempSock helper that returns a unix
// socket path short enough to satisfy macOS sun_path (104 bytes).
//
// Why: a test that does `filepath.Join(t.TempDir(), "x.sock")`
// works on Linux (sun_path is 108 bytes, $TMPDIR is /tmp) but fails on macOS
// with "bind: invalid argument": t.TempDir() roots under $TMPDIR (typically
// /var/folders/<2-char>/<hash>/T/<test-name><digits>/001/), ~70-90 bytes on
// its own, and the kernel rejects sun_path > 103 + NUL.
//
// TempSock roots under /tmp on every OS (/private/tmp in the Tart base
// image; CI runners always have /tmp), keeping paths < 50 bytes regardless
// of test name. The directory is removed on cleanup.
package socketpath

import (
	"os"
	"path/filepath"
	"testing"
)

// TempSock returns a short, unique path for a unix domain socket
// under /tmp. The parent directory is removed on test cleanup.
func TempSock(t *testing.T, name string) string {
	t.Helper()
	if name == "" {
		name = "sock"
	}
	dir, err := os.MkdirTemp("/tmp", "ao-*")
	if err != nil {
		t.Fatalf("MkdirTemp /tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, name)
}

// TempSockDir is like TempSock but returns the directory and the
// caller composes the socket basename. Useful when a test wants
// other files alongside the socket.
func TempSockDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ao-*")
	if err != nil {
		t.Fatalf("MkdirTemp /tmp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
