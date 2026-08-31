package truth

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestAppendThenReplay(t *testing.T) {
	SetRoot(t.TempDir())
	type rec struct {
		Task int `json:"task"`
	}
	if err := Append("ledger", rec{Task: 412}); err != nil {
		t.Fatal(err)
	}
	if err := Append("ledger", rec{Task: 413}); err != nil {
		t.Fatal(err)
	}

	var got []int
	err := Replay("ledger", func(raw json.RawMessage) error {
		var r rec
		if err := json.Unmarshal(raw, &r); err != nil {
			return err
		}
		got = append(got, r.Task)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0] != 412 || got[1] != 413 {
		t.Fatalf("replay = %v, want [412 413]", got)
	}
}

// A truncated final line (crash mid-write) must not destroy the whole log.
func TestReplayToleratesTruncatedTail(t *testing.T) {
	dir := t.TempDir()
	SetRoot(dir)
	Append("ledger", map[string]int{"task": 1})
	appendRaw(t, dir, "ledger", `{"task":2`) // truncated, no newline

	n := 0
	if err := Replay("ledger", func(json.RawMessage) error { n++; return nil }); err != nil {
		t.Fatalf("replay must tolerate a truncated tail, got %v", err)
	}
	if n != 1 {
		t.Fatalf("recovered %d records, want 1", n)
	}
}

// appendRaw writes a raw, unterminated line directly to the log file to
// simulate a crash mid-append (no trailing newline, no JSON validity guarantee).
func appendRaw(t *testing.T, dir, kind, raw string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, kind+".jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(raw); err != nil {
		t.Fatal(err)
	}
}
