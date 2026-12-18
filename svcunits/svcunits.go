// Package svcunits answers, for a program the agent-os package installs
// as a per-account service, which accounts on this host have it
// installed — read from the service manager's own files, so there is no
// second record to drift (SERVICE-TEMPLATES 2.2). Read-only: installing,
// starting and stopping are agentctl's (internal/hostsvc).
//
//	macOS: /Library/LaunchDaemons/<prefix><account>.plist, <prefix> being
//	       the program's plist template's Label up to {{USER}}
//	Linux: an enable symlink <unit dir>/<target>.wants/<program>@<account>.service
//
// The Label is written once, in the template the component ships; this
// package reads it from there instead of knowing it. It sits with
// rundir in Core: agentctl and the console both ask it, and it
// imports only the standard library.
//
// It also renders and checks the templates a component hands in —
// RenderPlist, RenderSystemd, CheckShellQuoting. Those are pure functions
// of the template's bytes and the values they are given: nothing of the
// host is read here.
package svcunits

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ErrTemplate is wrapped by every refusal of a template: the caller maps
// it to EX_DATAERR (65).
var ErrTemplate = errors.New("service template")

// Units is one program's per-account service units on this host.
type Units struct {
	// Program is the program's name: its plist template is
	// <Program>.plist.tmpl, its systemd template unit <Program>@.service.
	Program string
	// BinDir is the directory the program is installed in; its templates
	// are found from there (FindTemplate).
	BinDir string
	// Template, when set, is the plist template's path, used instead of
	// looking it up from BinDir. For tests and development trees only —
	// nothing a user configures.
	Template string
	// PlistDir is the LaunchDaemons directory; UnitDir the systemd
	// directory holding the *.wants enable links.
	PlistDir, UnitDir string
}

// DefaultPlistDir / DefaultUnitDir are where the service managers keep
// the units agentctl installs.
const (
	DefaultPlistDir = "/Library/LaunchDaemons"
	DefaultUnitDir  = "/etc/systemd/system"
)

// For is program's units as installed alongside the running executable:
// the package puts every agent-os program in one directory, so the
// caller's own directory is the program's too.
func For(program string) Units {
	u := Units{Program: program, PlistDir: DefaultPlistDir, UnitDir: DefaultUnitDir}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		u.BinDir = filepath.Dir(exe)
	}
	return u
}

// TemplatePath is the program's plist template.
func (u Units) TemplatePath() (string, error) {
	if u.Template != "" {
		return u.Template, nil
	}
	return FindTemplate(u.BinDir, u.Program+".plist.tmpl")
}

// LabelPrefix is the template's Label up to {{USER}}: every account's
// launchd job is <prefix><account>.
func (u Units) LabelPrefix() (string, error) {
	path, err := u.TemplatePath()
	if err != nil {
		return "", err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the %s service template: %w", u.Program, err)
	}
	prefix, err := LabelPrefix(b)
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	return prefix, nil
}

// Label is the account's launchd label.
func (u Units) Label(account string) (string, error) {
	prefix, err := u.LabelPrefix()
	if err != nil {
		return "", err
	}
	return prefix + account, nil
}

// PlistPath is the account's plist: <PlistDir>/<label>.plist.
func (u Units) PlistPath(account string) (string, error) {
	label, err := u.Label(account)
	if err != nil {
		return "", err
	}
	return filepath.Join(u.PlistDir, label+".plist"), nil
}

// SystemdTemplate is the program's systemd template unit's name,
// <program>@.service; SystemdUnit the account's instance of it.
func (u Units) SystemdTemplate() string           { return u.Program + "@.service" }
func (u Units) SystemdUnit(account string) string { return u.Program + "@" + account + ".service" }

// SystemdDropInDir is where the account's instance takes drop-ins:
// <UnitDir>/<program>@<account>.service.d.
func (u Units) SystemdDropInDir(account string) string {
	return filepath.Join(u.UnitDir, u.SystemdUnit(account)+".d")
}

// SystemdDropInTemplates lists, sorted, the drop-in templates the program
// hands in beside its template unit: <program>@.service.d/*.conf.tmpl, in
// the first template directory that has that subdirectory (FindTemplate's
// order; with Template set, Template's directory). A program with none
// has none; a directory that cannot be read is an error.
func (u Units) SystemdDropInTemplates() ([]string, error) {
	dirs := []string{filepath.Join(u.BinDir, TemplateSubdir), u.BinDir}
	if u.Template != "" {
		dirs = []string{filepath.Dir(u.Template)}
	}
	for _, d := range dirs {
		sub := filepath.Join(d, u.SystemdTemplate()+".d")
		if fi, err := os.Stat(sub); err != nil || !fi.IsDir() {
			continue
		}
		files, err := filepath.Glob(filepath.Join(sub, "*.conf.tmpl"))
		if err != nil {
			return nil, err
		}
		if _, err := os.ReadDir(sub); err != nil {
			return nil, fmt.Errorf("read %s: %w", sub, err)
		}
		sort.Strings(files)
		return files, nil
	}
	return nil, nil
}

// Accounts lists the accounts with the program installed on goos,
// sorted. A directory that cannot be read, or a template that cannot be,
// is an error, not "none"; a missing directory is none. Other platforms
// have none.
func (u Units) Accounts(goos string) ([]string, error) {
	switch goos {
	case "darwin":
		return u.darwinAccounts()
	case "linux":
		return u.linuxAccounts()
	}
	return nil, nil
}

// Has reports whether account has the program installed on goos — the
// same test Accounts lists by. When that cannot be told (no template, an
// unreadable directory) the answer is false, with the reason.
func (u Units) Has(goos, account string) (bool, error) {
	switch goos {
	case "darwin":
		path, err := u.PlistPath(account)
		if err != nil {
			return false, err
		}
		_, err = os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return err == nil, err
	case "linux":
		wants, err := wantsDirs(u.UnitDir)
		if err != nil {
			return false, err
		}
		for _, dir := range wants {
			if _, err := os.Lstat(filepath.Join(dir, u.SystemdUnit(account))); err == nil {
				return true, nil
			}
		}
	}
	return false, nil
}

func (u Units) darwinAccounts() ([]string, error) {
	prefix, err := u.LabelPrefix()
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(u.PlistDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var accounts []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if a := trimAround(e.Name(), prefix, ".plist"); a != "" {
			accounts = append(accounts, a)
		}
	}
	sort.Strings(accounts)
	return accounts, nil
}

// linuxAccounts: the instances with an enable symlink in one of UnitDir's
// *.wants directories, which is what `systemctl enable` makes and
// `systemctl disable` removes — the answer of `systemctl is-enabled`,
// read from the files so it needs no systemctl. An instance running
// without being enabled is not listed.
func (u Units) linuxAccounts() ([]string, error) {
	wants, err := wantsDirs(u.UnitDir)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var accounts []string
	for _, dir := range wants {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if a := trimAround(e.Name(), u.Program+"@", ".service"); a != "" && !seen[a] {
				seen[a] = true
				accounts = append(accounts, a)
			}
		}
	}
	sort.Strings(accounts)
	return accounts, nil
}

// wantsDirs is unitDir's <target>.wants directories; a missing unitDir
// has none.
func wantsDirs(unitDir string) ([]string, error) {
	entries, err := os.ReadDir(unitDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".wants") {
			// A .wants entry may itself be a symlink to a directory, so
			// it is checked with Stat rather than e.IsDir.
			if info, err := os.Stat(filepath.Join(unitDir, e.Name())); err == nil && info.IsDir() {
				dirs = append(dirs, filepath.Join(unitDir, e.Name()))
			}
		}
	}
	return dirs, nil
}

// trimAround is name without prefix and suffix, "" unless name has both
// and something between them.
func trimAround(name, prefix, suffix string) string {
	if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) || len(name) <= len(prefix)+len(suffix) {
		return ""
	}
	return name[len(prefix) : len(name)-len(suffix)]
}

// TemplateSubdir is where, relative to the directory a component's
// programs are installed in, the package puts the components' service
// templates: <bindir>/../share/agent-os/templates.
const TemplateSubdir = "../share/agent-os/templates"

// FindTemplate returns the path of the service template file (e.g.
// "workflowd.plist.tmpl") for programs installed in binDir: the
// package's templates directory, else next to the programs (a
// development build or an unpacked tarball). The error names both
// places it looked.
func FindTemplate(binDir, file string) (string, error) {
	tries := []string{
		filepath.Join(binDir, TemplateSubdir, file),
		filepath.Join(binDir, file),
	}
	for _, p := range tries {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			return p, nil
		}
	}
	return "", fmt.Errorf("service template %s not found (looked at %s and %s); install the agent-os package (it ships the template)", file, tries[0], tries[1])
}

// PlistLabel reads the Label out of a plist: the <string> right after
// <key>Label</key> at the top level of the dict.
func PlistLabel(plist []byte) (string, error) {
	d := xml.NewDecoder(bytes.NewReader(plist))
	d.Strict = false
	depth, wantLabel := 0, false
	var inKey, inString bool
	var text strings.Builder
	for {
		tok, err := d.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			text.Reset()
			inKey = t.Name.Local == "key" && depth == 3
			inString = t.Name.Local == "string" && depth == 3
		case xml.CharData:
			if inKey || inString {
				text.Write(t)
			}
		case xml.EndElement:
			switch {
			case inKey:
				wantLabel = text.String() == "Label"
			case inString && wantLabel:
				if l := text.String(); l != "" {
					return l, nil
				}
			case depth == 3:
				wantLabel = false
			}
			inKey, inString = false, false
			depth--
		}
	}
	return "", fmt.Errorf("%w: no Label in the plist", ErrTemplate)
}

// LabelPrefix is the part of the template's Label before {{USER}}, which
// the contract puts last: every installed instance's plist is
// <prefix><account>.plist in the LaunchDaemons directory, so listing them
// needs no record besides what launchd has.
func LabelPrefix(tmpl []byte) (string, error) {
	l, err := PlistLabel(tmpl)
	if err != nil {
		return "", err
	}
	prefix, ok := strings.CutSuffix(l, "{{USER}}")
	if !ok || strings.Contains(prefix, "{{") {
		return "", fmt.Errorf("%w: Label %q must end in {{USER}} and hold no other placeholder", ErrTemplate, l)
	}
	return prefix, nil
}
