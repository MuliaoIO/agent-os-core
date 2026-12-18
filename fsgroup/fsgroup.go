// Package fsgroup owns ONE thing: setting a filesystem path's owning group
// by GROUP NAME, on Linux and macOS, from a CGO-free binary.
//
// Why not a two-line os.Chown: the binaries build with CGO_ENABLED=0, so
// pure-Go os/user only sees /etc/group. The shared `agents` group is LOCAL,
// but on macOS local groups live in Directory Services, which pure-Go
// os/user cannot resolve — a name→gid lookup that silently fails on one
// platform is the half-working authorization plumbing this package exists
// to prevent. chgrp(1) resolves names through the platform's real name
// service (NSS / DS), so the implementation shells out.
//
// Callers, all best-effort (a missing group is logged, never fatal), each
// logging its own failure with its own consequence sentence:
//
//   - transport: the agent chgrps its runtime dir and inbound
//     socket to `agents` at every bind.
//   - internal/ownermail (secure.go): the owner inbox store's directories
//     get `agents`, so agents can write into it.
package fsgroup

import (
	"fmt"
	"os/exec"
	"strings"
)

// Agents is the shared group every first-party party that talks to agents
// is a member of: the agent's runtime dir and inbound socket default to it
// (internal/config's DefaultSocketGroup), and workflowd chgrps its runtime
// dir to it. It lives here, beside the code that applies a group, so a
// program outside the agent (workflowd) need not link the agent's config.
const Agents = "agents"

// Chgrp sets path's owning group to group, via chgrp(1).
//
// An empty group is a deliberate no-op (callers pass an unset config
// value straight through and keep the owner's primary group).
//
// The returned error carries chgrp's combined output — the reason
// ("no such group" vs "operation not permitted") is what tells an
// operator whether to create the group or fix who owns the path, so it
// must survive into the caller's log line rather than be flattened to
// "chgrp failed".
func Chgrp(path, group string) error {
	if group == "" {
		return nil
	}
	out, err := exec.Command("chgrp", group, path).CombinedOutput()
	if err == nil {
		return nil
	}
	if msg := strings.TrimSpace(string(out)); msg != "" {
		return fmt.Errorf("chgrp %s %s: %w: %s", group, path, err, msg)
	}
	return fmt.Errorf("chgrp %s %s: %w", group, path, err)
}
