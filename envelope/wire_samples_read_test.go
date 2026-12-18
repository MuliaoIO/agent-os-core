package envelope

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every sample file under this module's docs/wire is read by the Go test
// it names in tested_by ("<package dir> <TestName>", a directory of this
// module): that test must be in that
// package and name the file. A file nobody reads is red here, and so is
// anything else in the directory but its README.
func TestRepo_WireSamplesAllRead(t *testing.T) {
	root := ".."
	dir := filepath.Join(root, "docs", "wire")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range entries {
		name := e.Name()
		if name == "README.md" {
			continue
		}
		if !strings.HasSuffix(name, ".samples.json") {
			t.Errorf("docs/wire/%s: only <name>.samples.json files and README.md belong here", name)
			continue
		}
		n++
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		var head struct {
			About    string `json:"_about"`
			TestedBy string `json:"tested_by"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			t.Errorf("docs/wire/%s: %v", name, err)
			continue
		}
		if head.About == "" {
			t.Errorf("docs/wire/%s: no _about: say what the samples are and how a reader judges them", name)
		}
		pkg, test, ok := strings.Cut(head.TestedBy, " ")
		if !ok || pkg == "" || !strings.HasPrefix(test, "TestRepo_") {
			t.Errorf("docs/wire/%s: tested_by %q: want \"<package dir> TestRepo_<name>\" (TestRepo_: it reads outside its package)", name, head.TestedBy)
			continue
		}
		files, _ := filepath.Glob(filepath.Join(root, pkg, "*_test.go"))
		decl := regexp.MustCompile(`(?m)^func ` + regexp.QuoteMeta(test) + `\(t \*testing\.T\)`)
		found := false
		for _, f := range files {
			src, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if decl.Match(src) && strings.Contains(string(src), `"`+name+`"`) {
				found = true
			}
		}
		if !found {
			t.Errorf("docs/wire/%s: no %s in %s/*_test.go that names %q", name, test, pkg, name)
		}
	}
	if n == 0 {
		t.Fatal("no sample files under docs/wire")
	}
}
