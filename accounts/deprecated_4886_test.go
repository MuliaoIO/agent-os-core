package accounts

import "testing"

// The deprecated lookups (to be removed, MuliaoIO/agent-os#4886) answer
// what Lookup answers, in their old shapes.
func TestDeprecatedLookups_AnswerAsLookup(t *testing.T) {
	r := newFake()
	r.set("getent", []string{"passwd", "hermes"}, "hermes:x:1000:1001:Hermes:/srv/hermes:/bin/bash\n", 0)
	if u, g, ok := UIDGID(r, "linux", "hermes"); !ok || u != 1000 || g != 1001 {
		t.Errorf("UIDGID = %d, %d, %v", u, g, ok)
	}
	if h := HomeDir(r, "linux", "hermes"); h != "/srv/hermes" {
		t.Errorf("HomeDir = %q", h)
	}
	if u, g, ok := UIDGID(r, "linux", "nobody-here"); ok || u != -1 || g != -1 {
		t.Errorf("UIDGID(no such) = %d, %d, %v", u, g, ok)
	}
	if h := HomeDir(r, "linux", "nobody-here"); h != "" {
		t.Errorf("HomeDir(no such) = %q", h)
	}
	d := newFake()
	d.set("dscl", []string{".", "-read", "/Users/hermes", "UniqueID", "PrimaryGroupID", "NFSHomeDirectory"},
		"NFSHomeDirectory: /Users/hermes\nPrimaryGroupID: 20\nUniqueID: 501\n", 0)
	if u, g, err := DarwinUserIDs(d, "hermes"); err != nil || u != 501 || g != 20 {
		t.Errorf("DarwinUserIDs = %d, %d, %v", u, g, err)
	}
}
