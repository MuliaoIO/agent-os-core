# agent-os-core

The kernel every Agent OS program speaks: addresses, the envelope, the
socket's both halves, the ways of asking (get / do / follow), ids, and the
account / runtime-directory rules every door resolves by. Module
`github.com/MuliaoIO/agent-os-core`; every package sits at the top (Go lets
no other module import an `internal/` one). It uses the standard library
and `golang.org/x/sys` only.

The programs that speak it require this module by a release tag (`vX.Y.Z`;
`testkit/` is a module of its own, tagged `testkit/vX.Y.Z`). The history
before v0.1.0 is not in this repository.

`docs/wire/` holds the samples of what goes over the sockets; each names
the Go test that reads it (`tested_by`), and envelope's
`TestRepo_WireSamplesAllRead` holds the directory to that.

Each public package has an `api.txt`: what it exports, one declaration
per line, written by `go run ./tools/apisnap` and checked by CI
(`go run ./tools/apisnap -check`). Core only grows by adding, so a change
to the exported surface shows up as a diff of `api.txt`; a PR that adds a
line says why the export belongs to Core. `tools/` holds programs run with
`go run`; they are not part of the API.

`tools/wallclockscan` finds test lines that decide red / green by the wall
clock; CI's wall-clock gate (`.github/ci/wallclock-gate.py`) runs it over
every change, and components run it with
`go run github.com/MuliaoIO/agent-os-core/tools/wallclockscan` at the Core
version they pin. How to wait in a test instead: `docs/testing.md`.

`testkit/` is a module of its own (`github.com/MuliaoIO/agent-os-core/testkit`,
tagged `testkit/vX.Y.Z`): helpers component tests import. `testkit/hang`
is the bounded wait (it hands on Core's own `internal/testutil/hang`, so
testkit requires Core; Core does not require testkit). This module's
`./...` does not reach it.

`.github/` is this module's CI once it is a repository of its own; inside
MuliaoIO/agent-os, GitHub does not run it (job `core` of the root ci.yml
checks this directory there).
