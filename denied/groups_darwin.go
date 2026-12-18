package denied

import (
	"os"

	"golang.org/x/sys/unix"
)

// ProcessGroups is the group list in this process's credential, read
// from the kernel's own copy (kern.proc.pid → kinfo_proc e_ucred; xnu's
// fill_eproc copies cr_groups / cr_ngroups into it, at most NGROUPS = 16).
// Not syscall.Getgroups as the source: on darwin that goes through
// libSystem, and whether it answers from the credential or from the
// directory service depends on which getgroups variant is linked. Within
// the cap the two agree (the test checks it); past it, unchecked.
//
// The list is what the kernel checks first. If the credential also carries
// a membership uid (it opted in with initgroups), xnu's
// kauth_cred_ismember_gid then asks the directory service about a gid not
// in the list; that second step leaves no trace here.
func ProcessGroups() ([]uint32, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", os.Getpid())
	if err != nil {
		return nil, err
	}
	cr := kp.Eproc.Ucred
	n := max(0, min(int(cr.Ngroups), len(cr.Groups)))
	return append([]uint32(nil), cr.Groups[:n]...), nil
}

// credGroupsMax is how many groups a darwin credential keeps (NGROUPS);
// an account in more has the rest left out of ProcessGroups.
const credGroupsMax = len(unix.Ucred{}.Groups)
