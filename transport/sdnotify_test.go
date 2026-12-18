package transport

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

// TestNotifyReadyNoopWithoutEnv verifies the dev-mode contract: when
// NOTIFY_SOCKET is unset, NotifyReady returns nil without dialing.
// This is the path `go run cmd/agent` exercises.
func TestNotifyReadyNoopWithoutEnv(t *testing.T) {
	t.Setenv(notifySocketEnv, "")
	if err := NotifyReady(); err != nil {
		t.Errorf("NotifyReady() = %v, want nil", err)
	}
}

// TestNotifyReadySendsReady verifies that when NOTIFY_SOCKET points
// at a live AF_UNIX SOCK_DGRAM listener, NotifyReady writes exactly
// the bytes `READY=1`.  Mirrors the on-the-wire protocol systemd
// expects.
func TestNotifyReadySendsReady(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("AF_UNIX datagram not portable on windows")
	}
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "notify.sock")
	addr, err := net.ResolveUnixAddr("unixgram", sockPath)
	if err != nil {
		t.Fatalf("ResolveUnixAddr: %v", err)
	}
	conn, err := net.ListenUnixgram("unixgram", addr)
	if err != nil {
		t.Fatalf("ListenUnixgram: %v", err)
	}
	defer conn.Close()

	got := make(chan string, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]byte, 64)
		bound := hang.Bound()
		_ = conn.SetReadDeadline(time.Now().Add(bound))
		n, _, err := conn.ReadFromUnix(buf)
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				hang.Trip()
				err = fmt.Errorf("no READY in %v, taken as hung: %w", bound, err)
			}
			t.Errorf("ReadFromUnix: %v", err)
			got <- ""
			return
		}
		got <- string(buf[:n])
	}()

	t.Setenv(notifySocketEnv, sockPath)
	if err := NotifyReady(); err != nil {
		t.Fatalf("NotifyReady: %v", err)
	}
	wg.Wait()
	if msg := <-got; msg != "READY=1" {
		t.Errorf("notify payload = %q, want %q", msg, "READY=1")
	}
}

// TestNotifyReadyDialFailure verifies NotifyReady surfaces dial
// errors: a stale NOTIFY_SOCKET pointing at a path that doesn't
// resolve must not be silently swallowed (operators must see why
// systemd never thought we became ready).
func TestNotifyReadyDialFailure(t *testing.T) {
	dir := t.TempDir()
	bogus := filepath.Join(dir, "does-not-exist.sock")
	t.Setenv(notifySocketEnv, bogus)
	if err := NotifyReady(); err == nil {
		t.Errorf("NotifyReady() with bad socket = nil, want error")
	}
}
