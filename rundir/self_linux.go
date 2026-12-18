//go:build linux

package rundir

import (
	"errors"
	"os"
)

// Self returns THIS process's runtime directory. The `user`
// parameter exists so callers that KNOW their own name can pass it (see
// the darwin implementation, where the directory is keyed on the name);
// on Linux the directory is keyed on the uid, so the name is not needed
// and the parameter is accepted and ignored. One entry point, both
// platforms, so no caller has to branch on the OS.
func Self(_ string) (string, error) {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		d, err := For("linux", "", os.Getuid())
		if err != nil {
			return "", ErrNoRuntimeDir
		}
		dir = d
	}
	if _, err := os.Stat(dir); err != nil {
		return "", ErrNoRuntimeDir
	}
	return dir, nil
}

// ErrNoRuntimeDir is what Self returns when XDG_RUNTIME_DIR could not be
// resolved.
// cmd/agent maps this to exit 75 with a user-facing diagnostic.
var ErrNoRuntimeDir = errors.New("XDG_RUNTIME_DIR not set; user session not active?")
