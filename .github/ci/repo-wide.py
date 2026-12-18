#!/usr/bin/env python3
"""The repo-wide Go tests: tests that live in one package but check
something about the whole repository — a source scan over cmd/ and
internal/, a doc / packaging / workflow file held against code, a golden
file the page reads. They are named TestRepo_* and run on every PR round,
whatever its scope, in job `repo-wide` (ci.yml): the other jobs pick Go
packages by what a change can reach through imports, or (a full PR round
that is not a train) leave the Go tests to the train, and a file outside
the package — docs/, packaging/, .github/, the module's whole source — is
no import (#4382 went red on the train in core/agentaddr's socket scan;
its PR round, scope full, had run no Go test).

  repo-wide.py check [<root>]
      The lint (job `changes`). Every Test function in a _test.go file
      under cmd/ and internal/ that this script sees reaching outside its
      package (below) must be named TestRepo_*, and every TestRepo_* must
      sit in a file go test builds on Linux without tags (job `repo-wide`
      runs there). Prints one line per offence; exit 1 when there is one,
      0 otherwise.
  repo-wide.py check --all <root>
      The same lint over a module whose packages sit at the top of <root>
      (Core, job core): every top directory but docs/ and testdata/ counts
      as "inside", the rest — the root, docs/ — as outside.
  repo-wide.py pkgs [<root>]
      The package directories that hold a TestRepo_* test, as ./<dir>,
      one per line, sorted (job `repo-wide` runs `go test -run '^TestRepo_'`
      over them). Exit 1 when there is none: the job would test nothing.
  repo-wide.py reach <file>...
      For the cases script: prints "<file> <func>" for each function the
      lint sees reaching out, then "-- <offence>" lines as check would.

What it sees, read from the source text (no go tooling, about a second
over the whole tree). Functions and methods of one package are pooled
across its _test.go files.
  * An outside path: a string literal, "…" or `…`, of the form
    [./]../…; a filepath.Join / path.Join / filepath.Abs whose leading
    literal arguments ("." and ".." first) climb; or two ".." literals in
    a row anywhere (a []string{"..", ".."} handed to a variadic Join) —
    when, taken from the package directory, it lands on the repository
    root or outside cmd/ and internal/ (docs/, packaging/, .github/,
    skills/, web/, infra/, Makefile…).
  * A package-level var / const whose value holds an outside path counts
    as an outside path wherever its name is used.
  * A function that holds an outside path, or calls (name( or .name()
    one that does, carries the path; a function that reads — os.ReadFile /
    ReadDir / Open / Stat / DirFS, fs.ReadFile / WalkDir, ioutil.ReadFile,
    filepath.Walk / WalkDir / Glob, exec.Command, build.Import*,
    template.ParseFiles / ParseGlob — or calls one that does, reads. A
    function that both carries and reads reaches out, and so does every
    function that calls one that reaches out. So a helper that only returns
    the path and a caller that reads it are caught, wherever in the
    package's test files the helper is.
  * A walk up to go.mod (the moduleRoot / repoRoot helpers), and `go list`
    of anything but the package itself ("."), reach out on their own.
Not seen (write such a test as TestRepo_ by hand; the lint accepts a
TestRepo_ it does not see reaching out): a path built from
runtime.Caller, from an environment variable or from git output; a helper
called through a function value; reading another cmd/ or internal/
package's source by a relative path ("../session/store.go"); a path
handed in by a caller outside the function chain the lint follows.
Not repo-wide, on purpose:
  * Another package's testdata ("../envelope/testdata/…"): a test that
    reads it imports that package, and the import graph picks the test
    whenever it changes.
  * Building another main package (`go build ../../cmd/agent-console`,
    internal/agentctl's builtConsole): one program depending on another,
    not a property of the repository's files. Known gap: a PR that only
    changes cmd/agent-console does not run agentctl's builtConsole tests
    (18 call sites) on its PR round — console-scope.py's import graph does
    not reach them; see #4409.
  * A path inside the arguments of os.Symlink / os.WriteFile / os.MkdirAll
    / os.Mkdir / os.Link / os.Rename: a path in a temp tree, not a read.
What it gets wrong the other way goes into ALLOW below with the reason.
"""
import os
import re
import sys

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
# The top directories that hold the module's packages: cmd/ and internal/
# here; every top directory of a module like Core (check --all).
TOPS = ("cmd", "internal")
PREFIX = "TestRepo_"

# "<dir>/<file> <func>": functions the lint would flag that do not reach
# out (with why).
ALLOW = {
    # Both hand "../../<name>" to the code under test as a file name it must
    # refuse; nothing is read from there.
    "internal/agent/session_upload_test.go TestSessionUpload_RefusesNamesThatClimbOut",
    "internal/mailbox/daemon_test.go TestUpload_PathEscapingName_RefusedAsMalformed",
    # Core (check --all, job core): "../x" is an agent name HasAgent must
    # refuse, written into the test's own temp registry; nothing is read
    # from the repository.
    "agentowner/registry_test.go TestHasAgentNotAName",
}

READERS = re.compile(r"\b(os\.(ReadFile|ReadDir|Open|OpenFile|Stat|Lstat|DirFS)|fs\.(ReadFile|ReadDir|WalkDir|Glob)|"
                     r"ioutil\.(ReadFile|ReadDir)|filepath\.(Walk|WalkDir|Glob)|"
                     r"exec\.Command(Context)?|build\.Import(Dir)?|parser\.Parse(Dir|File)|"
                     r"template\.(ParseFiles|ParseGlob)|template\.Must\(\s*template\.Parse(Files|Glob))\s*\(")
WRITERS = re.compile(r"\bos\.(Symlink|WriteFile|MkdirAll|Mkdir|Link|Rename)\s*\(")
JOIN = re.compile(r"\b(filepath\.Join|path\.Join|filepath\.Abs)\s*\(")
LIT = re.compile(r'"((?:\./)*(?:\.\./)+[^"]*|\.\.)"|`((?:\./)*(?:\.\./)+[^`]*)`')
DOTS = re.compile(r'(?:"\."\s*,\s*)*"\.\."(?:\s*,\s*"\.\.")+')
GO_LIST = re.compile(r'exec\.Command(?:Context)?\s*\((?:[^,()]*,\s*)?"go"\s*,\s*"list"([^)]*)\)')
FUNC = re.compile(r"^func\s+(?:\([^)]*\)\s*)?([A-Za-z_]\w*)\s*[\[(]", re.M)
END = re.compile(r"^}[ \t]*$", re.M)   # a lone "}" (not "} {" after a struct result type)
TEST = re.compile(r"^Test(?:[A-Z_]|$)")
GOOS = {"aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux", "nacl",
        "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos"}
GOARCH = {"386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le", "mipsle", "ppc64",
          "ppc64le", "riscv64", "s390x", "wasm"}


TOKEN = re.compile(r'//[^\n]*|/\*.*?\*/|"(?:[^"\\\n]|\\.)*"|\'(?:[^\'\\\n]|\\.)*\'|`[^`]*`', re.S)


def strip_comments(src):
    """src with comments blanked (newlines kept, so line numbers hold);
    strings are kept as they are."""
    def blank(m):
        t = m.group(0)
        return re.sub(r"[^\n]", " ", t) if t.startswith("/") else t
    return TOKEN.sub(blank, src)


def split(code):
    """([(name, body)] of the top-level functions and methods — each up to
    its lone closing "}" or the next func, whichever comes first — and the
    rest of the file: package-level declarations)."""
    fns, rest, last = [], [], 0
    for m in FUNC.finditer(code):
        if m.start() < last:
            continue
        end = END.search(code, m.end())
        nxt = FUNC.search(code, m.end())   # a one-line func has no lone "}" of its own
        stop = min(end.end() if end else len(code), nxt.start() if nxt else len(code))
        rest.append(code[last: m.start()])
        fns.append((m.group(1), code[m.start(): stop]))
        last = stop
    rest.append(code[last:])
    return fns, "".join(rest)


def args(code, open_paren):
    """The text between the parenthesis at open_paren and its match."""
    depth, i = 0, open_paren
    while i < len(code):
        c = code[i]
        if c in "\"'`":
            q = c; i += 1
            while i < len(code) and code[i] != q:
                i += 2 if code[i] == "\\" and q != "`" else 1
        elif c == "(":
            depth += 1
        elif c == ")":
            depth -= 1
            if depth == 0:
                return code[open_paren + 1: i]
        i += 1
    return code[open_paren + 1:]


def lands_outside(pkg_dir, rel):
    """Does rel, taken from the package directory, land on the repository
    root or outside cmd/ and internal/ (or outside the repository)?"""
    p = os.path.normpath(os.path.join(pkg_dir, rel))
    if p == "." or p.startswith(".."):
        return True
    return p.split(os.sep)[0] not in TOPS


def outside_path(pkg_dir, text):
    """The first outside path written in text (writer arguments skipped),
    as a short quote, or None."""
    skip = []
    for m in WRITERS.finditer(text):
        skip.append((m.end(), m.end() + len(args(text, m.end() - 1))))
    inside = lambda pos: any(a <= pos < b for a, b in skip)
    for m in JOIN.finditer(text):
        if inside(m.start()):
            continue
        parts = []
        for a in args(text, m.end() - 1).split(","):
            lit = re.fullmatch(r'\s*(?:"([^"]*)"|`([^`]*)`)\s*', a)
            if not lit:
                break
            parts.append(lit.group(1) if lit.group(1) is not None else lit.group(2))
        climb = [p for p in parts if p != "."]
        if climb and climb[0].startswith("..") and lands_outside(pkg_dir, os.path.join(*climb)):
            return f'{m.group(1)}({", ".join(repr(p) for p in parts)})'
    for m in DOTS.finditer(text):
        if inside(m.start()):
            continue
        if lands_outside(pkg_dir, "/".join([".."] * m.group(0).count('".."'))):
            return m.group(0)
    for m in LIT.finditer(text):
        if inside(m.start()):
            continue
        p = m.group(1) if m.group(1) is not None else m.group(2)
        if lands_outside(pkg_dir, p):
            return m.group(0)
    return None


def own_reach(body):
    """Why this function body reaches out on its own (go list, go.mod), or None."""
    for m in GO_LIST.finditer(body):
        targets = [t for t in re.findall(r'"([^"]*)"', m.group(1)) if not t.startswith("-") and "{{" not in t]
        if not targets or any(t != "." for t in targets):
            return "go list of another package"
    if '"go.mod"' in body and re.search(r"\b(os\.Stat|os\.Getwd|filepath\.Dir)\b", body):
        return "walks up to go.mod"
    return None


CALL = re.compile(r"(?<![\w])([A-Za-z_]\w*)\s*\(")   # name( and .name(
IDENT = re.compile(r"(?<![\w.])([A-Za-z_]\w*)\b(?!\s*:?=[^=])")   # a name used, not assigned to


def package_paths(pkg_dir, decls):
    """{name: path} for package-level var / const whose value holds an
    outside path."""
    out = {}
    for line in decls.splitlines():
        if ".." not in line:
            continue
        m = re.match(r"\s*(?:(?:var|const)\s+)?([A-Za-z_]\w*)(?:\s+[\w.\[\]*]+)?\s*=\s*(.+)$", line)
        p = m and outside_path(pkg_dir, m.group(2))
        if p:
            out[m.group(1)] = p
    return out


def closure(callers, seed):
    """Grow {name: why} from seed along callers ({callee: {caller names}}):
    a function that calls a member joins, with the member named in why."""
    have, todo = dict(seed), list(seed)
    while todo:
        h = todo.pop()
        for c in callers.get(h, ()):
            if c not in have:
                have[c] = f"via {h}: {have[h]}" if not have[h].startswith("via ") else f"via {h}: {have[h].split(': ', 1)[1]}"
                todo.append(c)
    return have


def judge(pkg_dir, files):
    """(reaching: {name: why}, offences: [str]) for one package."""
    fns, decls = [], []   # fns: (file, name, body, src)
    for path, src in files:
        f, d = split(strip_comments(src))
        decls.append(d)
        fns += [(path, n, b, src) for n, b in f]
    fns = [x for x in fns if f"{x[0]} {x[1]}" not in ALLOW]
    pvars = package_paths(pkg_dir, "\n".join(decls))
    names = {name for _, name, _, _ in fns}
    callers = {}
    for _, name, body, _ in fns:
        for c in set(CALL.findall(body)) & names - {name}:
            callers.setdefault(c, set()).add(name)
    carry = {}
    for _, name, body, _ in fns:
        p = outside_path(pkg_dir, body)
        if not p and pvars:
            used = set(IDENT.findall(body)) & set(pvars)
            p = next((f"{v} = {pvars[v]}" for v in sorted(used)), None)
        if p:
            carry.setdefault(name, p)
    carry = closure(callers, carry)
    reads = closure(callers, {name: "reads" for _, name, body, _ in fns if READERS.search(body)})
    reach = {}
    for _, name, body, _ in fns:
        why = own_reach(body)
        if why:
            reach.setdefault(name, why)
        elif name in carry and name in reads:
            reach.setdefault(name, carry[name])
    reach = closure(callers, reach)
    bad = []
    for path, name, _, src in fns:
        if not TEST.match(name) or name == "TestMain":
            continue
        if name in reach and not name.startswith(PREFIX):
            bad.append(f"{path}: {name} reaches outside its package ({reach[name]}): "
                       f"name it {PREFIX}{name[len('Test'):].lstrip('_')} so job repo-wide runs it on every PR "
                       f"(or, if the lint is wrong, add \"{path} {name}\" to ALLOW in .github/ci/repo-wide.py with the reason)")
        if name.startswith(PREFIX) and constrained(path, src):
            bad.append(f"{path}: {name} is in a file plain `go test` on Linux leaves out (build tag or GOOS/GOARCH "
                       "suffix): job repo-wide would never run it — move it to a file without one")
    return {n: reach[n] for n in reach}, bad


def constrained(path, src):
    """Is this file left out of a plain `go test` on linux/arm64 or amd64?"""
    base = os.path.basename(path)[: -len("_test.go")]
    parts = base.split("_")
    if parts[-1] in GOOS and parts[-1] != "linux":
        return True
    if parts[-1] in GOARCH and parts[-1] not in ("arm64", "amd64"):
        return True
    if len(parts) > 1 and parts[-2] in GOOS and parts[-2] != "linux" and parts[-1] in GOARCH:
        return True
    head = src.split("\npackage ", 1)[0]
    return bool(re.search(r"^//(go:build|\s*\+build)\s", head, re.M))


def packages(root):
    """{pkg dir relative to root: [(file, src)]} for every _test.go under
    cmd/ and internal/ (testdata and node_modules skipped)."""
    out = {}
    for top in TOPS:
        for d, subs, files in os.walk(os.path.join(root, top)):
            subs[:] = sorted(s for s in subs if s not in ("testdata", "node_modules", "vendor"))
            for f in sorted(files):
                if f.endswith("_test.go"):
                    p = os.path.join(d, f)
                    with open(p, encoding="utf-8") as fh:
                        out.setdefault(os.path.relpath(d, root), []).append((os.path.relpath(p, root), fh.read()))
    return out


def check(root):
    bad = []
    for d, files in sorted(packages(root).items()):
        bad += judge(d, files)[1]
    for b in bad:
        print(b)
    print(f"repo-wide: {len(bad)} offence(s)" if bad else "repo-wide: no offence (every test the lint sees reaching outside its package is a TestRepo_ one)")
    return 1 if bad else 0


def pkgs(root):
    out = sorted(d for d, files in packages(root).items()
                 if any(re.search(rf"^func {PREFIX}\w*\(", s, re.M) for _, s in files))
    for d in out:
        print("./" + d)
    return 0 if out else 1


def reach_cmd(paths):
    by = {}
    for p in paths:
        with open(p, encoding="utf-8") as fh:
            by.setdefault(os.path.dirname(os.path.relpath(p, ROOT)), []).append((os.path.relpath(p, ROOT), fh.read()))
    rc = 0
    for d, files in sorted(by.items()):
        r, bad = judge(d, files)
        for name in sorted(r):
            print(f"{d} {name}")
        for b in bad:
            print("-- " + b); rc = 1
    return rc


def all_tops(root):
    return tuple(sorted(d for d in os.listdir(root) if os.path.isdir(os.path.join(root, d))
                        and d not in ("docs", "testdata", "node_modules", "vendor") and not d.startswith(".")))


def main(argv):
    global TOPS
    if len(argv) >= 4 and argv[1] == "check" and argv[2] == "--all":
        root = os.path.abspath(argv[3])
        TOPS = all_tops(root)
        return check(root)
    if len(argv) >= 2 and argv[1] in ("check", "pkgs"):
        root = os.path.abspath(argv[2]) if len(argv) > 2 else ROOT
        return check(root) if argv[1] == "check" else pkgs(root)
    if len(argv) >= 3 and argv[1] == "reach":
        return reach_cmd(argv[2:])
    print(__doc__, file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv))
