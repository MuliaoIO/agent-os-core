package fsgroup

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestChgrp_EmptyGroupIsNoOp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := gidOf(t, path)
	if err := Chgrp(path, ""); err != nil {
		t.Fatalf("empty group must be a no-op, got %v", err)
	}
	if after := gidOf(t, path); after != before {
		t.Errorf("gid changed %d → %d on an empty group", before, after)
	}
}

// A group that does not exist must FAIL, and the failure must carry the
// system's own reason. Callers turn this into an operator-facing line —
// "no such group" and "operation not permitted" call for opposite fixes,
// so flattening both to "chgrp failed" would strand whoever reads the log.
func TestChgrp_MissingGroupReportsReason(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Chgrp(path, "no-such-grp-1593")
	if err == nil {
		t.Fatal("expected an error for a nonexistent group")
	}
	msg := err.Error()
	for _, want := range []string{"no-such-grp-1593", path} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q missing %q", msg, want)
		}
	}
	// chgrp(1)'s own stderr — the reason — must survive.
	if !strings.Contains(strings.ToLower(msg), "group") {
		t.Errorf("error %q does not carry chgrp's reason", msg)
	}
}

func TestChgrp_AppliesJoinableGroup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f")
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, gid := otherGroup(t, gidOf(t, path))
	if err := Chgrp(path, name); err != nil {
		t.Fatalf("Chgrp(%q): %v", name, err)
	}
	if got := gidOf(t, path); got != gid {
		t.Errorf("gid = %d, want %d (group %q)", got, gid, name)
	}
}

func gidOf(t *testing.T, path string) int {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("stat %s: no syscall.Stat_t", path)
	}
	return int(st.Gid)
}

// otherGroup returns a group the test process belongs to whose gid is
// not `exclude` — so a passing test cannot be explained by the file
// already being in that group.
func otherGroup(t *testing.T, exclude int) (string, int) {
	t.Helper()
	gidsOut, err := exec.Command("id", "-G").Output()
	if err != nil {
		t.Skipf("id -G unavailable: %v", err)
	}
	namesOut, err := exec.Command("id", "-Gn").Output()
	if err != nil {
		t.Skipf("id -Gn unavailable: %v", err)
	}
	gids, names := strings.Fields(string(gidsOut)), strings.Fields(string(namesOut))
	if len(gids) != len(names) {
		t.Skipf("id -G / id -Gn disagree (%d vs %d)", len(gids), len(names))
	}
	for i, raw := range gids {
		g, err := strconv.Atoi(raw)
		if err != nil || g == exclude {
			continue
		}
		return names[i], g
	}
	t.Skip("no second group available to chgrp to")
	return "", 0
}
