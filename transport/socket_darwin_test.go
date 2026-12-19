// Copyright 2026 The Muliao Authors.
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package transport

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/socketpath"
)

// On macOS nothing makes the agent's runtime leaf
// (/Library/AgentOS/run/<agent>) for it: Bind makes it under the shared
// base (ensureRuntimeDir), then applies the directory contract
// (secureSocketDir). Here the base is a short temp dir standing in for
// /Library/AgentOS/run.

func nopDispatch(context.Context, envelope.Envelope) (envelope.Envelope, bool) {
	return envelope.Envelope{}, false
}

// Bind makes the missing leaf, owned by the binding user, 0750 whatever
// the umask, and binds the socket in it at 0770.
func TestBindDarwin_MakesItsOwnRuntimeLeaf(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)

	leaf := filepath.Join(socketpath.TempSockDir(t), "hermes")
	addr := filepath.Join(leaf, "agent.sock")
	l, err := Bind(addr, nopDispatch, nil)
	if err != nil {
		t.Fatalf("Bind with no leaf yet: %v", err)
	}
	defer func() { _ = l.ln.Close() }()

	info, err := os.Stat(leaf)
	if err != nil {
		t.Fatalf("leaf not made: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("leaf %s is not a directory", leaf)
	}
	if got := info.Mode().Perm(); got != socketDirMode {
		t.Errorf("leaf mode = %#o; want %#o", got, socketDirMode)
	}
	if uid := info.Sys().(*syscall.Stat_t).Uid; int(uid) != os.Getuid() {
		t.Errorf("leaf owner uid = %d; want the binding user %d", uid, os.Getuid())
	}
	sock, err := os.Stat(addr)
	if err != nil {
		t.Fatalf("socket not bound: %v", err)
	}
	if sock.Mode()&os.ModeSocket == 0 || sock.Mode().Perm() != socketMode {
		t.Errorf("socket mode = %v; want a socket at %#o", sock.Mode(), socketMode)
	}
}

// The leaf is made at 0750 itself, not made open and narrowed after:
// with no umask at all it is still never group-writable or
// world-readable between mkdir and secureSocketDir. Again on an
// existing leaf it is a no-op.
func TestBindDarwin_LeafIsMadeClosed(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)

	leaf := filepath.Join(socketpath.TempSockDir(t), "hermes")
	if err := ensureRuntimeDir(leaf); err != nil {
		t.Fatalf("ensureRuntimeDir: %v", err)
	}
	info, err := os.Stat(leaf)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != socketDirMode {
		t.Errorf("leaf made at %#o with umask 0; want %#o", got, socketDirMode)
	}
	if err := ensureRuntimeDir(leaf); err != nil {
		t.Errorf("ensureRuntimeDir on an existing leaf: %v", err)
	}
}

// A base the agent cannot write (never provisioned for it) fails the
// bind, naming the directory; no socket appears anywhere else.
func TestBindDarwin_BaseNotWritableFailsLoud(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through a 0555 directory")
	}
	base := socketpath.TempSockDir(t)
	if err := os.Chmod(base, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(base, 0o755) })

	leaf := filepath.Join(base, "hermes")
	l, err := Bind(filepath.Join(leaf, "agent.sock"), nopDispatch, nil)
	if err == nil {
		_ = l.ln.Close()
		t.Fatal("Bind under an unwritable base succeeded")
	}
	if !strings.Contains(err.Error(), "mkdir socket parent "+leaf) {
		t.Errorf("err = %q; want it to name the directory it could not make", err)
	}
	if entries, _ := os.ReadDir(base); len(entries) != 0 {
		t.Errorf("base holds %d entries after the failed bind; want none", len(entries))
	}
}
