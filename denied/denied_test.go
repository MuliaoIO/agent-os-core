package denied

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// refusedSocket listens on a socket in a short /tmp directory (the AF_UNIX
// path limit is 104 on macOS). The refusals below come from mode bits this
// user sets on its own files, so they need no root and touch nothing
// outside /tmp.
func refusedSocket(t *testing.T) (dir, addr string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root is not refused by mode bits")
	}
	dir, err := os.MkdirTemp("/tmp", "denied-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o700)
		_ = os.RemoveAll(dir)
	})
	addr = filepath.Join(dir, "agent.sock")
	l, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return dir, addr
}

// DialingAgent: the error line, this process's own groups, and one stat
// line per path up to the first that stats.
func TestDialingAgent(t *testing.T) {
	dir, addr := refusedSocket(t)
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	DialingAgent(&b, "alice", addr)
	out := b.String()
	if !strings.HasPrefix(out, "error: permission denied dialing agent alice at "+addr+"\n") {
		t.Errorf("first line:\n%s", out)
	}
	groups, err := ProcessGroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		fmt.Sprintf("  caller groups (this process): %v; euid %d, egid %d\n", groups, os.Geteuid(), os.Getegid()),
		"  " + addr + ": cannot stat: ",
		fmt.Sprintf("  %s: owner %d", dir, os.Geteuid()),
		"mode d--------- (0000)\n",
		"so this is not about group membership; look at the mode bits, an ACL",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
}

func TestGroupAddCommand(t *testing.T) {
	want := "sudo usermod -aG agents alice"
	if runtime.GOOS == "darwin" {
		want = "sudo dseditgroup -o edit -a alice -t user agents"
	}
	if got := GroupAddCommand("alice", "agents"); got != want {
		t.Errorf("GroupAddCommand = %q, want %q", got, want)
	}
}

func TestGroupsGating(t *testing.T) {
	const me, other, egid = 501, 600, 20
	entry := func(uid, gid, perm uint32) statEntry {
		return statEntry{path: "/x", uid: uid, gid: gid, perm: perm}
	}
	cases := []struct {
		name    string
		entries []statEntry
		groups  []uint32
		want    []uint32
	}{
		{"group grants more than other, not held", []statEntry{entry(other, 402, 0o750)}, []uint32{12}, []uint32{402}},
		{"held in the list", []statEntry{entry(other, 402, 0o750)}, []uint32{12, 402}, nil},
		{"held only as egid", []statEntry{entry(other, egid, 0o750)}, []uint32{12}, nil},
		{"own file: owner bits decide", []statEntry{entry(me, 402, 0o700)}, []uint32{12}, nil},
		{"other has the same rights as group", []statEntry{entry(other, 0, 0o755)}, []uint32{12}, nil},
		{"unstattable entry skipped", []statEntry{{path: "/x", err: os.ErrPermission}}, []uint32{12}, nil},
		{"each gid once", []statEntry{entry(other, 402, 0o660), entry(other, 402, 0o750)}, []uint32{12}, []uint32{402}},
	}
	for _, c := range cases {
		if got := groupsGating(c.entries, me, egid, c.groups); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

// The last line says only what the groups prove.
func TestWriteGroupVerdict(t *testing.T) {
	const gid = 3999999 // no such group: printed as a number and a placeholder
	verdict := func(missing []uint32, full bool, accountGroups int) string {
		var b bytes.Buffer
		writeGroupVerdict(&b, missing, full, 16, "alice", accountGroups)
		return b.String()
	}
	none := verdict(nil, false, -1)
	for _, want := range []string{"not about group membership", "the mode bits, an ACL", "ls -led", "getfacl", "on each path above", "sandbox"} {
		if !strings.Contains(none, want) {
			t.Errorf("nothing missing: no %q in %q", want, none)
		}
	}
	short := verdict([]uint32{gid}, false, -1)
	for _, want := range []string{"do not include gid 3999999", "`id alice`", "log in again or restart", "if not, and this account should have this access, add it: ", "<the group with gid 3999999>"} {
		if !strings.Contains(short, want) {
			t.Errorf("missing, list not full: no %q in %q", want, short)
		}
	}
	full := verdict([]uint32{gid}, true, 24)
	for _, want := range []string{"not in this process's groups: gid 3999999", "holds 16 groups, the most a macOS process credential keeps", "the account is in 24 (`id -G alice`)", "cannot tell whether a group is missing"} {
		if !strings.Contains(full, want) {
			t.Errorf("missing, list full: no %q in %q", want, full)
		}
	}
	for _, unwanted := range []string{"got its groups before", "add it: "} {
		if strings.Contains(full, unwanted) {
			t.Errorf("list full: says %q, which a truncated list cannot back: %q", unwanted, full)
		}
	}
	// In exactly as many groups as the list holds: the list is all of them,
	// and the missing group is really missing.
	whole := verdict([]uint32{gid}, true, 16)
	if !strings.Contains(whole, "got its groups before") || strings.Contains(whole, "cannot tell") {
		t.Errorf("account in 16 groups, list of 16: should read as a real miss: %q", whole)
	}
}

// The whole report for a credential whose group list is at the cap: a
// directory gated by a group the list lacks reads as "cannot tell" on
// darwin, as a plain miss where there is no cap.
func TestDeniedReport_FullList(t *testing.T) {
	dir, addr := refusedSocket(t)
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	dirGID := fi.Sys().(*syscall.Stat_t).Gid
	groups := make([]uint32, 16)
	for i := range groups {
		groups[i] = 3999900 + uint32(i) // none of them dir's group
	}
	// A uid that owns nothing here and resolves to no account, so the
	// directory's group is what gates it.
	const stranger = 3999999
	var b bytes.Buffer
	writeReport(&b, addr, stranger, stranger, groups, nil)
	out := b.String()
	if !strings.Contains(out, fmt.Sprintf("gid %d", dirGID)) {
		t.Fatalf("the directory's group is not named:\n%s", out)
	}
	if credGroupsMax == 16 {
		if !strings.Contains(out, "the most a macOS process credential keeps") || strings.Contains(out, "got its groups before") {
			t.Errorf("darwin, 16 groups: should say the list cannot tell:\n%s", out)
		}
	} else if !strings.Contains(out, "got its groups before") {
		t.Errorf("no cap: 16 groups is a whole list, the miss is real:\n%s", out)
	}
}
