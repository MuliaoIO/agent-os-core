// Package agent's peercred helpers derive the OS uid of the peer
// connected to an inbound unix socket.
//
// Linux implementation: peercred_linux.go (SO_PEERCRED → unix.Ucred).
// macOS implementation:  peercred_darwin.go (LOCAL_PEERCRED → unix.Xucred).
// Other platforms fall through to the fallback in peercred_other.go,
// which returns an error so the daemon refuses to dispatch
// message.in envelopes on unsupported OSes.
//
// `getpwuid` lookup happens in the platform-neutral senderFromConnWith
// wrapper below so the syscall surface stays small.

package transport

import (
	"errors"
	"fmt"
	"net"
	"os/user"
	"strconv"

	"github.com/MuliaoIO/agent-os-core/peer"
)

// ErrPeerCredUnsupported is returned by PeerUID on platforms where
// SO_PEERCRED / LOCAL_PEERCRED is not implemented.  v0.1 supports
// linux + darwin; everything else surfaces this error so cmd/agent
// fails loudly rather than serving message.in without sender
// attribution.
var ErrPeerCredUnsupported = errors.New("agent: peer credentials not supported on this platform")

// senderFromConnWith derives a peer.SenderEndpoint from an inbound
// unix-socket connection: PEERCRED → uid → username via lookup
// (os/user.LookupId in production; the Listener threads its
// WithUserLookup override through here). Returns the populated
// endpoint or an error that callers map to envelope `error{internal}`.
//
// Callers must pass the *net.UnixConn that owns the file descriptor
// the peer connected on.  Plumbing through a generic net.Conn is
// rejected on purpose: PEERCRED has no meaning outside AF_UNIX.
//
// Contract: sender is the local OS user name.
// Empty username from getpwuid (NSS miss / passwd race) is treated
// as a hard error; we do NOT fall back to "uid:<n>".
//
// Kind field removed from SenderEndpoint. PEERCRED only tells
// us a peer uid — sender identity is just (id, channel_id). Self-
// loopback paths (e.g. cron trigger) still stamp the envelope's `by`
// explicitly and senderFromEnvelopeOrCtx prefers it over this
// PEERCRED-derived ctx sender.
func senderFromConnWith(conn *net.UnixConn, lookup func(string) (*user.User, error)) (peer.SenderEndpoint, error) {
	if conn == nil {
		return peer.SenderEndpoint{}, errors.New("agent: nil unix conn")
	}
	uid, err := PeerUID(conn)
	if err != nil {
		return peer.SenderEndpoint{}, fmt.Errorf("agent: peercred: %w", err)
	}
	u, err := lookup(strconv.FormatUint(uint64(uid), 10))
	if err != nil {
		return peer.SenderEndpoint{}, fmt.Errorf("agent: getpwuid uid=%d: %w", uid, err)
	}
	if u.Username == "" {
		return peer.SenderEndpoint{}, fmt.Errorf("agent: empty username for uid=%d", uid)
	}
	// Display defaults to the username — channel adapters can
	// upgrade it later via participant.rename events.
	return peer.SenderEndpoint{
		ID:      u.Username,
		Display: u.Username,
		// ChannelID is the CLI-channel machine key —
		// strconv.FormatUint of the PEERCRED uid.  uid is
		// stable across `usermod -l` rename events; username
		// is the audit label (Display + sender.ID).
		ChannelID: strconv.FormatUint(uint64(uid), 10),
	}, nil
}
