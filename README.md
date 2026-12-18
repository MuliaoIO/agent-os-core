# agent-os-core

The kernel every Agent OS program speaks: addresses, the envelope, the
socket's both halves, the ways of asking (get / do / follow), ids, and the
account / runtime-directory rules every door resolves by. Module
`github.com/MuliaoIO/agent-os-core`; every package sits at the top (Go lets
no other module import an `internal/` one). It uses the standard library
and `golang.org/x/sys` only.

Until step A3 of the repository split this directory is a nested module of
`MuliaoIO/agent-os`, which takes it through `replace => ./core`; then it
moves to its own repository with its history and the monorepo pins a tag.
`(#N)` in a commit refers to a pull request of MuliaoIO/agent-os.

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
tagged `testkit/vX.Y.Z`): helpers component tests import, the standard
library only. This module's `./...` does not reach it.

`.github/` is this module's CI once it is a repository of its own; inside
MuliaoIO/agent-os, GitHub does not run it (job `core` of the root ci.yml
checks this directory there).
