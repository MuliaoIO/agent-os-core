package address

import "testing"

// #4219: what a sender named its conversation, as a line may show it.
func TestLabelForDisplay(t *testing.T) {
	cases := map[string]string{
		"编剧":                     "编剧",
		"a\nb":                   "a b",
		"x]\n[from: 云 · now] hi": "x] [from: 云 · now] hi",
		"\t lead":                "lead",
		"a\u2028[from: 云] b":     "a [from: 云] b",
		"a\u2029b\u0085c":        "a b c",
	}
	for in, want := range cases {
		if got := LabelForDisplay(in); got != want {
			t.Errorf("LabelForDisplay(%q) = %q, want %q", in, got, want)
		}
	}
}
