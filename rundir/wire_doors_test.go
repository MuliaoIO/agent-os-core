package rundir

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/MuliaoIO/agent-os-core/rundir/internal/seam"
)

// The doors in docs/wire/reply-address.samples.json are laid out under the
// real macOS runtime root, seam.DefaultDarwinBase (internal/agent's
// TestRepo_WireReplyAddressSamples checks the layout below the root, in a
// test process whose root is a temp dir): if the root moves, the samples
// move with it.
func TestRepo_WireDoorsUnderTheRuntimeRoot(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "docs", "wire", "reply-address.samples.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Doors map[string]struct {
			Inbox        string   `json:"inbox"`
			Workflowd    string   `json:"workflowd"`
			AgentSockets []string `json:"agent_sockets"`
		} `json:"doors"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if len(file.Doors) == 0 {
		t.Fatal("no doors in reply-address.samples.json")
	}
	for account, d := range file.Doors {
		for _, p := range append([]string{d.Inbox, d.Workflowd}, d.AgentSockets...) {
			if filepath.Dir(filepath.Dir(p)) != seam.DefaultDarwinBase || filepath.Base(filepath.Dir(p)) != account {
				t.Errorf("doors.%s: %q is not under %s/%s", account, p, seam.DefaultDarwinBase, account)
			}
		}
	}
}
