package accounts

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRepo_CredentialDropOnlyInAccounts: Core drops from root to an account
// one way — CommandAs, the only function that sets a SysProcAttr's
// Credential. A Credential anywhere else is a second way, and it skips
// CommandAs's rules (no supplementary groups, /, SelfAsEnv); this says so
// before a review has to. Judged by syntax over this module's non-test
// code: any use of a Credential type or a Credential field, under any
// import name (syscall.Credential, unix.Credential, a SysProcAttr{Credential:
// …} or .Credential = …), outside the body of CommandAs in accounts.go.
// The monorepo and each component repo keep a scan of their own tree that
// wants none at all.
func TestRepo_CredentialDropOnlyInAccounts(t *testing.T) {
	root := moduleRoot(t)
	const allowedFile, allowedFunc = "accounts/accounts.go", "CommandAs"
	var files, inAllowed int
	var bad []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); path != root && (n == "testdata" || strings.HasPrefix(n, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		files++
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		for _, u := range credentialUses(t, path) {
			if rel == allowedFile && u.fn == allowedFunc {
				inAllowed++
				continue
			}
			bad = append(bad, fmt.Sprintf("%s:%d (in %s)", rel, u.line, u.fn))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 40 {
		t.Fatalf("scanned only %d files — the walk is not seeing the tree", files)
	}
	if inAllowed == 0 {
		t.Fatalf("no Credential found in %s's %s: the scan no longer matches where the drop lives", allowedFile, allowedFunc)
	}
	for _, b := range bad {
		t.Errorf("%s: a Credential outside %s.%s — drop privileges through accounts.CommandAs", b, allowedFile, allowedFunc)
	}
}

// The scan sees the ways a Credential is written.
func TestCredentialScan_CatchesTheShapes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.go")
	src := `package x

import (
	"os/exec"
	s "syscall"
)

func a(c *exec.Cmd) { c.SysProcAttr = &s.SysProcAttr{Credential: &s.Credential{Uid: 1}} }
func b(c *exec.Cmd) { c.SysProcAttr = &s.SysProcAttr{}; c.SysProcAttr.Credential = nil }
func ok(c *exec.Cmd) { c.SysProcAttr = &s.SysProcAttr{Setsid: true} }
`
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, u := range credentialUses(t, p) {
		got = append(got, fmt.Sprintf("%s:%d", u.fn, u.line))
	}
	if want := "a:8,a:8,b:9"; strings.Join(got, ",") != want {
		t.Fatalf("found %v, want %s", got, want)
	}
}

type credentialUse struct {
	fn   string
	line int
}

// credentialUses: every selector X.Credential and every composite-literal
// key Credential in path, with the function it is in ("(top level)" outside
// any).
func credentialUses(t *testing.T, path string) []credentialUse {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var out []credentialUse
	add := func(fn string, n ast.Node) {
		out = append(out, credentialUse{fn: fn, line: fset.Position(n.Pos()).Line})
	}
	walk := func(fn string, root ast.Node) {
		ast.Inspect(root, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.SelectorExpr:
				if x.Sel.Name == "Credential" {
					add(fn, x)
				}
			case *ast.KeyValueExpr:
				if id, ok := x.Key.(*ast.Ident); ok && id.Name == "Credential" {
					add(fn, x)
				}
			}
			return true
		})
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok {
			walk(fd.Name.Name, fd)
		} else {
			walk("(top level)", d)
		}
	}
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
