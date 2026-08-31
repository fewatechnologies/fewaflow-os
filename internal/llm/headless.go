package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

// RunOpts configures a headless invocation. Model is an alias
// ("haiku"|"sonnet"|"opus"|"fable") or a full model name; empty uses the
// CLI's own default. AllowedTools restricts what the headless session may
// call -- callers that only need PushNotification should pass exactly that,
// never leave it unrestricted.
type RunOpts struct {
	Model        string
	AllowedTools []string
}

// runner is indirected so tests never invoke the real `claude` binary --
// same pattern as procAliveFunc in internal/daemon/reaper.go.
var runner = execRunner

func execRunner(args []string) ([]byte, error) {
	// FewaFlow's own summaries are infrastructure calls, not user coding
	// sessions.  Safe mode prevents local lifecycle hooks/plugins from seeing
	// these prompts and manufacturing fake tasks or "reporting" agents.
	return exec.Command("claude", safeModeArgs(args)...).Output()
}

func safeModeArgs(args []string) []string {
	return append([]string{"--safe-mode"}, args...)
}

// resultEnvelope is the shape of one event in `claude -p --output-format
// json`'s stdout. Despite --help documenting "json" as a single result
// object, a real invocation (verified in Task 5 step 5, claude_code_version
// 2.1.221, reproduced with a fully stripped environment to rule out
// nested-session interference) returns a JSON ARRAY of stream events
// (system init, assistant, rate_limit_event, ..., result) -- the same shape
// as stream-json, just batched into one array instead of newline-delimited.
// Only the last event, type=="result", carries is_error/result.
type resultEnvelope struct {
	Type    string `json:"type"`
	Subtype string `json:"subtype"`
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
}

// Run sends prompt to a headless, non-interactive Claude Code invocation and
// returns the assistant's final text (already unwrapped from the CLI's JSON
// envelope). Callers that expect structured output should instruct the
// prompt itself to respond with pure JSON and json.Unmarshal the returned
// string.
func Run(prompt string, opts RunOpts) (string, error) {
	args := []string{"-p", prompt, "--output-format", "json"}
	if opts.Model != "" {
		args = append(args, "--model", opts.Model)
	}
	if len(opts.AllowedTools) > 0 {
		args = append(args, "--allowed-tools", strings.Join(opts.AllowedTools, ","))
	}

	out, err := runner(args)
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return "", fmt.Errorf("llm.Run: exec: %w (stderr: %s)", err, truncate(ee.Stderr, 500))
		}
		return "", fmt.Errorf("llm.Run: exec: %w", err)
	}

	var events []resultEnvelope
	if err := json.Unmarshal(out, &events); err != nil {
		return "", fmt.Errorf("llm.Run: decode envelope: %w (raw: %s)", err, truncate(out, 500))
	}

	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != "result" {
			continue
		}
		if events[i].IsError {
			return "", fmt.Errorf("llm.Run: claude returned is_error=true, subtype=%q", events[i].Subtype)
		}
		return events[i].Result, nil
	}
	return "", fmt.Errorf("llm.Run: no result event in output (raw: %s)", truncate(out, 500))
}

func truncate(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	return string(b[:n]) + "…"
}
