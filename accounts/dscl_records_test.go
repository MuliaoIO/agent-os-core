package accounts

import (
	"errors"
	"strconv"
	"testing"
)

// #2175: on macOS an account's ids and group memberships are read from its
// directory record (dscl), never from `id`, which asks the resolver cache.
// In these tests the two disagree the way they did in the stress loop: the
// record says 400 / 402, the cache still has the same-named account deleted
// a moment ago (401 / 404).

const (
	dirUID, dirGID = 400, 402
)

// staleCache is a runner whose directory record of name says dirUID /
// dirGID while `id` answers with the cache's old values.
func staleCache(name string) *fake {
	r := newFake()
	r.set("dscl", []string{".", "-read", "/Users/" + name, "UniqueID", "PrimaryGroupID", "NFSHomeDirectory"},
		"NFSHomeDirectory: /Users/"+name+"\nPrimaryGroupID: "+strconv.Itoa(dirGID)+"\nUniqueID: "+strconv.Itoa(dirUID)+"\n", 0)
	r.set("id", []string{"-u", name}, "401\n", 0)
	r.set("id", []string{"-g", name}, "404\n", 0)
	return r
}

func noIDCalls(t *testing.T, r *fake) {
	t.Helper()
	if r.hasCall("id") {
		t.Errorf("asked the resolver cache: %v", r.calls)
	}
}

func TestLookup_MacOSReadsTheDirectoryRecord(t *testing.T) {
	r := staleCache("hermes")
	a, err := Lookup(r, "darwin", "hermes")
	if err != nil || a.UID != dirUID || a.GID != dirGID || a.Home != "/Users/hermes" {
		t.Fatalf("Lookup = %+v, %v; want the record's %d, %d, /Users/hermes", a, err, dirUID, dirGID)
	}
	noIDCalls(t, r)
}

// No record: no such account, and no second opinion from `id` (which in
// the failure this fixes says "no such user" or names the old account).
func TestLookup_MacOSNoRecordIsNoSuchAccount(t *testing.T) {
	r := newFake()
	r.set("dscl", []string{".", "-read", "/Users/hermes", "UniqueID", "PrimaryGroupID", "NFSHomeDirectory"},
		"<dscl_cmd> DS Error: -14136 (eDSRecordNotFound)", DsclNotFound)
	r.set("id", []string{"-u", "hermes"}, "401\n", 0)
	r.set("id", []string{"-g", "hermes"}, "404\n", 0)
	if a, err := Lookup(r, "darwin", "hermes"); !errors.Is(err, ErrNoSuchAccount) {
		t.Fatalf("Lookup = %+v, %v; want ErrNoSuchAccount", a, err)
	}
	noIDCalls(t, r)
}

func TestDsclAttrValues(t *testing.T) {
	cases := map[string]map[string]string{
		"PrimaryGroupID: 402\nUniqueID: 400\n":         {"PrimaryGroupID": "402", "UniqueID": "400"},
		"UniqueID: 400\nPrimaryGroupID: 402":           {"PrimaryGroupID": "402", "UniqueID": "400"},
		"PrimaryGroupID:\n 402\nUniqueID:\n 400\n":     {"PrimaryGroupID": "402", "UniqueID": "400"},
		"No such key: UniqueID\nPrimaryGroupID: 402\n": {"PrimaryGroupID": "402", "No such key": "UniqueID"},
	}
	for in, want := range cases {
		got := dsclAttrValues(in)
		for k, v := range want {
			if got[k] != v {
				t.Errorf("dsclAttrValues(%q)[%q] = %q; want %q", in, k, got[k], v)
			}
		}
	}
}

// The cache still lists the same-named old account in agents; the
// directory says the new one is not there — so create adds it.
func TestUserInGroup_MacOSReadsTheDirectoryNotTheCache(t *testing.T) {
	r := newFake()
	r.set("id", []string{"-nG", "hermes"}, "hermes agents\n", 0)
	r.set("dscl", []string{".", "-read", "/Groups/agents", "GroupMembership"}, "GroupMembership: athena luban\n", 0)
	r.set("dscl", []string{".", "-read", "/Groups/agents", "PrimaryGroupID"}, "PrimaryGroupID: 1005\n", 0)
	r.set("dscl", []string{".", "-read", "/Users/hermes", "PrimaryGroupID"}, "PrimaryGroupID: 402\n", 0)
	if in, err := UserInGroup(r, "darwin", "hermes", "agents"); err != nil || in {
		t.Fatalf("userInGroup = %v, %v; want false (the directory does not list hermes)", in, err)
	}
	noIDCalls(t, r)

	r.set("dscl", []string{".", "-read", "/Groups/agents", "GroupMembership"}, "GroupMembership: athena hermes luban\n", 0)
	if in, err := UserInGroup(r, "darwin", "hermes", "agents"); err != nil || !in {
		t.Fatalf("listed in GroupMembership: userInGroup = %v, %v; want true", in, err)
	}
	// the group is the user's primary group
	r.set("dscl", []string{".", "-read", "/Groups/hermes", "GroupMembership"}, "", DsclNotFound)
	r.set("dscl", []string{".", "-read", "/Groups/hermes", "PrimaryGroupID"}, "PrimaryGroupID: 402\n", 0)
	if in, err := UserInGroup(r, "darwin", "hermes", "hermes"); err != nil || !in {
		t.Fatalf("primary group: userInGroup = %v, %v; want true", in, err)
	}
	// dscl cannot be read: "could not tell", not "not a member"
	r.set("dscl", []string{".", "-read", "/Groups/agents", "GroupMembership"}, "DS Error: -14009 (eDSUnknownNodeName)", 1)
	if _, err := UserInGroup(r, "darwin", "hermes", "agents"); err == nil {
		t.Fatal("an unreadable directory read as an answer")
	}
	noIDCalls(t, r)
}
