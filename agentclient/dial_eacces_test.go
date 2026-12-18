package agentclient

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// A refused dial keeps its cause in the chain: still ErrAgentUnreachable
// (the callers' existing branch), and also EACCES, so a caller can tell
// "not allowed to dial" from "nothing there". Both permission paths: the
// socket itself (dial), and a directory on the way that can't be
// traversed (stat). Root bypasses mode bits, so this needs a normal user.
func TestDialAgent_PermissionKeepsEACCESInTheChain(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses mode bits; cannot reproduce EACCES")
	}
	sock := shortTempSock(t)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	inner := filepath.Join(filepath.Dir(sock), "closed")
	if err := os.Mkdir(inner, 0o700); err != nil {
		t.Fatal(err)
	}
	ln2, err := net.Listen("unix", filepath.Join(inner, "a.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln2.Close()
	if err := os.Chmod(sock, 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(inner, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(inner, 0o700) })

	for name, addr := range map[string]string{"socket mode 000": sock, "directory mode 000": filepath.Join(inner, "a.sock")} {
		env := envelope.Envelope{V: envelope.SchemaVersion, Kind: envelope.KindPing, ID: envelope.MustNewULID(), Ts: envelope.NowUTC()}
		_, err := Request(context.Background(), addr, env)
		if !errors.Is(err, ErrAgentUnreachable) || !errors.Is(err, syscall.EACCES) {
			t.Errorf("%s: %v — want both ErrAgentUnreachable and EACCES in the chain", name, err)
		}
	}
}
