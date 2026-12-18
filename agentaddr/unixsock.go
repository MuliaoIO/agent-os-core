// Copyright 2026 The Muliao Authors.
// SPDX-License-Identifier: Apache-2.0

package agentaddr

import (
	"context"
	"net"
	"time"
)

// The ONLY places in the module's non-test code that dial or listen on
// a unix socket (unixsock_scan_test.go fails on any other): each one
// passes the path through GuardUnixSocketPath first, so a test can
// never reach a real daemon's socket whatever way the path was made.

// DialUnix is net.DialTimeout("unix", path, timeout), guarded.
func DialUnix(path string, timeout time.Duration) (net.Conn, error) {
	GuardUnixSocketPath(path)
	return net.DialTimeout("unix", path, timeout)
}

// DialUnixContext is (&net.Dialer{Deadline: deadline}).DialContext(ctx,
// "unix", path), guarded. A zero deadline means none.
func DialUnixContext(ctx context.Context, path string, deadline time.Time) (net.Conn, error) {
	GuardUnixSocketPath(path)
	d := net.Dialer{Deadline: deadline}
	return d.DialContext(ctx, "unix", path)
}

// DialUnixgram is net.Dial("unixgram", path), guarded (sd_notify).
func DialUnixgram(path string) (net.Conn, error) {
	GuardUnixSocketPath(path)
	return net.Dial("unixgram", path)
}

// ListenUnix is net.ListenConfig{}.Listen(ctx, "unix", path), guarded.
// A caller that removes a stale socket first must call
// GuardUnixSocketPath before that removal, not rely on this.
func ListenUnix(ctx context.Context, path string) (net.Listener, error) {
	GuardUnixSocketPath(path)
	var lc net.ListenConfig
	return lc.Listen(ctx, "unix", path)
}
