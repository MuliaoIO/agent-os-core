package accounts

import (
	"errors"
	"os"
	"os/user"
	"testing"
)

// "Not there" and "could not read" are different answers: a caller that
// took a dscl / getent failure for "no such account" would, say, tell
// `agent create` the name is free, or drop a letter as undeliverable.
func TestLookup_NotThereAndCannotReadAreDifferent(t *testing.T) {
	darwinArgs := []string{".", "-read", "/Users/hermes", "UniqueID", "PrimaryGroupID", "NFSHomeDirectory"}
	cases := []struct {
		goos, cmd string
		args      []string
		out       string
		code      int
		noSuch    bool
	}{
		{"darwin", "dscl", darwinArgs, "<dscl_cmd> DS Error: -14136 (eDSRecordNotFound)", DsclNotFound, true},
		{"darwin", "dscl", darwinArgs, "<dscl_cmd> DS Error: -14009 (eDSCannotAccessSession)", 70, false},
		{"darwin", "dscl", darwinArgs, "UniqueID: x\nPrimaryGroupID: 20\n", 0, false},
		{"linux", "getent", []string{"passwd", "hermes"}, "", getentNotFound, true},
		{"linux", "getent", []string{"passwd", "hermes"}, "", 1, false},
		{"linux", "getent", []string{"passwd", "hermes"}, "hermes:x:abc:1000::/home/hermes:/bin/sh", 0, false},
		{"linux", "getent", []string{"passwd", "hermes"}, "hermes:x:1000", 0, false},
	}
	for _, c := range cases {
		r := newFake()
		r.set(c.cmd, c.args, c.out, c.code)
		_, err := Lookup(r, c.goos, "hermes")
		if err == nil {
			t.Errorf("%s %q exit %d: no error", c.goos, c.out, c.code)
			continue
		}
		if got := errors.Is(err, ErrNoSuchAccount); got != c.noSuch {
			t.Errorf("%s %q exit %d: ErrNoSuchAccount = %v, want %v (%v)", c.goos, c.out, c.code, got, c.noSuch, err)
		}
	}
}

// A runner that cannot start the command at all is "could not read".
type brokenRunner struct{}

func (brokenRunner) Run(string, ...string) (string, int, error) {
	return "", -1, errors.New("exec: not found")
}

func TestLookup_CommandThatCannotStartIsNotNoSuchAccount(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		if _, err := Lookup(brokenRunner{}, goos, "hermes"); err == nil || errors.Is(err, ErrNoSuchAccount) {
			t.Errorf("%s: err = %v; want a read error, not ErrNoSuchAccount", goos, err)
		}
	}
}

func TestLookup_Linux(t *testing.T) {
	r := newFake()
	r.set("getent", []string{"passwd", "hermes"}, "hermes:x:1000:1001:Hermes:/srv/hermes:/bin/bash\n", 0)
	a, err := Lookup(r, "linux", "hermes")
	if err != nil || a != (Account{Name: "hermes", UID: 1000, GID: 1001, Home: "/srv/hermes"}) {
		t.Fatalf("Lookup = %+v, %v", a, err)
	}
}

// A record without a home is still an account; the home is "" (callers
// that need one refuse it). dscl prints "No such key" for it and exits 0.
func TestLookup_MacOSRecordWithoutHome(t *testing.T) {
	r := newFake()
	r.set("dscl", []string{".", "-read", "/Users/hermes", "UniqueID", "PrimaryGroupID", "NFSHomeDirectory"},
		"No such key: NFSHomeDirectory\nPrimaryGroupID: 402\nUniqueID: 400\n", 0)
	a, err := Lookup(r, "darwin", "hermes")
	if err != nil || a != (Account{Name: "hermes", UID: 400, GID: 402}) {
		t.Fatalf("Lookup = %+v, %v", a, err)
	}
}

// A long home is printed on the line after its key.
func TestLookup_MacOSWrappedHome(t *testing.T) {
	r := newFake()
	r.set("dscl", []string{".", "-read", "/Users/hermes", "UniqueID", "PrimaryGroupID", "NFSHomeDirectory"},
		"NFSHomeDirectory:\n /Volumes/A Long Disk Name/home/hermes\nPrimaryGroupID: 402\nUniqueID: 400\n", 0)
	a, err := Lookup(r, "darwin", "hermes")
	if err != nil || a.Home != "/Volumes/A Long Disk Name/home/hermes" {
		t.Fatalf("Lookup = %+v, %v", a, err)
	}
}

// A name that is not one (it would be read as a path or an option) is
// no such account, and nothing is asked.
func TestLookup_NotANameAsksNothing(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		for _, name := range []string{"", "a/b", "../x", "a:b", "-u", "a\nb"} {
			r := newFake()
			if _, err := Lookup(r, goos, name); !errors.Is(err, ErrNoSuchAccount) {
				t.Errorf("%s %q: err = %v; want ErrNoSuchAccount", goos, name, err)
			}
			if len(r.calls) != 0 {
				t.Errorf("%s %q: ran %v", goos, name, r.calls)
			}
		}
	}
}

// Both ways find the account this test runs as, with the uid the kernel
// gives the process: LookupRecord's dscl / getent are where systemBin
// looks, and LookupHere's name service answers for it.
func TestLookupHereAndRecord_FindTheTestsOwnAccount(t *testing.T) {
	me, err := user.Current()
	if err != nil {
		t.Skipf("no name for this process's uid: %v", err)
	}
	for name, lookup := range map[string]func(string) (Account, error){"LookupHere": LookupHere, "LookupRecord": LookupRecord} {
		a, err := lookup(me.Username)
		if err != nil {
			t.Fatalf("%s(%q): %v", name, me.Username, err)
		}
		if a.UID != os.Getuid() || a.Name != me.Username {
			t.Errorf("%s(%q) = %+v; the process runs as %d", name, me.Username, a, os.Getuid())
		}
	}
}

// LookupHere says "not there" and "could not read" as Lookup does: only
// os/user's UnknownUserError is ErrNoSuchAccount; and never another
// account's answer under the name asked for.
func TestLookupHere_NotThereAndCannotReadAreDifferent(t *testing.T) {
	prev := osUserLookup
	t.Cleanup(func() { osUserLookup = prev })
	cases := []struct {
		answer func(string) (*user.User, error)
		noSuch bool
	}{
		{func(n string) (*user.User, error) { return nil, user.UnknownUserError(n) }, true},
		{func(string) (*user.User, error) { return nil, errors.New("opendirectoryd did not answer") }, false},
		{func(string) (*user.User, error) { return &user.User{Username: "root", Uid: "0", Gid: "0"}, nil }, true},
		{func(n string) (*user.User, error) { return &user.User{Username: n, Uid: "x", Gid: "0"}, nil }, false},
	}
	for i, c := range cases {
		osUserLookup = c.answer
		_, err := LookupHere("hermes")
		if err == nil {
			t.Errorf("case %d: no error", i)
			continue
		}
		if got := errors.Is(err, ErrNoSuchAccount); got != c.noSuch {
			t.Errorf("case %d: ErrNoSuchAccount = %v, want %v (%v)", i, got, c.noSuch, err)
		}
	}
	osUserLookup = func(n string) (*user.User, error) {
		return &user.User{Username: n, Uid: "601", Gid: "602", HomeDir: "/Users/hermes"}, nil
	}
	if a, err := LookupHere("hermes"); err != nil || a != (Account{Name: "hermes", UID: 601, GID: 602, Home: "/Users/hermes"}) {
		t.Errorf("found: %+v, %v", a, err)
	}
	for _, bad := range []string{"", "a/b", "-u", "a:b"} {
		osUserLookup = func(string) (*user.User, error) { t.Fatalf("asked about %q", bad); return nil, nil }
		if _, err := LookupHere(bad); !errors.Is(err, ErrNoSuchAccount) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// getent reads a key that is all digits as a uid: `getent passwd 0` is
// root's line. Looking up the NAME "0" must not find root.
func TestLookup_LinuxNumericNameIsNotAUID(t *testing.T) {
	r := newFake()
	r.set("getent", []string{"passwd", "0"}, "root:x:0:0:root:/root:/bin/bash\n", 0)
	if a, err := Lookup(r, "linux", "0"); !errors.Is(err, ErrNoSuchAccount) {
		t.Fatalf("Lookup(0) = %+v, %v; want ErrNoSuchAccount, not root", a, err)
	}
}
