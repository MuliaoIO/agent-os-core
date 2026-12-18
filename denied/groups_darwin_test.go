package denied

import (
	"slices"
	"syscall"
	"testing"
)

// ProcessGroups against libSystem's getgroups, which answers from the same
// credential for a list within the cap. Prefix only: whether it adds groups
// past the 16th from the directory service is not pinned here.
func TestProcessGroups_MatchesGetgroups(t *testing.T) {
	got, err := ProcessGroups()
	if err != nil {
		t.Fatal(err)
	}
	ints, err := syscall.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	want := make([]uint32, len(ints))
	for i, g := range ints {
		want[i] = uint32(g)
	}
	if len(got) == 0 || len(got) > credGroupsMax || len(want) < len(got) || !slices.Equal(got, want[:len(got)]) {
		t.Fatalf("ProcessGroups %v, getgroups %v", got, want)
	}
}

func TestGroupListFull_AtSixteen(t *testing.T) {
	if groupListFull(15) || !groupListFull(16) {
		t.Fatalf("groupListFull(15)=%v, (16)=%v; a darwin credential keeps 16", groupListFull(15), groupListFull(16))
	}
}
