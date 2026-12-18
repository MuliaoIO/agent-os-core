package agentaddr

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MuliaoIO/agent-os-core/agentaddr/agentaddrtest"
	"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"
)

func mustPanic(t *testing.T, want string, f func()) {
	t.Helper()
	defer func() {
		t.Helper()
		r := recover()
		if r == nil {
			t.Fatalf("no panic; want one mentioning %q", want)
		}
		if s, _ := r.(string); !strings.Contains(s, want) {
			t.Fatalf("panic %v; want it to mention %q", r, want)
		}
	}()
	f()
}

// A test that resolves an agent through the real user database is
// stopped right there (2026-11-16: a mutated gateway test reached the
// live "hermes" agent).
func TestGuard_RealLookupPanicsInTests(t *testing.T) {
	mustPanic(t, `"hermes"'s real socket`, func() { _, _ = realResolveAgentSocket("hermes") })
	mustPanic(t, `"hermes"'s real home`, func() { _, _ = realResolveAgentHome("hermes") })
}

var realSockets = []string{
	"/Library/AgentOS/run/hermes/agent.sock",
	"/run/user/1001/mailbox.sock",
	"/var/run/agent-os/any.sock",
	"/run/agent-os/any.sock",
}

// Every dial / listen entry point refuses a real socket path.
func TestGuard_DialAndListenPanicOnRealSockets(t *testing.T) {
	for _, p := range realSockets {
		mustPanic(t, p, func() { _, _ = DialUnix(p, time.Millisecond) })
		mustPanic(t, p, func() { _, _ = DialUnixContext(context.Background(), p, time.Time{}) })
		mustPanic(t, p, func() { _, _ = DialUnixgram(p) })
		mustPanic(t, p, func() { _, _ = ListenUnix(context.Background(), p) })
	}
}

// …and lets a temp-dir socket through, both ways.
func TestGuard_TempSocketWorks(t *testing.T) {
	p := filepath.Join(shortTemp(t), "s.sock")
	ln, err := ListenUnix(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := DialUnix(p, hang.Bound())
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Close()
}

// The allowance opens path COMPUTATION only: lookups stop panicking,
// dialing and listening on a real socket still panic.
func TestGuard_AllowanceIsComputationOnly(t *testing.T) {
	t.Run("allowed", func(t *testing.T) {
		agentaddrtest.AllowRealPathComputation(t)
		guardRealLookup("socket", "hermes") // no panic
		for _, p := range realSockets {
			mustPanic(t, p, func() { _, _ = DialUnix(p, time.Millisecond) })
			mustPanic(t, p, func() { _, _ = ListenUnix(context.Background(), p) })
		}
	})
	// It ends with the test that asked for it.
	if RealPathComputationAllowed() {
		t.Fatal("allowance outlived the test that asked for it")
	}
	mustPanic(t, `"hermes"'s real socket`, func() { guardRealLookup("socket", "hermes") })
}

// An environment variable switches nothing off any more.
func TestGuard_NoEnvironmentEscape(t *testing.T) {
	t.Setenv("AGENT_OS_ALLOW_REAL_PATHS_IN_TEST", "1")
	mustPanic(t, `"hermes"'s real socket`, func() { guardRealLookup("socket", "hermes") })
	mustPanic(t, realSockets[0], func() { GuardUnixSocketPath(realSockets[0]) })
}

func shortTemp(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "aa")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// Adding a root for a test never takes the default ones away.
func TestGuard_AddedRootKeepsTheDefaults(t *testing.T) {
	extra := shortTemp(t)
	agentaddrtest.AddRealSocketRootForTest(t, extra)
	mustPanic(t, extra, func() { GuardUnixSocketPath(filepath.Join(extra, "x.sock")) })
	for _, p := range realSockets {
		mustPanic(t, p, func() { GuardUnixSocketPath(p) })
	}
}

// Other spellings of the default real roots, refused by name (no
// filesystem needed): each was shown to reach a real agent or gateway
// on a machine running them (review of #1973).
func TestGuard_SpellingsOfRealRoots_ByName(t *testing.T) {
	for _, p := range []string{
		// linux
		"/run//user/1001/agent.sock",
		"//run/user/1001/agent.sock",
		"/run/./user/1001/agent.sock",
		"/tmp/../run/user/1001/agent.sock",
		// macOS
		"/Library//AgentOS/run/hermes/agent.sock",
		"/Library/./AgentOS/run/hermes/agent.sock",
		"/var/./run/agent-os/any.sock",
		"/private/var//run/agent-os/any.sock",
		"/private//var/run/agent-os/any.sock",
		"/var/../var/run/agent-os/any.sock",
	} {
		mustPanic(t, "REAL socket", func() { GuardUnixSocketPath(p) })
	}
}

// Spellings of the default real roots that only the filesystem can tie
// to them (a symlinked /var/run, /proc/self/root, a macOS firmlink).
// They need the real root to exist on this machine; where it does not
// there is nothing to reach, and the same mechanism is covered against
// a temp-dir root by TestGuard_SpellingsOfARoot_ByIdentity.
func TestGuard_SpellingsOfRealRoots_ByIdentity(t *testing.T) {
	for _, c := range []struct{ root, alias, path string }{
		{"/run/user", "/var/run/user", "/var/run/user/1001/agent.sock"},
		{"/run/user", "/proc/self/root/run/user", "/proc/self/root/run/user/1001/agent.sock"},
		{"/run/agent-os", "/var/run/../run/agent-os", "/var/run/../run/agent-os/any.sock"},
		{"/run/agent-os", "/proc/self/root/run/agent-os", "/proc/self/root/run/agent-os/any.sock"},
		{"/Library/AgentOS/run", "/System/Volumes/Data/Library/AgentOS/run", "/System/Volumes/Data/Library/AgentOS/run/hermes/agent.sock"},
		{"/var/run/agent-os", "/System/Volumes/Data/private/var/run/agent-os", "/System/Volumes/Data/private/var/run/agent-os/any.sock"},
	} {
		if !dirExists(c.root) || !dirExists(c.alias) {
			t.Logf("%s or %s does not exist here; skipped %s", c.root, c.alias, c.path)
			continue
		}
		mustPanic(t, "REAL socket", func() { GuardUnixSocketPath(c.path) })
	}
}

// The identity check against a temp-dir root, so it runs everywhere:
// relative, symlinked directory, symlinked socket file, "link/.." that
// the kernel resolves differently from the name, and the platform's
// alias prefixes.
func TestGuard_SpellingsOfARoot_ByIdentity(t *testing.T) {
	root := shortTemp(t)
	agentaddrtest.AddRealSocketRootForTest(t, root)
	real, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	other := shortTemp(t)
	mustSymlink := func(target, link string) string {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		return link
	}
	dirLink := mustSymlink(root, filepath.Join(other, "dirlink"))
	subLink := mustSymlink(filepath.Join(root, "sub"), filepath.Join(other, "sublink"))
	if err := os.WriteFile(filepath.Join(root, "real.sock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fileLink := mustSymlink(filepath.Join(root, "real.sock"), filepath.Join(other, "agent.sock"))

	paths := []string{
		root + "/./sub/../agent.sock",
		filepath.Join(dirLink, "agent.sock"),
		subLink + "/../agent.sock", // by name: <other>/agent.sock; the kernel: <root>/agent.sock
		fileLink,
	}
	switch {
	case dirExists("/proc/self/root"):
		paths = append(paths, "/proc/self/root"+real+"/agent.sock")
	case dirExists("/System/Volumes/Data"):
		paths = append(paths, "/System/Volumes/Data"+real+"/agent.sock")
	}
	for _, p := range paths {
		mustPanic(t, "REAL socket", func() { GuardUnixSocketPath(p) })
	}
	t.Chdir(root)
	mustPanic(t, "REAL socket", func() { GuardUnixSocketPath("agent.sock") })
	t.Chdir(other)
	mustPanic(t, "REAL socket", func() { GuardUnixSocketPath("dirlink/agent.sock") })

	// …and a temp socket outside any root still goes through.
	GuardUnixSocketPath(filepath.Join(other, "fine.sock"))
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}
