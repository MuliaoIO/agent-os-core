package agentowner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/accounts"
	"github.com/MuliaoIO/agent-os-core/agentowner/internal/seam"
)

// useTempDir points the registry at <temp>/registry/agents, whose files
// count as root's (the tests do not run as root); the levels above <temp>
// count as root's root-only directories. agentownertest.Use does the same
// for other packages; it cannot be imported here (it imports this package).
// The old place (OldDir) is <temp>/agentctl/agents, not there. Returns <temp>.
func useTempDir(t *testing.T) string {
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
			return aboveTemp{}, nil
		}
		return os.Lstat(p)
	}
	t.Cleanup(func() { seam.Dir, seam.OldDir, seam.OwnedByRoot, seam.Lstat = prevDir, prevOld, prevRoot, prevLstat })
	if err := os.MkdirAll(seam.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return top
}

// aboveTemp is a level above the temp dir: root's, writable by root only.
type aboveTemp struct{}

func (aboveTemp) Name() string       { return "above" }
func (aboveTemp) Size() int64        { return 0 }
func (aboveTemp) Mode() fs.FileMode  { return fs.ModeDir | 0o755 }
func (aboveTemp) ModTime() time.Time { return time.Time{} }
func (aboveTemp) IsDir() bool        { return true }
func (aboveTemp) Sys() any           { return nil }

func writeRaw(t *testing.T, agent, body string) {
	t.Helper()
	if err := os.WriteFile(Path(agent), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRecordRoundTrip(t *testing.T) {
	useTempDir(t)
	if err := Write("hermes", Record{UID: 4242, HasUID: true, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(Path("hermes"))
	if err != nil || fi.Mode().Perm() != 0o644 {
		t.Fatalf("record mode = %v, %v; want 0644", fi, err)
	}
	raw, _ := os.ReadFile(Path("hermes"))
	if string(raw) != "uid=4242\nowner=alice\n" {
		t.Errorf("record = %q", raw)
	}
	rec, err := Read("hermes")
	if err != nil || rec != (Record{UID: 4242, HasUID: true, Owner: "alice"}) {
		t.Errorf("Read = %+v, %v", rec, err)
	}
	// No temp file left behind.
	ents, _ := os.ReadDir(seam.Dir)
	if len(ents) != 1 {
		t.Errorf("files in the record dir: %v", ents)
	}
}

func TestRecordRead(t *testing.T) {
	useTempDir(t)
	for _, c := range []struct {
		name, body string
		want       Record
		err        string
	}{
		{"old mark, no owner", "uid=7\n", Record{UID: 7, HasUID: true}, ""},
		{"any order, unknown keys", "note=x\nowner=alice\n\nuid=7\nwhatever\n", Record{UID: 7, HasUID: true, Owner: "alice"}, ""},
		{"owner only", "owner=alice\n", Record{Owner: "alice"}, ""},
		{"two owners", "uid=7\nowner=alice\nowner=mallory\n", Record{}, "more than one owner"},
		{"empty owner", "uid=7\nowner=\n", Record{}, "account name"},
		{"bad uid", "uid=x\n", Record{}, "does not hold a uid"},
		{"two uids", "uid=7\nuid=8\n", Record{}, "more than one uid"},
	} {
		writeRaw(t, "a", c.body)
		rec, err := Read("a")
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: err = %v; want %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || rec != c.want {
			t.Errorf("%s: Read = %+v, %v; want %+v", c.name, rec, err, c.want)
		}
	}
	if _, err := Read("missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing record: err = %v; want not-exist", err)
	}
}

// A record anyone but root could have written is no record.
func TestRecordUntrusted(t *testing.T) {
	for _, c := range []struct {
		name  string
		setup func(t *testing.T)
	}{
		{"file not root's", func(t *testing.T) {
			seam.OwnedByRoot = func(fi fs.FileInfo) bool { return fi.IsDir() }
		}},
		{"file group-writable", func(t *testing.T) {
			if err := os.Chmod(Path("hermes"), 0o664); err != nil {
				t.Fatal(err)
			}
		}},
		{"dir writable by others", func(t *testing.T) {
			if err := os.Chmod(seam.Dir, 0o777); err != nil {
				t.Fatal(err)
			}
		}},
		{"parent writable by group", func(t *testing.T) {
			if err := os.Chmod(filepath.Dir(seam.Dir), 0o775); err != nil {
				t.Fatal(err)
			}
		}},
		{"dir not root's", func(t *testing.T) {
			seam.OwnedByRoot = func(fi fs.FileInfo) bool { return !fi.IsDir() }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			useTempDir(t)
			if err := os.Chmod(filepath.Dir(seam.Dir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := Write("hermes", Record{UID: 1, HasUID: true, Owner: "alice"}); err != nil {
				t.Fatal(err)
			}
			c.setup(t)
			if rec, err := Read("hermes"); err == nil || errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Read = %+v, %v; want an untrusted-record error", rec, err)
			}
			// Not "no owner": it says it cannot read it, why, and the
			// command that shows an admin the same.
			if got := Ask("hermes"); got != "Its owner record couldn't be read. An admin can see why with:\nsudo agentctl agent owner --name hermes" {
				t.Errorf("Ask with an untrusted record = %q", got)
			}
			if problem("hermes") == nil {
				t.Error("problem says the record reads fine")
			}
		})
	}
}

func TestRemoveAndNames(t *testing.T) {
	useTempDir(t)
	for _, n := range []string{"a", "b"} {
		if err := Write(n, Record{Owner: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	if got := strings.Join(Names(), ","); got != "a,b" {
		t.Errorf("Names = %q", got)
	}
	if err := Remove("a"); err != nil {
		t.Fatal(err)
	}
	if err := Remove("a"); err != nil {
		t.Errorf("removing a missing record: %v", err)
	}
	if got := strings.Join(Names(), ","); got != "b" {
		t.Errorf("Names after remove = %q", got)
	}
}

// fakeDirectory is a small host: groups by name, accounts by name, and
// their supplementary groups.
func fakeDirectory() Directory {
	groups := map[string]string{"hermes": "601", "staff": "20", "athena": "602"}
	users := map[string]*user.User{
		"root":   {Username: "root", Uid: "0", Gid: "0"},
		"toor":   {Username: "toor", Uid: "0", Gid: "20"},      // another name for uid 0
		"hermes": {Username: "hermes", Uid: "601", Gid: "601"}, // the agent itself
		"alice":  {Username: "alice", Uid: "501", Gid: "20"},   // in hermes as a member
		"prim":   {Username: "prim", Uid: "502", Gid: "601"},   // hermes is its primary group
		"talker": {Username: "talker", Uid: "503", Gid: "20"},  // only in agents
		"athena": {Username: "athena", Uid: "602", Gid: "602"}, // another agent
		"helper": {Username: "helper", Uid: "603", Gid: "603"}, // another agent, put in hermes
		"broken": {Username: "broken", Uid: "504", Gid: "20"},  // its groups cannot be read
	}
	supp := map[string][]string{
		"alice":  {"20", "601", "700"},
		"talker": {"20", "700"},
		"athena": {"602", "700"},
		"helper": {"603", "601", "700"},
	}
	return Directory{
		User: func(name string) (*user.User, error) {
			if u, ok := users[name]; ok {
				return u, nil
			}
			return nil, fmt.Errorf("account %q: %w", name, accounts.ErrNoSuchAccount) // as accounts.LookupHere says it
		},
		Group: func(name string) (*user.Group, error) {
			if gid, ok := groups[name]; ok {
				return &user.Group{Name: name, Gid: gid}, nil
			}
			return nil, user.UnknownGroupError(name)
		},
		GroupIDs: func(u *user.User) ([]string, error) {
			if u.Username == "broken" {
				return nil, errors.New("directory service did not answer")
			}
			return supp[u.Username], nil
		},
	}
}

func TestMayManage(t *testing.T) {
	d := fakeDirectory()
	for _, c := range []struct {
		account, agent string
		want, err      bool
	}{
		{"root", "hermes", true, false},
		{"toor", "hermes", true, false},
		{"hermes", "hermes", true, false},
		{"alice", "hermes", true, false},
		{"prim", "hermes", true, false},
		{"helper", "hermes", true, false}, // another agent its group lists
		{"talker", "hermes", false, false},
		{"athena", "hermes", false, false},
		{"alice", "no-group", false, false}, // no group of its name: root and itself only
		{"no-group", "no-group", true, false},
		{"nobody-here", "hermes", false, true},
		{"broken", "hermes", false, true},
		{"", "hermes", false, false},
	} {
		got, err := d.MayManage(c.account, c.agent)
		if got != c.want || (err != nil) != c.err {
			t.Errorf("MayManage(%s, %s) = %v, %v; want %v (error: %v)", c.account, c.agent, got, err, c.want, c.err)
		}
	}
}

// A group lookup that fails for another reason than "no such group" is
// "could not tell", not "no".
func TestMayManageGroupLookupFails(t *testing.T) {
	d := fakeDirectory()
	d.Group = func(string) (*user.Group, error) { return nil, errors.New("opendirectoryd did not answer") }
	if ok, err := d.MayManage("alice", "hermes"); ok || err == nil {
		t.Errorf("MayManage = %v, %v; want false with an error", ok, err)
	}
}

// The system directory answers for this host: an account manages itself,
// and a name with no group has no one else. Nothing here depends on who
// else is in which group.
func TestMayManageSystem(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := System().MayManage(me.Username, "no-such-group-4259"); err != nil || ok {
		t.Errorf("an agent with no group of its name = %v, %v; want only root and itself", ok, err)
	}
	if ok, err := System().MayManage(me.Username, me.Username); err != nil || !ok {
		t.Errorf("%s managing itself = %v, %v; want true", me.Username, ok, err)
	}
}

func TestRefusal(t *testing.T) {
	useTempDir(t)
	if err := Write("hermes", Record{UID: 1, HasUID: true, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	if got, want := Refusal("hermes", "photo"), "Only people who manage hermes can change its photo. Ask its owner, alice."; got != want {
		t.Errorf("with an owner:\n got %q\nwant %q", got, want)
	}
	if err := Write("hermes", Record{UID: 1, HasUID: true}); err != nil {
		t.Fatal(err)
	}
	want := "Only people who manage hermes can change its keys. It has no owner yet. An admin can set one with:\nsudo agentctl agent owner --name hermes --set <account>"
	if got := Refusal("hermes", "keys"); got != want {
		t.Errorf("without an owner:\n got %q\nwant %q", got, want)
	}
	if got := Refusal("nobody", "keys"); !strings.HasSuffix(got, "\nsudo agentctl agent owner --name nobody --set <account>") {
		t.Errorf("without a record: %q", got)
	}
}

// Root's umask does not decide the directories' mode: under 077 they would
// be 0700 and no agent could read its owner.
func TestWriteMakesReadableDirsUnderUmask077(t *testing.T) {
	useTempDir(t)
	if err := os.RemoveAll(filepath.Dir(seam.Dir)); err != nil {
		t.Fatal(err)
	}
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })
	if err := Write("hermes", Record{UID: 1, HasUID: true, Owner: "alice"}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{filepath.Dir(seam.Dir), seam.Dir} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("%s: %v, %v; want 0755", d, fi.Mode().Perm(), err)
		}
	}
	if fi, _ := os.Stat(Path("hermes")); fi.Mode().Perm() != 0o644 {
		t.Errorf("record mode %v, want 0644", fi.Mode().Perm())
	}
	// A directory already there keeps its mode (checkDir judges it).
	if err := os.Chmod(seam.Dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := Write("hermes", Record{UID: 1, HasUID: true, Owner: "kevin"}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(seam.Dir); fi.Mode().Perm() != 0o750 {
		t.Errorf("an existing directory was changed to %v", fi.Mode().Perm())
	}
}

// The log gets an unreadable record once, again when the reason changes,
// and nothing for a record that reads (or is missing).
func TestProblemLogOnce(t *testing.T) {
	useTempDir(t)
	var l ProblemLog
	var got []string
	note := func() { l.Note("hermes", func(err error) { got = append(got, err.Error()) }) }
	note() // missing: nothing
	writeRaw(t, "hermes", "owner=a\nowner=b\n")
	note()
	note()
	writeRaw(t, "hermes", "uid=x\n")
	note()
	writeRaw(t, "hermes", "owner=a\n")
	note()
	writeRaw(t, "hermes", "uid=x\n")
	note()
	if len(got) != 3 || !strings.Contains(got[0], "more than one owner") || !strings.Contains(got[1], "uid") || got[2] != got[1] {
		t.Errorf("logged %q", got)
	}
}
