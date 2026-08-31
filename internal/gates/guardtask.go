package gates

import (
	"fmt"

	"github.com/fewatechnologies/fewaflow-os/internal/hook"
)

// GuardTask is the "required task routing" gate: an Edit/Write with no task
// bound to the session's capability is flagged. Like every gate it returns a
// RAW decision on the merits — hook.Run applies shadow/enforce centrally, so
// this ships observing-only until the owner promotes it (spec §5.4). That
// matters here specifically: work is live right now (a security re-review is
// in flight) and this gate must not be able to interrupt it on day one.
//
// The fix is always a rewrite, never a bare block: `fw task start "<title>"`
// creates+claims a task in one call, so the agent can self-correct in seconds
// without losing its place.
func GuardTask(in hook.In) (hook.Decision, error) {
	if in.ToolName != "Edit" && in.ToolName != "Write" && in.ToolName != "NotebookEdit" {
		return hook.Decision{}, nil
	}
	cap, err := hook.ReadCapability(in.SessionID)
	if err != nil {
		// no live capability -> can't verify -> allow (this is not guard-deploy)
		return hook.Decision{}, nil
	}
	if cap.TaskID != nil {
		return hook.Decision{}, nil // already bound to a task
	}
	return hook.Decision{
		Reason: fmt.Sprintf(
			"no fewaflow task is bound to this session yet. Run `fw task start \"<short title>\"` "+
				"once, then continue — it claims/creates a task in one step and the board will show "+
				"this edit under a real task instead of a raw prompt. (shadow: observed, not blocked)",
		),
		Block: true,
	}, nil
}

func init() { hook.Register("guard-task", GuardTask) }
