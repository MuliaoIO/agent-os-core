package accounts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestRepo_AccountLookupOnlyInAccounts: an account is found by name one
// way — accounts.Lookup / LookupHere. A second way (os/user.Lookup, or a
// hand-run `dscl . -read /Users/<name> <attr>` / `getent passwd <name>`)
// answers differently on the same host: os/user goes through the resolver
// cache, which right after `agent create` can miss the new account or name
// a deleted one (#2175), and each copy has its own idea of "not there"
// versus "could not read". This holds it inside Core; the agent-os
// module's TestRepo_NoAccountLookupOutsideCore (internal/hostsvc) holds it
// there. The pair of TestRepo_CredentialDropOnlyInAccounts.
//
// Out of scope here: finding an account by uid (os/user.LookupId), groups,
// and the record writes and existence probes of creating and deleting an
// account (agent admin's own).
func TestRepo_AccountLookupOnlyInAccounts(t *testing.T) {
	root := moduleRoot(t)
	var bad []string
	seen := map[string]bool{}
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
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		hits, err := accountLookupsIn(path)
		if err != nil {
			return err
		}
		for _, h := range hits {
			if strings.HasPrefix(rel, "accounts/") {
				seen[h.kind] = true
				continue
			}
			bad = append(bad, rel+":"+strconv.Itoa(h.line)+": "+h.kind)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// accounts' own lookup must still be what the scan recognises.
	for _, k := range []string{lookupDscl, lookupGetent} {
		if !seen[k] {
			t.Errorf("the scan finds no %s in accounts: it no longer matches how Lookup reads the account", k)
		}
	}
	if len(bad) > 0 {
		t.Errorf("an account is looked up by name outside accounts; to look up an account by name, use accounts.Lookup (or accounts.LookupHere):\n  %s", strings.Join(bad, "\n  "))
	}
}

// TestRepo_CoreUsesLookupHere: Core's packages are libraries the daemons
// link (an address, a socket path, whether an account may manage an
// agent), asked on every request; LookupRecord starts a process each time
// (#4850 made the console's start take 0.3 s instead of 1 ms that way). So
// outside accounts, Core finds accounts with LookupHere only. A program
// that must see an account created a moment ago uses LookupRecord itself.
func TestRepo_CoreUsesLookupHere(t *testing.T) {
	root := moduleRoot(t)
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
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "accounts/") {
			return nil
		}
		lines, err := recordLookupsIn(path)
		if err != nil {
			return err
		}
		for _, l := range lines {
			bad = append(bad, rel+":"+strconv.Itoa(l))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(bad) > 0 {
		t.Errorf("Core looks an account up with a lookup that starts a process (accounts.LookupRecord / Lookup); Core's packages are on daemons' request paths, use accounts.LookupHere:\n  %s", strings.Join(bad, "\n  "))
	}
}

// The scan sees both names, under an import alias too, and nothing else.
func TestRecordLookupsIn(t *testing.T) {
	src := `package x
import acc "github.com/MuliaoIO/agent-os-core/accounts"
func a() {
	acc.LookupRecord("x")
	acc.Lookup(nil, "darwin", "x")
	acc.LookupHere("x")
}
`
	p := filepath.Join(t.TempDir(), "x.go")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	lines, err := recordLookupsIn(p)
	if err != nil || len(lines) != 2 || lines[0] != 4 || lines[1] != 5 {
		t.Errorf("lines = %v, %v; want [4 5]", lines, err)
	}
}

// Each rule fires on the shape it is for, and not on its neighbours.
func TestAccountLookupsIn_Rules(t *testing.T) {
	src := `package x
import (
	u "os/user"
	"os/exec"
)
func a(name string) {
	u.Lookup(name)                                                     // 1 hit
	f := u.Lookup                                                      // 2 hit
	u.LookupId("501")                                                  // by uid: not this rule
	r.Run("dscl", ".", "-read", "/Users/"+name, "UniqueID")            // 4 hit
	exec.Command("/usr/bin/dscl", ".", "-read", "/Users/x", "NFSHomeDirectory") // 5 hit
	r.Run("dscl", ".", "-read", "/Users/"+name)                        // existence probe: not this rule
	r.Run("dscl", ".", "-read", path, "NFSHomeDirectory")              // 7 hit: the path in a variable
	r.Run("dscl", ".", "-read", "/Groups/"+name, "PrimaryGroupID")     // a group: not this rule
	r.Run("getent", "passwd", name)                                    // 9 hit
	r.Run("getent", "passwd")                                          // every account: not this rule
	r.Run("getent", "group", name)                                     // a group: not this rule
	_ = f
}
`
	dir := t.TempDir()
	p := filepath.Join(dir, "x.go")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	hits, err := accountLookupsIn(p)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range hits {
		got = append(got, strconv.Itoa(h.line-6)+" "+h.kind)
	}
	want := []string{"1 " + lookupOSUser, "2 " + lookupOSUser, "4 " + lookupDscl, "5 " + lookupDscl, "7 " + lookupDscl, "9 " + lookupGetent}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Errorf("hits = %v; want %v", got, want)
	}
}

const (
	lookupOSUser = "os/user.Lookup"
	lookupDscl   = "dscl -read /Users/<name> <attribute>"
	lookupGetent = "getent passwd <name>"
)

type lookupHit struct {
	line int
	kind string
}

// accountLookupsIn finds the by-name account lookups in one Go file.
func accountLookupsIn(path string) ([]lookupHit, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	userName := ""
	for _, im := range f.Imports {
		if p, _ := strconv.Unquote(im.Path.Value); p == "os/user" {
			userName = "user"
			if im.Name != nil {
				userName = im.Name.Name
			}
		}
	}
	var hits []lookupHit
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && userName != "" && id.Name == userName && n.Sel.Name == "Lookup" {
				hits = append(hits, lookupHit{fset.Position(n.Pos()).Line, lookupOSUser})
			}
		case *ast.CallExpr:
			if k := commandLookup(n.Args); k != "" {
				hits = append(hits, lookupHit{fset.Position(n.Pos()).Line, k})
			}
		}
		return true
	})
	return hits, nil
}

// commandLookup recognises a command's argv, as the call spells it: each
// argument's string literal, or the literal a `+` starts with.
func commandLookup(args []ast.Expr) string {
	lits := make([]string, len(args))
	for i, a := range args {
		lits[i] = leadingLiteral(a)
	}
	for i, l := range lits {
		switch filepath.Base(l) {
		case "dscl":
			rest := lits[i+1:]
			// The record's path may be built in a variable first, so it
			// counts unless it is spelled out as another kind of record.
			read, other, attr := false, false, false
			for _, r := range rest {
				switch {
				case r == "-read":
					read = true
				case strings.HasPrefix(r, "/") && !strings.HasPrefix(r, "/Users/"):
					other = true
				case r == "UniqueID" || r == "PrimaryGroupID" || r == "NFSHomeDirectory":
					attr = true
				}
			}
			if read && attr && !other {
				return lookupDscl
			}
		case "getent":
			if i+1 < len(lits) && lits[i+1] == "passwd" && len(args) > i+2 {
				return lookupGetent
			}
		}
	}
	return ""
}

func leadingLiteral(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				s, _ := strconv.Unquote(x.Value)
				return s
			}
			return ""
		case *ast.BinaryExpr:
			if x.Op != token.ADD {
				return ""
			}
			e = x.X
		case *ast.ParenExpr:
			e = x.X
		default:
			return ""
		}
	}
}

// recordLookupsIn finds the uses of accounts.LookupRecord and
// accounts.Lookup — the lookups that start a process each time — in one Go
// file, under whatever name it imports accounts by.
func recordLookupsIn(path string) ([]int, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	name := ""
	for _, im := range f.Imports {
		if p, _ := strconv.Unquote(im.Path.Value); p == "github.com/MuliaoIO/agent-os-core/accounts" {
			name = "accounts"
			if im.Name != nil {
				name = im.Name.Name
			}
		}
	}
	if name == "" {
		return nil, nil
	}
	var lines []int
	ast.Inspect(f, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := s.X.(*ast.Ident); ok && id.Name == name && (s.Sel.Name == "LookupRecord" || s.Sel.Name == "Lookup") {
				lines = append(lines, fset.Position(s.Pos()).Line)
			}
		}
		return true
	})
	return lines, nil
}
