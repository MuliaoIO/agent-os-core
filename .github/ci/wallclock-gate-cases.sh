#!/usr/bin/env bash
# Cases for wallclock-gate.py (ci.yml's lint job runs this, after building
# tools/wallclockscan). Usage: wallclock-gate-cases.sh <scanner binary>.
# A few seconds: the real tree, then a throwaway git repo per case with one
# test package, a base commit and a head commit.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
G="$here/wallclock-gate.py"
root=$(cd "$here/../.." && pwd)
S=${1:?usage: wallclock-gate-cases.sh <wallclockscan binary>}
pass=0 fail=0
ok() {   # ok <name> <want> <got>
  if [ "$2" = "$3" ]; then pass=$((pass + 1)); echo "  ✔ $1"
  else fail=$((fail + 1)); echo "  ✖ $1: want [$2], got [$3]"; fi
}
t=$(mktemp -d); trap 'rm -rf "$t"' EXIT

echo "the real tree:"
ok "the baseline matches the tree (check against HEAD itself)" 0 \
  "$(python3 "$G" check --base HEAD --scanner "$S" >/dev/null 2>&1; echo $?)"
ok "the baseline is what \`baseline\` prints" yes \
  "$(diff -q <(python3 "$G" baseline --scanner "$S") "$root/.github/ci/wallclock-baseline.tsv" >/dev/null && echo yes)"

# Every case tree also holds internal/p/z_test.go with one hint-shape row:
# a scan with no row at all is "cannot tell" (exit 2), never clean.
extra() { printf 'package p\n\nfunc took() bool { return time.Since(t0) > 0 }\n' >"$1/internal/p/z_test.go"; }

# why <baseline file> [text]: fills every empty why (fifth column).
why() {
  python3 - "$1" "${2:-seeded by the case}" <<'PY'
import sys
p, w = sys.argv[1], sys.argv[2]
out = []
for l in open(p, encoding="utf-8").read().splitlines():
    c = l.split("\t")
    if not l.startswith("#") and len(c) == 5 and not c[4].strip():
        c[4] = w
    out.append("\t".join(c))
open(p, "w", encoding="utf-8").write("\n".join(out) + "\n")
PY
}

# repo_of <go file body at base>: a git repo with internal/p/x_test.go
# holding it, committed; the baseline is what the gate writes for it, each
# line with a why (committed too). Prints the repo's path.
repo_of() {
  local r
  r=$(mktemp -d "$t/case.XXXXXX")
  mkdir -p "$r/internal/p" "$r/.github/ci"
  printf 'package p\n\n%s\n' "$1" >"$r/internal/p/x_test.go"
  extra "$r"
  python3 "$G" baseline --write --scanner "$S" --root "$r" && why "$r/.github/ci/wallclock-baseline.tsv"
  git -C "$r" init -q && git -C "$r" add -A && git -C "$r" -c user.name=c -c user.email=c@c commit -qm base
  echo "$r"
}
head_with() {   # head_with <repo> <new go file body>: commit it as HEAD
  printf 'package p\n\n%s\n' "$2" >"$1/internal/p/x_test.go"
  git -C "$1" add -A && git -C "$1" -c user.name=c -c user.email=c@c commit -qm head
}
gate() { python3 "$G" check --scanner "$S" --root "$1"; }   # base HEAD^1
rc() { gate "$1" >/dev/null 2>&1; echo $?; }
gate_out() { gate "$1" || true; }   # its output, whatever its exit (pipefail)
# says <regex>: stdin has a matching line. Reads it all first: a grep -q
# that quits early would SIGPIPE the gate, and pipefail turns that red.
says() { local o; o=$(cat); grep -q -- "$1" <<<"$o"; }

OLD='func TestOld(t *testing.T) {
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("no")
	}
}'
WITH_NEW="$OLD"'
func TestNew(t *testing.T) {
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("no")
	}
}'

echo "a new line of a red shape:"
r=$(repo_of "$OLD"); head_with "$r" "$WITH_NEW"
ok "red" 1 "$(rc "$r")"
out=$(gate "$r")
ok "… names the line and the shape" yes "$(grep -q '^internal/p/x_test.go:13: after — ' <<<"$out" && echo yes)"
ok "… says what to write instead" yes "$(grep -q 'hang.After() + hang.Fatal' <<<"$out" && echo yes)"
ok "… points at the doc section" yes "$(grep -q 'See docs/testing.md 「等一件一定会来的事」' <<<"$out" && echo yes)"
ok "… and does not blame the old line" no "$(grep -q 'x_test.go:6:' <<<"$out" && echo yes || echo no)"
for shape in 'timeout := time.After(2 * time.Second); for { select { case <-ch: return; case <-timeout: t.Fatal("no") } }' \
  'select { case <-ch: case <-time.After(d): t.Errorf("no") }' \
  'deadline := time.Now().Add(5 * time.Second); for time.Now().Before(deadline) { time.Sleep(10 * time.Millisecond) }' \
  'start := time.Now(); for !done() { if time.Since(start) > 2*time.Second { t.Fatal(1) }; time.Sleep(time.Millisecond) }' \
  'select { case <-ch: case <-time.After(2 * time.Second): // not hang.Bound, short on purpose
	t.Fatal("no") }' \
  'conn, err := net.DialTimeout("unix", sock, time.Second); _, _ = conn, err' \
  'conn, err := net.DialTimeout("unix", sock, d); _, _ = conn, err' \
  'conn, err := agentaddr.DialUnix(sock, 2*time.Second); _, _ = conn, err'; do
  r=$(repo_of "$OLD"); head_with "$r" "$OLD
func TestNew(t *testing.T) { $shape }"
  ok "red: $shape" 1 "$(rc "$r")"
done

echo "not a finding on a new line:"
for shape in 'select { case <-time.After(hang.Bound()): }' 'bound := hang.Bound(); select { case <-time.After(bound): }' \
  'select { case <-time.After(time.Minute): }' 'select { case <-hang.After(): }' \
  'conn, err := net.DialTimeout("unix", sock, hang.Bound()); _, _ = conn, err' \
  'conn, err := agentaddr.DialUnix(sock, hang.Bound()); _, _ = conn, err' \
  'synctest.Test(t, func(t *testing.T) { select { case <-ch: case <-time.After(5 * time.Second): t.Fatal(1) } })' \
  'const hang = 30 * time.Second; deadline := time.Now().Add(hang); for time.Now().Before(deadline) { time.Sleep(time.Millisecond) }'; do
  r=$(repo_of "$OLD"); head_with "$r" "$OLD
func TestNew(t *testing.T) { $shape }"
  ok "clean: $shape" 0 "$(rc "$r")"
done

echo "a helper used only inside synctest bubbles is in the bubble too:"
HELPER='func next(t *testing.T, ch chan int) {
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("no")
	}
}'
r=$(repo_of "$OLD"); head_with "$r" "$OLD
$HELPER
func TestNew(t *testing.T) { synctest.Test(t, func(t *testing.T) { next(t, nil) }) }"
ok "called only from a bubble: clean" 0 "$(rc "$r")"
r=$(repo_of "$OLD"); head_with "$r" "$OLD
$HELPER
func inner(t *testing.T) { next(t, nil) }
func TestNew(t *testing.T) { synctest.Test(t, func(t *testing.T) { inner(t) }) }"
ok "called from a function itself only called from a bubble: clean" 0 "$(rc "$r")"
r=$(repo_of "$OLD"); head_with "$r" "$OLD
$HELPER
func TestNew(t *testing.T) { synctest.Test(t, func(t *testing.T) { next(t, nil) }); next(t, nil) }"
ok "called from a bubble and from outside: red" 1 "$(rc "$r")"
r=$(repo_of "$OLD"); printf 'package p\n\nfunc TestElsewhere(t *testing.T) { next(t, nil) }\n' >"$r/internal/p/w_test.go"
head_with "$r" "$OLD
$HELPER
func TestNew(t *testing.T) { synctest.Test(t, func(t *testing.T) { next(t, nil) }) }"
ok "only in bubbles in its own file, called outside one in another file of the package: red" 1 "$(rc "$r")"
r=$(repo_of "$OLD"); printf 'package p\n\nfunc TestElsewhere(t *testing.T) { synctest.Test(t, func(t *testing.T) { next(t, nil) }) }\nfunc other(x struct{ next int }) int { return x.next }\n' >"$r/internal/p/w_test.go"
head_with "$r" "$OLD
$HELPER
func TestNew(t *testing.T) { synctest.Test(t, func(t *testing.T) { next(t, nil) }) }"
ok "in bubbles in two files (a field of the same name is no use): clean" 0 "$(rc "$r")"
r=$(repo_of "$OLD"); head_with "$r" "$OLD
${HELPER/func next(/func Next(}
func TestNew(t *testing.T) { synctest.Test(t, func(t *testing.T) { Next(t, nil) }) }"
ok "an exported helper (another package may call it outside a bubble): red" 1 "$(rc "$r")"

echo "hint shapes on a new line (a warning, not red):"
for shape in 'start := time.Now(); f(); if time.Since(start) > time.Second { t.Fatal(1) }' \
  'time.Sleep(200 * time.Millisecond)' \
  'for !done() { time.Sleep(10 * time.Millisecond) }' \
  'ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second); defer cancel(); _ = ctx' \
  'conn.SetReadDeadline(time.Now().Add(2 * time.Second))' \
  'select { case <-ch: t.Fatal("early"); case <-time.After(200 * time.Millisecond): }' \
  'waitFor(t, 2*time.Second, cond)'; do
  r=$(repo_of "$OLD"); head_with "$r" "$OLD
func TestNew(t *testing.T) { $shape }"
  ok "clean: $shape" 0 "$(rc "$r")"
  ok "… with a hint line" yes "$(gate_out "$r" | says '^hint: internal/p/x_test.go:10: .* may decide red / green' && echo yes)"
done

echo "lines the change did not make:"
STALE='func TestStale(t *testing.T) {
	start := time.Now()
	waitFor(t, func() bool { return true })
	if time.Since(start) > time.Second {
		t.Fatal("slow")
	}
}'
r=$(repo_of "$OLD
$STALE"); head_with "$r" "$OLD
${STALE/return true/return ok()}"
ok "changing old lines of hint shapes (not in the baseline) is clean" 0 "$(rc "$r")"
r=$(repo_of "$OLD"); head_with "$r" "// a comment above
func helper() {}

$OLD"
ok "moving a baseline line (lines added above it) is clean" 0 "$(rc "$r")"

echo "the baseline:"
FIXED='func TestOld(t *testing.T) {
	bound := hang.Bound()
	select {
	case <-ch:
	case <-hang.After():
		hang.Fatal(t, bound, "no")
	}
}'
r=$(repo_of "$OLD"); head_with "$r" "$FIXED"
ok "fixing a baseline line without deleting it is red" 1 "$(rc "$r")"
ok "… and says to delete it" yes "$(gate_out "$r" | says 'wallclock-baseline.tsv: .*matches no line any more: delete it' && echo yes)"
r=$(repo_of "$OLD"); printf 'package p\n\n%s\n' "$FIXED" >"$r/internal/p/x_test.go"
grep '^#' "$r/.github/ci/wallclock-baseline.tsv" >"$r/b" && mv "$r/b" "$r/.github/ci/wallclock-baseline.tsv"
git -C "$r" add -A && git -C "$r" -c user.name=c -c user.email=c@c commit -qm head
ok "fixing it and deleting the baseline line is clean" 0 "$(rc "$r")"
r=$(repo_of "$OLD")
grep '^#' "$r/.github/ci/wallclock-baseline.tsv" >"$r/b" && mv "$r/b" "$r/.github/ci/wallclock-baseline.tsv"
git -C "$r" add -A && git -C "$r" -c user.name=c -c user.email=c@c commit -qm head
ok "deleting a baseline line while the test line stays is red" 1 "$(rc "$r")"
r=$(repo_of "$OLD"); head_with "$r" "${OLD/5 \* time.Second/3 * time.Second}"
ok "editing a baseline line (5 s → 3 s) is red: a changed line" 1 "$(rc "$r")"

echo "adding to the baseline (the why is in the file, nothing is read from the PR):"
add_line() {   # a repo whose HEAD adds TestNew's line to the code and to the baseline
  r=$(repo_of "$OLD"); printf 'package p\n\n%s\n' "$WITH_NEW" >"$r/internal/p/x_test.go"
  python3 "$G" baseline --write --scanner "$S" --root "$r"
}
add_line
ok "\`baseline --write\` keeps the old line's why, leaves the new one's empty" "|seeded by the case|" \
  "$(grep -v '^#' "$r/.github/ci/wallclock-baseline.tsv" | cut -f5 | tr '\n' '|')"
git -C "$r" add -A && git -C "$r" -c user.name=c -c user.email=c@c commit -qm head
ok "a line added without a why: red" 1 "$(rc "$r")"
ok "… and says which file and which column" yes \
  "$(gate_out "$r" | says "wallclock-baseline.tsv: .*TestNew.* has no why.*fifth column" && echo yes)"
why "$r/.github/ci/wallclock-baseline.tsv" "   " && git -C "$r" -c user.name=c -c user.email=c@c commit -qam blanks
ok "… a why of blanks is no why" 1 "$(rc "$r")"
add_line; why "$r/.github/ci/wallclock-baseline.tsv" "a lower bound, cannot go red on a slow host"
git -C "$r" add -A && git -C "$r" -c user.name=c -c user.email=c@c commit -qm head
ok "a line added with its why: clean" 0 "$(rc "$r")"
ok "… whatever the event and with no PR body (a train, a push)" 0 \
  "$(EVENT=pull_request PR_BODY= PR_NUMBER=1 GITHUB_TOKEN= python3 "$G" check --scanner "$S" --root "$r" >/dev/null 2>&1; echo $?)"
r=$(repo_of "$OLD")
python3 - "$r/.github/ci/wallclock-baseline.tsv" <<'PY'
import sys
p = sys.argv[1]; t = open(p, encoding="utf-8").read()
assert "\tseeded by the case\n" in t
open(p, "w", encoding="utf-8").write(t.replace("\tseeded by the case\n", "\t\n"))
PY
git -C "$r" -c user.name=c -c user.email=c@c commit -qam "drop a why"
ok "emptying an old line's why: red (every line keeps one)" 1 "$(rc "$r")"

echo "the merged tree (a PR round checks out the merge into main):"
# main had the line before the gate; the PR, branched then, fixes it; main
# then takes the gate's baseline with that line. The PR's own head against
# its old base is clean (no baseline anywhere); the merge commit is what CI
# judges, and there the baseline line is stale: red on the PR round, not
# after landing.
r=$(mktemp -d "$t/case.XXXXXX"); mkdir -p "$r/internal/p" "$r/.github/ci"
printf 'package p\n\n%s\n' "$OLD" >"$r/internal/p/x_test.go"
extra "$r"
gc() { git -C "$r" -c user.name=c -c user.email=c@c "$@"; }
git -C "$r" init -q -b main && git -C "$r" add -A && gc commit -qm m0
git -C "$r" checkout -q -b pr && printf 'package p\n\n%s\n' "$FIXED" >"$r/internal/p/x_test.go" && gc commit -qam fix
git -C "$r" checkout -q main
python3 "$G" baseline --write --scanner "$S" --root "$r" && why "$r/.github/ci/wallclock-baseline.tsv" && git -C "$r" add -A && gc commit -qm gate
git -C "$r" checkout -q pr
ok "the PR's head against its old base: clean" 0 "$(rc "$r")"
git -C "$r" checkout -q main && gc merge -q --no-ff -m merge pr
ok "the merge into main (HEAD^1 = main): red, the baseline line is stale" 1 "$(rc "$r")"
ok "… and says to delete it" yes "$(gate_out "$r" | says 'matches no line any more: delete it' && echo yes)"
# A train: train/* off main merging two PRs, judged on its merge into main
# (HEAD^1 = main). One PR adds a red line with its baseline line and why,
# the other a hint shape. The same verdict as each PR's own round, with no
# PR body anywhere.
r=$(repo_of "$OLD"); gc() { git -C "$r" -c user.name=c -c user.email=c@c "$@"; }
git -C "$r" branch -q -M main
git -C "$r" checkout -q -b a && printf 'package p\n\n%s\n' "$WITH_NEW" >"$r/internal/p/x_test.go" \
  && python3 "$G" baseline --write --scanner "$S" --root "$r" && why "$r/.github/ci/wallclock-baseline.tsv" "a's reason" && gc commit -qam a
ok "PR a's own round (its merge into main): clean" 0 "$(gc checkout -q -b a-merge main && gc merge -q --no-ff -m m a && rc "$r")"
gc checkout -q main && gc checkout -q -b b && printf 'package p\n\nfunc slow() { time.Sleep(time.Second) }\n' >"$r/internal/p/y_test.go" && gc add -A && gc commit -qm b
gc checkout -q -b train/x main && gc merge -q --no-ff -m a a && gc merge -q --no-ff -m b b
gc checkout -q -b train-merge main && gc merge -q --no-ff -m train train/x
ok "the train's merge into main, no PR body: clean, as on a's round" 0 "$(rc "$r")"
ok "… and the hint of b's line is there too" yes "$(gate_out "$r" | says '^hint: internal/p/y_test.go:3: sleep' && echo yes)"

echo "cannot tell:"
r=$(repo_of "$OLD")
ok "no base commit: exit 2" 2 "$(rc "$r")"
ok "the scan prints no row at all: exit 2" 2 \
  "$(python3 "$G" check --base HEAD --scanner "printf file\tline\n" --root "$r" >/dev/null 2>&1; echo $?)"

echo "the doc sections the messages point at:"
ok "every section a message names is a heading in docs/testing.md" "" \
  "$(python3 - "$G" "$root/docs/testing.md" <<'PY'
import importlib.util, re, sys
spec = importlib.util.spec_from_file_location("g", sys.argv[1]); g = importlib.util.module_from_spec(spec); spec.loader.exec_module(g)
heads = [l[3:] for l in open(sys.argv[2], encoding="utf-8") if l.startswith("## ")]
for sec in sorted({v[2] for v in g.SHAPES.values()}):
    name = sec.strip("「」")
    if not any(h.startswith(name) for h in heads):
        print(sec)
PY
)"

echo "hang imported under another name (the waits are known by the name hang):"
for imp in 'h "github.com/MuliaoIO/agent-os-core/testkit/hang"' 'h "github.com/MuliaoIO/agent-os-core/internal/testutil/hang"' \
  '. "github.com/MuliaoIO/agent-os-core/testkit/hang"'; do
  r=$(repo_of "$OLD"); head_with "$r" "import $imp
$OLD"
  ok "red: import $imp" 1 "$(rc "$r")"
  ok "… names it hang-alias" yes "$(gate_out "$r" | says 'hang-alias' && echo yes || echo no)"
done
for imp in '"github.com/MuliaoIO/agent-os-core/testkit/hang"' 'hang "github.com/MuliaoIO/agent-os-core/testkit/hang"' \
  '"github.com/MuliaoIO/agent-os-core/internal/testutil/hang"'; do
  r=$(repo_of "$OLD"); head_with "$r" "import $imp
$OLD
func TestNew(t *testing.T) { select { case <-ch: case <-hang.After(): hang.Fatal(t, hang.Bound(), \"no\") } }"
  ok "clean: import $imp, then hang.After / hang.Fatal" 0 "$(rc "$r")"
done

echo "the test helpers' own files are scanned: internal/testutil and testkit, not a package's code:"
for dir in testkit/p internal/testutil/p internal/q; do
  r=$(repo_of "$OLD"); mkdir -p "$r/$dir"
  printf 'package p\n\nfunc wait(t *testing.T) {\n\tselect {\n\tcase <-ch:\n\tcase <-time.After(2 * time.Second):\n\t\tt.Fatal("no")\n\t}\n}\n' >"$r/$dir/w.go"
  git -C "$r" add -A && git -C "$r" -c user.name=c -c user.email=c@c commit -qm head
  case $dir in internal/q) want=0 ;; *) want=1 ;; esac
  ok "$dir/w.go (not a _test.go) with a red shape: exit $want" "$want" "$(rc "$r")"
done

echo "$pass passed, $fail failed"
[ "$fail" = 0 ]
