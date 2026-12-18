# minimal — a program that talks to an agent's door with Core alone

The smallest program a third party writes to hand an agent a letter (PLAN
§2.4). It imports Core's packages and the standard library, nothing else,
and does three things, printing one line for each (two for the last):

1. **Ping** the agent's door: a control signal, answered at once (`pong`).
2. **Get `names`**: what the door answers, to this asker
   (`agentclient.Names`) — every door answers it.
3. **Hand over one letter** (`message.in`) once and read its ack on the same
   connection (`agentclient.RequestOnceOn`). The program dials the
   connection itself so it can ask the kernel who is at the other end
   (`transport.PeerUID`) before it writes anything: it must be the agent's
   account, never whoever the door claims to be. The ack must be an `ack`
   whose `correlation_id` is the letter's id.

## Run it

```sh
cd core && go run ./examples/minimal -agent <agent>
```

- `-agent` is the agent's account: the door is that account's (`-door`
  overrides the path), and the kernel must report that account at the other
  end of the connection.
- `-text` is the letter's text.

Exit codes are Core's (`sysexits`): 0 when the letter was acked,
64 a bad command line, 69 the door is not there, 77 the door refused or is
served by another account, 65 an answer that breaks the protocol (an ack of
another letter included), 75 no answer in time.

`main_test.go` builds it and runs it against a fake door served by Core's
listener (`transport.Bind`), the way `agentclient`'s tests do.

## Telling which conversation an answer belongs to

The kernel's envelope has no "which letter this answers". A program that
needs to tell its conversations apart puts its own mark in the letter's
`from.session` — this example puts a new one there on every run — and an
answer's `to` brings it back. So, once answers come, a program checks two
things about one: its `to` carries the mark of this conversation, and the
kernel reports the agent's account at the other end of the connection.

Reading the answer is not here yet: it comes when agents answer a program on
its own socket (#4192 「回信回到发信的那一方，并能带一份结构化数据」 AC-5).
Today an agent answers only the sending account's own doors
(`docs/wire/reply-address.samples.json`), so this example sends no
`from.socket`.

## Asking the agent itself

To ask an agent about itself — its sessions, its name (`session.info`), its
status — the names, their arguments and their values are the agent's, not
Core's: depend on the agent's api package (`github.com/MuliaoIO/agent-os-agent/api/agent`) and ask by
its names with `agentclient.Get` / `Do` / `StartFollow`.
