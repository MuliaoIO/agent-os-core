package agentowner

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/MuliaoIO/agent-os-core/agentowner/internal/seam"
)

// Until a host's package install has copied the agent records out of the
// place they were kept before #4496, Dir lacks the agents made before it:
// reading Dir alone, those agents look ownerless. NotCopied is the one
// test for that state; `agentctl agent status --all` shows it, Ask does
// not call such an agent ownerless, and `agentctl agent owner --set`
// refuses to write a second owner over it. The package's install can
// leave a host in it (its check did not pass: it says so and finishes),
// so it outlives the release that brings the copy in.

// OldDir is where agent records were kept before #4496; step 0 of the
// repo split ends with removing it. "" where there was none. A test points
// it at a temp dir with agentownertest. The package's install leaves a
// mark file in Dir once it has copied the records from here.
func OldDir() string { return seam.OldDir }

// NotCopied says whether the records in OldDir have not been copied into
// Dir yet: true when OldDir is there and Dir has no CopyMark. No OldDir
// (it does not exist, or the platform had none) is false. OldDir that
// cannot be looked at (anything but "does not exist") is an error: "could
// not tell" is not "nothing to copy". The mark is judged as today: only
// "does not exist" counts as not copied.
func NotCopied() (bool, error) {
	if seam.OldDir == "" || seam.Dir == "" {
		return false, nil
	}
	if _, err := os.Lstat(seam.OldDir); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("cannot tell whether the agent records in %s were copied to %s: %w", seam.OldDir, seam.Dir, err)
	}
	_, err := os.Lstat(filepath.Join(seam.Dir, seam.CopyMark))
	return errors.Is(err, fs.ErrNotExist), nil
}

// NotCopiedText says the records were not copied, and how to finish it.
func NotCopiedText() string {
	return fmt.Sprintf("the agent records in %s were not copied to %s (the package install's check did not pass, or it did not run). %s", seam.OldDir, seam.Dir, CopyRecovery())
}

// CopyRecovery is how an admin finishes the copy.
func CopyRecovery() string {
	return fmt.Sprintf("See why: sudo agentctl agent registry check %s; once it passes, install the package again", seam.Dir)
}
