// Copyright 2026 The Muliao Authors.
// SPDX-License-Identifier: Apache-2.0

package rundir

import (
	"fmt"
	"testing"

	"github.com/MuliaoIO/agent-os-core/agentaddr"
	"github.com/MuliaoIO/agent-os-core/rundir/internal/seam"
)

// guardRealBase panics when a TEST process computes a path under
// the machine's real runtime root — where every agent's, every owner's
// mailbox and the workflow daemon's sockets live — unless the test
// called agentaddrtest.AllowRealPathComputation (it only checks spelling).
// See agentaddr's testguard.go. No-op in a built binary.
func guardRealBase(base string) {
	if !testing.Testing() || agentaddr.RealPathComputationAllowed() {
		return
	}
	if base == seam.DefaultDarwinBase || base == seam.DefaultLinuxBase {
		panic(fmt.Sprintf("rundir: a test resolved a path under the REAL runtime root %s — "+
			"point the runtime roots at a temp dir first (rundirtest.SwapBases) "+
			"(or agentaddrtest.AllowRealPathComputation(t) in a test that only checks the production path's spelling)", base))
	}
}
