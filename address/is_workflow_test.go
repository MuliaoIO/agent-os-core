package address

import "testing"

func TestIsWorkflow(t *testing.T) {
	cases := map[string]bool{
		"workflow:athena:run:01M9TYZ1CBTYYZ6SS3D84BWFXF/node:review": true,
		"":                       false,
		"alice":                  false, // an agent's shared conversation
		"user:alice":             false, // a person's inbox
		"athena:session:01ABC":   false,
		"workflow:athena":        false, // malformed: no run / node
		"workflow:athena:run:x":  false,
		"athena:owner:alice/arc": false,
	}
	for s, want := range cases {
		if got := IsWorkflow(s); got != want {
			t.Errorf("IsWorkflow(%q) = %v, want %v", s, got, want)
		}
	}
}
