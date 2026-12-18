package svcunits

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

// A component hands its service in as a native template
// (docs/admin-commands.md, "服务模板"): a launchd plist with five
// placeholders, which the host fills in. Nothing else in the template is
// interpreted.

// TemplateValues are the five values a plist template may use. All are
// facts about the host and the account the service runs as; nothing of a
// component's own configuration belongs here.
type TemplateValues struct {
	User   string // {{USER}}: the account the service runs as
	Group  string // {{GROUP}}: that account's primary group (required)
	Home   string // {{HOME}}: that account's home
	BinDir string // {{BINDIR}}: the directory the component's programs are in
	LogDir string // {{LOGDIR}}: the account's agent-os log directory
}

var (
	placeholderRE = regexp.MustCompile(`\{\{[^{}]*\}\}`)
	// USER and GROUP: only characters every service manager and shell
	// take as they are.
	nameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
)

// pathOK: absolute, no quotes of either kind (so a single-quoted
// placeholder in a `sh -c` string cannot be closed early: CheckShellQuoting),
// no $, backquote or line break.
func pathOK(p string) bool {
	return filepath.IsAbs(p) && !strings.ContainsAny(p, "'\"`$\n\r")
}

// RenderPlist fills the template's placeholders, each value XML-escaped,
// and returns the plist and its Label. It refuses (ErrTemplate) a
// placeholder outside the five, a value that breaks the rules above, or
// a plist whose Label it cannot read back.
func RenderPlist(tmpl []byte, v TemplateValues) (plist []byte, label string, err error) {
	if err := CheckShellQuoting(tmpl); err != nil {
		return nil, "", err
	}
	out, err := fill(tmpl, v, func(val string) (string, error) {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(val))
		return b.String(), nil
	})
	if err != nil {
		return nil, "", err
	}
	label, err = PlistLabel(out)
	if err != nil {
		return nil, "", err
	}
	return out, label, nil
}

// RenderSystemd fills a systemd template (a drop-in a component hands in
// beside its template unit, <program>@.service.d/*.conf.tmpl) the way
// RenderPlist fills a plist: the same five placeholders, the same rules
// for the values, the same refusals (ErrTemplate). Each value is written
// as one word of a systemd setting that takes a space-separated list of
// paths (BindPaths=): a space, ':' or '\' gets a backslash, '%' (a unit
// specifier) is doubled, and a control character is refused — a unit
// file line cannot hold one.
func RenderSystemd(tmpl []byte, v TemplateValues) ([]byte, error) {
	return fill(tmpl, v, systemdWord)
}

// fill checks the template's placeholders and the values (the rules
// above), then replaces each placeholder with its value as escape writes
// it.
func fill(tmpl []byte, v TemplateValues, escape func(string) (string, error)) ([]byte, error) {
	vals := map[string]string{
		"{{USER}}": v.User, "{{GROUP}}": v.Group, "{{HOME}}": v.Home,
		"{{BINDIR}}": v.BinDir, "{{LOGDIR}}": v.LogDir,
	}
	for _, p := range placeholderRE.FindAll(tmpl, -1) {
		if _, ok := vals[string(p)]; !ok {
			return nil, fmt.Errorf("%w: unknown placeholder %s (only {{USER}} {{GROUP}} {{HOME}} {{BINDIR}} {{LOGDIR}})", ErrTemplate, p)
		}
	}
	if !nameRE.MatchString(v.User) {
		return nil, fmt.Errorf("%w: account name %q has characters a service unit cannot carry (allowed: letters, digits, _ . -)", ErrTemplate, v.User)
	}
	if v.Group == "" {
		return nil, fmt.Errorf("%w: no primary group for %s; check `dscl . -read /Users/%s PrimaryGroupID` and that the group exists", ErrTemplate, v.User, v.User)
	}
	if !nameRE.MatchString(v.Group) {
		return nil, fmt.Errorf("%w: group name %q has characters a service unit cannot carry (allowed: letters, digits, _ . -)", ErrTemplate, v.Group)
	}
	for _, p := range []struct{ name, val string }{{"HOME", v.Home}, {"BINDIR", v.BinDir}, {"LOGDIR", v.LogDir}} {
		if !pathOK(p.val) {
			return nil, fmt.Errorf("%w: %s %q must be an absolute path without quotes, $, backquotes or line breaks", ErrTemplate, p.name, p.val)
		}
	}
	escaped := map[string][]byte{}
	for k, val := range vals {
		e, err := escape(val)
		if err != nil {
			return nil, err
		}
		escaped[k] = []byte(e)
	}
	return placeholderRE.ReplaceAllFunc(tmpl, func(p []byte) []byte { return escaped[string(p)] }), nil
}

// systemdWord: see RenderSystemd.
func systemdWord(val string) (string, error) {
	var b strings.Builder
	for _, r := range val {
		switch {
		case r < 0x20 || r == 0x7f:
			return "", fmt.Errorf("%w: %q contains a control character, which a systemd unit file cannot hold", ErrTemplate, val)
		case r == '%':
			b.WriteString("%%")
		case r == ' ' || r == ':' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String(), nil
}

// CheckShellQuoting refuses (ErrTemplate) a template that puts a
// placeholder into a `sh -c` string outside single quotes. The values
// carry no quotes of either kind (RenderPlist), so inside single quotes a
// space, ';' or '&' in a path is a plain character; outside them the shell
// would split or run it (docs/admin-commands.md, 占位符).
func CheckShellQuoting(tmpl []byte) error {
	var bad []string
	for _, script := range shellScripts(tmpl) {
		for _, p := range unquotedPlaceholders(script) {
			bad = append(bad, p)
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%w: %s in a `sh -c` string outside single quotes; write '%s'", ErrTemplate, strings.Join(bad, " "), bad[0])
	}
	return nil
}

// shellScripts returns the strings that follow a "-c" string in the same
// array (ProgramArguments: /bin/sh -c <script>), XML-unescaped.
func shellScripts(plist []byte) []string {
	d := xml.NewDecoder(bytes.NewReader(plist))
	d.Strict = false
	var out []string
	var arrays []bool // per open <array>: the last string was "-c"
	var inString bool
	var text strings.Builder
	for {
		tok, err := d.Token()
		if err != nil {
			return out
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "array":
				arrays = append(arrays, false)
			case "string":
				inString = len(arrays) > 0
				text.Reset()
			}
		case xml.CharData:
			if inString {
				text.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "array":
				if len(arrays) > 0 {
					arrays = arrays[:len(arrays)-1]
				}
			case "string":
				if inString {
					top := len(arrays) - 1
					if arrays[top] {
						out = append(out, text.String())
					}
					arrays[top] = text.String() == "-c"
				}
				inString = false
			}
		}
	}
}

// unquotedPlaceholders lexes a shell string the way sh quotes it (single
// quotes, double quotes, backslash) and returns the placeholders that are
// not inside single quotes.
func unquotedPlaceholders(script string) []string {
	var out []string
	single, double := false, false
	for i := 0; i < len(script); i++ {
		c := script[i]
		switch {
		case single:
			if c == '\'' {
				single = false
				continue
			}
		case c == '\\':
			i++
			continue
		case double:
			if c == '"' {
				double = false
				continue
			}
		case c == '\'':
			single = true
			continue
		case c == '"':
			double = true
			continue
		}
		if strings.HasPrefix(script[i:], "{{") {
			if end := strings.Index(script[i:], "}}"); end > 0 {
				if !single {
					out = append(out, script[i:i+end+2])
				}
				i += end + 1
			}
		}
	}
	return out
}
