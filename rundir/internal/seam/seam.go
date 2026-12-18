// Package seam holds rundir's runtime roots as variables, so that only
// rundir and its test helper rundirtest can repoint them: Go lets nothing
// outside rundir import this package, so the public API carries
// no writable variable (CORE-SURFACE, architect 12-16).
package seam

// The production runtime roots.
const (
	DefaultDarwinBase = "/Library/AgentOS/run"
	DefaultLinuxBase  = "/run/user"
)

// DarwinBase and LinuxBase are what rundir resolves under; rundirtest
// points them at a temp dir for a test and puts them back.
var (
	DarwinBase = DefaultDarwinBase
	LinuxBase  = DefaultLinuxBase
)
