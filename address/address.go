// Package address is the one written form of "where a message goes" (#4192):
// the string an agent sees after `reply to:` on a message it received, and
// the string it gives `message` as `target` to answer. The same grammar
// names an agent's session in `session action=reparent parent=` and the
// other places that took `<agent>:<session target>` before
// (session.ParseParentAddress calls Parse).
//
//	athena                                  an agent (its shared conversation)
//	athena:session:<id>                     one session of it, by id
//	athena:owner:<id>                       an owner's default conversation with it
//	athena:owner:<id>/<label>               a named conversation of it
//	user:<account>                          a person's inbox
//	workflow:<account>:run:<id>/node:<key>  one node of a run of that account's workflowd
//	unix:///<absolute path>                 a program listening on that socket (#4348)
//
// unix:// is written by a workflow graph's author, as a message node's
// `to:` — configuration of the account's own, like a node's `cmd:` — and
// by a receiving agent, as the reply address of a message whose
// from.socket is a socket the sending account owns (a program's own,
// #4192 AC-5). `message` takes it as a target only when a message in that
// conversation gave it, and the answer goes only to the uid that message
// came from, by the kernel's word for the connection (docs/invariants.md
// B4 / B7).
//
// "user" and "workflow" are kind prefixes, which is why no agent may be
// named either (agentaddr's reservedNames).
//
// A leaf: it parses and formats, and knows nothing about whether the
// account, session or run exists.
package address

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Kind is what an address names.
type Kind string

const (
	Agent    Kind = "agent"
	User     Kind = "user"
	Workflow Kind = "workflow"
	// Program is a program listening on a unix socket: unix://<path>.
	Program Kind = "unix"
)

const (
	userPrefix     = "user:"
	workflowPrefix = "workflow:"
	runPrefix      = "run:"
	nodeSep        = "/node:"
	sessionPrefix  = "session:"
	ownerPrefix    = "owner:"
	unixPrefix     = "unix://"
)

// Address is a parsed address.
type Address struct {
	Kind Kind
	// Account is the OS account: the agent, the person, or the account
	// whose workflowd runs the workflow.
	Account string
	// Session (Agent only) is the session part in the session target
	// grammar: "session:<id>", "owner:<id>" or "owner:<id>/<label>"; ""
	// names the agent without a session.
	Session string
	// Run and Node (Workflow only): the run id and the node key. The node
	// key is opaque — everything after "/node:".
	Run  string
	Node string
	// Path (Program only) is the socket's absolute path, as written.
	Path string
}

// Usage is the grammar in one line, for error messages.
const Usage = `"<agent>", "<agent>:session:<id>", "<agent>:owner:<id>[/<label>]", "user:<account>" or "workflow:<account>:run:<id>/node:<key>"`

// NotText reports a character that may not be in an address or a session
// label: a control character (U+0085 among them) or one of Unicode's line
// and paragraph separators — anything a reader could take as the end of
// the line it is shown in, or as anything but text. One rule, used by
// Parse and by ValidateLabel, so a session that can be created
// can also be written from.
func NotText(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp)
}

// LabelForDisplay is a session label (or another name a sender chose) as
// a byline or cue may show it: a label is any filename, line breaks
// included, so what an address may not carry (NotText) becomes a space
// before it is put into a line a model or a person reads (#4219). A label
// written before labels were held to NotText is shown without it.
func LabelForDisplay(label string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if NotText(r) {
			return ' '
		}
		return r
	}, label))
}

// Parse reads one address. The error says what is wrong with it.
func Parse(s string) (Address, error) {
	if s == "" {
		return Address{}, errors.New("address is empty; it is " + Usage)
	}
	// An address is put verbatim into the line the model reads ("reply
	// to: …"), so nothing that could end that line may be in it (#4224 AC-2).
	if strings.IndexFunc(s, NotText) >= 0 {
		return Address{}, fmt.Errorf("address %q has a line break or control character in it", s)
	}
	switch {
	case strings.HasPrefix(s, userPrefix):
		account := strings.TrimPrefix(s, userPrefix)
		if err := checkAccount(account); err != nil {
			return Address{}, fmt.Errorf("address %q: %w", s, err)
		}
		return Address{Kind: User, Account: account}, nil
	case strings.HasPrefix(s, workflowPrefix):
		return parseWorkflow(s)
	case strings.HasPrefix(s, unixPrefix):
		return parseProgram(s)
	case s == "user" || s == "workflow":
		return Address{}, fmt.Errorf("address %q: %q is a kind prefix, write %q", s, s, s+":<account>…")
	}
	account, sess, hasSession := strings.Cut(s, ":")
	if err := checkAccount(account); err != nil {
		return Address{}, fmt.Errorf("address %q: %w", s, err)
	}
	if !hasSession {
		return Address{Kind: Agent, Account: account}, nil
	}
	if err := checkSession(sess); err != nil {
		return Address{}, fmt.Errorf("address %q: %w", s, err)
	}
	return Address{Kind: Agent, Account: account, Session: sess}, nil
}

func parseWorkflow(s string) (Address, error) {
	rest := strings.TrimPrefix(s, workflowPrefix)
	account, rest, ok := strings.Cut(rest, ":")
	if !ok {
		return Address{}, fmt.Errorf("address %q: a workflow address is workflow:<account>:run:<id>/node:<key>", s)
	}
	if err := checkAccount(account); err != nil {
		return Address{}, fmt.Errorf("address %q: %w", s, err)
	}
	run, ok := strings.CutPrefix(rest, runPrefix)
	if !ok {
		return Address{}, fmt.Errorf("address %q: after the account comes run:<id>", s)
	}
	run, node, ok := strings.Cut(run, nodeSep)
	if !ok {
		return Address{}, fmt.Errorf("address %q: after the run id comes /node:<key>", s)
	}
	if run == "" || strings.ContainsAny(run, "/: \t") {
		return Address{}, fmt.Errorf("address %q: run id %q is empty or has a '/', ':' or space in it", s, run)
	}
	if node == "" {
		return Address{}, fmt.Errorf("address %q: node key is empty", s)
	}
	return Address{Kind: Workflow, Account: account, Run: run, Node: node}, nil
}

// parseProgram reads unix:///<path>: an absolute, clean path (no "..",
// no "//", no trailing "/"), so the path shown is the path dialed.
func parseProgram(s string) (Address, error) {
	p := strings.TrimPrefix(s, unixPrefix)
	switch {
	case !strings.HasPrefix(p, "/"):
		return Address{}, fmt.Errorf("address %q: after unix:// comes an absolute path — three slashes: unix:///path/to/program.sock", s)
	case p == "/" || strings.HasSuffix(p, "/"):
		return Address{}, fmt.Errorf("address %q: the path names a directory; name the socket file", s)
	case strings.ContainsRune(p, 0):
		return Address{}, fmt.Errorf("address %q: the path has a NUL in it", s)
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "" || seg == "." || seg == ".." {
			return Address{}, fmt.Errorf("address %q: the path is not clean (an empty, \".\" or \"..\" part); write it the way it is: unix:///path/to/program.sock", s)
		}
	}
	return Address{Kind: Program, Path: p}, nil
}

func checkAccount(a string) error {
	if a == "" {
		return errors.New("account is empty")
	}
	if strings.ContainsAny(a, ":/ \t") {
		return fmt.Errorf("%q is not an account name (it has a ':', '/' or space in it)", a)
	}
	return nil
}

// checkSession checks the session part of an agent address: the session
// target grammar, non-empty after its keyword.
func checkSession(sess string) error {
	switch {
	case strings.HasPrefix(sess, sessionPrefix):
		id := strings.TrimPrefix(sess, sessionPrefix)
		if id == "" || strings.ContainsAny(id, "/: \t") {
			return fmt.Errorf("session part %q: no usable id after %q", sess, sessionPrefix)
		}
	case strings.HasPrefix(sess, ownerPrefix):
		owner, label, hasLabel := strings.Cut(strings.TrimPrefix(sess, ownerPrefix), "/")
		if owner == "" || strings.ContainsAny(owner, ": \t") {
			return fmt.Errorf("session part %q: no usable owner after %q", sess, ownerPrefix)
		}
		if hasLabel && label == "" {
			return fmt.Errorf("session part %q: empty label after '/'", sess)
		}
	default:
		return fmt.Errorf("session part %q must start with %q or %q", sess, sessionPrefix, ownerPrefix)
	}
	return nil
}

// Format writes a as Parse reads it. A zero Kind formats as "".
func Format(a Address) string {
	switch a.Kind {
	case Agent:
		if a.Session == "" {
			return a.Account
		}
		return a.Account + ":" + a.Session
	case User:
		return userPrefix + a.Account
	case Workflow:
		return workflowPrefix + a.Account + ":" + runPrefix + a.Run + nodeSep + a.Node
	case Program:
		return unixPrefix + a.Path
	}
	return ""
}

// String is Format(a).
func (a Address) String() string { return Format(a) }
