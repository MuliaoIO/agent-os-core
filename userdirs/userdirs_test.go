package userdirs

import "testing"

// The layout is on disk in every account already: these strings are what
// the programs have always used, byte for byte.
func TestLayout(t *testing.T) {
	if ConfigSubdir != ".config/agent-os" || StateSubdir != ".local/state/agent-os" {
		t.Fatalf("ConfigSubdir %q StateSubdir %q", ConfigSubdir, StateSubdir)
	}
	for home, want := range map[string]string{
		"/Users/yunjia": "/Users/yunjia/.local/state/agent-os/logs",
		"/home/alice/":  "/home/alice/.local/state/agent-os/logs",
		"":              ".local/state/agent-os/logs",
	} {
		if got := LogDirIn(home); got != want {
			t.Errorf("LogDirIn(%q) = %q, want %q", home, got, want)
		}
	}
}
