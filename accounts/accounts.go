// Package accounts answers, by name, what this host's account database
// says about an account or a group — its uid, its primary group, its home,
// whether it is in a group — and makes an account a member of a group.
// Who is in which group is the permission surface of every door (a
// socket's group decides who may dial it), so any program that opens a
// door for itself needs these; it sits in Core with fsgroup and
// peer, and imports only the standard library.
//
// Creating and deleting accounts is not here: that is the agent
// component's (`agent admin create / delete`).
//
// An account is found by name here and nowhere else (#4762), two ways:
//
//   - LookupRecord (and Lookup, through a Runner) reads the account's
//     record (dscl on macOS, getent on Linux): an account created or
//     deleted a moment ago is seen as it is now. Only it promises that.
//     It starts a process each time.
//   - LookupHere asks in this process, through the name service and its
//     cache: fast, for daemons and request paths, but an account created
//     or deleted a moment ago may for a while be missing or still there.
//
// Which one: if the answer goes straight to a person ("there is / is no
// such account"), or the step comes right after creating or deleting an
// account, LookupRecord; otherwise LookupHere. Both say ErrNoSuchAccount
// for "not there" and another error for "could not read".
//
// The other queries run a platform command through a Runner, so tests
// stand in for the host. macOS reads the local directory node (dscl)
// rather than asking the resolver (`id`), whose cache can still answer for
// a same-named account deleted a moment ago (#2175).
package accounts

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync/atomic"
	"syscall"
)

// Runner runs a command and returns its combined stdout / stderr, its exit
// code (non-zero exits are reported there, not as an error), and an error
// only when the command could not be started at all.
type Runner interface {
	Run(name string, args ...string) (output string, exitCode int, err error)
}

// Exec is the Runner that runs the command on this host, as this process.
type Exec struct{}

func (Exec) Run(name string, args ...string) (string, int, error) {
	return run(exec.Command(name, args...))
}

// ExecAs is a Runner that runs every command with its credential dropped
// to uid:gid before the program starts (syscall.SysProcAttr.Credential,
// the same on Linux and macOS). Whatever the command creates is that
// identity's from the start: there is no "root made it, now chown it" step
// to forget. Supplementary groups are left unset: its users write inside
// one account's own home, which needs nothing beyond its uid:gid. A
// credential the kernel refuses is an error, never a silent run as root.
type ExecAs struct{ UID, GID int }

func (a ExecAs) Run(name string, args ...string) (string, int, error) {
	return run(CommandAs(name, a.UID, a.GID, args...))
}

// started counts the processes run has started.
var started atomic.Int64

// ProcessesStarted is how many processes this package has started in this
// process: lookups through dscl / getent, commands run through a Runner. A
// test reads it to show that a daemon's path starts none
// (accountstest.NoProcess).
func ProcessesStarted() int64 { return started.Load() }

func run(cmd *exec.Cmd) (string, int, error) {
	started.Add(1)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	if err == nil {
		return buf.String(), 0, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return buf.String(), ee.ExitCode(), nil
	}
	return buf.String(), -1, err
}

// selfAsEnv is the whole environment of a SelfAs process: nothing of the
// caller's environment (root's, usually) is passed on.
var selfAsEnv = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin", "LANG=C"}

// SelfAs is this program, run again with args as uid:gid (CommandAs): how
// a program started as root does a piece of work as an account — that
// account's files are then its own from the start, and whether it may
// write is the kernel's answer to the account, not root's.
func SelfAs(uid, gid int, args ...string) (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return CommandAs(exe, uid, gid, args...), nil
}

// CommandAs is the program at path, to be run with args as uid:gid — the
// one way agent-os drops from root to an account (agentctl, every
// component's admin command). The child gets the uid and that primary gid
// and no supplementary groups (a Credential with no Groups and
// NoSetGroups false empties the list), runs in /, and its whole
// environment is PATH=/usr/bin:/bin:/usr/sbin:/sbin and LANG=C
// (selfAsEnv), nothing of the caller's. A caller that needs the account's
// own environment or directory (its HOME) sets cmd.Env / cmd.Dir after.
func CommandAs(path string, uid, gid int, args ...string) *exec.Cmd {
	cmd := exec.Command(path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
	cmd.Env = selfAsEnv
	cmd.Dir = "/"
	return cmd
}

// Signaled is the error for a process a signal ended before it finished.
type Signaled struct{ Sig syscall.Signal }

func (e Signaled) Error() string {
	return fmt.Sprintf("the process doing it was ended by signal %s (%d) before it finished", signalName(e.Sig), int(e.Sig))
}

// ExitCode turns cmd.Run's error into an exit code, or an error when there
// is none: the process could not start (the error as it is), or a signal
// ended it (Signaled).
func ExitCode(err error) (int, error) {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return -1, err
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return -1, Signaled{ws.Signal()}
	}
	return ee.ExitCode(), nil
}

// signalName is the signal's SIG… name, as golang.org/x/sys/unix's
// SignalName gives it, for the signals a process doing a piece of work
// is ended by; any other is "SIG<number>".
func signalName(s syscall.Signal) string {
	switch s {
	case syscall.SIGHUP:
		return "SIGHUP"
	case syscall.SIGINT:
		return "SIGINT"
	case syscall.SIGQUIT:
		return "SIGQUIT"
	case syscall.SIGILL:
		return "SIGILL"
	case syscall.SIGTRAP:
		return "SIGTRAP"
	case syscall.SIGABRT:
		return "SIGABRT"
	case syscall.SIGBUS:
		return "SIGBUS"
	case syscall.SIGFPE:
		return "SIGFPE"
	case syscall.SIGKILL:
		return "SIGKILL"
	case syscall.SIGUSR1:
		return "SIGUSR1"
	case syscall.SIGSEGV:
		return "SIGSEGV"
	case syscall.SIGUSR2:
		return "SIGUSR2"
	case syscall.SIGPIPE:
		return "SIGPIPE"
	case syscall.SIGALRM:
		return "SIGALRM"
	case syscall.SIGTERM:
		return "SIGTERM"
	}
	return fmt.Sprintf("SIG%d", int(s))
}
