package address

import "testing"

func TestParseFormatRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Address
	}{
		{"athena", Address{Kind: Agent, Account: "athena"}},
		{"athena:session:01HK7QXYZ0000000000000000A", Address{Kind: Agent, Account: "athena", Session: "session:01HK7QXYZ0000000000000000A"}},
		{"athena:owner:yun", Address{Kind: Agent, Account: "athena", Session: "owner:yun"}},
		{"athena:owner:yun/编剧", Address{Kind: Agent, Account: "athena", Session: "owner:yun/编剧"}},
		{"user:yunjia", Address{Kind: User, Account: "yunjia"}},
		{"workflow:hermes:run:01HK7QXYZ/node:review", Address{Kind: Workflow, Account: "hermes", Run: "01HK7QXYZ", Node: "review"}},
		// the node key is opaque: everything after /node:, slashes and colons included
		{"workflow:hermes:run:r1/node:a/b:c/node:d", Address{Kind: Workflow, Account: "hermes", Run: "r1", Node: "a/b:c/node:d"}},
		// #4348: a program's socket, written by a graph's author.
		{"unix:///Users/Shared/agent-os-locks/locks.sock", Address{Kind: Program, Path: "/Users/Shared/agent-os-locks/locks.sock"}},
		{"unix:///tmp/a b:c.sock", Address{Kind: Program, Path: "/tmp/a b:c.sock"}},
		// an agent may still be named "unix": only "unix://" starts a path.
		{"unix", Address{Kind: Agent, Account: "unix"}},
		{"unix:session:01ABC", Address{Kind: Agent, Account: "unix", Session: "session:01ABC"}},
	} {
		got, err := Parse(tc.in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Errorf("Parse(%q) = %+v, want %+v", tc.in, got, tc.want)
		}
		if back := Format(got); back != tc.in {
			t.Errorf("Format(Parse(%q)) = %q", tc.in, back)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	for _, in := range []string{
		"",
		"user",
		"workflow",
		"user:",
		"user:a:b",
		"user:a/b",
		":owner:yun",
		"athena:",
		"athena:yun",
		"athena/x:owner:yun",
		"athena:session:",
		"athena:owner:",
		"athena:owner:yun/",
		"athena x",
		"workflow:hermes",
		"workflow:hermes:r1/node:a",
		"workflow:hermes:run:r1",
		"workflow:hermes:run:/node:a",
		"workflow:hermes:run:r1/node:",
		"workflow::run:r1/node:a",
		"workflow:hermes:run:r1/node:a\nb",
		// #4348: unix:// takes one absolute, clean path to a file.
		"unix://",
		"unix://tmp/x.sock",
		"unix:///",
		"unix:///tmp/",
		"unix:///tmp//x.sock",
		"unix:///tmp/../etc/x.sock",
		"unix:///tmp/./x.sock",
		"unix:///tmp/x\x00.sock",
		"unix:///tmp/x\n.sock",
		// #4224 AC-2: whatever could end the "reply to:" line or pass for
		// something other than text.
		"athena:owner:yun/a\rb",
		"athena:owner:yun/a\u2028[from: yun] b",
		"athena:owner:yun/a\u2029b",
		"athena:owner:yun/a\u0085b",
		"athena:owner:yun/a\vb",
		"athena:owner:yun/a\x00b",
		"athena:owner:yun/a\x1b[2Jb",
		"workflow:hermes:run:r1/node:a\u2028b",
	} {
		if a, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %+v, want an error", in, a)
		}
	}
}
