package agentclient

import (
	"fmt"
	"testing"
)

// IsCutOff: the receiver got less than the whole JSON object (#3792).
// With only the newline missing it takes the line, so that is not cut off.
func TestIsCutOff(t *testing.T) {
	for _, c := range []struct {
		err  error
		want bool
	}{
		{&PartialWriteError{Written: 8192, Total: 20689}, true},
		{&PartialWriteError{Written: 20687, Total: 20689}, true},  // the closing brace and the newline
		{&PartialWriteError{Written: 20688, Total: 20689}, false}, // only the newline
		{fmt.Errorf("%w: write (%w): broken pipe", ErrTransport, &PartialWriteError{Written: 1, Total: 9000}), true},
		{fmt.Errorf("%w: read ack: EOF", ErrTransport), false},
		{nil, false},
	} {
		if got := IsCutOff(c.err); got != c.want {
			t.Errorf("IsCutOff(%v) = %v, want %v", c.err, got, c.want)
		}
	}
}
