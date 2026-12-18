package accounts

import (
	"fmt"
	"strconv"
	"strings"
)

// DsclNotFound is dscl's exit code for a record or attribute that is not
// there (eDSRecordNotFound / eDSAttributeNotFound).
const DsclNotFound = 56

// UserExists reports whether an account named name resolves (`id -u`).
func UserExists(r Runner, name string) bool {
	_, code, _ := r.Run("id", "-u", name)
	return code == 0
}

// GroupExists reports whether a group named name exists: `getent group` on
// Linux, `dseditgroup -o read` on macOS (which has no getent). Both need
// exit 0 AND output: a real success always prints the group, so a bare
// exit 0 with nothing (a test stub's default) is not "exists".
func GroupExists(r Runner, goos, name string) bool {
	if goos == "darwin" {
		out, code, _ := r.Run("dseditgroup", "-o", "read", name)
		return code == 0 && strings.TrimSpace(out) != ""
	}
	out, code, _ := r.Run("getent", "group", name)
	return code == 0 && strings.TrimSpace(out) != ""
}

// UserInGroup reports whether account name is a member of group, as its
// supplementary group or its primary one. An error means "could not
// tell" — never read it as "not a member" (#2908).
//
// Linux asks about the one group it needs: the group's gid from `getent
// group` and the account's numeric gids from `id -G`. Not `id -nG`: GNU id
// names EVERY gid and exits 1 when one has just been removed (another
// agent's group deleted in parallel), which used to read as "not in it".
//
// macOS reads the directory records: listed in the group's
// GroupMembership (what `dseditgroup -o edit -a` writes), or the group is
// the account's primary one. A missing group or account is "not a
// member"; a dscl that cannot be read is an error.
func UserInGroup(r Runner, goos, name, group string) (bool, error) {
	if goos == "darwin" {
		return darwinUserInGroup(r, name, group)
	}
	gout, gcode, err := r.Run("getent", "group", group)
	if err != nil {
		return false, fmt.Errorf("getent group %s: %w", group, err)
	}
	if gcode == 2 { // getent: key not found — the group does not exist
		return false, nil
	}
	gid, ok := parseGroupGID(gout)
	if gcode != 0 || !ok {
		return false, fmt.Errorf("getent group %s: exit %d: %s", group, gcode, strings.TrimSpace(gout))
	}
	out, code, err := r.Run("id", "-G", name)
	if err != nil {
		return false, fmt.Errorf("id -G %s: %w", name, err)
	}
	fields := strings.Fields(strings.TrimSpace(out))
	if code != 0 || len(fields) == 0 {
		return false, fmt.Errorf("id -G %s: exit %d: %s", name, code, strings.TrimSpace(out))
	}
	for _, f := range fields {
		n, convErr := strconv.Atoi(f)
		if convErr != nil {
			return false, fmt.Errorf("id -G %s: unexpected output %q", name, strings.TrimSpace(out))
		}
		if n == gid {
			return true, nil
		}
	}
	return false, nil
}

func darwinUserInGroup(r Runner, name, group string) (bool, error) {
	members, err := DsclValues(r, "/Groups/"+group, "GroupMembership")
	if err != nil {
		return false, err
	}
	for _, m := range members {
		if m == name {
			return true, nil
		}
	}
	groupGID, err := DsclValues(r, "/Groups/"+group, "PrimaryGroupID")
	if err != nil || len(groupGID) == 0 {
		return false, err
	}
	userGID, err := DsclValues(r, "/Users/"+name, "PrimaryGroupID")
	if err != nil || len(userGID) == 0 {
		return false, err
	}
	return userGID[0] == groupGID[0], nil
}

// parseGroupGID reads the gid out of one `getent group` line
// (name:passwd:gid:members).
func parseGroupGID(line string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(line), ":")
	if len(parts) < 3 {
		return -1, false
	}
	g, err := strconv.Atoi(parts[2])
	if err != nil {
		return -1, false
	}
	return g, true
}

// UIDGID is the account's uid and primary gid; (-1, -1, false) when they
// cannot be read. macOS reads the directory record (DarwinUserIDs), with
// no fallback to `id`: a cache answer that disagrees with the record is
// exactly the wrong one (#2175).
func UIDGID(r Runner, goos, name string) (uid, gid int, ok bool) {
	if goos == "darwin" {
		u, g, err := DarwinUserIDs(r, name)
		if err != nil {
			return -1, -1, false
		}
		return u, g, true
	}
	uOut, uCode, _ := r.Run("id", "-u", name)
	gOut, gCode, _ := r.Run("id", "-g", name)
	if uCode != 0 || gCode != 0 {
		return -1, -1, false
	}
	u, err1 := strconv.Atoi(strings.TrimSpace(uOut))
	g, err2 := strconv.Atoi(strings.TrimSpace(gOut))
	if err1 != nil || err2 != nil {
		return -1, -1, false
	}
	return u, g, true
}

// DarwinUserIDs reads an account's UniqueID and PrimaryGroupID from the
// local directory node (`dscl . -read`).
func DarwinUserIDs(r Runner, name string) (uid, gid int, err error) {
	path := "/Users/" + name
	out, code, err := r.Run("dscl", ".", "-read", path, "UniqueID", "PrimaryGroupID")
	if err != nil {
		return -1, -1, fmt.Errorf("dscl -read %s: %w", path, err)
	}
	if code != 0 {
		return -1, -1, fmt.Errorf("dscl -read %s: exit %d: %s", path, code, strings.TrimSpace(out))
	}
	vals := dsclAttrValues(out)
	uid, uerr := strconv.Atoi(vals["UniqueID"])
	gid, gerr := strconv.Atoi(vals["PrimaryGroupID"])
	if uerr != nil || gerr != nil {
		return -1, -1, fmt.Errorf("dscl -read %s: no numeric UniqueID / PrimaryGroupID in %q", path, strings.TrimSpace(out))
	}
	return uid, gid, nil
}

// HomeDir is the account's home directory as the host's account database
// has it (dscl NFSHomeDirectory on macOS, `getent passwd` elsewhere); ""
// when it cannot be read — callers refuse rather than guess a path.
func HomeDir(r Runner, goos, name string) string {
	if goos == "darwin" {
		out, code, _ := r.Run("dscl", ".", "-read", "/Users/"+name, "NFSHomeDirectory")
		if code != 0 {
			return ""
		}
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimSpace(line)
			if v, ok := strings.CutPrefix(line, "NFSHomeDirectory:"); ok {
				return strings.TrimSpace(v)
			}
		}
		return ""
	}
	out, code, _ := r.Run("getent", "passwd", name)
	if code != 0 {
		return ""
	}
	// name:passwd:uid:gid:gecos:home:shell
	fields := strings.Split(strings.TrimSpace(out), ":")
	if len(fields) < 6 {
		return ""
	}
	return fields[5]
}

// dsclAttrValues parses `dscl . -read <path> <key>...` output into key →
// value. dscl prints "Key: value", or "Key:" with the value on the next,
// indented line when it is long.
func dsclAttrValues(out string) map[string]string {
	vals := map[string]string{}
	pending := ""
	for _, line := range strings.Split(out, "\n") {
		if pending != "" && strings.HasPrefix(line, " ") {
			vals[pending] = strings.TrimSpace(line)
			pending = ""
			continue
		}
		pending = ""
		k, v, ok := strings.Cut(line, ":")
		if !ok || k == "" || strings.HasPrefix(k, " ") {
			continue
		}
		if v = strings.TrimSpace(v); v == "" {
			pending = k
			continue
		}
		vals[k] = v
	}
	return vals
}

// DsclValues returns the values of a multi-valued dscl attribute. A
// missing record or attribute (exit 56) is an empty list, not an error;
// any other failure is.
func DsclValues(r Runner, path, key string) ([]string, error) {
	out, code, err := r.Run("dscl", ".", "-read", path, key)
	if err != nil {
		return nil, fmt.Errorf("dscl -read %s %s: %w", path, key, err)
	}
	if code == DsclNotFound {
		return nil, nil
	}
	if code != 0 {
		return nil, fmt.Errorf("dscl -read %s %s: exit %d: %s", path, key, code, strings.TrimSpace(out))
	}
	// "Key: v1 v2 v3", possibly wrapped onto continuation lines.
	out = strings.TrimSpace(out)
	if !strings.HasPrefix(out, key+":") {
		return nil, nil
	}
	return strings.Fields(strings.TrimPrefix(out, key+":")), nil
}

// UserRecordExists reports whether the account's record is there: on
// macOS the local directory node's (`dscl . -read /Users/<name>`, which
// agrees with a record the moment it is written or removed, #2175), else
// UserExists.
func UserRecordExists(r Runner, goos, name string) bool {
	if goos == "darwin" {
		_, code, _ := r.Run("dscl", ".", "-read", "/Users/"+name)
		return code == 0
	}
	return UserExists(r, name)
}
