package daemon

import (
	"fmt"
	"os/exec"

	"github.com/fewatechnologies/fewaflow-os/internal/llm"
)

// llmNotify and shellNotify are indirected so tests never shell out for
// real -- same pattern as procAliveFunc/runner elsewhere in this codebase.
var llmNotify = headlessNotify
var shellNotify = desktopNotify

// notifyOwner is the daemon's ONLY path to PushNotification: the daemon has
// no chat session of its own, so it shells out to a headless, single-
// purpose Claude Code invocation whose only instruction is to call
// PushNotification. If that fails for any reason, it falls back to
// notify-send directly -- proven to work from a non-session process.
func notifyOwner(message string) error {
	if err := llmNotify(message); err == nil {
		return nil
	}
	return shellNotify(message)
}

func headlessNotify(message string) error {
	prompt := fmt.Sprintf("Call the PushNotification tool with status=\"proactive\" and this exact message: %s", message)
	_, err := llm.Run(prompt, llm.RunOpts{Model: "haiku", AllowedTools: []string{"PushNotification"}})
	return err
}

func desktopNotify(message string) error {
	return exec.Command("notify-send", "-i", "dialog-error", "FewaFlow: task blocked", message).Run()
}
