// Command apisnap writes and checks api.txt: in each public package of this
// module, the list of what the package exports, one declaration per line.
// Core only grows by adding: CI runs -check, so a change to the exported
// surface shows up as a diff of api.txt in the PR; a PR whose api.txt gains a
// line says in its body why the export belongs to Core (the approval check,
// not this tool, reads the body).
//
// Run at the module root:
//
//	go run ./tools/apisnap                # rewrite every package's api.txt
//	go run ./tools/apisnap -check         # exit 1 listing each package whose api.txt is stale
//	go run ./tools/apisnap -check testkit # the same for the nested module testkit/
//
// A public package is a non-main package of the module (go list ./...: not
// in testdata/, not in a nested module — a directory with its own go.mod is
// a module of its own: give it as the argument) with no internal element in
// its path. What it exports is read back from the compiler's export data
// (go list -export, then go/types), once for linux and once for darwin: a
// line only one of the two has ends in "[linux]" or "[darwin]". So a type is
// the type the compiler gave the name and a constant's value is the value it
// computed — an iota, an expression, another package's constant — not the
// text of the declaration.
//
// What a line holds (doc comments, parameter names and bodies do not count,
// so editing them leaves api.txt alone):
//
//	const Name Type = value                      Type may be "untyped int" and the like
//	var Name Type
//	func Name(param types) results
//	func (Recv) Name(param types) results       an exported method of an exported type
//	type Name struct | interface | = Other | <underlying type>
//	field Type.Name <type> [(embedded)] [tag]   an exported field
//	method Type.Name(param types) results       an interface's exported method
//	method Type embeds <type>                   an interface it embeds
//
// Not a public API itself: a main package, run with go run.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"go/importer"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

const (
	snapName = "api.txt"
	header   = "# What this package exports (go run ./tools/apisnap rewrites this file; CI checks it).\n"
)

// goos are the systems Core builds for.
var goos = []string{"linux", "darwin"}

func main() {
	check := flag.Bool("check", false, "compare each api.txt with the source instead of writing it; exit 1 when one differs")
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), "usage: go run ./tools/apisnap [-check] [module root, default .]\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	root := "."
	switch flag.NArg() {
	case 0:
	case 1:
		root = flag.Arg(0)
	default:
		flag.Usage()
		os.Exit(2)
	}
	os.Exit(run(root, *check, os.Stdout, os.Stderr))
}

func run(root string, check bool, stdout, stderr io.Writer) int {
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		fmt.Fprintf(stderr, "apisnap: %s is not a module root (no go.mod): run it at the module root, or give the nested module's directory\n", root)
		return 2
	}
	want, err := snapshots(root)
	if err != nil {
		fmt.Fprintf(stderr, "apisnap: %v\n", err)
		return 2
	}
	have, err := existing(root)
	if err != nil {
		fmt.Fprintf(stderr, "apisnap: %v\n", err)
		return 2
	}
	if !check {
		for dir, text := range want {
			if err := os.WriteFile(filepath.Join(root, dir, snapName), []byte(text), 0o644); err != nil {
				fmt.Fprintf(stderr, "apisnap: %v\n", err)
				return 2
			}
		}
		for dir := range have {
			if _, ok := want[dir]; !ok {
				if err := os.Remove(filepath.Join(root, dir, snapName)); err != nil {
					fmt.Fprintf(stderr, "apisnap: %v\n", err)
					return 2
				}
			}
		}
		return 0
	}
	var dirs []string
	for d := range want {
		dirs = append(dirs, d)
	}
	for d := range have {
		if _, ok := want[d]; !ok {
			dirs = append(dirs, d)
		}
	}
	sort.Strings(dirs)
	stale := 0
	for _, d := range dirs {
		w, inSource := want[d]
		h, onDisk := have[d]
		switch {
		case !onDisk:
			fmt.Fprintf(stdout, "%s: no %s; the package exports:\n", d, snapName)
			for _, l := range body(w) {
				fmt.Fprintf(stdout, "  + %s\n", l)
			}
		case !inSource:
			fmt.Fprintf(stdout, "%s: %s but no public package here any more: delete it\n", d, snapName)
		case w != h:
			fmt.Fprintf(stdout, "%s: %s differs from the source (+ the source has it, - only %s has it):\n", d, snapName, snapName)
			added, removed := diff(body(w), body(h))
			for _, l := range removed {
				fmt.Fprintf(stdout, "  - %s\n", l)
			}
			for _, l := range added {
				fmt.Fprintf(stdout, "  + %s\n", l)
			}
		default:
			continue
		}
		stale++
	}
	if stale == 0 {
		fmt.Fprintf(stdout, "apisnap: %d package(s), every %s matches the source\n", len(want), snapName)
		return 0
	}
	fmt.Fprintf(stdout, "apisnap: %d package(s) with a stale %s. Rewrite them with `go run ./tools/apisnap` (in a nested module: `go run ./tools/apisnap <its dir>`) and commit; "+
		"a line gained is a new export: say in the PR body why it belongs to Core\n", stale, snapName)
	return 1
}

// body is a snapshot's declaration lines, header and blank lines left out.
func body(text string) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if l != "" && !strings.HasPrefix(l, "#") {
			out = append(out, l)
		}
	}
	return out
}

// diff is what a has that b does not, and what b has that a does not.
func diff(a, b []string) (onlyA, onlyB []string) {
	inA, inB := map[string]bool{}, map[string]bool{}
	for _, l := range a {
		inA[l] = true
	}
	for _, l := range b {
		inB[l] = true
	}
	for _, l := range a {
		if !inB[l] {
			onlyA = append(onlyA, l)
		}
	}
	for _, l := range b {
		if !inA[l] {
			onlyB = append(onlyB, l)
		}
	}
	return onlyA, onlyB
}

// walk calls f with each directory under root (slash-separated, relative)
// that is in the module: not a nested module's, not testdata, not hidden.
func walk(root string, f func(rel string) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel != "." {
			n := d.Name()
			if n == "testdata" || strings.HasPrefix(n, ".") || strings.HasPrefix(n, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
				return filepath.SkipDir // a nested module: its own snapshots
			}
		}
		return f(filepath.ToSlash(rel))
	})
}

// existing is every api.txt in the module, by directory.
func existing(root string) (map[string]string, error) {
	out := map[string]string{}
	err := walk(root, func(rel string) error {
		b, err := os.ReadFile(filepath.Join(root, rel, snapName))
		if err == nil {
			out[rel] = string(b)
			return nil
		}
		if os.IsNotExist(err) {
			return nil
		}
		return err
	})
	return out, err
}

// listed is what go list says of a package.
type listed struct {
	Dir, ImportPath, Name, Export string
	GoFiles                       []string
	DepOnly                       bool
	Error                         *struct{ Err string }
}

// snapshots is the api.txt each public package should have, by directory:
// for each system, go list -export builds the module's packages and the
// gc importer reads back what each exports, types and constant values as
// the compiler computed them.
func snapshots(root string) (map[string]string, error) {
	abs, err := filepath.Abs(root)
	if err == nil {
		abs, err = filepath.EvalSymlinks(abs) // go list reports Dir with links resolved
	}
	if err != nil {
		return nil, err
	}
	per := map[string]map[string]map[string]bool{} // dir → line → systems
	for _, sys := range goos {
		cmd := exec.Command("go", "list", "-e", "-export", "-deps", "-json", "./...")
		cmd.Dir = abs
		cmd.Env = append(os.Environ(), "GOOS="+sys, "GOARCH=arm64", "CGO_ENABLED=0", "GOFLAGS=-mod=readonly")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			return nil, fmt.Errorf("GOOS=%s go list -export: %v\n%s", sys, err, stderr.String())
		}
		exports := map[string]string{}
		var mine []listed
		dec := json.NewDecoder(bytes.NewReader(out))
		for {
			var l listed
			if err := dec.Decode(&l); err == io.EOF {
				break
			} else if err != nil {
				return nil, fmt.Errorf("GOOS=%s go list: %v", sys, err)
			}
			if l.Error != nil {
				return nil, fmt.Errorf("GOOS=%s %s: %s", sys, l.ImportPath, l.Error.Err)
			}
			exports[l.ImportPath] = l.Export
			if !l.DepOnly && l.Name != "main" && len(l.GoFiles) > 0 && !internal(l.ImportPath) {
				mine = append(mine, l)
			}
		}
		fset := token.NewFileSet()
		imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
			f, ok := exports[path]
			if !ok || f == "" {
				return nil, fmt.Errorf("no export data for %s", path)
			}
			return os.Open(f)
		})
		for _, l := range mine {
			pkg, err := imp.Import(l.ImportPath)
			if err != nil {
				return nil, fmt.Errorf("GOOS=%s %s: %v", sys, l.ImportPath, err)
			}
			rel, err := filepath.Rel(abs, l.Dir)
			if err != nil {
				return nil, err
			}
			rel = filepath.ToSlash(rel)
			if per[rel] == nil {
				per[rel] = map[string]map[string]bool{}
			}
			for _, line := range packageLines(pkg) {
				if per[rel][line] == nil {
					per[rel][line] = map[string]bool{}
				}
				per[rel][line][sys] = true
			}
		}
	}
	snaps := map[string]string{}
	for dir, lines := range per {
		var out []string
		for l, systems := range lines {
			if len(systems) < len(goos) {
				for sys := range systems {
					l += " [" + sys + "]"
				}
			}
			out = append(out, l)
		}
		sort.Strings(out)
		snaps[dir] = header + strings.Join(out, "\n") + "\n"
	}
	return snaps, nil
}

// internal reports whether path has an internal element: no other module
// can import it, so it is no part of the API.
func internal(path string) bool {
	for _, e := range strings.Split(path, "/") {
		if e == "internal" {
			return true
		}
	}
	return false
}

// packageLines is pkg's exported declarations, one line each.
func packageLines(pkg *types.Package) []string {
	q := func(p *types.Package) string {
		if p == pkg {
			return ""
		}
		return p.Name()
	}
	ts := func(t types.Type) string { return types.TypeString(t, q) }
	var out []string
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		obj := scope.Lookup(name)
		if !obj.Exported() {
			continue
		}
		switch o := obj.(type) {
		case *types.Const:
			out = append(out, "const "+name+" "+ts(o.Type())+" = "+o.Val().ExactString())
		case *types.Var:
			out = append(out, "var "+name+" "+ts(o.Type()))
		case *types.Func:
			out = append(out, "func "+name+typeParams(o.Type().(*types.Signature).TypeParams(), ts)+signature(o.Type().(*types.Signature), ts))
		case *types.TypeName:
			out = append(out, typeLines(name, o, ts)...)
		}
	}
	return out
}

func typeLines(name string, o *types.TypeName, ts func(types.Type) string) []string {
	if o.IsAlias() {
		return []string{"type " + name + " = " + ts(types.Unalias(o.Type()))}
	}
	named, ok := o.Type().(*types.Named)
	if !ok {
		return []string{"type " + name + " " + ts(o.Type().Underlying())}
	}
	head := "type " + name + typeParams(named.TypeParams(), ts)
	var out []string
	switch u := named.Underlying().(type) {
	case *types.Struct:
		out = append(out, head+" struct")
		for i := 0; i < u.NumFields(); i++ {
			f := u.Field(i)
			if !f.Exported() {
				continue
			}
			l := "field " + name + "." + f.Name() + " " + ts(f.Type())
			if f.Embedded() {
				l += " (embedded)"
			}
			if tag := u.Tag(i); tag != "" {
				l += " `" + tag + "`"
			}
			out = append(out, l)
		}
	case *types.Interface:
		out = append(out, head+" interface")
		for i := 0; i < u.NumExplicitMethods(); i++ {
			m := u.ExplicitMethod(i)
			if m.Exported() {
				out = append(out, "method "+name+"."+m.Name()+signature(m.Type().(*types.Signature), ts))
			}
		}
		for i := 0; i < u.NumEmbeddeds(); i++ {
			out = append(out, "method "+name+" embeds "+ts(u.EmbeddedType(i)))
		}
	default:
		out = append(out, head+" "+ts(u))
	}
	for i := 0; i < named.NumMethods(); i++ {
		m := named.Method(i)
		if !m.Exported() {
			continue
		}
		sig := m.Type().(*types.Signature)
		out = append(out, "func ("+ts(sig.Recv().Type())+") "+m.Name()+signature(sig, ts))
	}
	return out
}

// signature is "(param types) results", parameter names left out.
func signature(sig *types.Signature, ts func(types.Type) string) string {
	var ps []string
	for i := 0; i < sig.Params().Len(); i++ {
		t := sig.Params().At(i).Type()
		if sig.Variadic() && i == sig.Params().Len()-1 {
			ps = append(ps, "..."+ts(t.(*types.Slice).Elem()))
			continue
		}
		ps = append(ps, ts(t))
	}
	s := "(" + strings.Join(ps, ", ") + ")"
	var rs []string
	for i := 0; i < sig.Results().Len(); i++ {
		rs = append(rs, ts(sig.Results().At(i).Type()))
	}
	switch len(rs) {
	case 0:
		return s
	case 1:
		return s + " " + rs[0]
	}
	return s + " (" + strings.Join(rs, ", ") + ")"
}

func typeParams(tp *types.TypeParamList, ts func(types.Type) string) string {
	if tp == nil || tp.Len() == 0 {
		return ""
	}
	var parts []string
	for i := 0; i < tp.Len(); i++ {
		parts = append(parts, tp.At(i).Obj().Name()+" "+ts(tp.At(i).Constraint()))
	}
	return "[" + strings.Join(parts, ", ") + "]"
}
