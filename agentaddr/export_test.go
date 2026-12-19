// Copyright 2026 The Muliao Authors.
// SPDX-License-Identifier: Apache-2.0

package agentaddr

import "github.com/MuliaoIO/agent-os-core/accounts"

// SwapLookupAccountForTest answers the account lookup behind SocketPath /
// AgentHome with fn, so a test in package agentaddr_test drives the
// production resolver (realResolveAgentSocket → resolveAgentSocketPath)
// with a record of its choosing instead of the machine's account
// database. Test-only: this file is not part of the package's API.
func SwapLookupAccountForTest(fn func(name string) (accounts.Account, error)) (restore func()) {
	prev := lookupAccount
	lookupAccount = fn
	return func() { lookupAccount = prev }
}
