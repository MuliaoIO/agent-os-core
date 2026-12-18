package denied

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// ProcessGroups against the kernel's own account of this process.
func TestProcessGroups_MatchesProcStatus(t *testing.T) {
	got, err := ProcessGroups()
	if err != nil {
		t.Fatal(err)
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	var want []uint32
	found := false
	for _, line := range strings.Split(string(status), "\n") {
		rest, ok := strings.CutPrefix(line, "Groups:")
		if !ok {
			continue
		}
		found = true
		for _, f := range strings.Fields(rest) {
			n, err := strconv.ParseUint(f, 10, 32)
			if err != nil {
				t.Fatalf("Groups: %q", line)
			}
			want = append(want, uint32(n))
		}
	}
	if !found || !slices.Equal(got, want) {
		t.Fatalf("ProcessGroups %v, /proc/self/status Groups: %v (line found: %v)", got, want, found)
	}
}

func TestGroupListFull_NoCap(t *testing.T) {
	if groupListFull(16) || groupListFull(65536) {
		t.Fatal("Linux keeps every group; no list is full")
	}
}
