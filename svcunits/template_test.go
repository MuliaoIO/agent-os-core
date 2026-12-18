package svcunits

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const labelTmpl = `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>io.example.svc.{{USER}}</string>
	<key>UserName</key>
	<string>{{USER}}</string>
	<key>GroupName</key>
	<string>{{GROUP}}</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>Label</key>
		<string>not-the-label</string>
	</dict>
	<key>WorkingDirectory</key>
	<string>{{HOME}}</string>
	<key>ProgramArguments</key>
	<array>
		<string>/bin/sh</string>
		<string>-c</string>
		<string>exec &#39;{{BINDIR}}&#39;/svc -user &#39;{{USER}}&#39; 2&gt;&#39;{{LOGDIR}}&#39;/e.log</string>
	</array>
</dict>
</plist>
`

func TestLabelPrefix(t *testing.T) {
	if p, err := LabelPrefix([]byte(labelTmpl)); err != nil || p != "io.example.svc." {
		t.Errorf("LabelPrefix = %q, %v", p, err)
	}
	for _, l := range []string{"io.example.{{USER}}.svc", "io.example.svc", "io.{{HOME}}.{{USER}}"} {
		bad := strings.Replace(labelTmpl, "io.example.svc.{{USER}}", l, 1)
		if _, err := LabelPrefix([]byte(bad)); !errors.Is(err, ErrTemplate) {
			t.Errorf("label %q: err = %v, want ErrTemplate ({{USER}} must be last and alone)", l, err)
		}
	}
}

func TestFindTemplate_PackageDirFirstThenNextToTheProgram(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	share := filepath.Join(root, "share", "agent-os", "templates")
	for _, d := range []string{bin, share} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := FindTemplate(bin, "x.plist.tmpl"); err == nil || !strings.Contains(err.Error(), filepath.Join(bin, TemplateSubdir, "x.plist.tmpl")) || !strings.Contains(err.Error(), "install the agent-os package (it ships the template)") {
		t.Errorf("missing: err = %v", err)
	}
	next := filepath.Join(bin, "x.plist.tmpl")
	if err := os.WriteFile(next, []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, err := FindTemplate(bin, "x.plist.tmpl"); err != nil || p != next {
		t.Errorf("next to the program: %q, %v", p, err)
	}
	pkg := filepath.Join(share, "x.plist.tmpl")
	if err := os.WriteFile(pkg, []byte("b"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p, err := FindTemplate(bin, "x.plist.tmpl"); err != nil || filepath.Clean(p) != pkg {
		t.Errorf("package dir wins: %q, %v", p, err)
	}
}
