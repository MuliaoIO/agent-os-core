// Package denied explains a permission refusal: when the kernel refuses
// this process on a path (a socket it dials, a file it reads), Report
// prints what the kernel judged by — this process's own credential, and the
// owner / group / mode of the path and of the directories above it — and
// which group, if any, the refusal comes down to, with the command that
// adds it.
//
// It is Core: every program that dials an agent-os door (agentctl, the
// agent's own admin command, a third-party client) hits the same refusals,
// and fsgroup, beside it, is the rule that makes them. It depends on the
// standard library, golang.org/x/sys/unix and Core's accounts
// (the group-add command it prints is the one accounts runs) only
// (TestRepo_Denied_ImportsOnlyStdlibUnixAccounts).
package denied

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/MuliaoIO/agent-os-core/accounts"
)

// DialingAgent is the report for a dial of an agent's socket that the
// kernel refused (EACCES / EPERM on the stat or the connect).
func DialingAgent(w io.Writer, name, addr string) {
	fmt.Fprintf(w, "error: permission denied dialing agent %s at %s\n", name, addr)
	Report(w, addr)
}

// Report follows a permission refusal on path with what the
// kernel judged it by: this process's own credential, and the owner /
// group / mode of path and of the directories above it, up to the first
// one this process can stat. The groups come from the process itself, not
// from the directory service: `id <user>` answers what the account is in
// now, while a process keeps the list it was started with (sudo fixes it
// when it starts the process), and only that list explains a refusal.
// Called only on the refusal branch; nothing on the success path pays for it.
func Report(w io.Writer, path string) {
	groups, gerr := ProcessGroups()
	writeReport(w, path, os.Geteuid(), os.Getegid(), groups, gerr)
}

// GroupAddCommand is the one-line fix for "user is not in group" on
// this platform: the command accounts.AddUserToGroup runs, with sudo.
func GroupAddCommand(user, group string) string {
	return "sudo " + strings.Join(accounts.GroupAddArgv(runtime.GOOS, user, group), " ")
}

// writeReport is Report for a given credential.
func writeReport(w io.Writer, path string, euid, egid int, groups []uint32, gerr error) {
	if gerr != nil {
		fmt.Fprintf(w, "  caller groups (this process): unknown (%v); euid %d, egid %d\n", gerr, euid, egid)
	} else {
		fmt.Fprintf(w, "  caller groups (this process): %v; euid %d, egid %d\n", groups, euid, egid)
	}
	entries := statUpward(path)
	for _, e := range entries {
		if e.err != nil {
			fmt.Fprintf(w, "  %s: cannot stat: %v\n", e.path, e.err)
			continue
		}
		fmt.Fprintf(w, "  %s: owner %s, group %s, mode %s (%04o)\n",
			e.path, uidLabel(e.uid), gidLabel(e.gid), e.mode, e.perm)
	}
	if gerr != nil || euid == 0 {
		return
	}
	missing := groupsGating(entries, uint32(euid), uint32(egid), groups)
	who := strconv.Itoa(euid)
	u, uerr := user.LookupId(who)
	if uerr == nil && u.Username != "" {
		who = u.Username
	}
	full := groupListFull(len(groups))
	accountGroups := -1
	if full && uerr == nil {
		if ids, err := u.GroupIds(); err == nil {
			accountGroups = len(ids)
		}
	}
	writeGroupVerdict(w, missing, full, len(groups), who, accountGroups)
}

// groupListFull: a list of n groups is at the credential's cap, so groups
// past it may be left out.
func groupListFull(n int) bool {
	return credGroupsMax > 0 && n >= credGroupsMax
}

// writeGroupVerdict is the last line of the report: what the groups do
// and do not explain. full: the list is at the credential's cap
// (credGroupsMax), so a group missing from it proves nothing — unless the
// account is in no more groups than the list holds, which is then all of
// them. accountGroups < 0: the account's own count is unknown.
func writeGroupVerdict(w io.Writer, missing []uint32, full bool, held int, who string, accountGroups int) {
	if len(missing) == 0 {
		fmt.Fprintln(w, "  no group that grants access above is missing from this process, so this is not about group membership; "+
			"look at the mode bits, an ACL (macOS: ls -led, Linux: getfacl, on each path above) or a sandbox")
		return
	}
	names := make([]string, len(missing))
	for i, gid := range missing {
		names[i] = groupLabel(gid)
	}
	if full && (accountGroups < 0 || accountGroups > held) {
		count := "more"
		if accountGroups >= 0 {
			count = strconv.Itoa(accountGroups)
		}
		fmt.Fprintf(w, "  not in this process's groups: %s. But this process holds %d groups, the most a macOS process credential keeps, "+
			"and the account is in %s (`id -G %s`): a group past the first %d is left out of the list, and the kernel either asks the "+
			"directory service about it at check time or does not see it at all. So the list cannot tell whether a group is missing, "+
			"and logging in again or restarting gives the same first %d; run it as the owner of the path, or with sudo\n",
			strings.Join(names, ", "), held, count, who, held, held)
		return
	}
	for i, gid := range missing {
		fmt.Fprintf(w, "  this process's groups do not include %s. `id %s` shows the account's groups as they are now: "+
			"if it lists that group, this process got its groups before the account was in it (they are fixed when a login, or sudo, "+
			"starts the process) — log in again or restart the process; if not, and this account should have this access, add it: %s\n",
			names[i], who, GroupAddCommand(who, groupNameOr(gid)))
	}
}

type statEntry struct {
	path     string
	err      error
	uid, gid uint32
	mode     os.FileMode
	perm     uint32 // the permission bits incl. setuid / setgid / sticky, as stat reports them
}

// statUpward stats path, then each directory above it, stopping after
// the first one that stats; the parent is always included, since a socket
// (or a file) is reached through it.
func statUpward(path string) []statEntry {
	var out []statEntry
	p := filepath.Clean(path)
	for {
		e := statEntry{path: p}
		fi, err := os.Stat(p)
		var pe *fs.PathError
		if errors.As(err, &pe) {
			e.err = pe.Err // the path is already on the line
		} else if err != nil {
			e.err = err
		} else {
			st := fi.Sys().(*syscall.Stat_t) // always, on darwin and linux
			e.uid, e.gid, e.mode, e.perm = st.Uid, st.Gid, fi.Mode(), uint32(st.Mode)&0o7777
		}
		out = append(out, e)
		parent := filepath.Dir(p)
		if parent == p || (e.err == nil && len(out) >= 2) {
			return out
		}
		p = parent
	}
}

// groupsGating is the gids of the stat'd entries whose group class
// grants something the other class does not, that this process does not
// own and whose group it holds neither as egid nor in its list — the
// groups whose absence can be the refusal. Whether the account should be
// in them is not something the bits can say.
func groupsGating(entries []statEntry, euid, egid uint32, groups []uint32) []uint32 {
	var out []uint32
	for _, e := range entries {
		if e.err != nil || e.uid == euid {
			continue
		}
		groupBits, otherBits := (e.perm>>3)&0o7, e.perm&0o7
		if groupBits&^otherBits == 0 || e.gid == egid || slices.Contains(groups, e.gid) || slices.Contains(out, e.gid) {
			continue
		}
		out = append(out, e.gid)
	}
	return out
}

func uidLabel(uid uint32) string {
	s := strconv.FormatUint(uint64(uid), 10)
	if u, err := user.LookupId(s); err == nil && u.Username != "" {
		return s + " (" + u.Username + ")"
	}
	return s
}

// groupLabel names a gid in a sentence: "gid 402 (agents)".
func groupLabel(gid uint32) string {
	return "gid " + gidLabel(gid)
}

// groupNameOr is the group's name, or a placeholder a person can fill in.
func groupNameOr(gid uint32) string {
	if n := groupName(gid); n != "" {
		return n
	}
	return fmt.Sprintf("<the group with gid %d>", gid)
}

func gidLabel(gid uint32) string {
	s := strconv.FormatUint(uint64(gid), 10)
	if n := groupName(gid); n != "" {
		return s + " (" + n + ")"
	}
	return s
}

// groupName is best effort: a gid that does not resolve prints as the
// number alone (a Linux build without cgo knows only /etc/group).
func groupName(gid uint32) string {
	if g, err := user.LookupGroupId(strconv.FormatUint(uint64(gid), 10)); err == nil {
		return g.Name
	}
	return ""
}
