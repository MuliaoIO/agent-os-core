#!/usr/bin/env bash
# What a module of this repository builds in, tests included, on both
# systems: the standard library, the module itself and the extra prefixes
# given; and its go.mod requires no github.com/MuliaoIO module but a nested
# module of its own (Core's tests may use testkit, checklist §1.8): Core is
# the bottom, nothing of Agent OS sits under it. Run in the module's
# directory.
#
#   deps.sh golang.org/x/sys    # Core: the standard library, itself and x/sys
#   deps.sh                     # testkit: the standard library and itself
#
# Exit 1 with one ::error:: line per offence, 0 when there is none, 2 when it
# cannot tell (go list or go mod edit failed).
set -u
mod=$(go list -m -f '{{.Path}}') || exit 2
allowed=("$mod" "$mod/*")
for p in "$@"; do allowed+=("$p" "$p/*"); done

bad=0
for os in linux darwin; do
  deps=$(GOOS=$os go list -deps -test -f '{{if not .Standard}}{{.ImportPath}}{{end}}' ./... 2>/dev/null) || {
    # no package yet (a module that holds only its go.mod) is nothing to judge
    [ -z "$(go list ./... 2>/dev/null)" ] && continue
    echo "::error::GOOS=$os: go list -deps failed"; exit 2
  }
  # a test variant prints as "p [p.test]" or "p.test": its package
  for p in $(sed 's/ \[.*\]$//; s/\.test$//' <<<"$deps" | sort -u); do
    ok=0
    for a in "${allowed[@]}"; do
      # shellcheck disable=SC2053 # a is a glob on purpose
      [[ $p == $a ]] && { ok=1; break; }
    done
    if [ $ok = 0 ]; then
      echo "::error::GOOS=$os: $mod links $p — it may use only the standard library, itself${1:+ and $*}"
      bad=1
    fi
  done
done

reqs=$(go mod edit -json | python3 -c 'import json,sys; [print(r["Path"]) for r in json.load(sys.stdin).get("Require") or []]') || exit 2
for r in $reqs; do
  case "$r" in
    "$mod"/*) ;;
    github.com/MuliaoIO/*) echo "::error::go.mod requires $r — this module may require no github.com/MuliaoIO module but its own nested ones"; bad=1;;
  esac
done
exit $bad
