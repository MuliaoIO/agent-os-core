package accounts

import (
	"strings"
	"testing"
)

// fake answers each "<name> <args…>" with what a test set, and "" / 0
// for everything else; it records the commands run.
type fake struct {
	out   map[string]string
	code  map[string]int
	calls []string
}

func newFake() *fake { return &fake{out: map[string]string{}, code: map[string]int{}} }

func (f *fake) set(name string, args []string, out string, code int) {
	k := name + " " + strings.Join(args, " ")
	f.out[k], f.code[k] = out, code
}

func (f *fake) Run(name string, args ...string) (string, int, error) {
	k := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, k)
	return f.out[k], f.code[k], nil
}

func (f *fake) hasCall(name string) bool {
	for _, c := range f.calls {
		if c == name || strings.HasPrefix(c, name+" ") {
			return true
		}
	}
	return false
}

// #1112 groupExists / ensureGroupExists platform + race semantics.
//
// Darwin has NO getent binary at all (exit 127), so groupExists must ask
// Directory Services via `dseditgroup -o read`. And two concurrent
// provisioners (both acceptance waves, or agentctl racing the package
// postinst) can both see "missing" and both create — the loser's
// non-zero create exit must still count as success when a recheck shows
// the group present. CI caught the darwin half live: every
// `agentctl agent create` failed "create group agents: exit 73" because
// the getent probe reported the postinst-created group as missing.

func TestGroupExistsDarwinUsesDSEditGroupNotGetent(t *testing.T) {
	s := newFake()
	s.set("dseditgroup", []string{"-o", "read", "agents"}, "dsAttrTypeStandard:PrimaryGroupID 987", 0)
	if !GroupExists(s, "darwin", "agents") {
		t.Fatalf("dseditgroup read exit 0 should mean the group exists")
	}
	if s.hasCall("getent") {
		t.Fatalf("darwin must not probe with getent (macOS ships no getent); calls: %+v", s.calls)
	}

	s2 := newFake()
	s2.set("dseditgroup", []string{"-o", "read", "agents"}, "Group not found.", 56)
	if GroupExists(s2, "darwin", "agents") {
		t.Fatalf("dseditgroup read non-zero should mean the group is missing")
	}
}

// raceRunner simulates the lost-create-race: the existence probe says
// "missing" until a create command has been attempted, after which the
// group exists (the OTHER provisioner won) — but the create itself
// reports the platform's "already exists" failure.
type raceRunner struct {
	created bool
	calls   []string
}

func (r *raceRunner) Run(name string, args ...string) (string, int, error) {
	r.calls = append(r.calls, name)
	switch name {
	case "getent":
		if r.created {
			return "agents:x:987:", 0, nil
		}
		return "", 2, nil
	case "groupadd":
		r.created = true
		return "groupadd: group 'agents' already exists", 9, nil
	case "dseditgroup":
		if len(args) >= 2 && args[1] == "read" {
			if r.created {
				return "dsAttrTypeStandard:PrimaryGroupID 987", 0, nil
			}
			return "Group not found.", 56, nil
		}
		if len(args) >= 2 && args[1] == "create" {
			r.created = true
			return "", 73, nil
		}
	}
	return "", 0, nil
}

func TestEnsureGroupExistsLinuxLostRaceIsSuccess(t *testing.T) {
	r := &raceRunner{}
	code, err := EnsureGroup(r, "linux", "agents")
	if code != 0 || err != nil {
		t.Fatalf("lost groupadd race must be success (group exists now); got code=%d err=%v", code, err)
	}
}

func TestEnsureGroupExistsDarwinLostRaceIsSuccess(t *testing.T) {
	r := &raceRunner{}
	code, err := EnsureGroup(r, "darwin", "agents")
	if code != 0 || err != nil {
		t.Fatalf("lost dseditgroup create race must be success (group exists now); got code=%d err=%v", code, err)
	}
}

// userInGroup on Linux: only a definite answer is a bool; a lookup that
// failed or printed something unparseable is an error, never "not a
// member" (#2908).
func TestUserInGroup_Linux(t *testing.T) {
	type stub struct {
		out  string
		code int
	}
	cases := []struct {
		name    string
		group   string
		getent  stub
		idG     stub
		want    bool
		wantErr bool
	}{
		{"member via supplementary gid", "agents", stub{"agents:x:1005:hermes\n", 0}, stub{"1000 1005\n", 0}, true, false},
		{"member via primary gid", "hermes", stub{"hermes:x:1000:\n", 0}, stub{"1000\n", 0}, true, false},
		{"not a member", "agents", stub{"agents:x:1005:\n", 0}, stub{"1000 27\n", 0}, false, false},
		{"group does not exist", "agents", stub{"", 2}, stub{"1000\n", 0}, false, false},
		{"id fails", "agents", stub{"agents:x:1005:\n", 0}, stub{"id: 'hermes': no such user\n", 1}, false, true},
		{"id prints nothing", "agents", stub{"agents:x:1005:\n", 0}, stub{"", 0}, false, true},
		{"id prints a name", "agents", stub{"agents:x:1005:\n", 0}, stub{"1000 agents\n", 0}, false, true},
		{"getent fails", "agents", stub{"", 1}, stub{"1000 1005\n", 0}, false, true},
		{"getent unparseable", "agents", stub{"agents\n", 0}, stub{"1000 1005\n", 0}, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newFake()
			r.set("getent", []string{"group", tc.group}, tc.getent.out, tc.getent.code)
			r.set("id", []string{"-G", "hermes"}, tc.idG.out, tc.idG.code)
			got, err := UserInGroup(r, "linux", "hermes", tc.group)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("userInGroup = %v, %v; want %v, err=%v", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
