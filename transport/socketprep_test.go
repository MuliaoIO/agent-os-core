package transport

import (
	"bytes"
	"context"
	"github.com/MuliaoIO/agent-os-core/envelope"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// TestSecureSocketDir_AppliesMode: the centralized dir contract forces
// mode 0750 regardless of the dir's prior mode.
func TestSecureSocketDir_AppliesMode(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := secureSocketDir(dir, "", nil); err != nil {
		t.Fatalf("secureSocketDir: %v", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != socketDirMode {
		t.Errorf("dir mode = %#o, want %#o", got, socketDirMode)
	}
}

// TestSecureStagingDir_CreatesGroupWritable: the #1143 staging dir
// contract creates <runtimeDir>/inbox at 0770 (owner+group rwx),
// regardless of umask, so the gateway (an `agents` member) can write
// staged media. No setgid — the gateway chgrps what it stages
// explicitly (see relocateAttachments), because renamed-in files
// wouldn't inherit a setgid group anyway. Returns the staging path.
func TestSecureStagingDir_CreatesGroupWritable(t *testing.T) {
	// A restrictive umask must not defeat the explicit chmod.
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)

	runtimeDir := t.TempDir()
	staging, err := secureStagingDir(runtimeDir, "", nil)
	if err != nil {
		t.Fatalf("secureStagingDir: %v", err)
	}
	if want := filepath.Join(runtimeDir, "inbox"); staging != want {
		t.Errorf("staging path = %q, want %q", staging, want)
	}
	info, err := os.Stat(staging)
	if err != nil {
		t.Fatalf("stat staging: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("staging %q is not a dir", staging)
	}
	if got := info.Mode().Perm(); got != stagingDirMode {
		t.Errorf("staging mode = %#o, want %#o", got, stagingDirMode)
	}
	// Group must have write (the whole point: gateway writes here).
	if info.Mode().Perm()&0o070 != 0o070 {
		t.Errorf("staging group bits = %#o, want rwx", info.Mode().Perm()&0o070)
	}
	// Explicitly NOT setgid: we do not depend on group inheritance.
	if info.Mode()&os.ModeSetgid != 0 {
		t.Errorf("staging must not be setgid; mode=%v", info.Mode())
	}
}

// TestSecureStagingDir_Idempotent: re-running on an existing dir
// re-applies the mode (self-heal on every bind).
func TestSecureStagingDir_Idempotent(t *testing.T) {
	runtimeDir := t.TempDir()
	staging := filepath.Join(runtimeDir, "inbox")
	if err := os.MkdirAll(staging, 0o700); err != nil { // wrong mode
		t.Fatal(err)
	}
	if _, err := secureStagingDir(runtimeDir, "", nil); err != nil {
		t.Fatalf("secureStagingDir (2nd): %v", err)
	}
	info, _ := os.Stat(staging)
	if got := info.Mode().Perm(); got != stagingDirMode {
		t.Errorf("staging mode after re-secure = %#o, want %#o", got, stagingDirMode)
	}
}

// TestSecureSocket_AppliesMode: the socket-file contract forces 0770.
func TestSecureSocket_AppliesMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := secureSocket(p, "", nil); err != nil {
		t.Fatalf("secureSocket: %v", err)
	}
	info, _ := os.Stat(p)
	if got := info.Mode().Perm(); got != socketMode {
		t.Errorf("socket mode = %#o, want %#o", got, socketMode)
	}
}

// TestChgrpToGroup_EmptyGroupNoop: group="" is a deliberate no-op — no
// chgrp attempt, no warning (legacy / test callers keep owner group).
func TestChgrpToGroup_EmptyGroupNoop(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	chgrpToGroup(p, "", "socket", log.New(&buf, "", 0))
	if buf.Len() != 0 {
		t.Errorf("empty group should log nothing, got: %q", buf.String())
	}
}

// TestChgrpToGroup_MissingGroupBestEffort: a nonexistent group must NOT
// brick — chgrp fails, we warn and carry on (the #1112 migration-lockstep
// window). The file survives untouched.
func TestChgrpToGroup_MissingGroupBestEffort(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	chgrpToGroup(p, "no-such-group-zzz-1112", "socket", log.New(&buf, "", 0))
	if buf.Len() == 0 {
		t.Errorf("missing group should emit a warning")
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("file should survive a failed chgrp: %v", err)
	}
}

// TestBind_BestEffortGroupDoesNotBrick is the end-to-end guard for the
// centralized flow: binding with a group that doesn't exist still
// succeeds (best-effort chgrp) and applies the socket mode. This is the
// safety property that keeps a misordered migration from bricking agents.
func TestBind_BestEffortGroupDoesNotBrick(t *testing.T) {
	// Short /tmp path: macOS caps unix socket paths at ~104 bytes, and
	// t.TempDir() under /var/folders is already close to that.
	dir, err := os.MkdirTemp("/tmp", "b")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	addr := filepath.Join(dir, "a.sock")
	dispatch := func(ctx context.Context, in envelope.Envelope) (envelope.Envelope, bool) {
		return envelope.Envelope{}, false
	}
	var buf bytes.Buffer
	l, err := Bind(addr, dispatch, log.New(&buf, "", 0), WithSocketGroup("no-such-group-zzz-1112"))
	if err != nil {
		t.Fatalf("Bind should not fail on a missing group (best-effort): %v", err)
	}
	defer func() { _ = l.ln.Close() }()
	info, err := os.Stat(addr)
	if err != nil {
		t.Fatalf("socket not bound: %v", err)
	}
	if got := info.Mode().Perm(); got != socketMode {
		t.Errorf("socket mode = %#o, want %#o", got, socketMode)
	}
}
