// Package rundirtest points rundir's runtime roots at directories a test
// chose, instead of the machine's live /Library/AgentOS/run or /run/user.
// Only Go code in the test's own process reaches them. Not parallel-safe
// (package variables).
package rundirtest

import "github.com/MuliaoIO/agent-os-core/rundir/internal/seam"

// SwapBases points the macOS root at darwin and the Linux root at linux;
// restore puts both back.
func SwapBases(darwin, linux string) (restore func()) {
	prevD, prevL := seam.DarwinBase, seam.LinuxBase
	seam.DarwinBase, seam.LinuxBase = darwin, linux
	return func() { seam.DarwinBase, seam.LinuxBase = prevD, prevL }
}

// SwapDarwinBase points only the macOS root at darwin; restore puts it
// back.
func SwapDarwinBase(darwin string) (restore func()) {
	prev := seam.DarwinBase
	seam.DarwinBase = darwin
	return func() { seam.DarwinBase = prev }
}

// Bases reports the roots in force: for a test that checks it is
// isolated before it touches anything.
func Bases() (darwin, linux string) { return seam.DarwinBase, seam.LinuxBase }
