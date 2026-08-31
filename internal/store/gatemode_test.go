package store

import (
	"path/filepath"
	"testing"
)

func TestGateModeReadsExistingGates(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	mode, err := s.GateMode("supervisor-revive")
	if err != nil {
		t.Fatal(err)
	}
	if mode != "shadow" {
		t.Fatalf("mode=%q, want shadow", mode)
	}

	if _, err := s.GateMode("does-not-exist"); err == nil {
		t.Fatal("expected an error for an unknown gate name")
	}
}
