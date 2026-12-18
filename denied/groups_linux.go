package denied

import "syscall"

// ProcessGroups is the supplementary group list in this process's
// credential. On Linux syscall.Getgroups is the getgroups(2) system call
// itself (no libc in between), answering from the credential with no
// truncation; it is the same list /proc/self/status shows as Groups:.
// Go applies setgroups to every thread, so any thread's answer is the
// process's.
func ProcessGroups() ([]uint32, error) {
	gs, err := syscall.Getgroups()
	if err != nil {
		return nil, err
	}
	out := make([]uint32, len(gs))
	for i, g := range gs {
		out[i] = uint32(g)
	}
	return out, nil
}

// credGroupsMax: Linux keeps every group in the credential, no cap to
// warn about.
const credGroupsMax = 0
