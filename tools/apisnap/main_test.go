package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The module file of a temp module. Not a literal in module: the TestRepo_
// lint reads a "go.mod" literal next to filepath.Dir as a walk up to the
// repository's root, and these tests read only their temp trees.
const goModFile = "go.mod"

// module writes files (path → content) under a temp module root.
func module(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files[goModFile] = "module example.com/m\n\ngo 1.22\n"
	for p, c := range files {
		f := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func apisnap(t *testing.T, root string, check bool) (int, string) {
	t.Helper()
	var out, errs bytes.Buffer
	rc := run(root, check, &out, &errs)
	return rc, out.String() + errs.String()
}

const pkgP = `package p

import "time"

// Doc comments do not count.
const (
	A Kind = "a"
	b      = 1
	C      = 1 << 3
)

type Kind string

var Err = error(nil)

type T[K comparable] struct {
	Name string ` + "`json:\"name\"`" + `
	hidden int
	*time.Timer
}

type I interface {
	Do(ctx int, more ...string) (n int, err error)
	fmt() string
}

type Alias = T[string]

func New(a, b int, c string) *T[int] { return nil }

func (t *T[K]) Method(x K) {}

func (t *T[K]) unexported() {}

type hiddenType struct{}

func (hiddenType) Exported() {}

func unexported() {}
`

func TestSnapshotLines(t *testing.T) {
	root := module(t, map[string]string{
		"p/p.go":          pkgP,
		"p/p_test.go":     "package p\n\nfunc ExportedInTest() {}\n",
		"p/only_linux.go": "//go:build linux\n\npackage p\n\nfunc OnLinux() {}\n",
		"p/only_win.go":   "//go:build windows\n\npackage p\n\nfunc OnWindows() {}\n",
	})
	if rc, out := apisnap(t, root, false); rc != 0 {
		t.Fatalf("write: rc %d\n%s", rc, out)
	}
	b, err := os.ReadFile(filepath.Join(root, "p", "api.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := header + strings.Join([]string{
		"const A Kind = \"a\"",
		"const C untyped int = 8",
		"field T.Name string `json:\"name\"`",
		"field T.Timer *time.Timer (embedded)",
		"func (*T[K]) Method(K)",
		"func New(int, int, string) *T[int]",
		"func OnLinux() [linux]",
		"method I.Do(int, ...string) (int, error)",
		"type Alias = T[string]",
		"type I interface",
		"type Kind string",
		"type T[K comparable] struct",
		"var Err error",
	}, "\n") + "\n"
	if string(b) != want {
		t.Errorf("api.txt:\n%s\nwant:\n%s", b, want)
	}
}

func TestCheck(t *testing.T) {
	root := module(t, map[string]string{
		"p/p.go":                "package p\n\nfunc F() {}\n",
		"p/internal/q/q.go":     "package q\n\nfunc Q() {}\n",
		"p/testdata/x/x.go":     "package x\n\nfunc X() {}\n",
		"cmd/tool/main.go":      "package main\n\nfunc main() {}\n\nfunc Exported() {}\n",
		"nested/" + goModFile:   "module example.com/m/nested\n\ngo 1.22\n",
		"nested/n/n.go":         "package n\n\nfunc N() {}\n",
		"docs/README.md":        "no package here\n",
		"p/onlytests/x_test.go": "package onlytests\n",
	})
	if rc, out := apisnap(t, root, true); rc != 1 || !strings.Contains(out, "p: no api.txt") {
		t.Fatalf("no snapshot yet: rc %d, want 1 naming p\n%s", rc, out)
	}
	if rc, out := apisnap(t, root, false); rc != 0 {
		t.Fatalf("write: rc %d\n%s", rc, out)
	}
	for _, d := range []string{"p/internal/q", "p/testdata/x", "cmd/tool", "nested/n", "docs", "p/onlytests"} {
		if _, err := os.Stat(filepath.Join(root, d, snapName)); err == nil {
			t.Errorf("%s got an api.txt: not a public package of this module", d)
		}
	}
	if rc, out := apisnap(t, root, true); rc != 0 {
		t.Fatalf("fresh snapshots: rc %d, want 0\n%s", rc, out)
	}

	// an added export is red, and named
	if err := os.WriteFile(filepath.Join(root, "p", "more.go"), []byte("package p\n\nfunc G(x int) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, out := apisnap(t, root, true); rc != 1 || !strings.Contains(out, "  + func G(int)") {
		t.Errorf("an added export: rc %d, want 1 with \"+ func G(int)\"\n%s", rc, out)
	}
	// so is a changed signature: the old line goes, the new one comes
	if err := os.WriteFile(filepath.Join(root, "p", "more.go"), []byte("package p\n\nfunc G(x string) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, out := apisnap(t, root, false); out != "" {
		t.Fatal(out)
	}
	if err := os.WriteFile(filepath.Join(root, "p", "more.go"), []byte("package p\n\nfunc G(y int) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, out := apisnap(t, root, true); rc != 1 || !strings.Contains(out, "  - func G(string)") || !strings.Contains(out, "  + func G(int)") {
		t.Errorf("a changed signature: rc %d, want 1 with the old line and the new\n%s", rc, out)
	}
	// a parameter's name is no part of it
	if err := os.WriteFile(filepath.Join(root, "p", "more.go"), []byte("package p\n\n// G does.\nfunc G(renamed int) {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, out := apisnap(t, root, false); out != "" {
		t.Fatal(out)
	}
	if err := os.WriteFile(filepath.Join(root, "p", "more.go"), []byte("package p\n\nfunc G(other int) { _ = other }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc, out := apisnap(t, root, true); rc != 0 {
		t.Errorf("a renamed parameter, a doc comment and a body: rc %d, want 0\n%s", rc, out)
	}
	// a removed package leaves its api.txt behind: red until deleted
	if err := os.RemoveAll(filepath.Join(root, "p", "more.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "p", "p.go"), filepath.Join(root, "p", "p.go.gone")); err != nil {
		t.Fatal(err)
	}
	if rc, out := apisnap(t, root, true); rc != 1 || !strings.Contains(out, "p: api.txt but no public package here any more") {
		t.Errorf("a package gone: rc %d, want 1\n%s", rc, out)
	}
	// the nested module has its own
	if rc, out := apisnap(t, filepath.Join(root, "nested"), true); rc != 1 || !strings.Contains(out, "n: no api.txt") {
		t.Errorf("nested module: rc %d, want 1 naming n\n%s", rc, out)
	}
}

// What the compiler computed, not the text: an iota's value, a constant
// taken from another package, a variable's type (#4870's review: each of
// these changed with api.txt still matching when it held the text only).
func TestValuesAndTypes(t *testing.T) {
	const pkg = `package p

import (
	"time"

	"example.com/m/p/internal/seam"
)

type Role string

const (
	RoleManager Role = "manager"
	RoleOwner   Role = "owner"
)

type Level int

const (
	LevelLow Level = iota
	LevelHigh
)

const CopyMark = seam.CopyMark

var Budget time.Duration
`
	root := module(t, map[string]string{
		"p/p.go":               pkg,
		"p/internal/seam/s.go": "package seam\n\nconst CopyMark = \"copied-by-agentctl\"\n",
	})
	if _, out := apisnap(t, root, false); out != "" {
		t.Fatal(out)
	}
	b, err := os.ReadFile(filepath.Join(root, "p", snapName))
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{
		"const LevelLow Level = 0",
		"const LevelHigh Level = 1",
		"const CopyMark untyped string = \"copied-by-agentctl\"",
		"var Budget time.Duration",
	} {
		if !strings.Contains(string(b), l+"\n") {
			t.Errorf("api.txt lacks %q:\n%s", l, b)
		}
	}
	for _, c := range []struct{ what, file, from, to, want string }{
		{"two iota lines swapped", "p/p.go", "LevelLow Level = iota\n\tLevelHigh", "LevelHigh Level = iota\n\tLevelLow", "  + const LevelHigh Level = 0"},
		{"the other package's constant changed", "p/internal/seam/s.go", "copied-by-agentctl", "copied", "  + const CopyMark untyped string = \"copied\""},
		{"a variable's type changed", "p/p.go", "var Budget time.Duration", "var Budget int64 = int64(time.Second)", "  + var Budget int64"},
	} {
		f := filepath.Join(root, c.file)
		was, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(was), c.from) {
			t.Fatalf("%s: %q not in %s", c.what, c.from, c.file)
		}
		if err := os.WriteFile(f, []byte(strings.Replace(string(was), c.from, c.to, 1)), 0o644); err != nil {
			t.Fatal(err)
		}
		if rc, out := apisnap(t, root, true); rc != 1 || !strings.Contains(out, c.want) {
			t.Errorf("%s: rc %d, want 1 with %q\n%s", c.what, rc, c.want, out)
		}
		if err := os.WriteFile(f, was, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if rc, out := apisnap(t, root, true); rc != 0 {
		t.Errorf("restored: rc %d, want 0\n%s", rc, out)
	}
}

func TestNotAModuleRoot(t *testing.T) {
	if rc, _ := apisnap(t, t.TempDir(), true); rc != 2 {
		t.Errorf("rc %d, want 2", rc)
	}
}
