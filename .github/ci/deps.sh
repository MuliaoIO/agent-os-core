#!/usr/bin/env bash
# What a module of this repository builds in, tests included, on both
# systems: the standard library, the module itself and the extra prefixes
# given; and its go.mod requires no github.com/MuliaoIO module but one an
# extra prefix lies in. Core is the bottom, nothing of Agent OS sits under
# it, and it requires no testkit: testkit requires Core (its hang hands on
# Core's internal/testutil/hang), so the other way would be a cycle. Run in
# the module's directory.
#
#   deps.sh golang.org/x/sys    # Core: the standard library, itself and x/sys
#   deps.sh github.com/MuliaoIO/agent-os-core/internal/testutil/hang
#                               # testkit: the standard library, itself and Core's hang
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
    github.com/MuliaoIO/*)
      ok=0
      for p in "$@"; do
        case "$p" in "$r"/*) ok=1 ;; esac
      done
      if [ $ok = 0 ]; then
        echo "::error::go.mod requires $r — this module may require no github.com/MuliaoIO module but one a prefix it may link lies in${1:+ ($*)}"
        bad=1
      fi ;;
  esac
done
exit $bad
