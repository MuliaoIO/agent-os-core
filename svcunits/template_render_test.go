package svcunits

import (
	"encoding/xml"
	"errors"
	"strings"
	"testing"
)

const tinyTmpl = `<?xml version="1.0" encoding="UTF-8"?>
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

func goodValues() TemplateValues {
	return TemplateValues{User: "hermes", Group: "hermes", Home: "/Library/AgentOS/agents/hermes", BinDir: "/usr/local/bin", LogDir: "/Library/AgentOS/agents/hermes/.local/state/agent-os/logs"}
}

func TestRenderPlist_FillsEveryPlaceholderAndReadsTheLabel(t *testing.T) {
	out, label, err := RenderPlist([]byte(tinyTmpl), goodValues())
	if err != nil {
		t.Fatal(err)
	}
	if label != "io.example.svc.hermes" {
		t.Errorf("label = %q (the nested dict's Label key must not be taken)", label)
	}
	if strings.Contains(string(out), "{{") {
		t.Errorf("placeholder left in:\n%s", out)
	}
	if !strings.Contains(string(out), "exec &#39;/usr/local/bin&#39;/svc -user &#39;hermes&#39; 2&gt;&#39;/Library/AgentOS/agents/hermes/.local/state/agent-os/logs&#39;/e.log") {
		t.Errorf("ProgramArguments not filled as expected:\n%s", out)
	}
}

func TestRenderPlist_EscapesValuesForXML(t *testing.T) {
	v := goodValues()
	v.Home = "/Users/a&b <c>"
	out, _, err := RenderPlist([]byte(tinyTmpl), v)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "<string>/Users/a&amp;b &lt;c&gt;</string>") {
		t.Errorf("home not XML-escaped:\n%s", out)
	}
}

func TestRenderPlist_Refusals(t *testing.T) {
	for _, c := range []struct {
		name string
		tmpl string
		mod  func(*TemplateValues)
		want string
	}{
		{"unknown placeholder", strings.Replace(tinyTmpl, "{{HOME}}", "{{PORT}}", 1), nil, "{{PORT}}"},
		{"user with a space", tinyTmpl, func(v *TemplateValues) { v.User = "a b" }, "account name"},
		{"user with a quote", tinyTmpl, func(v *TemplateValues) { v.User = "a'b" }, "account name"},
		{"no group", tinyTmpl, func(v *TemplateValues) { v.Group = "" }, "no primary group"},
		{"group with $", tinyTmpl, func(v *TemplateValues) { v.Group = "a$b" }, "group name"},
		{"relative home", tinyTmpl, func(v *TemplateValues) { v.Home = "Users/x" }, "HOME"},
		{"bindir with $", tinyTmpl, func(v *TemplateValues) { v.BinDir = "/usr/$x" }, "BINDIR"},
		{"logdir with a newline", tinyTmpl, func(v *TemplateValues) { v.LogDir = "/a\nb" }, "LOGDIR"},
		{"logdir with a backquote", tinyTmpl, func(v *TemplateValues) { v.LogDir = "/a`b" }, "LOGDIR"},
		{"no label", strings.Replace(tinyTmpl, "<key>Label</key>\n\t<string>io.example.svc.{{USER}}</string>", "", 1), nil, "no Label"},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := goodValues()
			if c.mod != nil {
				c.mod(&v)
			}
			_, _, err := RenderPlist([]byte(c.tmpl), v)
			if !errors.Is(err, ErrTemplate) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want ErrTemplate mentioning %q", err, c.want)
			}
		})
	}
}

func TestCheckShellQuoting(t *testing.T) {
	ok := []string{
		`'{{BINDIR}}'/x -user '{{USER}}'`,
		`exec '{{BINDIR}}/x' 2>'{{LOGDIR}}'/e`,
		`echo "it's" '{{HOME}}'`, // a quote inside double quotes opens nothing
		`echo {{`,                // not a placeholder
	}
	bad := map[string]string{
		`exec {{BINDIR}}/x`:          "{{BINDIR}}",
		`exec "{{BINDIR}}"/x`:        "{{BINDIR}}", // double quotes still expand $ and `
		`exec '{{BINDIR}}' {{USER}}`: "{{USER}}",
		`exec \'{{BINDIR}}\'`:        "{{BINDIR}}", // escaped quotes quote nothing
		`echo 'a' {{LOGDIR}}/x 'b'`:  "{{LOGDIR}}",
		`echo "'" {{HOME}} "'"`:      "{{HOME}}",
	}
	wrap := func(script string) []byte {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(script))
		return []byte("<plist><dict><key>ProgramArguments</key><array><string>/bin/sh</string><string>-c</string><string>" + b.String() + "</string></array></dict></plist>")
	}
	for _, s := range ok {
		if err := CheckShellQuoting(wrap(s)); err != nil {
			t.Errorf("%s: %v, want accepted", s, err)
		}
	}
	for s, ph := range bad {
		if err := CheckShellQuoting(wrap(s)); !errors.Is(err, ErrTemplate) || !strings.Contains(err.Error(), ph) {
			t.Errorf("%s: err = %v, want a refusal naming %s", s, err, ph)
		}
	}
	// Only the string after "-c" is a shell string: a placeholder elsewhere
	// in the array is an argument as it is.
	if err := CheckShellQuoting([]byte("<plist><dict><array><string>{{BINDIR}}/x</string><string>-user</string><string>{{USER}}</string></array></dict></plist>")); err != nil {
		t.Errorf("plain arguments: %v", err)
	}
	// RenderPlist refuses such a template too.
	if _, _, err := RenderPlist([]byte(strings.Replace(tinyTmpl, "&#39;{{BINDIR}}&#39;", "{{BINDIR}}", 1)), goodValues()); !errors.Is(err, ErrTemplate) {
		t.Errorf("RenderPlist of an unquoted {{BINDIR}}: err = %v", err)
	}
}

// A systemd drop-in template: the same placeholders and refusals as a
// plist's; each value written as one word of a path list.
func TestRenderSystemd(t *testing.T) {
	const tmpl = "# for {{USER}}\n[Service]\nBindPaths={{HOME}}/state {{LOGDIR}}\n"
	v := goodValues()
	v.Home = "/home/a b:c\\d%e"
	v.LogDir = "/var/log/x"
	out, err := RenderSystemd([]byte(tmpl), v)
	if err != nil {
		t.Fatal(err)
	}
	if want := "# for hermes\n[Service]\nBindPaths=/home/a\\ b\\:c\\\\d%%e/state /var/log/x\n"; string(out) != want {
		t.Errorf("got %q\nwant %q", out, want)
	}
	for _, c := range []struct {
		name string
		tmpl string
		mod  func(*TemplateValues)
		want string
	}{
		{"unknown placeholder", tmpl + "{{PORT}}\n", nil, "{{PORT}}"},
		{"no group", tmpl, func(v *TemplateValues) { v.Group = "" }, "no primary group"},
		{"home with a quote", tmpl, func(v *TemplateValues) { v.Home = "/home/a'b" }, "HOME"},
		{"home with a tab", tmpl, func(v *TemplateValues) { v.Home = "/home/a\tb" }, "control character"},
	} {
		v := goodValues()
		if c.mod != nil {
			c.mod(&v)
		}
		if _, err := RenderSystemd([]byte(c.tmpl), v); !errors.Is(err, ErrTemplate) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want ErrTemplate mentioning %q", c.name, err, c.want)
		}
	}
}
