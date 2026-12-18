# docs/wire — samples of what goes over Agent OS sockets (Core)

Each `<name>.samples.json` here says, with examples, what a reader of one
wire shape must take, must refuse, and must be lenient about. The samples
are the contract between programs: a third-party program that speaks Agent
OS can check itself against them. A component reads them from the Core
module it builds against (`go list -m -f '{{.Dir}}'
github.com/MuliaoIO/agent-os-core`), so it checks itself against the
version it pinned. A component's own wire shapes (its names and their args
and values) have their samples in its own repository.

## The format

```json
{
  "_about": "what the samples are and how a reader judges them",
  "tested_by": "<package dir> TestRepo_<name>",
  "<section>": {
    "valid":    [ { "why": "…", … } ],
    "refuse":   [ { "why": "…", "code": "<error code>", … } ],
    "tolerate": [ { "why": "…", "reads_as": … } ]
  }
}
```

- `valid`: a reader takes it as written.
- `refuse`: a reader refuses it, with `code` where the wire has one (the
  `code` of an error envelope: `malformed`, `unsupported_version`,
  `forbidden`, …). Where a reader only says why in words (an address that
  does not parse), there is no code.
- `tolerate`: a reader takes it although it is not quite what a writer
  sends today — a field it does not know, a value it does not know —
  and `reads_as` is what it takes it as.

Each file is read by the Go test named in `tested_by` (a package directory
of this module). That test runs every sample through the real decode path
and fails on a sample it cannot judge. `envelope`'s
`TestRepo_WireSamplesAllRead` fails when a file here names no test, or
names one that does not read it.

## What is here

| File | What |
|---|---|
| `envelope.samples.json` | the envelope frame, a message.in payload with its attachments, a message's data |
| `address.samples.json` | the written address: agent, session, owner conversation, person, workflow node, `unix://` program |
| `kernel-ask.samples.json` | the ways of asking (get / do / follow) and the names every door answers |
| `reply-address.samples.json` | how a receiving agent works out the reply address from the connection's account and `from`; `address` checks every address in it, the agent runs the rule on it |

Not here yet: workflowd's door — where a program's own `unix://` socket is
answered with `in_reply_to` today.
