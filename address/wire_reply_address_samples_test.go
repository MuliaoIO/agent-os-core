package address

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The reply-address samples (docs/wire/reply-address.samples.json) are a
// rule of the kernel's: where a receiving agent answers, worked out from
// the connection's account and from.socket. The rule itself runs in the
// agent (its TestRepo_WireReplyAddressSamples reads this file from the
// Core module it builds against). Here every address in the file goes
// through the grammar both ways: each door and each from.socket a reader
// is to take is a unix:// program address that formats back to itself,
// and each reply parses, formats back to itself and names the peer's own
// account — the answer goes to whoever is on the other end of the socket,
// never to an account the sender names. A reply that is a program's own
// socket is from.socket itself, held to the peer's uid (reply_peer_uid).
func TestRepo_WireReplyAddressSamples(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "docs", "wire", "reply-address.samples.json"))
	if err != nil {
		t.Fatal(err)
	}
	type doors struct {
		UID          int      `json:"uid"`
		Inbox        string   `json:"inbox"`
		Workflowd    string   `json:"workflowd"`
		AgentSockets []string `json:"agent_sockets"`
		// other sockets the account owns (a program's), and paths with
		// nothing there
		ProgramSockets []string `json:"program_sockets"`
		Gone           []string `json:"gone"`
	}
	type sample struct {
		Why   string          `json:"why"`
		Peer  string          `json:"peer"`
		From  json.RawMessage `json:"from"`
		Reply *string         `json:"reply"`
		// ReplyPeerUID is the uid an answer to a program's socket is held to
		ReplyPeerUID *int   `json:"reply_peer_uid"`
		Code         string `json:"code"`
	}
	var file struct {
		About    string           `json:"_about"`
		TestedBy string           `json:"tested_by"`
		Doors    map[string]doors `json:"doors"`
		Reply    struct {
			Valid    []sample `json:"valid"`
			Refuse   []sample `json:"refuse"`
			Tolerate []sample `json:"tolerate"`
		} `json:"reply"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatal(err)
	}
	if len(file.Doors) == 0 || len(file.Reply.Valid) == 0 || len(file.Reply.Refuse) == 0 {
		t.Fatal("needs doors, at least one valid and one refuse sample")
	}

	program := func(t *testing.T, what, s string) {
		t.Helper()
		a, err := Parse(s)
		if err != nil {
			t.Fatalf("%s %q: %v", what, s, err)
		}
		if a.Kind != Program {
			t.Fatalf("%s %q is a %s address, want a unix:// program", what, s, a.Kind)
		}
		if got := Format(a); got != s {
			t.Fatalf("%s: Format = %q, want it back as %q", what, got, s)
		}
	}
	for account, d := range file.Doors {
		t.Run("doors/"+account, func(t *testing.T) {
			paths := append([]string{d.Inbox, d.Workflowd}, d.AgentSockets...)
			paths = append(append(paths, d.ProgramSockets...), d.Gone...)
			for _, p := range paths {
				program(t, "door", "unix://"+p)
			}
		})
	}

	socketOf := func(t *testing.T, s sample) string {
		t.Helper()
		var from *struct {
			Socket string `json:"socket"`
		}
		if err := json.Unmarshal(s.From, &from); err != nil {
			t.Fatalf("from: %v", err)
		}
		if from == nil {
			return ""
		}
		return from.Socket
	}
	for cat, list := range map[string][]sample{"valid": file.Reply.Valid, "tolerate": file.Reply.Tolerate} {
		for _, s := range list {
			t.Run(cat+"/"+s.Why, func(t *testing.T) {
				if s.Reply == nil || s.Code != "" {
					t.Fatal("a valid / tolerate sample gives reply and no code")
				}
				sock := socketOf(t, s)
				if sock != "" {
					program(t, "from.socket", sock)
				}
				if *s.Reply == "" {
					if s.ReplyPeerUID != nil {
						t.Fatal("no reply, and a reply_peer_uid")
					}
					return
				}
				a, err := Parse(*s.Reply)
				if err != nil {
					t.Fatalf("reply %q: %v", *s.Reply, err)
				}
				if got := Format(a); got != *s.Reply {
					t.Fatalf("reply: Format = %q, want it back as %q", got, *s.Reply)
				}
				if a.Kind == Program {
					// a program's socket: answered there, to the peer's uid
					if *s.Reply != sock {
						t.Fatalf("reply %q is a program's socket other than from.socket %q", *s.Reply, sock)
					}
					d, ok := file.Doors[s.Peer]
					if !ok || s.ReplyPeerUID == nil || *s.ReplyPeerUID != d.UID {
						t.Fatalf("reply %q: reply_peer_uid must be the peer %s's uid", *s.Reply, s.Peer)
					}
					return
				}
				if s.ReplyPeerUID != nil {
					t.Fatalf("reply %q is no program's socket, and has a reply_peer_uid", *s.Reply)
				}
				if a.Account != s.Peer {
					t.Fatalf("reply %q names account %q; the answer goes to the peer, %q", *s.Reply, a.Account, s.Peer)
				}
			})
		}
	}
	for _, s := range file.Reply.Refuse {
		t.Run("refuse/"+s.Why, func(t *testing.T) {
			if s.Reply != nil || s.Code == "" {
				t.Fatal("a refuse sample gives code and no reply")
			}
			sock := socketOf(t, s)
			if !strings.HasPrefix(sock, "unix://") {
				// Not an address at all: refused as malformed.
				if s.Code != "malformed" {
					t.Fatalf("from.socket %q is no address; want code malformed, the sample says %s", sock, s.Code)
				}
				if _, err := Parse(sock); err == nil {
					t.Fatalf("from.socket %q parses as an address", sock)
				}
				return
			}
			// A well-formed socket, refused for whose door it is or for
			// the session / run part: the socket itself is an address.
			program(t, "from.socket", sock)
		})
	}
}
