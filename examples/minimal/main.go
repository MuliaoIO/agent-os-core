// Command minimal is the smallest program that talks to an agent's door
// with Core alone: it dials the door, pings it, asks it what it answers
// (get "names"), and hands it one letter (message.in), reading the ack
// that comes back on the same connection.
//
// It imports nothing but Core's packages (.github/ci/components.txt) and
// the standard library. What it prints, one line per step, is what the
// test (main_test.go) checks; README.md says how to run it.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/MuliaoIO/agent-os-core/accounts"
	"github.com/MuliaoIO/agent-os-core/agentaddr"
	"github.com/MuliaoIO/agent-os-core/agentclient"
	"github.com/MuliaoIO/agent-os-core/envelope"
	"github.com/MuliaoIO/agent-os-core/sysexits"
	"github.com/MuliaoIO/agent-os-core/transport"
)

func main() {
	code, err := run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "minimal: %v\n", err)
	}
	os.Exit(code)
}

func run() (int, error) {
	agent := flag.String("agent", "", "the agent's account name (required): whose door, and who must be at the other end")
	door := flag.String("door", "", "the door's socket path (default: the agent's, from its account)")
	text := flag.String("text", "hello from a Core-only program", "the letter's text")
	flag.Parse()
	if *agent == "" {
		return sysexits.EX_USAGE, errors.New("usage: minimal -agent <name> [-door <path>] [-text <text>]")
	}
	acct, err := accounts.LookupHere(*agent)
	if errors.Is(err, accounts.ErrNoSuchAccount) {
		return sysexits.EX_USAGE, fmt.Errorf("no account %q", *agent)
	} else if err != nil {
		return sysexits.EX_UNAVAILABLE, err
	}
	uid := acct.UID
	if *door == "" {
		p, err := agentaddr.SocketPath(*agent)
		if err != nil {
			return sysexits.EX_USAGE, err
		}
		*door = p
	}
	ctx := context.Background()

	// 1. Ping: a control signal, answered at once.
	pong, err := agentclient.Request(ctx, *door, newEnvelope(envelope.KindPing, struct{}{}))
	if err != nil {
		return exitFor(err), fmt.Errorf("ping %s: %w", *door, err)
	}
	var p envelope.PongPayload
	_ = json.Unmarshal(pong.Payload, &p)
	fmt.Printf("ping: pong from pid %d\n", p.Pid)

	// 2. Get "names": what the other side answers, to this asker.
	names, err := agentclient.Names(ctx, *door)
	if err != nil {
		return exitFor(err), fmt.Errorf("get names: %w", err)
	}
	fmt.Printf("names: %d (hash %s)\n", len(names.Names), names.Hash)

	// 3. Hand one letter over, once, on a connection we dialed ourselves so
	// we can ask the kernel who is at the other end — the agent's account,
	// never what the door says — before anything is written.
	conn, err := agentaddr.DialUnixContext(ctx, *door, time.Now().Add(5*time.Second))
	if err != nil {
		return sysexits.EX_UNAVAILABLE, fmt.Errorf("dial %s: %w", *door, err)
	}
	defer conn.Close()
	uc, _ := conn.(*net.UnixConn)
	if got, err := transport.PeerUID(uc); err != nil || got != uint32(uid) {
		return sysexits.EX_NOPERM, fmt.Errorf("%s is not served by %s (uid %d): the kernel says uid %d (%v); nothing was sent", *door, *agent, uid, got, err)
	}
	// from.session is this program's own mark for the conversation, new on
	// every run: an answer's `to` carries it back (README.md).
	mark := envelope.MustNewULID()
	letter := newEnvelope(envelope.KindMessageIn, envelope.MessagePayload{Text: *text})
	letter.From = &envelope.Address{Session: &envelope.SessionRef{ID: mark}, Program: "minimal"}
	ack, err := agentclient.RequestOnceOn(ctx, conn, letter, time.Now().Add(30*time.Second))
	if err != nil {
		return exitFor(err), fmt.Errorf("send: %w", err)
	}
	// agentclient has already refused a reply to another envelope id; the
	// check is spelled out here because it is the step a program must do.
	if ack.Kind != envelope.KindAck || ack.CorrelationID != letter.ID {
		return sysexits.EX_DATAERR, fmt.Errorf("send: answered %s for %q, not an ack of %s", ack.Kind, ack.CorrelationID, letter.ID)
	}
	fmt.Printf("sent: %s from session:%s\n", letter.ID, mark)
	fmt.Printf("ack: correlation_id %s, from %s (uid %d)\n", ack.CorrelationID, *agent, uid)
	return 0, nil
}

func newEnvelope(kind envelope.Kind, payload any) envelope.Envelope {
	raw, _ := json.Marshal(payload)
	return envelope.Envelope{V: envelope.SchemaVersion, Kind: kind, ID: envelope.MustNewULID(), Ts: envelope.NowUTC(), Payload: raw}
}

// exitFor maps agentclient's typed failures to exit codes.
func exitFor(err error) int {
	switch {
	case errors.Is(err, agentclient.ErrAgentUnreachable):
		return sysexits.EX_UNAVAILABLE
	case errors.Is(err, agentclient.ErrAgentRejected):
		return sysexits.EX_NOPERM
	case errors.Is(err, agentclient.ErrProtocol):
		return sysexits.EX_DATAERR
	}
	return sysexits.EX_TEMPFAIL
}
