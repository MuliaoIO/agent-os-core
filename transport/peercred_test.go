//go:build linux || darwin

package transport

import (
	"errors"
	"net"
	"os"
	"os/user"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// Tests in this file inject the passwd / NSS lookup via
// senderFromConnWith (no package-level mutable state, #1237).
// They are NOT safe for t.Parallel().

// unixSocketpair creates an AF_UNIX SOCK_STREAM socketpair and wraps
// each end in a *net.UnixConn.  Both ends share the same kernel-
// recorded peer credentials (same process, same uid/gid), which is
// exactly what we want for the PeerUID round-trip test.
func unixSocketpair(t *testing.T) (a, b *net.UnixConn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("socketpair: %v", err)
	}
	mk := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "socketpair")
		c, err := net.FileConn(f)
		// FileConn dup'd the fd; close the *os.File reference so
		// only the *net.UnixConn keeps it alive.
		_ = f.Close()
		if err != nil {
			t.Fatalf("FileConn: %v", err)
		}
		uc, ok := c.(*net.UnixConn)
		if !ok {
			t.Fatalf("FileConn returned %T, want *net.UnixConn", c)
		}
		return uc
	}
	a, b = mk(fds[0]), mk(fds[1])
	t.Cleanup(func() {
		_ = a.Close()
		_ = b.Close()
	})
	return a, b
}

// TestPeerUIDMatchesProcessUID is the core platform contract: a
// socketpair endpoint reports the calling process's uid via
// PEERCRED.  Linux uses SO_PEERCRED, macOS uses LOCAL_PEERCRED;
// both code paths converge on the same uid as os.Getuid().
func TestPeerUIDMatchesProcessUID(t *testing.T) {
	a, _ := unixSocketpair(t)
	got, err := PeerUID(a)
	if err != nil {
		t.Fatalf("PeerUID: %v", err)
	}
	want := uint32(os.Getuid())
	if got != want {
		t.Errorf("PeerUID = %d, want %d (os.Getuid)", got, want)
	}
}

func TestPeerUIDOnNilConn(t *testing.T) {
	if _, err := senderFromConnWith(nil, user.LookupId); err == nil {
		t.Errorf("expected error on nil conn")
	}
}

// TestSenderFromConnWithUsesUserLookup verifies the uid → username step
// goes through the injected lookup.  We pass a fake
// that returns a known username and confirm the SenderEndpoint
// surfaces it verbatim.
func TestSenderFromConnWithUsesUserLookup(t *testing.T) {
	a, _ := unixSocketpair(t)

	lookup := func(uid string) (*user.User, error) {
		// uid arg is the decimal-string form of os.Getuid().
		want := strconv.Itoa(os.Getuid())
		if uid != want {
			t.Errorf("userLookupID called with %q, want %q", uid, want)
		}
		return &user.User{Uid: uid, Username: "alice"}, nil
	}

	s, err := senderFromConnWith(a, lookup)
	if err != nil {
		t.Fatalf("senderFromConnWith: %v", err)
	}
	// #520: Kind field removed from SenderEndpoint.
	if s.ID != "alice" {
		t.Errorf("ID = %q, want alice", s.ID)
	}
	if s.Display != "alice" {
		t.Errorf("Display = %q, want alice (default to username)", s.Display)
	}
	wantCID := strconv.Itoa(os.Getuid())
	if s.ChannelID != wantCID {
		t.Errorf("ChannelID = %q, want %q (uid digit string)", s.ChannelID, wantCID)
	}
}

// TestSenderFromConnWithSetsChannelID verifies BL-012 §A.2: the CLI
// channel adapter populates SenderEndpoint.ChannelID with the uid
// as a decimal string, distinct from sender.ID (the username).
//
// Injects a lookup returning a known username so we can
// distinguish ID (username) from ChannelID (uid digits) without
// depending on the host's /etc/passwd layout.
func TestSenderFromConnWithSetsChannelID(t *testing.T) {
	a, _ := unixSocketpair(t)

	lookup := func(uid string) (*user.User, error) {
		return &user.User{Uid: uid, Username: "alice"}, nil
	}

	s, err := senderFromConnWith(a, lookup)
	if err != nil {
		t.Fatalf("senderFromConnWith: %v", err)
	}
	wantCID := strconv.Itoa(os.Getuid())
	if s.ChannelID != wantCID {
		t.Errorf("ChannelID = %q, want %q (PEERCRED uid digits)", s.ChannelID, wantCID)
	}
	// Sanity: ID stays the username, not the uid (BL-012 invariant).
	if s.ID != "alice" {
		t.Errorf("ID = %q, want alice (sender.ID is username, not uid)", s.ID)
	}
	if s.ChannelID == s.ID {
		t.Errorf("ChannelID == ID (%q): username and uid must be distinct in this fake", s.ID)
	}
}

// TestSenderFromConnWithLookupErrorIsFatal: when getpwuid misses (NSS
// error / passwd race), senderFromConnWith must NOT fall back to a
// synthetic name — BL-008 §F is explicit that this rejects the
// envelope with error{internal}.
func TestSenderFromConnWithLookupErrorIsFatal(t *testing.T) {
	a, _ := unixSocketpair(t)

	lookup := func(string) (*user.User, error) {
		return nil, errors.New("nss miss")
	}

	if _, err := senderFromConnWith(a, lookup); err == nil {
		t.Errorf("expected error when userLookupID fails")
	}
}

// TestSenderFromConnWithEmptyUsernameIsFatal: a passwd record that
// somehow returned an empty Username string should also be rejected
// (defence in depth — getpwuid returning empty user.Username is
// pathological but cheap to guard against).
func TestSenderFromConnWithEmptyUsernameIsFatal(t *testing.T) {
	a, _ := unixSocketpair(t)

	lookup := func(uid string) (*user.User, error) {
		return &user.User{Uid: uid, Username: ""}, nil
	}

	if _, err := senderFromConnWith(a, lookup); err == nil {
		t.Errorf("expected error on empty Username")
	}
}

// TestSenderFromConnWithIDNoUnknownPrefix is a BL-018 §C fence:
// senderFromConnWith must never return an ID with an "unknown:"
// prefix. BL-008 fixed this; this test guards against regression.
func TestSenderFromConnWithIDNoUnknownPrefix(t *testing.T) {
	a, _ := unixSocketpair(t)

	lookup := func(uid string) (*user.User, error) {
		return &user.User{Uid: uid, Username: "alice"}, nil
	}

	s, err := senderFromConnWith(a, lookup)
	if err != nil {
		t.Fatalf("senderFromConnWith: %v", err)
	}
	if strings.HasPrefix(s.ID, "unknown:") {
		t.Errorf("sender.ID = %q starts with 'unknown:' — BL-008 regression", s.ID)
	}
}
