package agentowner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/MuliaoIO/agent-os-core/accounts"
	"github.com/MuliaoIO/agent-os-core/agentowner/internal/seam"
)

// Directory is where account and group facts come from: the system's in
// production, a table in tests (who is in which group on a test host is
// not the test's to choose — #4203's TestInOwnGroup went red on a CI
// runner whose account is in more groups than the test assumed).
type Directory struct {
	User     func(name string) (*user.User, error)
	Group    func(name string) (*user.Group, error)
	GroupIDs func(*user.User) ([]string, error)
}

// System answers from the host's account database: the account by
// accounts.LookupHere, its groups by os/user. It asks every time: someone taken
// out of the group cannot manage the agent from the next request on, with
// nothing to restart. A test stands in for it with agentownertest.SwapUser.
func System() Directory {
	return Directory{User: seam.User, Group: seam.Group, GroupIDs: seam.GroupIDs}
}

// MayManage reports whether account may manage agent, by the system's
// directory (Directory.MayManage).
func MayManage(account, agent string) (bool, error) { return System().MayManage(account, agent) }

// MayManage reports whether account may manage agent: root, the agent
// itself, or an account in the group named after the agent (a member, or
// its primary group). An agent with no group of its name is managed by
// root and itself only. An error means "could not tell", which the caller
// must not read as yes.
func (d Directory) MayManage(account, agent string) (bool, error) {
	if account == "" || agent == "" {
		return false, nil
	}
	if account == agent || account == "root" {
		return true, nil
	}
	u, err := d.User(account)
	if err != nil {
		return false, err
	}
	if u.Uid == "0" {
		return true, nil
	}
	g, err := d.Group(agent)
	if err != nil {
		var unknown user.UnknownGroupError
		if errors.As(err, &unknown) {
			return false, nil
		}
		return false, err
	}
	if u.Gid == g.Gid {
		return true, nil
	}
	ids, err := d.GroupIDs(u)
	if err != nil {
		return false, err
	}
	return slices.Contains(ids, g.Gid), nil
}

// Agents lists the agents installed on this host, by the system's
// directory (Directory.Agents).
func Agents() ([]string, error) { return System().Agents() }

// Agents lists the agents installed on this host, sorted: the names in the
// registry whose record is valid (HasAgent). A registry that cannot be
// read — some level of it, or one of its files, fails checkLevels, or a
// file names two owners — is an error, never an empty list: only root
// makes such a file, and it is to be seen and fixed, not skipped. A
// registry that is not there yet (no agent was ever made here) is none.
func (d Directory) Agents() ([]string, error) {
	if err := checkDir(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("the agent registry cannot be read: %w", err)
	}
	ents, err := os.ReadDir(seam.Dir)
	if err != nil {
		return nil, fmt.Errorf("the agent registry cannot be read: %w", err)
	}
	var out []string
	for _, e := range ents {
		n := e.Name()
		if strings.HasPrefix(n, ".") {
			continue // Write's temp files
		}
		ok, err := d.HasAgent(n)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

// HasAgent reports whether an agent is installed on account: the registry
// holds a record for it, and the uid in the record is the account's uid
// now. A record without a uid (an agent made before records held one) or
// with another uid (the account was deleted and a same-named one made
// again) is no record of it: false, no error; so is an account that is
// gone. A record that cannot be read, or an account that cannot be looked
// up, is an error, which the caller must not read as false.
func (d Directory) HasAgent(account string) (bool, error) {
	rec, err := Read(account)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("the agent registry cannot be read: %w — to write %s's record again: %s", err, account, SetCommand(account))
	}
	if !rec.HasUID {
		return false, nil
	}
	u, err := d.User(account)
	if errors.Is(err, accounts.ErrNoSuchAccount) {
		return false, nil // the record's account is gone: no agent there
	}
	if err != nil {
		return false, err
	}
	return u.Uid == strconv.Itoa(rec.UID), nil
}

// SetCommand is the command that gives agent an owner. "<account>" is left
// for the reader to fill in.
func SetCommand(agent string) string {
	return "sudo agentctl agent owner --name " + agent + " --set <account>"
}

// Ask is the end of a refusal: whom to ask. With an owner, "Ask its owner,
// <owner>."; without one, that it has none and the command an admin gives
// it one with, on a line of its own — unless the host's records were not
// copied to Dir yet, or that cannot be told (NotCopied): then the owner may
// be in the old place, and it says so and points at `agent status --all`,
// with no --set. A record that is there but cannot be read (permissions, not root's, two owners) is not "no owner": it says
// so and gives the command that shows an admin why; the reason itself is
// not in the words (they reach whoever was refused), it is what
// ProblemLog writes to the refusing daemon's log, and what that command
// prints. Worded by the console's designer (12-13).
func Ask(agent string) string {
	rec, err := Read(agent)
	switch {
	case err == nil && rec.Owner != "":
		return "Ask its owner, " + rec.Owner + "."
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "Its owner record couldn't be read. An admin can see why with:\n" + showCommand(agent)
	}
	// Its record may still be in the old place: not "no owner", and no
	// --set, which would write a second owner over the real one.
	switch notCopied, err := NotCopied(); {
	case err != nil:
		// The reason is not in the words (they reach whoever was
		// refused): problem gives it to the refusing daemon's log.
		return "This machine's agent records could not be checked; see `agentctl agent status --all`."
	case notCopied:
		return "This machine's agent records have not been copied to the new place yet; see `agentctl agent status --all`."
	}
	return "It has no owner yet. An admin can set one with:\n" + SetCommand(agent)
}

// problem is why agent's record cannot be read, or nil when it can or
// there is none. With none, whether the host's records were copied to Dir
// cannot always be told (NotCopied's error): that reason too, the one Ask
// does not put in its words.
func problem(agent string) error {
	_, err := Read(agent)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err != nil {
		if _, err := NotCopied(); err != nil {
			return err
		}
	}
	return nil
}

// ProblemLog writes a record that cannot be read to a daemon's log once:
// when it appears or its reason changes, not on every refused request.
// The zero value is ready.
type ProblemLog struct {
	mu   sync.Mutex
	last map[string]string
}

// Note looks at agent's record and calls log with the reason when it
// cannot be read and the reason is new.
func (l *ProblemLog) Note(agent string, log func(error)) {
	err := problem(agent)
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	l.mu.Lock()
	if l.last == nil {
		l.last = map[string]string{}
	}
	changed := l.last[agent] != msg
	l.last[agent] = msg
	l.mu.Unlock()
	if changed && err != nil {
		log(err)
	}
}

// showCommand is the command that shows agent's owner, or why it cannot
// be read.
func showCommand(agent string) string {
	return "sudo agentctl agent owner --name " + agent
}

// Unreadable is how `agentctl agent owner` and `status` show an owner whose
// record is there but cannot be read: why, and the command that writes it
// again.
func Unreadable(agent string, err error) string {
	return "can't be read (" + err.Error() + ") — to write it again: " + SetCommand(agent)
}

// Refusal is what a gate says to an account that may not change thing
// ("photo", "keys") of agent. Worded by the console's designer (12-13).
func Refusal(agent, thing string) string {
	return "Only people who manage " + agent + " can change its " + thing + ". " + Ask(agent)
}

// OwnerLine is what an agent's owner reads as: the account, or that there
// is none and the command that gives it one (AC-2).
func OwnerLine(agent string) string {
	rec, err := Read(agent)
	switch {
	case err == nil && rec.Owner != "":
		return rec.Owner
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return Unreadable(agent, err)
	}
	return "no owner — " + SetCommand(agent)
}
