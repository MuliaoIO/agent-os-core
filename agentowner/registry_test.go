package agentowner

import (
	"errors"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentowner/internal/seam"
)

// The registry's place on each platform; none guessed for the rest.
func TestDefaultDir(t *testing.T) {
	for goos, want := range map[string]string{
		"darwin":  "/Library/AgentOS/registry/agents",
		"linux":   "/var/lib/agent-os/registry/agents",
		"freebsd": "/var/db/agent-os/registry/agents",
		"openbsd": "/var/db/agent-os/registry/agents",
		"netbsd":  "/var/db/agent-os/registry/agents",
		"windows": "",
		"plan9":   "",
	} {
		if got := seam.DefaultDir(goos); got != want {
			t.Errorf("defaultDir(%s) = %q; want %q", goos, got, want)
		}
	}
}

func TestNoPlaceIsAnError(t *testing.T) {
	prev := seam.Dir
	seam.Dir = ""
	t.Cleanup(func() { seam.Dir = prev })
	if _, err := Read("hermes"); !errors.Is(err, ErrNoPlace) {
		t.Errorf("Read = %v; want ErrNoPlace", err)
	}
	if _, err := fakeDirectory().Agents(); !errors.Is(err, ErrNoPlace) {
		t.Errorf("Agents = %v; want ErrNoPlace", err)
	}
	if err := Write("hermes", Record{UID: 1, HasUID: true}); !errors.Is(err, ErrNoPlace) {
		t.Errorf("Write = %v; want ErrNoPlace", err)
	}
}

// registryWith writes records for hermes (uid 601, the account's) and the
// rest, and returns <temp>.
func registryWith(t *testing.T, recs map[string]string) string {
	t.Helper()
	top := useTempDir(t)
	for name, body := range recs {
		writeRaw(t, name, body)
	}
	return top
}

// Valid records only: the uid in the record is the account's now.
func TestAgentsValidRecordsOnly(t *testing.T) {
	registryWith(t, map[string]string{
		"hermes":  "uid=601\nowner=alice\n",  // valid
		"athena":  "uid=602\n",               // valid, no owner
		"helper":  "uid=9999\nowner=alice\n", // account made again: another uid
		"talker":  "owner=alice\n",           // no uid line
		"gone":    "uid=700\n",               // no such account
		".hermes": "uid=601\n",               // Write's temp file
	})
	got, err := fakeDirectory().Agents()
	if err != nil || strings.Join(got, ",") != "athena,hermes" {
		t.Errorf("Agents = %q, %v; want athena,hermes", got, err)
	}
	for name, want := range map[string]bool{"hermes": true, "helper": false, "talker": false, "gone": false, "alice": false} {
		if ok, err := fakeDirectory().HasAgent(name); ok != want || err != nil {
			t.Errorf("HasAgent(%s) = %v, %v; want %v", name, ok, err, want)
		}
	}
}

// No registry yet (no agent ever made here) is none, not an error.
func TestAgentsNoRegistryYet(t *testing.T) {
	useTempDir(t)
	if err := os.RemoveAll(filepath.Dir(seam.Dir)); err != nil {
		t.Fatal(err)
	}
	if got, err := fakeDirectory().Agents(); err != nil || len(got) != 0 {
		t.Errorf("Agents = %q, %v; want none", got, err)
	}
}

// An account that cannot be looked up is "could not tell", not "no".
func TestHasAgentLookupFails(t *testing.T) {
	registryWith(t, map[string]string{"hermes": "uid=601\n"})
	d := fakeDirectory()
	d.User = func(string) (*user.User, error) { return nil, errors.New("opendirectoryd did not answer") }
	if ok, err := d.HasAgent("hermes"); ok || err == nil {
		t.Errorf("HasAgent = %v, %v; want false with an error", ok, err)
	}
	if got, err := d.Agents(); err == nil {
		t.Errorf("Agents = %q; want an error", got)
	}
}

// A name that is not one file in the registry is no record of anything.
func TestHasAgentNotAName(t *testing.T) {
	top := registryWith(t, map[string]string{"hermes": "uid=601\n"})
	writeRaw(t, "../x", "uid=601\n")
	_ = top
	for _, n := range []string{"", ".", "..", "../x", "../agents/hermes", ".hermes"} {
		if ok, err := fakeDirectory().HasAgent(n); ok || err != nil {
			t.Errorf("HasAgent(%q) = %v, %v; want false, no error", n, ok, err)
		}
	}
}

// Every level from / down to the file must be root's and writable by root
// only, through symbolic links; one that is not makes the whole registry
// unreadable — an error naming the level and how to fix it, never an empty
// list or "no record".
func TestRegistryEveryLevel(t *testing.T) {
	for _, c := range []struct {
		name, want string
		setup      func(t *testing.T, top string)
	}{
		{"the temp dir (two levels above the registry) group-writable", "every level from / down", func(t *testing.T, top string) {
			chmod(t, top, 0o775)
		}},
		{"the registry's parent writable by others", "every level from / down", func(t *testing.T, top string) {
			chmod(t, filepath.Join(top, "registry"), 0o757)
		}},
		{"the registry group-writable", "every level from / down", func(t *testing.T, top string) {
			chmod(t, seam.Dir, 0o775)
		}},
		{"a level above the registry not root's", "not a directory owned by root", func(t *testing.T, top string) {
			seam.OwnedByRoot = func(fi fs.FileInfo) bool { return fi.Name() != filepath.Base(top) }
		}},
		{"a record file not root's", "not a regular file owned by root", func(t *testing.T, top string) {
			seam.OwnedByRoot = func(fi fs.FileInfo) bool { return fi.Name() != "athena" }
		}},
		{"a record file group-writable", "not a regular file owned by root", func(t *testing.T, top string) {
			chmod(t, Path("athena"), 0o664)
		}},
		{"a record file naming two owners", "more than one owner", func(t *testing.T, top string) {
			writeRaw(t, "athena", "uid=602\nowner=a\nowner=b\n")
		}},
		{"the registry's parent a link to a writable dir", "every level from / down", func(t *testing.T, top string) {
			moveBehindLink(t, top, 0o777)
		}},
		{"a link on the way not root's", "symbolic link not owned by root", func(t *testing.T, top string) {
			moveBehindLink(t, top, 0o755)
			seam.OwnedByRoot = func(fi fs.FileInfo) bool { return fi.Mode()&fs.ModeSymlink == 0 }
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := registryWith(t, map[string]string{"hermes": "uid=601\nowner=alice\n", "athena": "uid=602\n"})
			c.setup(t, top)
			got, err := fakeDirectory().Agents()
			if err == nil || errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Agents = %q, %v; want an error saying %q", got, err, c.want)
			}
			if !strings.Contains(err.Error(), "fix") && !strings.Contains(err.Error(), "write") {
				t.Errorf("the error does not say how to fix it: %v", err)
			}
			if _, err := Read("athena"); err == nil || errors.Is(err, fs.ErrNotExist) {
				t.Errorf("Read = %v; want unreadable, not missing", err)
			}
		})
	}
}

// A link on the way that is root's and leads to root-only levels is
// followed.
func TestRegistryThroughRootLink(t *testing.T) {
	top := registryWith(t, map[string]string{"hermes": "uid=601\n"})
	moveBehindLink(t, top, 0o755)
	if got, err := fakeDirectory().Agents(); err != nil || strings.Join(got, ",") != "hermes" {
		t.Errorf("Agents = %q, %v; want hermes", got, err)
	}
}

func chmod(t *testing.T, p string, mode fs.FileMode) {
	t.Helper()
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
}

// moveBehindLink moves <top>/registry to <top>/real (mode as given) and
// leaves a symbolic link in its place.
func moveBehindLink(t *testing.T, top string, mode fs.FileMode) {
	t.Helper()
	real := filepath.Join(top, "real")
	if err := os.Rename(filepath.Join(top, "registry"), real); err != nil {
		t.Fatal(err)
	}
	chmod(t, real, mode)
	if err := os.Symlink(real, filepath.Join(top, "registry")); err != nil {
		t.Fatal(err)
	}
}

// CheckTree (the install's check on its copy): the same levels, every file
// in the directory, dot files too, and nothing parsed.
func TestCheckTree(t *testing.T) {
	registryWith(t, map[string]string{"hermes": "uid=601\n", "athena": "owner=a\nowner=b\n"})
	if err := CheckTree(seam.Dir); err != nil {
		t.Fatalf("CheckTree = %v; want it to pass (contents are not judged)", err)
	}
	writeRaw(t, ".hermes.tmp", "uid=601\n")
	chmod(t, Path(".hermes.tmp"), 0o666)
	if err := CheckTree(seam.Dir); err == nil || !strings.Contains(err.Error(), ".hermes.tmp") {
		t.Errorf("a writable dot file: CheckTree = %v; want it named", err)
	}
	chmod(t, Path(".hermes.tmp"), 0o644)
	chmod(t, filepath.Dir(seam.Dir), 0o775)
	if err := CheckTree(seam.Dir); err == nil || !strings.Contains(err.Error(), "every level from / down") {
		t.Errorf("a group-writable level: CheckTree = %v", err)
	}
}

// The Linux layout (云 12-15 11:25): /var/lib/agent-os is the system state
// root, root's and 0755, with the owners' mailbox root state/ (3775
// root:agents, sticky) and the registry beside it. Every level from / to a
// record is root's and writable by root only, so the registry reads; the
// state root left 3775 as before the layout (group-writable) makes it
// unreadable.
func TestRegistryLinuxLayout(t *testing.T) {
	top := useTempDir(t)
	root := filepath.Join(top, "var", "lib", "agent-os")
	seam.Dir = filepath.Join(root, "registry", "agents")
	for _, d := range []string{filepath.Join(top, "var"), filepath.Join(top, "var", "lib"), root, filepath.Join(root, "registry"), seam.Dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		chmod(t, d, 0o755)
	}
	if err := os.Mkdir(filepath.Join(root, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	chmod(t, filepath.Join(root, "state"), 0o3775)
	writeRaw(t, "hermes", "uid=601\nowner=alice\n")
	if got, err := fakeDirectory().Agents(); err != nil || strings.Join(got, ",") != "hermes" {
		t.Fatalf("Linux layout: Agents = %q, %v; want [hermes]", got, err)
	}
	chmod(t, root, 0o3775)
	if got, err := fakeDirectory().Agents(); err == nil || !strings.Contains(err.Error(), "every level from / down") {
		t.Fatalf("state root 3775: Agents = %q, %v; want the registry unreadable", got, err)
	}
}

// A record whose account has been deleted, through the real System():
// what the host's account lookup says for a name that is not there must
// read as "no agent there", not as an error — or one stale record makes
// every listing of agents fail.
func TestSystem_RecordOfADeletedAccountIsNoAgent(t *testing.T) {
	const gone = "zzgone4850" // no such account on any host the tests run on
	registryWith(t, map[string]string{gone: "uid=77777\n"})
	if ok, err := System().HasAgent(gone); ok || err != nil {
		t.Errorf("HasAgent(%s) = %v, %v; want false, nil", gone, ok, err)
	}
	if got, err := System().Agents(); err != nil || len(got) != 0 {
		t.Errorf("Agents = %q, %v; want none, nil", got, err)
	}
}
