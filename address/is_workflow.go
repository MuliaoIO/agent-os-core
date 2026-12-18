package address

// IsWorkflow reports whether s, a reply address the receiving agent put
// together itself (PEERCRED account + a from.socket that is exactly that
// account's own workflowd.sock), names a run of a workflow: the message
// came from a workflow. It is the one test for that (#4384, #4381):
// nothing a message says about itself is asked. A reply address is only
// ever written by the receiver, so a sender cannot put one on a row.
func IsWorkflow(s string) bool {
	if s == "" {
		return false
	}
	a, err := Parse(s)
	return err == nil && a.Kind == Workflow
}
