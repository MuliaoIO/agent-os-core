package svcunits

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/usr/lib/systemd/system/svc@.service", path); err != nil {
		t.Fatal(err)
	}
}

// units is program "svc" with its plist template next to it in a fresh
// bin directory (Label io.example.svc.{{USER}}), and empty service
// manager directories.
func units(t *testing.T) Units {
	t.Helper()
	root := t.TempDir()
	u := Units{Program: "svc", BinDir: filepath.Join(root, "bin"), PlistDir: filepath.Join(root, "LaunchDaemons"), UnitDir: filepath.Join(root, "systemd")}
	for _, d := range []string{u.BinDir, u.PlistDir, u.UnitDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(u.BinDir, "svc.plist.tmpl"), []byte(labelTmpl), 0o644); err != nil {
		t.Fatal(err)
	}
	return u
}

// macOS: the accounts named by the program's plists — the prefix read from
// its template — sorted; nothing from other plists next to them, nor a
// plist with no account.
func TestDarwin_AccountsByTheTemplatesLabel(t *testing.T) {
	u := units(t)
	for _, n := range []string{
		"io.example.svc.jianguo.plist",
		"io.example.svc.athena.plist",
		"io.example.other.hermes.plist",
		"io.example.svc..plist",
		"io.example.svc.mozi.plist.bak",
	} {
		touch(t, filepath.Join(u.PlistDir, n))
	}
	got, err := u.Accounts("darwin")
	if err != nil || !reflect.DeepEqual(got, []string{"athena", "jianguo"}) {
		t.Fatalf("got %q, %v; want [athena jianguo]", got, err)
	}
	if ok, err := u.Has("darwin", "athena"); !ok || err != nil {
		t.Errorf("Has(athena) = %v, %v", ok, err)
	}
	if ok, err := u.Has("darwin", "hermes"); ok || err != nil {
		t.Errorf("Has(hermes) = %v, %v", ok, err)
	}
	if got, err := u.PlistPath("athena"); err != nil || got != filepath.Join(u.PlistDir, "io.example.svc.athena.plist") {
		t.Errorf("plist path %q, %v", got, err)
	}
}

// The template is what names the units: no template, no answer — an
// error naming where it looked, not "none installed".
func TestDarwin_NoTemplateIsAnError(t *testing.T) {
	u := units(t)
	if err := os.Remove(filepath.Join(u.BinDir, "svc.plist.tmpl")); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(u.PlistDir, "io.example.svc.athena.plist"))
	if got, err := u.Accounts("darwin"); err == nil || !strings.Contains(err.Error(), "svc.plist.tmpl") || !strings.Contains(err.Error(), "install the agent-os package") {
		t.Errorf("Accounts = %q, %v; want the template's error, naming the file and the fix", got, err)
	}
	if ok, err := u.Has("darwin", "athena"); ok || err == nil {
		t.Errorf("Has = %v, %v; want false and the template's error", ok, err)
	}
	// The test seam stands in for the lookup.
	u.Template = filepath.Join(t.TempDir(), "t.plist.tmpl")
	if err := os.WriteFile(u.Template, []byte(labelTmpl), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := u.Accounts("darwin"); err != nil || !reflect.DeepEqual(got, []string{"athena"}) {
		t.Errorf("with Template: %q, %v", got, err)
	}
}

// Linux: the accounts whose instance has an enable symlink in any .wants
// directory, sorted and once each; not the template, not other units.
func TestLinux_EnabledInstancesSorted(t *testing.T) {
	u := units(t)
	dir := u.UnitDir
	link(t, filepath.Join(dir, "multi-user.target.wants", "svc@jianguo.service"))
	link(t, filepath.Join(dir, "multi-user.target.wants", "svc@athena.service"))
	link(t, filepath.Join(dir, "default.target.wants", "svc@athena.service"))
	link(t, filepath.Join(dir, "multi-user.target.wants", "svc@.service"))
	link(t, filepath.Join(dir, "multi-user.target.wants", "agent@hermes.service"))
	// A unit file of that name outside a .wants directory is not "enabled".
	touch(t, filepath.Join(dir, "svc@mozi.service"))
	got, err := u.Accounts("linux")
	if err != nil || !reflect.DeepEqual(got, []string{"athena", "jianguo"}) {
		t.Fatalf("got %q, %v; want [athena jianguo]", got, err)
	}
	for acct, want := range map[string]bool{"athena": true, "mozi": false, "hermes": false} {
		if ok, err := u.Has("linux", acct); ok != want || err != nil {
			t.Errorf("Has(%s) = %v, %v; want %v", acct, ok, err, want)
		}
	}
	if u.SystemdUnit("athena") != "svc@athena.service" || u.SystemdTemplate() != "svc@.service" {
		t.Errorf("unit names %q %q", u.SystemdUnit("athena"), u.SystemdTemplate())
	}
}

// The console keeps its last list on a failure and shows an empty one when
// there is none: a directory that cannot be read is an error, a missing
// one is none.
func TestAccounts_FailureIsAnErrorNoneIsEmpty(t *testing.T) {
	u := units(t)
	notADir := filepath.Join(t.TempDir(), "file")
	touch(t, notADir)
	bad := u
	bad.PlistDir, bad.UnitDir = notADir, notADir
	for _, goos := range []string{"darwin", "linux"} {
		if got, err := bad.Accounts(goos); err == nil {
			t.Errorf("%s, unreadable: got %q and no error", goos, got)
		}
	}
	missing := u
	missing.PlistDir, missing.UnitDir = filepath.Join(notADir+"-x", "a"), filepath.Join(notADir+"-x", "b")
	for _, goos := range []string{"darwin", "linux"} {
		if got, err := missing.Accounts(goos); err != nil || len(got) != 0 {
			t.Errorf("%s, missing: got %q, %v", goos, got, err)
		}
	}
	if got, err := u.Accounts("plan9"); err != nil || got != nil {
		t.Errorf("other platform: %q, %v", got, err)
	}
	if os.Getuid() == 0 {
		return // root reads a mode-000 directory anyway
	}
	wants := filepath.Join(u.UnitDir, "multi-user.target.wants")
	link(t, filepath.Join(wants, "svc@athena.service"))
	if err := os.Chmod(wants, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(wants, 0o755) })
	if got, err := u.Accounts("linux"); err == nil {
		t.Fatalf("linux, .wants unreadable: got %q and no error", got)
	}
}

// A program's drop-in templates are found beside its template unit, in the
// first template directory that has <program>@.service.d; none is none.
func TestSystemdDropInTemplates(t *testing.T) {
	bin := t.TempDir()
	share := filepath.Join(bin, TemplateSubdir)
	if err := os.MkdirAll(filepath.Join(share, "svc@.service.d"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"20-b.conf.tmpl", "10-a.conf.tmpl", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(share, "svc@.service.d", n), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	u := Units{Program: "svc", BinDir: bin, UnitDir: "/etc/systemd/system"}
	got, err := u.SystemdDropInTemplates()
	if err != nil || len(got) != 2 || filepath.Base(got[0]) != "10-a.conf.tmpl" || filepath.Base(got[1]) != "20-b.conf.tmpl" {
		t.Fatalf("got %v, %v", got, err)
	}
	if d := u.SystemdDropInDir("alice"); d != "/etc/systemd/system/svc@alice.service.d" {
		t.Errorf("drop-in dir %s", d)
	}
	if got, err := (Units{Program: "other", BinDir: bin}).SystemdDropInTemplates(); err != nil || got != nil {
		t.Errorf("a program with none: %v, %v", got, err)
	}
}
