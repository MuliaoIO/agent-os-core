package address

import (
	"errors"
	"fmt"
	"strings"
)

// MaxLabelBytes caps a named-session label's length in BYTES.
//
// It is 240, not the filesystem's 255, because a label is not stored
// on disk alone: the by-owner index derives two sibling names from it —
// `.creating-<label>.lock` (namedLockPath, +15 bytes) and
// `<label>.tmp` (namedLinkTmp, +4 bytes). Allowing the full 255 would
// mean a 250-byte label passes validation and then fails at create
// time with a raw ENAMETOOLONG from the lock file — a rule that
// promises something the create path cannot deliver. 240 + the longest
// derived suffix stays inside 255 on every filesystem we target.
const MaxLabelBytes = 240

// reservedLabels are exact names that would collide with an entry the
// by-owner index already owns.
//
//   - ""          — a label is a filename; empty is not one.
//   - "default"   — the default session's own symlink.
//   - "." / ".."  — directory self/parent, not creatable as an entry.
//   - ".creating.lock" — the DEFAULT session's first-create lock
//     (firstCreateLockPath). A symlink squatting on that name would
//     wedge default-session creation for this owner permanently.
//   - "default.tmp" — the default symlink's staging name
//     (defaultLinkTmp); a live entry there breaks the atomic rotation
//     rename.
var reservedLabels = map[string]bool{
	"":               true,
	"default":        true,
	".":              true,
	"..":             true,
	".creating.lock": true,
	"default.tmp":    true,
}

// ErrInvalidLabel is returned by OpenNamed when the label fails
// ValidateLabel.
var ErrInvalidLabel = errors.New("session: invalid named-session label")

// ValidateLabel reports whether `label` is a valid named-session label:
// nil on success, ErrInvalidLabel (wrapped with a reason) on failure.
//
// The rule is "a filename": a label becomes `by-owner/<owner>/<label>`,
// one symlink per named session, so the rule is the filesystem's own
// rather than an invented ascii subset:
//   - non-empty, at most MaxLabelBytes bytes;
//   - no `/` and no NUL;
//   - does not start with `.`: the index derives its bookkeeping names
//     (`.creating-<label>.lock`) with that prefix, so a dot-prefixed
//     label could squat on another label's lock path;
//   - not a name the by-owner index uses itself (reservedLabels), and
//     not a `*.tmp` name (the index's staging suffix, namedLinkTmp), which
//     could collide with another label's in-flight create.
//
// Everything else is allowed, including non-ascii: 「编剧」 is valid.
//
// Two inherited consequences: macOS filesystems (APFS/HFS+) compare
// case-INSENSITIVELY, so `Drama` and `drama` are one session there and
// two on Linux; and they compare normalisation-insensitively (NFC vs
// NFD) while Linux does not. We do not normalise: a label is stored and
// compared as the bytes given.
func ValidateLabel(label string) error {
	if reservedLabels[label] {
		return fmt.Errorf("%w: %q is reserved by the session index", ErrInvalidLabel, label)
	}
	if strings.Contains(label, "/") {
		return fmt.Errorf("%w: %q contains a '/' — a label is a single filename, not a path",
			ErrInvalidLabel, label)
	}
	if strings.IndexFunc(label, NotText) >= 0 {
		// NUL among them. A label becomes part of the conversation's
		// address, which carries none of these (NotText): such a
		// conversation could be made but never write to anyone.
		return fmt.Errorf("%w: %q contains a line break or control character", ErrInvalidLabel, label)
	}
	if strings.HasPrefix(label, ".") {
		// The by-owner index keeps its own bookkeeping in the same
		// directory, under dot-prefixed names it DERIVES from a label:
		// `.creating-<label>.lock`. So `.creating-drama.lock` is a
		// legal-looking label that, once published as a symlink,
		// permanently steals the O_EXCL lock path for the label
		// `drama` — that owner can never create `drama` again, and
		// nothing says why.
		//
		// Refusing the whole dot prefix (rather than pattern-matching
		// the lock names) is the version that stays correct when a
		// future bookkeeping file is added: everything hidden belongs
		// to the index.
		return fmt.Errorf("%w: %q starts with a '.' — the session index reserves dot-prefixed "+
			"names for its own bookkeeping", ErrInvalidLabel, label)
	}
	if strings.HasSuffix(label, ".tmp") {
		return fmt.Errorf("%w: %q ends in \".tmp\", which the session index reserves for its staging entries",
			ErrInvalidLabel, label)
	}
	if len(label) > MaxLabelBytes {
		return fmt.Errorf("%w: %q is %d bytes, over the %d-byte limit",
			ErrInvalidLabel, label, len(label), MaxLabelBytes)
	}
	return nil
}
