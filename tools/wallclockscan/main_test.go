package main

import (
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

// The scanner holds hang.Full as a constant of its own (it is not test code,
// so it does not import hang); this keeps the two equal. testkit/hang hands
// on Core's hang.Full, so one check covers both.
func TestHangFullMS_IsHangFull(t *testing.T) {
	if want := float64(hang.Full / time.Millisecond); hangFullMS != want {
		t.Fatalf("hangFullMS = %v, hang.Full is %v ms", hangFullMS, want)
	}
}
