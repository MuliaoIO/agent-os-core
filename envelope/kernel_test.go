package envelope

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The kernel's kinds (KIND-DESIGN 1.x): the only values this package may
// declare a Kind with. A component's own requests go by name through get /
// do / follow; their names and shapes live in the component's api package.
var guardKinds = []string{
	"message.in", "message.lookup", "message.lookup.result", "ack", "error", "ping", "pong",
	"get", "get.result", "do", "do.result",
	"follow", "follow.ok", "follow.item", "follow.end", "follow.ack",
}

// The kernel's types (ENVELOPE-OWNERSHIP, "kernel"): the only exported types
// this package may define. What a third program needs to send a door a
// letter, get the receipt or the error, and ask by get / do / follow: the
// frame, the addresses, the letter's common view, the error and pong
// payloads, the attachment descriptor, the asking payloads and
// message.lookup's. A component's payloads are defined in its api package
// and ride in Envelope.Payload as raw JSON.
var guardTypes = []string{
	"Envelope", "Kind", "EnvelopeSender",
	"Address", "SessionRef", "ChannelRef", "RunRef",
	"ErrorPayload", "ErrorCode", "ErrorClass", "PongPayload",
	"MessageAttachment", "AttachmentKind",
	"MessagePayload", "Delivery",
	"GetPayload", "GetResultPayload", "DoPayload", "DoResultPayload",
	"FollowPayload", "FollowOKPayload", "FollowItemPayload", "FollowEndPayload", "FollowAckPayload",
	"FDInfo", "NameInfo", "NamesValue",
	"MessageLookupPayload", "MessageLookupResultPayload",
}

// sourceFiles parses this package's non-test .go files, every build tag
// alike (a file only one system builds still declares what it declares).
func sourceFiles(t *testing.T) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for _, n := range names {
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, n, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files[n] = f
	}
	if len(files) == 0 {
		t.Fatal("no non-test .go file in the package directory: nothing to judge")
	}
	return fset, files
}

func sortedNames(files map[string]*ast.File) []string {
	var out []string
	for n := range files {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Every Kind declared here — `X Kind = <value>` (const or var, at any
// level) or a conversion `Kind(<value>)` — has a kernel kind's string
// literal for its value.
func TestRepo_EnvelopeDeclaresOnlyKernelKinds(t *testing.T) {
	kernel := map[string]bool{}
	for _, k := range guardKinds {
		kernel[k] = true
	}
	isKernel := func(e ast.Expr) bool {
		lit, ok := e.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return false
		}
		v, err := strconv.Unquote(lit.Value)
		return err == nil && kernel[v]
	}
	isKind := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Name == "Kind"
	}
	fset, files := sourceFiles(t)
	var bad []string
	seen := 0 // kernel kinds declared: the scan read the declarations at all
	report := func(at token.Pos, what string) {
		bad = append(bad, fset.Position(at).String()+": "+what)
	}
	for _, name := range sortedNames(files) {
		ast.Inspect(files[name], func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ValueSpec:
				if x.Type == nil || !isKind(x.Type) {
					return true
				}
				for i, v := range x.Values {
					if isKernel(v) {
						seen++
					} else {
						report(v.Pos(), x.Names[min(i, len(x.Names)-1)].Name+" Kind = "+exprText(fset, v))
					}
				}
			case *ast.CallExpr:
				if isKind(x.Fun) && len(x.Args) == 1 && !isKernel(x.Args[0]) {
					report(x.Pos(), "Kind("+exprText(fset, x.Args[0])+")")
				}
			}
			return true
		})
	}
	if seen < len(guardKinds) {
		t.Errorf("saw %d declarations of a kernel kind, want at least %d: the scan does not see this package's Kind constants", seen, len(guardKinds))
	}
	if len(bad) > 0 {
		t.Errorf("%d Kind(s) here that are not the kernel's. The envelope holds the kernel's %d kinds only (%s); "+
			"a component's own requests go by name through get / do / follow, the names and shapes in its api package (KIND-DESIGN S7f):\n  %s",
			len(bad), len(guardKinds), strings.Join(guardKinds, ", "), strings.Join(bad, "\n  "))
	}
}

// Every exported type this package defines (alone, in a type ( … ) group,
// aliases too) is on guardTypes.
func TestRepo_EnvelopeDefinesOnlyKernelTypes(t *testing.T) {
	kernel := map[string]bool{}
	for _, k := range guardTypes {
		kernel[k] = true
	}
	fset, files := sourceFiles(t)
	var bad []string
	seen := 0
	for _, name := range sortedNames(files) {
		for _, d := range files[name].Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.TYPE {
				continue
			}
			for _, s := range g.Specs {
				ts := s.(*ast.TypeSpec)
				if kernel[ts.Name.Name] {
					seen++
				}
				if ts.Name.IsExported() && !kernel[ts.Name.Name] {
					bad = append(bad, fset.Position(ts.Name.Pos()).String()+": type "+ts.Name.Name)
				}
			}
		}
	}
	if seen == 0 {
		t.Error("saw no kernel type defined here: the scan does not see this package's type declarations")
	}
	if len(bad) > 0 {
		t.Errorf("%d exported type(s) here that are not the kernel's. The envelope defines the kernel's %d types only (guardTypes in kernel_test.go); "+
			"a component's payloads are defined in its api package and the envelope carries them as raw payload (ENVELOPE-OWNERSHIP):\n  %s",
			len(bad), len(guardTypes), strings.Join(bad, "\n  "))
	}
}

func exprText(fset *token.FileSet, e ast.Expr) string {
	start, end := fset.Position(e.Pos()), fset.Position(e.End())
	b, err := os.ReadFile(start.Filename)
	if err != nil || start.Offset < 0 || end.Offset > len(b) {
		return "?"
	}
	return string(b[start.Offset:end.Offset])
}
