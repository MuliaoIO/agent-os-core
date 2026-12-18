package denied

import (
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
)

// DirAdvice is what to tell whoever could not have user change dir (a
// step done AS that user — agentctl's, or a component's admin command's —
// failed there): the nearest level of dir that exists, whether it is a link
// and to where, who owns it, how to look at it as the user, and what it has
// to be. One wording for every program that drops to an account to write
// (accounts.CommandAs).
func DirAdvice(user, dir string) string {
	return dirAdviceAt(user, nearestExisting(dir))
}

// dirAdviceAt is what to do about a directory the user could not change:
// whether it is a link and to where, who owns it now, how to look at it
// as the user, and what it has to be. It offers no chown to copy: a
// failure here may be a link that leads to a directory that is not the
// user's, and a chown (which follows links) would hand that directory
// over. Looked at as the user, not as root: on a volume that ignores
// ownership root sees an owner that decides nothing.
func dirAdviceAt(user, at string) string {
	return fmt.Sprintf("%sLook at it as %s: sudo -u %s ls -ld %s — it has to be a directory %s may change "+
		"(its own, or a link to one of its own). %sLook at every level before changing anything: a link here or "+
		"above may lead to a directory that is not %s's, and changing owners there follows the link. On a volume "+
		"that ignores ownership the owner shown decides nothing; what %s sees is what counts. Nothing was done as root",
		linkNote(at), user, user, at, user, ownerNote(at), user, user)
}

// ownerNote says who owns at — for a link, the directory it leads to,
// which is what would be changed.
func ownerNote(at string) string {
	fi, err := os.Lstat(at)
	if err != nil {
		return ""
	}
	what := at
	if fi.Mode()&fs.ModeSymlink != 0 {
		if fi, err = os.Stat(at); err != nil {
			return ""
		}
		if to, err := os.Readlink(at); err == nil {
			what = strconv.Quote(to) // the agent's text: quoted, one line
		}
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	who := strconv.FormatUint(uint64(st.Uid), 10)
	name := "uid " + who
	if u, err := user.LookupId(who); err == nil {
		name = u.Username + " (uid " + who + ")"
	}
	return fmt.Sprintf("%s is owned by %s. ", what, name)
}

// nearestExisting is dir if it exists (as itself — a link counts),
// else the nearest existing level above it.
func nearestExisting(dir string) string {
	for p := dir; ; {
		if _, err := os.Lstat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return dir
		}
		p = parent
	}
}

// linkNote says whether dir is a symbolic link and where it points,
// ending in a space; "" when it is not (for an error message only — it
// decides nothing).
func linkNote(dir string) string {
	fi, err := os.Lstat(dir)
	if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		return ""
	}
	if to, err := os.Readlink(dir); err == nil {
		// %q: the target is whatever the link's owner wrote — a newline
		// would add a line of its own to the error, an escape sequence
		// could rewrite the terminal
		return fmt.Sprintf("%s is a symbolic link to %q. ", dir, to)
	}
	return dir + " is a symbolic link. "
}
