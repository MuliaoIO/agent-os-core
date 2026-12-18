package address

import (
	"errors"
	"strings"
	"testing"
)

// TestValidateLabel pins the #4723 AC-2 rule: a label is a FILENAME,
// not an ascii identifier. The pre-#1613 regex
// (^[a-z0-9][a-z0-9_-]{0,63}$) is gone, so everything a filesystem
// accepts as one path component is accepted here — capitals, spaces,
// dots and 中文 included — and only what the by-owner index itself
// needs is refused.
func TestValidateLabel(t *testing.T) {
	cases := []struct {
		label  string
		ok     bool
		reason string
	}{
		// Still valid — the old ascii shapes did not stop working.
		{"acceptance-1", true, "plain ascii"},
		{"us-023-skills", true, "plain ascii"},
		{"a", true, "single char"},
		{"01ab", true, "leading digit"},
		{"my_session", true, "underscore"},

		// NEWLY valid — the whole point of the relaxation.
		{"编剧", true, "chinese, the motivating case"},
		{"引擎", true, "chinese"},
		{"Has-Upper", true, "capitals are legal filename bytes"},
		{"has spaces", true, "spaces are legal filename bytes"},
		{"has.dot", true, "dots are legal filename bytes"},
		{"-leading", true, "leading dash: a filename, not a flag"},
		{"_leading", true, "leading underscore"},

		{"drama:2", true, "colon"},
		{"a very long name that would have blown the old 64 char cap but is fine as a filename", true, "under the byte cap"},
		{strings.Repeat("编", 80), true, "240 bytes exactly (80 * 3)"},

		// Refused — each for a concrete on-disk reason.
		{"", false, "empty is not a filename"},
		{"default", false, "the default session's own symlink"},
		{".", false, "directory self"},
		{"..", false, "directory parent"},
		{".creating.lock", false, "default session's first-create lock"},
		{"default.tmp", false, "default symlink staging name"},
		{"has/slash", false, "path separator"},
		{"/leading", false, "path separator"},
		{"a\x00b", false, "control character"},
		// #4224 AC-2: what an address may not carry, a label may not either.
		{"a\tb", false, "control character"},
		{"a\nb", false, "control character"},
		{"a\u2028b", false, "control character"},
		{"a\u0085b", false, "control character"},
		{"drama.tmp", false, "index staging suffix"},
		{".hidden", false, "dot prefix belongs to the index's bookkeeping"},
		{".creating-drama.lock", false, "would squat on label 'drama''s create lock"},
		{strings.Repeat("x", MaxLabelBytes+1), false, "over the byte cap"},
		{strings.Repeat("编", 81), false, "243 bytes, over the byte cap"},
	}
	for _, c := range cases {
		err := ValidateLabel(c.label)
		if c.ok && err != nil {
			t.Errorf("ValidateLabel(%q) = %v, want nil (%s)", c.label, err, c.reason)
		}
		if !c.ok && err == nil {
			t.Errorf("ValidateLabel(%q) = nil, want error (%s)", c.label, c.reason)
		}
		if !c.ok && err != nil && !errors.Is(err, ErrInvalidLabel) {
			t.Errorf("ValidateLabel(%q) error not ErrInvalidLabel: %v", c.label, err)
		}
	}
}

// TestValidateLabel_ErrorNamesTheReason keeps the refusal messages
// actionable: AC-20 shows them verbatim in the console, so "invalid"
// alone is not good enough — the message must say WHICH rule bit.
func TestValidateLabel_ErrorNamesTheReason(t *testing.T) {
	cases := []struct{ label, want string }{
		{"default", "reserved"},
		{"a/b", "'/'"},
		{"x.tmp", ".tmp"},
		{strings.Repeat("x", MaxLabelBytes+1), "byte limit"},
	}
	for _, c := range cases {
		err := ValidateLabel(c.label)
		if err == nil {
			t.Fatalf("ValidateLabel(%q) = nil, want error", c.label)
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("ValidateLabel(%q) error %q does not mention %q", c.label, err, c.want)
		}
	}
}
