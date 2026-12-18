// Package agentowner is an agent's owner and the one rule for who may
// manage an agent (#4259).
//
// The owner is written in the agent record, a file only root can write and
// anyone can read: Dir/<agent>, lines of key=value. `agentctl agent create`
// writes it, `agentctl agent owner --set` changes it, `agentctl agent
// delete` removes it. The record answers "whose agent is this"; it does not
// decide who may do what.
//
// Who may manage an agent is MayManage: root, the agent itself, and the
// accounts in the agent's own group (the group named after it, as a member
// or as their primary group). The owner is put in that group when it is
// made owner, so the owner can; anyone else put there helps manage it. The
// gates on an agent's own things (its photo, its keys, its workflows) ask
// MayManage and nothing else, and read the record only to say whom to ask
// (Ask, Refusal).
//
// The package is named for the question it answers, "whose agent is this
// and who may manage it", which is wider than the old Linux-only agent mark
// it grew out of (agentctl's agent_mark.go): the record is on both
// platforms, and the rule is the gates', not agentctl's.
package agentowner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/MuliaoIO/agent-os-core/agentowner/internal/seam"
)

// Dir is where the registry is: one record per agent, the registry of the
// agents installed on this host (WHO-IS-AGENT, 云 12-15). Under the system
// state root (/var/lib/agent-os on Linux, /Library/AgentOS on macOS,
// /var/db/agent-os on the BSDs: root's, 0755), next to the owners' mailbox
// root state/, not in it nor under /Library/AgentOS/agents: those are
// writable by the `agents` group, and every level from / down must be
// root's and writable by root only (checkLevels). "" on a platform it has
// no place on: every read then says so. A test points it at a temp dir
// with agentownertest.
func Dir() string { return seam.Dir }

// ErrNoPlace is what every read and write says on a platform the registry
// has no place on: it is not guessed.
var ErrNoPlace = errors.New("the agent registry has no place defined on " + runtime.GOOS)

// Record is what the record says about one agent.
type Record struct {
	// UID is the agent account's uid when the record was written; HasUID
	// says the line is there. A same-named account made later by hand, with
	// another uid, is not this agent.
	UID    int
	HasUID bool
	// Owner is the owner's account name; "" = the agent has no owner.
	Owner string
}

// Path is the record file of agent.
func Path(agent string) string { return filepath.Join(seam.Dir, agent) }

// Read reads agent's record. A record that is missing gives an error that
// is fs.ErrNotExist; one on a path some level of which is not root's or is
// writable by anyone but root (checkLevels), or that names two owners,
// gives an error saying so — it is no record, and not "no record" either.
// Lines may come in any order, and keys it does not know are skipped.
func Read(agent string) (Record, error) {
	if seam.Dir == "" {
		return Record{}, ErrNoPlace
	}
	p := Path(agent)
	if agent == "" || agent != filepath.Base(p) || strings.HasPrefix(agent, ".") {
		return Record{}, fmt.Errorf("%q is not an agent name: %w", agent, fs.ErrNotExist)
	}
	real, fi, err := checkLevels(p)
	if err != nil {
		return Record{}, err
	}
	if !fi.Mode().IsRegular() {
		return Record{}, fmt.Errorf("%s is not a regular file owned by root and writable by root only", p)
	}
	raw, err := os.ReadFile(real)
	if err != nil {
		return Record{}, err
	}
	return parse(p, string(raw))
}

func parse(p, raw string) (Record, error) {
	var rec Record
	owners := 0
	for _, line := range strings.Split(raw, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "uid":
			if rec.HasUID {
				return Record{}, fmt.Errorf("%s has more than one uid line", p)
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				return Record{}, fmt.Errorf("%s does not hold a uid (%q)", p, v)
			}
			rec.UID, rec.HasUID = n, true
		case "owner":
			owners++
			if owners > 1 {
				return Record{}, fmt.Errorf("%s names more than one owner", p)
			}
			if v == "" || strings.ContainsAny(v, " \t/") {
				return Record{}, fmt.Errorf("%s does not hold an account name for its owner (%q)", p, v)
			}
			rec.Owner = v
		}
	}
	return rec, nil
}

// Write replaces agent's record with rec: a new file renamed over the old
// one, root's (the caller is root), mode 0644.
func Write(agent string, rec Record) error {
	if seam.Dir == "" {
		return fmt.Errorf("agent record: %w", ErrNoPlace)
	}
	if err := makeDirs(); err != nil {
		return fmt.Errorf("agent record: %w", err)
	}
	if err := checkDir(); err != nil {
		return fmt.Errorf("agent record: %w", err)
	}
	tmp, err := os.CreateTemp(seam.Dir, "."+agent+".*")
	if err != nil {
		return fmt.Errorf("agent record: %w", err)
	}
	var b strings.Builder
	if rec.HasUID {
		fmt.Fprintf(&b, "uid=%d\n", rec.UID)
	}
	if rec.Owner != "" {
		fmt.Fprintf(&b, "owner=%s\n", rec.Owner)
	}
	_, werr := tmp.WriteString(b.String())
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr, os.Chmod(tmp.Name(), 0o644)); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("agent record: %w", err)
	}
	if err := os.Rename(tmp.Name(), Path(agent)); err != nil {
		_ = os.Remove(tmp.Name())
		return fmt.Errorf("agent record: %w", err)
	}
	return nil
}

// makeDirs makes the record directory and its parent when they are
// missing, mode 0755 whatever root's umask is: under umask 077 they would
// come out 0700, and then nobody but root could read an owner (the agents'
// doors would say they cannot read it). Directories that are already there
// are left as they are; checkDir judges them.
func makeDirs() error {
	for _, d := range []string{filepath.Dir(seam.Dir), seam.Dir} {
		err := os.Mkdir(d, 0o755)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := os.Chmod(d, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// Remove takes agent's record away; a missing one is fine.
func Remove(agent string) error {
	if seam.Dir == "" {
		return ErrNoPlace
	}
	if err := os.Remove(Path(agent)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Names lists the names that have a record file in Dir, valid or not
// (agentctl's own lists); none when the directory is missing or fails
// checkLevels. Who is installed on this host is Agents.
func Names() []string {
	if checkDir() != nil {
		return nil
	}
	ents, err := os.ReadDir(seam.Dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range ents {
		if n := e.Name(); !strings.HasPrefix(n, ".") && e.Type().IsRegular() {
			out = append(out, n)
		}
	}
	return out
}

// checkDir: Dir must pass checkLevels and be a directory.
func checkDir() error {
	if seam.Dir == "" {
		return ErrNoPlace
	}
	_, fi, err := checkLevels(seam.Dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", seam.Dir)
	}
	return nil
}

// maxLinks bounds the symbolic links checkLevels follows, as the kernel's
// own lookup does (ELOOP).
const maxLinks = 40

// checkLevels judges p the way sshd's StrictModes and sudo judge their
// files, by stat alone, so it holds on every Unix: every level from / down
// to p itself must be owned by root and writable by neither group nor
// others, or anyone who could write in one of them could make an account
// look like an agent, or name themselves its owner. A symbolic link on the
// way must be root's too, and is followed: the levels it leads to are
// judged the same, from / again when it is absolute. It returns the path
// with the links resolved and what p is there. A level that is missing
// gives an error that is fs.ErrNotExist. ACLs are not looked at: only a
// file's owner (or root) can set one, and every level's owner is root.
func checkLevels(p string) (string, fs.FileInfo, error) {
	if !filepath.IsAbs(p) {
		return "", nil, fmt.Errorf("%s is not an absolute path", p)
	}
	at := "/"
	fi, err := seam.Lstat(at)
	if err != nil {
		return "", nil, err
	}
	if err := rootOnly(at, fi); err != nil {
		return "", nil, err
	}
	rest := strings.Split(strings.TrimPrefix(filepath.Clean(p), "/"), "/")
	links := 0
	for len(rest) > 0 {
		name := rest[0]
		rest = rest[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, name)
		fi, err = seam.Lstat(next)
		if err != nil {
			return "", nil, err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			if links++; links > maxLinks {
				return "", nil, fmt.Errorf("%s: too many symbolic links on the way", p)
			}
			if !seam.OwnedByRoot(fi) {
				return "", nil, fmt.Errorf("%s is a symbolic link not owned by root (on the way to %s) — fix: sudo chown -h root %s", next, p, next)
			}
			target, err := os.Readlink(next)
			if err != nil {
				return "", nil, err
			}
			if filepath.IsAbs(target) {
				at = "/"
			}
			rest = append(strings.Split(strings.TrimPrefix(filepath.Clean(target), "/"), "/"), rest...)
			continue
		}
		if len(rest) > 0 && !fi.IsDir() {
			return "", nil, fmt.Errorf("%s is not a directory (on the way to %s)", next, p)
		}
		if err := rootOnly(next, fi); err != nil {
			return "", nil, err
		}
		at = next
	}
	return at, fi, nil
}

// rootOnly: one level of checkLevels. The words say how to fix it.
func rootOnly(p string, fi fs.FileInfo) error {
	if seam.OwnedByRoot(fi) && fi.Mode().Perm()&0o022 == 0 {
		return nil
	}
	kind := "directory"
	if !fi.IsDir() {
		kind = "regular file"
	}
	return fmt.Errorf("%s is not a %s owned by root and writable by root only (%v; every level from / down must be) — fix: sudo chown root %s && sudo chmod go-w %s", p, kind, fi.Mode(), p, p)
}

// CheckTree judges dir and every file in it the way the registry is read:
// every level from / down to dir, and each file in it (temp files of Write,
// named with a leading dot, included), root's and writable by root only,
// the files regular. Nothing is parsed. The package's install runs it, by
// way of `agentctl agent registry check`, on the copy it is about to put in
// place, so a registry it would make unreadable is never put there.
func CheckTree(dir string) error {
	real, fi, err := checkLevels(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	ents, err := os.ReadDir(real)
	if err != nil {
		return err
	}
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		_, fi, err := checkLevels(p)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file owned by root and writable by root only", p)
		}
	}
	return nil
}
