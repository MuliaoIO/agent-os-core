package agentaddr

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Every socket dial and listen in the module's non-test code goes
// through unixsock.go (DialUnix / DialUnixContext / DialUnixgram /
// ListenUnix), so the test guard there sees every path. This scan fails
// on any other use of package net's dial / listen family — by syntax,
// not by the network argument: a call or a bare reference
// (`dial := net.Dial`), under any import name (`import n "net"`), and
// net.Dialer / net.ListenConfig values (their DialContext / Listen take
// the network as a value). The network name is not looked at, so a
// variable, a constant or "un"+"ix" makes no difference. The few TCP
// listeners are named in tcpListeners below.
//
// Not covered, and not meant to be: syscall / x/sys/unix sockets, and
// test files (a test that itself dials a real path is not "a test that
// ran into production code's dial", which is what the guard is for).
//
// Scope: every .go file of this module (the Core module), _test.go
// files and unixsock.go excepted. The monorepo and each component repo
// keep a copy that scans their own tree.
func TestRepo_SocketsOnlyThroughTheGuardedHelpers(t *testing.T) {
	root := moduleRoot(t)
	var bad []string
	seen := map[string]bool{}
	files := 0
	for _, top := range []string{"."} {
		err := filepath.WalkDir(filepath.Join(root, top), func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if n := d.Name(); n == "testdata" || n == "node_modules" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") ||
				p == filepath.Join(root, "agentaddr", "unixsock.go") {
				return nil
			}
			files++
			rel, _ := filepath.Rel(root, p)
			for _, u := range scanNetUses(t, p) {
				if tcpListeners[rel+" "+u.sym] {
					seen[rel+" "+u.sym] = true
					continue
				}
				bad = append(bad, fmt.Sprintf("%s:%d net.%s", rel, u.line, u.sym))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files < 40 {
		t.Fatalf("scanned only %d files — the walk is not seeing the tree", files)
	}
	for _, b := range bad {
		t.Errorf("%s: dials or listens through package net directly — use agentaddr.DialUnix / DialUnixContext / DialUnixgram / ListenUnix (they stop a test from reaching a real daemon); a TCP listener goes into tcpListeners with its reason", b)
	}
	for k := range tcpListeners {
		if !seen[k] {
			t.Errorf("tcpListeners lists %q, which is no longer there — drop it", k)
		}
	}
}

// tcpListeners: "<file> <symbol>" pairs allowed to use package net
// directly, each a TCP listener (no unix socket, nothing the guard is
// about).
var tcpListeners = map[string]bool{
	// none in Core: it listens on unix sockets only
}

// The scan sees the bypasses a string match would not.
func TestSocketScan_CatchesTheBypasses(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "x.go")
	src := `package x

import (
	"context"
	n "net"
	"time"
)

const network = "unix"

func a() { n.Dial("unix", "/x") }                              // alias
func b() { n.DialTimeout(network, "/x", time.Second) }        // network in a constant
func c() { n.Listen("un"+"ix", "/x") }                        // built-up name
func d() { dial := n.Dial; dial("unix", "/x") }               // function value
func e(v string) { var d n.Dialer; d.DialContext(context.Background(), v, "/x") } // Dialer, network in a variable
func f() { var lc n.ListenConfig; lc.Listen(context.Background(), "unix", "/x") }
func g() { n.ListenUnix("unix", nil) }
func ok() { _ = n.JoinHostPort("a", "1") }                    // not a dial / listen
`
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	got := scanNetUses(t, p)
	want := []string{"Dial", "DialTimeout", "Listen", "Dial", "Dialer", "ListenConfig", "ListenUnix"}
	var syms []string
	for _, u := range got {
		syms = append(syms, u.sym)
	}
	if strings.Join(syms, ",") != strings.Join(want, ",") {
		t.Fatalf("found %v, want %v", syms, want)
	}
	// A dot import gives no name to look for: refused outright.
	if err := os.WriteFile(p, []byte("package x\nimport . \"net\"\nfunc a() { Dial(\"unix\", \"/x\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := scanNetUses(t, p); len(got) != 1 || got[0].sym != "(dot import)" {
		t.Fatalf("dot import: %v", got)
	}
}

// netDialListen: package net's names that open a socket, or make a
// value that does.
var netDialListen = map[string]bool{
	"Dial": true, "DialTimeout": true, "DialTCP": true, "DialUDP": true, "DialIP": true, "DialUnix": true,
	"Listen": true, "ListenPacket": true, "ListenTCP": true, "ListenUDP": true, "ListenIP": true,
	"ListenUnix": true, "ListenUnixgram": true, "ListenMulticastUDP": true,
	"FileConn": true, "FileListener": true, "FilePacketConn": true,
	"Dialer": true, "ListenConfig": true,
}

type netUse struct {
	sym  string
	line int
}

func scanNetUses(t *testing.T, path string) []netUse {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	local := ""
	for _, imp := range f.Imports {
		if v, _ := strconv.Unquote(imp.Path.Value); v != "net" {
			continue
		}
		local = "net"
		if imp.Name != nil {
			local = imp.Name.Name
		}
	}
	switch local {
	case "":
		return nil
	case "_":
		return nil
	case ".":
		return []netUse{{sym: "(dot import)", line: 1}}
	}
	var out []netUse
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == local && id.Obj == nil && netDialListen[sel.Sel.Name] {
			out = append(out, netUse{sym: sel.Sel.Name, line: fset.Position(sel.Pos()).Line})
		}
		return true
	})
	return out
}

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod above the test's directory")
		}
		dir = parent
	}
}
