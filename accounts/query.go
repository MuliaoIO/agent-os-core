package accounts

import (
	"errors"
	"fmt"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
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

// ErrNoSuchAccount is "there is no account by that name on this host".
// Lookup wraps it; any other error from Lookup means the account database
// could not be read, which callers must not take for "no such account".
var ErrNoSuchAccount = errors.New("no such account")

// Account is what the host's account database says about an account.
type Account struct {
	Name string
	UID  int
	GID  int    // primary group
	Home string // "" when the record has none
}

// Lookup finds an account by name from its record, through r: its uid,
// primary gid and home. LookupRecord is Lookup on this host.
//
// macOS reads the account's record in the local directory node (`dscl .
// -read /Users/<name>`), never the resolver (`id`, os/user): right after an
// account is created the resolver's cache can still miss it, or answer for
// a deleted one of the same name (#2175). Linux reads `getent passwd`, the
// name service every tool on the host goes through (os/user built without
// cgo reads only /etc/passwd).
//
// A name that could not be an account (empty, or one the command would
// read as a path or an option) is ErrNoSuchAccount without asking.
func Lookup(r Runner, goos, name string) (Account, error) {
	if notAName(name) {
		return Account{}, fmt.Errorf("account %q: %w", name, ErrNoSuchAccount)
	}
	if goos == "darwin" {
		return darwinLookup(r, name)
	}
	return passwdLookup(r, name)
}

// OSUser is the account in os/user's shape, for code whose seams take a
// *user.User (its groups are still read through os/user).
func (a Account) OSUser() *user.User {
	return &user.User{Username: a.Name, Uid: strconv.Itoa(a.UID), Gid: strconv.Itoa(a.GID), HomeDir: a.Home}
}

// notAName: a name that could not be an account — empty, or one a command
// would read as a path, a field separator or an option.
func notAName(name string) bool {
	return name == "" || strings.ContainsAny(name, "/:\n\x00") || strings.HasPrefix(name, "-")
}

// LookupRecord finds an account by name from its record on this host
// (Lookup with dscl / getent run from /usr/bin). An account created or
// deleted a moment ago is seen as it is now. Each call starts a process:
// for a step whose answer goes straight to a person ("there is no such
// account"), or that comes right after creating or deleting one — not for
// a daemon's every request (LookupHere).
func LookupRecord(name string) (Account, error) {
	return Lookup(systemBin{}, runtime.GOOS, name)
}

// LookupHere finds an account by name in this process, through the
// host's name service with its cache (os/user): no process is started,
// so it is for daemons and anything on a request path. An account created
// or deleted a moment ago may for a while be missing, or still be there
// (#2175); what must see it at once uses LookupRecord.
//
// Not there is ErrNoSuchAccount; any other failure is a read error, as
// with Lookup.
func LookupHere(name string) (Account, error) {
	if notAName(name) {
		return Account{}, fmt.Errorf("account %q: %w", name, ErrNoSuchAccount)
	}
	u, err := osUserLookup(name)
	var unknown user.UnknownUserError
	switch {
	case errors.As(err, &unknown):
		return Account{}, fmt.Errorf("account %q: %w", name, ErrNoSuchAccount)
	case err != nil:
		return Account{}, fmt.Errorf("look up account %q: %w", name, err)
	case u.Username != name:
		// Never another account's answer under this name (the getent
		// check in passwdLookup, kept here too).
		return Account{}, fmt.Errorf("account %q: %w", name, ErrNoSuchAccount)
	}
	uid, uerr := strconv.Atoi(u.Uid)
	gid, gerr := strconv.Atoi(u.Gid)
	if uerr != nil || gerr != nil {
		return Account{}, fmt.Errorf("look up account %q: non-numeric uid / gid %q / %q", name, u.Uid, u.Gid)
	}
	return Account{Name: name, UID: uid, GID: gid, Home: u.HomeDir}, nil
}

// osUserLookup is os/user.Lookup; a var so tests can answer for it.
var osUserLookup = user.Lookup

// systemBin runs the command from /usr/bin — where dscl (macOS) and getent
// (Linux) are — not whatever PATH finds: LookupRecord is called by root,
// where a PATH entry someone else can write would choose what root runs,
// and by programs whose environment may have no PATH at all.
type systemBin struct{}

func (systemBin) Run(name string, args ...string) (string, int, error) {
	return run(exec.Command(filepath.Join("/usr/bin", name), args...))
}

func darwinLookup(r Runner, name string) (Account, error) {
	out, code, err := r.Run("dscl", ".", "-read", "/Users/"+name, "UniqueID", "PrimaryGroupID", "NFSHomeDirectory")
	switch {
	case err != nil:
		return Account{}, fmt.Errorf("look up account %q: dscl: %w", name, err)
	case code == DsclNotFound:
		return Account{}, fmt.Errorf("account %q: %w", name, ErrNoSuchAccount)
	case code != 0:
		return Account{}, fmt.Errorf("look up account %q: dscl . -read /Users/%s: exit %d: %s", name, name, code, strings.TrimSpace(out))
	}
	// A key the record lacks is a "No such key" line, not a failure: a
	// record without a home is still an account (callers that need the
	// home refuse an empty one).
	vals := dsclAttrValues(out)
	uid, uerr := strconv.Atoi(vals["UniqueID"])
	gid, gerr := strconv.Atoi(vals["PrimaryGroupID"])
	if uerr != nil || gerr != nil {
		return Account{}, fmt.Errorf("look up account %q: dscl . -read /Users/%s: no numeric UniqueID / PrimaryGroupID in %q", name, name, strings.TrimSpace(out))
	}
	return Account{Name: name, UID: uid, GID: gid, Home: vals["NFSHomeDirectory"]}, nil
}

// getentNotFound is getent's exit code for a key that is not in the
// database.
const getentNotFound = 2

func passwdLookup(r Runner, name string) (Account, error) {
	out, code, err := r.Run("getent", "passwd", name)
	switch {
	case err != nil:
		return Account{}, fmt.Errorf("look up account %q: getent: %w", name, err)
	case code == getentNotFound:
		return Account{}, fmt.Errorf("account %q: %w", name, ErrNoSuchAccount)
	case code != 0:
		return Account{}, fmt.Errorf("look up account %q: getent passwd: exit %d: %s", name, code, strings.TrimSpace(out))
	}
	// name:passwd:uid:gid:gecos:home:shell
	f := strings.Split(strings.TrimSpace(out), ":")
	if len(f) < 7 {
		return Account{}, fmt.Errorf("look up account %q: getent passwd: unexpected output %q", name, strings.TrimSpace(out))
	}
	if f[0] != name {
		// getent takes a key that reads as a number for a uid (`getent
		// passwd 0` is root): the line is another account's, not one by
		// this name.
		return Account{}, fmt.Errorf("account %q: %w", name, ErrNoSuchAccount)
	}
	uid, uerr := strconv.Atoi(f[2])
	gid, gerr := strconv.Atoi(f[3])
	if uerr != nil || gerr != nil {
		return Account{}, fmt.Errorf("look up account %q: getent passwd: non-numeric uid / gid in %q", name, strings.TrimSpace(out))
	}
	return Account{Name: name, UID: uid, GID: gid, Home: f[5]}, nil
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

// UIDGID is the account's uid and primary gid; (-1, -1, false) when they
// cannot be read or there is no such account.
//
// Deprecated: use Lookup (or LookupRecord / LookupHere); it tells "no such
// account" from "could not read". To be removed (MuliaoIO/agent-os#4886).
func UIDGID(r Runner, goos, name string) (uid, gid int, ok bool) {
	a, err := Lookup(r, goos, name)
	if err != nil {
		return -1, -1, false
	}
	return a.UID, a.GID, true
}

// DarwinUserIDs reads an account's UniqueID and PrimaryGroupID from the
// local directory node (`dscl . -read`).
//
// Deprecated: use Lookup with goos "darwin". To be removed
// (MuliaoIO/agent-os#4886).
func DarwinUserIDs(r Runner, name string) (uid, gid int, err error) {
	a, err := Lookup(r, "darwin", name)
	if err != nil {
		return -1, -1, err
	}
	return a.UID, a.GID, nil
}

// HomeDir is the account's home directory as the host's account database
// has it; "" when it cannot be read.
//
// Deprecated: use Lookup (Account.Home). To be removed
// (MuliaoIO/agent-os#4886).
func HomeDir(r Runner, goos, name string) string {
	a, err := Lookup(r, goos, name)
	if err != nil {
		return ""
	}
	return a.Home
}
