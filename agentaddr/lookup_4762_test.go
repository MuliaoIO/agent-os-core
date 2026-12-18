package agentaddr

import (
	"errors"
	"fmt"
	"testing"

	"github.com/MuliaoIO/agent-os-core/accounts"
)

// An agent whose account is not there is ErrNoSuchAgent; an account
// database that could not be read is an error, not "no such agent"
// (#4762).
func TestLookupAgentAccount_NoAccountAndCannotReadAreDifferent(t *testing.T) {
	prev := lookupAccount
	t.Cleanup(func() { lookupAccount = prev })

	lookupAccount = func(name string) (accounts.Account, error) {
		return accounts.Account{}, fmt.Errorf("account %q: %w", name, accounts.ErrNoSuchAccount)
	}
	if _, err := lookupAgentAccount("hermes"); !errors.Is(err, ErrNoSuchAgent) {
		t.Errorf("no account: err = %v; want ErrNoSuchAgent", err)
	}

	lookupAccount = func(string) (accounts.Account, error) {
		return accounts.Account{}, errors.New("dscl: exec: no such file")
	}
	if _, err := lookupAgentAccount("hermes"); err == nil || errors.Is(err, ErrNoSuchAgent) {
		t.Errorf("cannot read: err = %v; want a read error, not ErrNoSuchAgent", err)
	}

	lookupAccount = func(name string) (accounts.Account, error) {
		return accounts.Account{Name: name, UID: 601, GID: 601, Home: "/Users/hermes"}, nil
	}
	if a, err := lookupAgentAccount("hermes"); err != nil || a.UID != 601 {
		t.Errorf("found: %+v, %v", a, err)
	}
}
