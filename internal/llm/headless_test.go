package llm

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// The real `claude -p --output-format json` CLI (verified in Task 5 step 5,
// claude_code_version 2.1.221) returns a JSON ARRAY of stream events, not a
// single object -- despite --help documenting "json" as a single result.
// These literals mirror that real shape: system init + assistant events
// precede the terminal type=="result" event that Run must extract.

func TestRunUnwrapsResultField(t *testing.T) {
	orig := runner
	defer func() { runner = orig }()
	runner = func(args []string) ([]byte, error) {
		if args[0] != "-p" {
			t.Fatalf("args[0]=%q, want -p", args[0])
		}
		return []byte(`[{"type":"system","subtype":"init","session_id":"abc"},{"type":"assistant","session_id":"abc"},{"type":"result","subtype":"success","is_error":false,"result":"{\"expected_output\":\"x\"}","session_id":"abc"}]`), nil
	}

	out, err := Run("decompose this task", RunOpts{Model: "haiku"})
	if err != nil {
		t.Fatal(err)
	}
	if out != `{"expected_output":"x"}` {
		t.Fatalf("out=%q", out)
	}
}

func TestExecRunnerAlwaysDisablesLocalCustomizations(t *testing.T) {
	// Run builds the logical invocation; execRunner is the single production
	// boundary that adds --safe-mode. Keep this assertion close to that
	// boundary so an internal LLM call can never trigger user-session hooks.
	got := safeModeArgs([]string{"-p", "prompt"})
	if got[0] != "--safe-mode" {
		t.Fatalf("first argument = %q, want --safe-mode", got[0])
	}
	if strings.Join(got[1:], " ") != "-p prompt" {
		t.Fatalf("remaining arguments = %q, want original invocation", got[1:])
	}
}

func TestRunPropagatesIsError(t *testing.T) {
	orig := runner
	defer func() { runner = orig }()
	runner = func(args []string) ([]byte, error) {
		return []byte(`[{"type":"system","subtype":"init","session_id":"abc"},{"type":"result","subtype":"error_max_turns","is_error":true,"result":"","session_id":"abc"}]`), nil
	}

	if _, err := Run("do something impossible", RunOpts{}); err == nil {
		t.Fatal("expected an error when is_error=true")
	}
}

func TestRunIncludesStderrOnExecFailure(t *testing.T) {
	orig := runner
	defer func() { runner = orig }()
	runner = func(args []string) ([]byte, error) {
		cmd := exec.Command("sh", "-c", "echo 'auth failed: invalid api key' >&2; exit 1")
		return cmd.Output()
	}

	_, err := Run("prompt", RunOpts{})
	if err == nil {
		t.Fatal("expected an error")
	}
	if !strings.Contains(err.Error(), "auth failed: invalid api key") {
		t.Fatalf("error %q does not include captured stderr", err.Error())
	}
}

func TestRunSkipsNonResultEventsWhileScanning(t *testing.T) {
	orig := runner
	defer func() { runner = orig }()
	runner = func(args []string) ([]byte, error) {
		// A trailing non-result event after the terminal result event --
		// the backward scan must skip it via `continue` before matching.
		return []byte(`[{"type":"system","subtype":"init","session_id":"abc"},{"type":"result","subtype":"success","is_error":false,"result":"real answer","session_id":"abc"},{"type":"housekeeping","session_id":"abc"}]`), nil
	}

	out, err := Run("prompt", RunOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if out != "real answer" {
		t.Fatalf("out=%q, want %q", out, "real answer")
	}
}

func TestRunPropagatesExecError(t *testing.T) {
	orig := runner
	defer func() { runner = orig }()
	runner = func(args []string) ([]byte, error) {
		return nil, errors.New("exit status 1")
	}

	if _, err := Run("prompt", RunOpts{}); err == nil {
		t.Fatal("expected the underlying exec error to propagate")
	}
}
