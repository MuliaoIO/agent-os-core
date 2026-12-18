package agentaddr

import "testing"

func TestNameProblem(t *testing.T) {
	none := func(string) (int, bool) { return 0, false }
	daemon := func(n string) (int, bool) { return 1, n == "daemon" }
	cases := []struct {
		name   string
		lookup func(string) (int, bool)
		cutoff int
		want   string
	}{
		{"", none, 1000, ""},
		{"hermes", none, 1000, ""},
		{"hermes", daemon, 1000, ""},
		{"Wrong!", none, 1000, `invalid agent name "Wrong!"; must match [a-z][a-z0-9_-]{0,31}`},
		{"a234567890123456789012345678901234", none, 1000, `invalid agent name "a234567890123456789012345678901234"; must match [a-z][a-z0-9_-]{0,31}`},
		{"gateway", none, 0, `reserved name "gateway"; agent identifiers must not collide with the agent-os platform users (gateway/agents/root) or any existing system user`},
		{"daemon", daemon, 1000, `reserved name "daemon"; agent identifiers must not collide with the agent-os platform users (gateway/agents/root) or any existing system user`},
		{"daemon", daemon, 0, ""}, // macOS: the uid check is off
	}
	for _, c := range cases {
		if got := NameProblem(c.name, c.lookup, c.cutoff); got != c.want {
			t.Errorf("NameProblem(%q, cutoff %d) = %q, want %q", c.name, c.cutoff, got, c.want)
		}
	}
	for _, r := range []string{"agents", "root", "user", "workflow"} {
		if NameProblem(r, none, 0) == "" {
			t.Errorf("%q is reserved", r)
		}
	}
}
