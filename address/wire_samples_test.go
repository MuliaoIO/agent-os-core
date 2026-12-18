package address

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// The address samples every program goes by (docs/wire/address.samples.json):
// each valid one parses to its parts and formats back to itself, each refuse
// one does not parse.
func TestRepo_WireAddressSamples(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "docs", "wire", "address.samples.json"))
	if err != nil {
		t.Fatal(err)
	}
	type sample struct {
		Why     string `json:"why"`
		Address string `json:"address"`
		Kind    Kind   `json:"kind"`
		Account string `json:"account"`
		Session string `json:"session"`
		Run     string `json:"run"`
		Node    string `json:"node"`
		Path    string `json:"path"`
	}
	var file struct {
		About    string `json:"_about"`
		TestedBy string `json:"tested_by"`
		Address  struct {
			Valid    []sample `json:"valid"`
			Refuse   []sample `json:"refuse"`
			Tolerate []sample `json:"tolerate"`
		} `json:"address"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatal(err)
	}
	if len(file.Address.Valid) == 0 || len(file.Address.Refuse) == 0 {
		t.Fatal("needs at least one valid and one refuse sample")
	}
	if len(file.Address.Tolerate) != 0 {
		t.Fatal("an address has no fields to be lenient about: a tolerate sample here is read by nothing")
	}
	for _, s := range file.Address.Valid {
		t.Run("valid/"+s.Why, func(t *testing.T) {
			a, err := Parse(s.Address)
			if err != nil {
				t.Fatalf("Parse(%q): %v", s.Address, err)
			}
			want := Address{Kind: s.Kind, Account: s.Account, Session: s.Session, Run: s.Run, Node: s.Node, Path: s.Path}
			if a != want {
				t.Fatalf("Parse(%q) = %+v, want %+v", s.Address, a, want)
			}
			if got := Format(a); got != s.Address {
				t.Fatalf("Format = %q, want it back as %q", got, s.Address)
			}
		})
	}
	for _, s := range file.Address.Refuse {
		t.Run("refuse/"+s.Why, func(t *testing.T) {
			if a, err := Parse(s.Address); err == nil {
				t.Fatalf("Parse(%q) = %+v, want refused", s.Address, a)
			}
		})
	}
}
