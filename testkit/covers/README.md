# covers — which acceptance criteria a test covers

A test says which acceptance criteria (the AC-n of a User Story or a bug issue) it covers with a **covers value**.
`ref.re` here is the format, once: one POSIX ERE line that matches a whole value. Every check reads it from there
(`test/acceptance/check-covers.sh` today, for the shell and page scenarios alike); none writes its own copy.

## The value

One or more refs, apart by `;`. A ref is an issue and the ACs of it the test covers:

```
[<repo>]#<N> AC-<n>[ AC-<m>…]
```

- `#N` with nothing in front is issue N of **agent-os**, the main repo. An issue of another repo carries the
  repo's name in front: `agent-os-desktop#9`, `agent-os-ios#259`. (A component repo's own check will pin its
  bare `#N` to itself.)
- An AC is `AC-` and its number, which may end in a letter: `AC-3`, `AC-7b`. No leading zero.
- The ACs of one issue go apart by spaces or commas: `#4723 AC-1 AC-2`, `#4723 AC-1, AC-2`.
- Different issues go apart by `;`: `#4723 AC-1 AC-2; #4719 AC-2`.
- Every AC is written whole — not `AC-1/2`, not `AC-1–3`. An issue with no AC is not a ref.

Examples: `#4189 AC-2` · `#4723 AC-1 AC-2; agent-os-ios#259 AC-2` · `agent-os-desktop#9 AC-5, AC-6`.

Only the format is checked; nothing asks GitHub whether the issue or the AC is there. A test without a covers
value is as valid as one with.

## Where it is written

- Shell acceptance scenario: `scenario "<title>" --covers '<value>'` (`acc_shared_scenario` and
  `acc_shared_scenario_local` take it the same way).
- Page acceptance scenario (`test/acceptance/console/page/*.mjs`): `scenario(title, body, { covers: "<value>" })`.
- Go tests: to come, in a form of their own.
