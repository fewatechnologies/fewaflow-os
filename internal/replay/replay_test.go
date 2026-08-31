package replay

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/hook"
)

// writeCorpus writes lines (already-JSON-encoded corpus records) to a fresh
// *.jsonl file under t.TempDir() and returns a glob that matches only it, so
// each test replays a small, private, synthetic corpus rather than the
// owner's real ~/.claude corpus, which may not exist in CI (per the task
// brief: TestReplayOnSyntheticCorpus/TestBlockedExampleIsCaptured must not
// depend on it).
func writeCorpus(t *testing.T, lines ...string) []string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "corpus.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{filepath.Join(dir, "*.jsonl")}
}

func rec(t *testing.T, toolName string, toolInput map[string]any) string {
	t.Helper()
	b, err := json.Marshal(corpusRecord{ToolName: toolName, ToolInput: toolInput})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestReplayOnSyntheticCorpus is the harness's own core promise: replaying a
// corpus of calls that really are fine must not error out, and the plumbing
// (file -> hook.In -> hook.Evaluate -> Report) must actually run every
// record. guard-git is used directly rather than through the (not yet built)
// internal/gates package -- its stateless fallback lives in
// internal/hook/decide.go's evaluate() and needs no registration, so this
// test has no dependency on Task 8 having landed.
func TestReplayOnSyntheticCorpus(t *testing.T) {
	globs := writeCorpus(t,
		rec(t, "Bash", map[string]any{"command": "git status"}),
		rec(t, "Bash", map[string]any{"command": "git commit -m \"fix bug\""}),
		rec(t, "Read", map[string]any{"file_path": "/tmp/foo.go"}),
		rec(t, "Edit", map[string]any{"file_path": "/tmp/foo.go", "old_string": "a", "new_string": "b"}),
	)

	report, err := Replay(globs, "guard-git")
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if report.Calls != 4 {
		t.Fatalf("Calls = %d, want 4", report.Calls)
	}
	if report.Errors != 0 {
		t.Fatalf("Errors = %d, want 0", report.Errors)
	}
	if report.Blocked != 0 {
		t.Fatalf("Blocked = %d, want 0 -- these benign calls are false positives:\n%s",
			report.Blocked, FormatReport("guard-git", report))
	}
}

// TestBlockedExampleIsCaptured proves the diagnosability half of the
// contract: when a gate DOES block something, Replay must surface it as an
// Example an operator can read without re-running anything.
//
// `git add -A` is deliberately NOT used here: guard-git's real behavior for
// it is a REWRITE (UpdatedInput set), not a block -- spec §5.5 says so
// explicitly ("git add -A/. -> rewritten to explicit paths via
// updatedInput, not blocked"), and Replay must not count a rewrite as
// Blocked (see Replay's doc comment). `git add .env` is a genuine hard
// block with no rewrite (guard-git cannot safely guess what a secret file
// should be replaced with), so it is the correct fixture for "a gate WOULD
// block this."
func TestBlockedExampleIsCaptured(t *testing.T) {
	globs := writeCorpus(t,
		rec(t, "Bash", map[string]any{"command": "git status"}),
		rec(t, "Bash", map[string]any{"command": "git add .env"}),
		rec(t, "Read", map[string]any{"file_path": "/tmp/foo.go"}),
	)

	report, err := Replay(globs, "guard-git")
	if err != nil {
		t.Fatalf("Replay: %v", err)
	}
	if report.Calls != 3 {
		t.Fatalf("Calls = %d, want 3", report.Calls)
	}
	if report.Blocked < 1 {
		t.Fatalf("Blocked = %d, want >= 1", report.Blocked)
	}
	found := false
	for _, ex := range report.Examples {
		if ex.Gate != "guard-git" {
			t.Fatalf("Example.Gate = %q, want %q", ex.Gate, "guard-git")
		}
		if cmd, _ := ex.In.ToolInput["command"].(string); strings.Contains(cmd, "git add .env") {
			found = true
			if !strings.Contains(ex.Reason, "secret") {
				t.Fatalf("Example.Reason = %q, want it to name the secret-path block", ex.Reason)
			}
		}
	}
	if !found {
		t.Fatalf("expected an Example naming the blocked `git add .env` call, got: %+v", report.Examples)
	}

	// A rewrite must never inflate Blocked -- verify that guarantee directly
	// against the same command Run() would treat as a rewrite.
	d, err := hook.Evaluate("guard-git", hook.In{ToolName: "Bash", ToolInput: map[string]any{"command": "git add -A"}})
	if err != nil {
		t.Fatalf("hook.Evaluate: %v", err)
	}
	if len(d.UpdatedInput) == 0 {
		t.Fatalf("expected `git add -A` to be a rewrite (UpdatedInput set); guard-git's contract may have changed")
	}
}

// TestBuildCorpusExtractsToolUse checks BuildCorpus against a tiny synthetic
// transcript file shaped like a real Claude Code transcript line: only
// assistant tool_use content blocks should survive, everything else (a
// non-assistant line, a malformed line, a text content block) must be
// silently skipped rather than aborting the build.
func TestBuildCorpusExtractsToolUse(t *testing.T) {
	dir := t.TempDir()
	transcript := filepath.Join(dir, "session.jsonl")

	lines := []string{
		`{"type":"user","message":{"content":[{"type":"text","text":"do a thing"}]}}`,
		`not valid json at all`,
		`{"type":"assistant","message":{"content":[` +
			`{"type":"text","text":"On it."},` +
			`{"type":"tool_use","name":"Bash","input":{"command":"git status"}}` +
			`]}}`,
	}
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "corpus.jsonl")
	n, err := BuildCorpus([]string{filepath.Join(dir, "*.jsonl")}, out, 10)
	if err != nil {
		t.Fatalf("BuildCorpus: %v", err)
	}
	if n != 1 {
		t.Fatalf("BuildCorpus wrote %d records, want 1", n)
	}

	f, err := os.Open(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	var got []corpusRecord
	for scanner.Scan() {
		if strings.TrimSpace(scanner.Text()) == "" {
			continue
		}
		var r corpusRecord
		if err := json.Unmarshal(scanner.Bytes(), &r); err != nil {
			t.Fatalf("corpus line is not valid JSON: %v", err)
		}
		got = append(got, r)
	}
	if len(got) != 1 {
		t.Fatalf("corpus file has %d lines, want 1: %+v", len(got), got)
	}
	if got[0].ToolName != "Bash" {
		t.Fatalf("ToolName = %q, want %q", got[0].ToolName, "Bash")
	}
	if cmd, _ := got[0].ToolInput["command"].(string); cmd != "git status" {
		t.Fatalf("ToolInput[command] = %q, want %q", cmd, "git status")
	}
}

// TestBuildCorpusRespectsMax ensures the cap is honored across files, not
// just within one -- the real corpus build caps at ~5,000 out of ~27,000+
// real events (spec §5.4), so silently ignoring max would make every future
// replay run slower and its CI cost unbounded.
func TestBuildCorpusRespectsMax(t *testing.T) {
	dir := t.TempDir()
	var lines []string
	for i := 0; i < 5; i++ {
		lines = append(lines, `{"type":"assistant","message":{"content":[`+
			`{"type":"tool_use","name":"Read","input":{"file_path":"/tmp/f.go"}}`+
			`]}}`)
	}
	transcript := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(transcript, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "corpus.jsonl")
	n, err := BuildCorpus([]string{filepath.Join(dir, "*.jsonl")}, out, 3)
	if err != nil {
		t.Fatalf("BuildCorpus: %v", err)
	}
	if n != 3 {
		t.Fatalf("BuildCorpus wrote %d records, want capped at 3", n)
	}
}

// TestFormatReport is a light sanity check on the string `fw hook --replay`
// will print (main.go wiring, not yet added -- see the return note): it must
// name the gate, the counts, and every captured Example.
func TestFormatReport(t *testing.T) {
	r := Report{
		Calls:   10,
		Blocked: 1,
		Errors:  0,
		Examples: []Example{
			{Gate: "guard-git", In: hook.In{ToolName: "Bash", ToolInput: map[string]any{"command": "git add .env"}}, Reason: "looks like a secret path"},
		},
	}
	out := FormatReport("guard-git", r)
	for _, want := range []string{"guard-git", "10 calls", "1 blocked", "0 errors", "git add .env", "looks like a secret path"} {
		if !strings.Contains(out, want) {
			t.Fatalf("FormatReport output missing %q:\n%s", want, out)
		}
	}
}
