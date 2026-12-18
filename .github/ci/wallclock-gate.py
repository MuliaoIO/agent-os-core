#!/usr/bin/env python3
"""The wall-clock gate (MuliaoIO/agent-os#4436, under agent-os#3747): a Go
test line this change adds or changes must not decide red / green by how
fast the machine is. Run by ci.yml's lint job on every round; the ways to
wait instead are docs/testing.md.

  wallclock-gate.py check [--base <rev>] [--scanner <binary>] [--root <dir>]
      Scans the tree with Core's tools/wallclockscan, then:
      * red: a row of a red shape (RED below) on a line <base>..HEAD added
        or changed, not in the baseline;
      * red: a row of a red shape that is in neither the baseline nor this
        change's lines (a baseline line went away while the test line
        stayed);
      * red: a baseline line no row matches any more (the test line was
        fixed, moved or edited: delete the baseline line — after checking
        the change meant it to go);
      * red: a baseline line with no why (its fifth column empty): every
        line says why it may stay, in the file itself, so a PR round, a
        train round on the merge and anyone reading the file later all see
        the same reason (a reviewer checks the whys a
        change adds). Nothing is read from the PR: a train's body is
        train.sh's, and a push has none;
      * a ::warning:: only: a row of any other shape (not in RED) on a line
        this change adds or changes.
      <base> defaults to HEAD^1: a pull_request run checks out GitHub's
      merge commit, whose first parent is the base branch, so
      HEAD^1..HEAD is what the PR adds; a push to main
      gets the merge's own change. Exit 1 with one line per offence, 0
      when clean, 2 when it cannot tell (no base, the scan failed).
  wallclock-gate.py baseline [--write] [--scanner <binary>] [--root <dir>]
      Prints (--write: writes over the file) the baseline for the tree as it is (sorted), each line's why
      kept from the baseline file where the line was already there, empty
      where it is new (fill it in before pushing): after fixing lines a
      sweep PR writes this, and it is the old file minus those lines.

Scanner rows (see tools/wallclockscan's doc for the columns) that are
never findings, whatever the shape: inside a testing/synctest bubble
(fake time); a frozen injected clock; a duration that evaluates to >= 30 s (a hang bound: hang.Bound()
and hang.Full count as 60 s); a line that itself calls hang.*; a
time.Now().Add of a negative duration (a fixture in the past).

Which shapes are red and which are only hinted came from replaying the
scanner over the test lines main took in the two weeks before the gate
(agent-os#4436's body has the numbers per shape): red where nearly every hit was
a real race. A row is keyed by file, function, shape and its source text
(spaces squeezed), not by line number, so edits elsewhere in a file do
not move it out of the baseline.
"""
import collections
import os
import re
import subprocess
import sys

ROOT = os.path.abspath(os.path.join(os.path.dirname(__file__), "..", ".."))
BASELINE = ".github/ci/wallclock-baseline.tsv"
DOC = "docs/testing.md"
HEADER = ("# The wall-clock gate's baseline (.github/ci/wallclock-gate.py): rows of the red shapes the gate\n"
          "# lets stay. Tab-separated: file, function, shape, source text, why. It only shrinks: a #3747\n"
          "# sweep PR deletes the lines it fixed. A line added here needs its why filled in (the\n"
          "# reviewer checks it); a line with an empty why is red.\n")

# shape -> (what it is, what to write instead, the docs/testing.md section)
WAIT = "「等一件一定会来的事」"
TIME = "「要的是时间本身」"
SHAPES = {
    "after": ("a select that fails the test when time.After(N), N < 30 s, fires first",
              "waiting for something that will come: hang.After() + hang.Fatal(t, bound, …); "
              "the time itself under test: a testing/synctest bubble", WAIT),
    "after-window": ("a select on time.After(N) whose timeout branch goes on (a window or a poll tick)",
                     "nothing if it is a window that can only pass falsely (\"N ms in which X must not "
                     "happen\"); if it waits for something that will come: hang.After() + hang.Fatal", WAIT),
    "poll-loop": ("a hand-written poll loop with its own deadline under 30 s",
                  "hang.Until(t, every, \"what\", cond), or wait on the event's channel", WAIT),
    "poll-loop-open": ("a poll loop (for … time.Sleep) whose deadline the scan cannot read",
                       "hang.Until(t, every, \"what\", cond); a loop with no deadline at all is only slow to "
                       "report a hang", WAIT),
    "sleep": ("time.Sleep, then a check that something happened meanwhile",
              "wait for the event itself (a channel, a gate, hang.Until); "
              "the sleep is the timing under test: a testing/synctest bubble", WAIT),
    "ctx-timeout": ("context.WithTimeout under 60 s",
                    "a bound on something that will come: context.WithTimeout(…, hang.Bound()), "
                    "and hang.Fatal when it runs out; a product deadline under test: a testing/synctest bubble", WAIT),
    "dial-timeout": ("net.DialTimeout / agentaddr.DialUnix under 30 s",
                     "net.DialTimeout(…, hang.Bound()) / agentaddr.DialUnix(path, hang.Bound()): a dial of a listening socket connects at once, "
                     "and a short one times out only when the process stalls; through agentclient: "
                     "agentclient.WithDialTimeout(ctx, hang.Bound())", WAIT),
    "deadline": ("a short SetDeadline / context.WithDeadline",
                 "time.Now().Add(hang.Bound()) and hang.Fatal on a timeout; "
                 "a deadline under test: a testing/synctest bubble", WAIT),
    "now+d": ("time.Now().Add(N) with N < 30 s",
              "a bound: time.Now().Add(hang.Bound()); a deadline under test: a testing/synctest bubble "
              "or an injected clock", TIME),
    "elapsed": ("time.Since / time.Until against the wall clock",
                "assert on order or state instead of duration; \"returned at once\": "
                "synctest.Wait() in a bubble, then time.Since(start) == 0", TIME),
    "timer": ("a real time.NewTimer / NewTicker / AfterFunc",
              "a testing/synctest bubble, or a channel the test closes", TIME),
    "dur-var": ("a variable named like a wait / budget set to under 30 s",
                "hang.Bound() for a bound; a product budget under test: a testing/synctest bubble", WAIT),
    "dur-field": ("a field / key named like a timeout / budget set to under 30 s",
                  "if it bounds a wait for something that will come: hang.Bound(); "
                  "if it is the product's parameter under test: a testing/synctest bubble", TIME),
    "dur-arg": ("a short duration handed to a wait-like helper",
                "hang.Bound(), or make the helper a hang.Until", WAIT),
    "wait-helper": ("a call to a helper named like a wait",
                    "make sure the helper waits with hang (hang.Until / hang.After) or on an event, "
                    "not a short timeout of its own", WAIT),
    "socket-wait": ("a socket file seen as \"ready\" (os.Stat in a loop)",
                    "wait until a dial succeeds (hang.Until around the dial): "
                    "the file exists at bind, before listen", WAIT),
    "fixed-future": ("a date written into the test",
                     "an injected clock or time.Now().Add(…)", "「钟和日期」"),
    "hang-alias": ("hang imported under another name (or with a dot)",
                   "import it as hang: the scan and this gate know the bounded waits by that name", WAIT),
    "frozen-clock": ("a frozen injected clock",
                     "fine for pure logic; follow the real clock if it ever sets a socket / context deadline",
                     "「钟和日期」"),
}


def shape(row):
    """The gate's shape for a scanner row: the scanner's pattern, split where
    the replay showed one half nearly always a race and the other not."""
    p = row["pattern"]
    if p == "after":
        return "after" if "on-timeout=fail" in row["hint"] else "after-window"
    if p == "poll-loop":
        d = dur(row)
        return "poll-loop" if d is not None and 0 <= d < 30000 else "poll-loop-open"
    return p


# Red: a hit on a changed line fails the round. The rest: a ::warning:: only.
# Replay (#4436): after 58 of 59 hits a race, poll-loop 20 of 20; every
# other shape had a fifth or more of its hits wrongly accused. dial-timeout
# (#4547): every hit in the tree a race (12-15: two CI reds, 1 s dials of a
# listening socket), none a dial meant to time out. hang-alias: not a race
# itself, but the waits on its lines would go unrecognised (the scan and
# the "calls hang.*" rule know hang by its name), so it is held as one.
RED = {"after", "poll-loop", "dial-timeout", "hang-alias"}


def dur(row):
    try:
        return float(row["dur_ms"])
    except ValueError:
        return None


def code_part(line):
    """The line without a trailing // comment (a // inside a string stays)."""
    quote, i = None, 0
    while i < len(line):
        c = line[i]
        if quote:
            if c == "\\" and quote != "`":
                i += 1
            elif c == quote:
                quote = None
        elif c in "\"'`":
            quote = c
        elif line.startswith("//", i):
            return line[:i]
        i += 1
    return line


def exempt(row):
    """Why a scanner row is not a finding at all ('' when it is one)."""
    if row["bubble"] == "1":
        return "bubble"
    if row["pattern"] == "frozen-clock":
        return "frozen"  # an injected clock that does not move: not the wall clock
    if "hang." in code_part(row["snippet"]):
        return "hang"
    d = dur(row)
    if d is None or d in (-1, -2):  # unknown / none
        return ""
    if d >= 30000:
        return ">=30s"
    if d < 0 and row["pattern"] == "now+d":
        return "past"
    return ""


def key(row):
    return "\t".join([row["file"], row["func"], row["pattern"], " ".join(row["snippet"].split())])


def scan(root, scanner):
    cmd = scanner.split() if scanner else ["go", "run", "github.com/MuliaoIO/agent-os-core/tools/wallclockscan"]
    p = subprocess.run(cmd, cwd=root, capture_output=True, text=True)
    if p.returncode != 0:
        sys.stderr.write(p.stderr)
        cannot_tell(f"the scan failed ({' '.join(cmd)}, exit {p.returncode})")
    lines = [l for l in p.stdout.splitlines() if l and not l.startswith("#")]
    if len(lines) < 2:
        cannot_tell(f"the scan found no row at all ({' '.join(cmd)}): not a tree this gate can judge")
    head = lines[0].split("\t")
    rows = []
    for l in lines[1:]:
        f = l.split("\t")
        f += [""] * (len(head) - len(f))
        rows.append(dict(zip(head, f)))
    return rows


def cannot_tell(why):
    print(f"wallclock-gate: {why}")
    sys.exit(2)


def git(root, *args):
    return subprocess.run(["git", "-C", root, *args], capture_output=True, text=True)


def changed_lines(root, base):
    """{file: set(line)} of the lines HEAD has that <base> did not (added or changed)."""
    # --relative: paths from root, and nothing outside it, as the scanner
    # names the files
    # the files the scanner reads: tests, and the test helpers (internal/testutil, testkit)
    p = git(root, "diff", "-U0", "--no-renames", "--relative", base, "HEAD", "--", "*_test.go", "internal/testutil", "testkit")
    if p.returncode != 0:
        cannot_tell(f"git diff {base} HEAD failed: {p.stderr.strip()}")
    out, cur = collections.defaultdict(set), None
    for l in p.stdout.splitlines():
        if l.startswith("+++ "):
            cur = l[6:] if l.startswith("+++ b/") else None
        elif l.startswith("@@") and cur:
            m = re.search(r"\+(\d+)(?:,(\d+))?", l)
            s, n = int(m.group(1)), int(m.group(2) if m.group(2) is not None else 1)
            out[cur].update(range(s, s + n))
    return out


def baseline_lines(text):
    """[(key, why)] of a baseline file: key = the first four columns, why = the fifth."""
    out = []
    for l in text.splitlines():
        if not l or l.startswith("#"):
            continue
        cols = l.split("\t", 4)
        cols += [""] * (5 - len(cols))
        out.append(("\t".join(cols[:4]), cols[4].strip()))
    return out


def baseline_rows(rows, old):
    """The baseline for these scanner rows, each key's why taken (in order)
    from the old file's lines with that key, empty for one it lacks."""
    whys = collections.defaultdict(list)
    for k, why in old:
        whys[k].append(why)
    out = []
    for k in sorted(key(r) for r in rows if shape(r) in RED and not exempt(r)):
        out.append(k + "\t" + (whys[k].pop(0) if whys[k] else ""))
    return out


def explain(row):
    sh = shape(row)
    what, instead, sec = SHAPES.get(sh, ("?", "?", WAIT))
    verb = "decides" if sh in RED else "may decide"
    return (f"{row['file']}:{row['line']}: {sh} — {what} (`{row['snippet'].strip()}`) "
            f"{verb} red / green by how fast the machine is. Instead: {instead}. "
            f"See {DOC} {sec}.")


def annotate(level, row, msg):
    if os.environ.get("GITHUB_ACTIONS"):
        print(f"::{level} file={row['file']},line={row['line']}::{msg}")


def check(root, base, scanner):
    if git(root, "rev-parse", "-q", "--verify", f"{base}^{{commit}}").returncode != 0:
        print(f"wallclock-gate: no base {base} (checkout needs fetch-depth >= 2)")
        return 2
    rows = scan(root, scanner)
    changed = changed_lines(root, base)
    bpath = os.path.join(root, BASELINE)
    lines = baseline_lines(open(bpath, encoding="utf-8").read()) if os.path.exists(bpath) else []
    base_now = collections.Counter(k for k, _ in lines)

    offences = []
    on_change = lambda r: int(r["line"]) in changed.get(r["file"], ())
    red = collections.defaultdict(list)
    for r in rows:
        if exempt(r):
            continue
        if shape(r) in RED:
            red[key(r)].append(r)
        elif on_change(r):
            msg = explain(r) + " (a hint: this shape is not a gate yet)"
            print("hint: " + msg)
            annotate("warning", r, msg)
    for k, rs in sorted(red.items()):
        extra = len(rs) - base_now.get(k, 0)
        if extra <= 0:
            continue
        mine = [r for r in rs if on_change(r)]
        for r in mine[:extra]:
            msg = explain(r)
            offences.append(msg)
            annotate("error", r, msg)
        for r in [r for r in rs if not on_change(r)][: max(0, extra - len(mine))]:
            offences.append(f"{r['file']}:{r['line']}: {shape(r)} `{r['snippet'].strip()}` is in the tree but not "
                            f"in {BASELINE}, and this change did not touch the line. One of: a baseline line was "
                            f"deleted while the test line stayed (put it back, or fix the line); the function or "
                            f"file was renamed (write the baseline again with `python3 .github/ci/{os.path.basename(__file__)} "
                            f"baseline --write`, which keeps the whys of the lines it had, and write the why in the new line's fifth column); a constant "
                            f"or helper the line reads changed (fix the line, or the same).")
    for k, n in sorted(base_now.items()):
        gone = n - len(red.get(k, ()))
        for _ in range(max(0, gone)):
            f, fn, pat, snip = (k.split("\t") + ["", "", "", ""])[:4]
            offences.append(f"{BASELINE}: `{k.replace(chr(9), ' | ')}` matches no line any more: delete it "
                            f"(first check that {f} {fn} lost that line on purpose — a fix, not code gone "
                            f"missing). The baseline only shrinks.")

    for k, why in lines:
        if not why:
            offences.append(f"{BASELINE}: `{k.replace(chr(9), ' | ')}` has no why: a line stays in the baseline "
                            f"only with a reason. Write it in that line's fifth column (after a tab), e.g. why the "
                            f"line is not a race, or which #3747 issue clears it; a reviewer "
                            f"checks it.")

    for o in offences:
        print(o)
    if offences:
        print(f"wallclock-gate: {len(offences)} offence(s). The ways to wait: {DOC}.")
        return 1
    print(f"wallclock-gate: clean ({sum(len(v) for v in red.values())} rows of the red shapes, "
          f"{sum(base_now.values())} in the baseline)")
    return 0


def main(argv):
    if not argv or argv[0] not in ("check", "baseline"):
        print(__doc__)
        return 2
    opts = {"--base": "HEAD^1", "--scanner": "", "--root": ROOT}
    rest = argv[1:]
    write = argv[0] == "baseline" and "--write" in rest
    rest = [a for a in rest if not (write and a == "--write")]
    while rest:
        if rest[0] not in opts or len(rest) < 2:
            print(f"wallclock-gate: unknown argument {rest[0]}")
            return 2
        opts[rest[0]] = rest[1]
        rest = rest[2:]
    if argv[0] == "baseline":
        bpath = os.path.join(opts["--root"], BASELINE)
        old = baseline_lines(open(bpath, encoding="utf-8").read()) if os.path.exists(bpath) else []
        text = HEADER + "\n".join(baseline_rows(scan(opts["--root"], opts["--scanner"]), old)) + "\n"
        if write:
            with open(bpath, "w", encoding="utf-8") as f:
                f.write(text)
        else:
            sys.stdout.write(text)
        return 0
    return check(opts["--root"], opts["--base"], opts["--scanner"])


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
