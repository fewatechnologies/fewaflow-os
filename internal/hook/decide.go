// Package hook is the process invoked as a PreToolUse hook on every Claude
// Code tool call. It is an HTTP client, never a DB opener (spec §3.1): gates
// read the daemon's capability lease (internal/capfile) and, only when they
// need fresher state than the lease carries, POST to the daemon. They never
// open SQLite.
//
// This file carries the exit-code contract in one place. Get it wrong and the
// whole safety system is voided:
//
//  1. Only exit 2 blocks a tool call. Any OTHER non-zero exit is a
//     NON-BLOCKING error to Claude Code -- the tool still runs. So every
//     failure path (panic, malformed stdin, an internal gate error that
//     should fail closed) MUST map to exit 2, never exit 1.
//  2. Fail open on every gate except guard-deploy. A false positive that
//     blocks all git at 3am is the outage that gets the plugin deleted; a
//     missed deploy gate ships an unreviewed migration to prod, which is not
//     recoverable by redeploy.
package hook

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
)

const (
	ExitAllow = 0
	ExitDeny  = 2 // the ONLY blocking code. A gate must NEVER exit 1.
)

// In is the PreToolUse stdin payload. Hooks parse it defensively: unknown
// fields are ignored (forward compatibility -- encoding/json already does
// this by default), but a MISSING critical field (tool_name absent when a
// gate needs it) is a contract break, not a reason to allow. See spec §13.
type In struct {
	SessionID     string         `json:"session_id"`
	AgentID       string         `json:"agent_id"` // present only in subagents
	Cwd           string         `json:"cwd"`
	ToolName      string         `json:"tool_name"`
	ToolInput     map[string]any `json:"tool_input"`
	HookEventName string         `json:"hook_event_name"`
}

// Decision is what a gate wants to happen to the tool call.
type Decision struct {
	Block        bool
	Reason       string
	UpdatedInput map[string]any // prefer rewriting the call over denying it
}

// registry lets gates plug themselves in by name (registerGate), and lets
// tests inject failure modes (a panicking gate) without depending on the real
// internal/gates package. The future gates package registers "guard-git",
// "guard-secret", "guard-worktree" and "guard-deploy" here; until it does,
// evaluate falls back to the stateless checks / daemon reachability below.
var (
	registryMu sync.RWMutex
	registry   = map[string]func(In) (Decision, error){}
)

func registerGate(name string, fn func(In) (Decision, error)) {
	registryMu.Lock()
	defer registryMu.Unlock()
	registry[name] = fn
}

// Run is the single entry point for every gate invocation. It guarantees:
//  1. the PANIC file short-circuits everything, before any I/O;
//  2. EVERY error path -- including a panic in gate logic -- exits 2, never 1.
func Run(gate string, stdin io.Reader, stdout io.Writer) (code int) {
	// (1) Panic switch. FIRST statement, before any I/O. No daemon, no DB, no
	// systemd needed to check it -- a wedged gate must never be able to stop
	// the owner working.
	if _, err := os.Stat(filepath.Join(capfile.Root(), "PANIC")); err == nil {
		return ExitAllow
	}

	// (2) A panic anywhere below (decode, evaluate, a gate itself) must DENY,
	// not fail open. A safety system whose failure mode is "disable the
	// safety" is worse than no safety at all.
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "fewaflow: gate %s panicked: %v (failing closed)\n", gate, r)
			code = ExitDeny
		}
	}()

	// (3) Decode stdin. A contract break (malformed JSON, a schema Claude
	// Code changed under us) is NOT a reason to allow.
	var in In
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		fmt.Fprintf(os.Stderr, "fewaflow: cannot parse hook input: %v (failing closed)\n", err)
		return ExitDeny
	}

	// A gate cannot evaluate anything without knowing which tool is being
	// called. Treat a missing tool_name as the contract break it is, and fail
	// closed unconditionally -- this is not the daemon-down case, so it must
	// not go through the per-gate fail-open policy below.
	if in.ToolName == "" {
		fmt.Fprintln(os.Stderr, "fewaflow: missing tool_name in hook payload (contract break, failing closed)")
		return ExitDeny
	}

	// (4) Evaluate.
	d, err := evaluate(gate, in)
	if err != nil {
		if failsOpen(gate) {
			spool(gate, in) // reconciled by the daemon on recovery
			return ExitAllow
		}
		fmt.Fprintf(os.Stderr, "fewaflow: %s unavailable: %v (failing closed)\n", gate, err)
		return ExitDeny
	}

	// (5) A rewrite beats a deny: emit it and allow.
	if len(d.UpdatedInput) != 0 {
		emit(stdout, map[string]any{"hookSpecificOutput": map[string]any{
			"hookEventName": "PreToolUse", "updatedInput": d.UpdatedInput,
		}})
		return ExitAllow
	}

	// (6) Block — but only ENFORCE mode actually blocks. In shadow mode the
	// gate logs a would_block and ALLOWS (spec §5.4: no gate ships straight to
	// enforce; it must replay clean against the real corpus first). This is the
	// single most important safety property of the rollout: a false positive in
	// a shadow gate is a log line, not a 3am outage.
	if d.Block {
		switch Mode(gate) {
		case ModeEnforce:
			emit(stdout, map[string]any{"hookSpecificOutput": map[string]any{
				"hookEventName": "PreToolUse", "permissionDecision": "deny",
				"permissionDecisionReason": d.Reason,
			}})
			fmt.Fprintln(os.Stderr, d.Reason)
			return ExitDeny
		default: // shadow (and any unpublished gate) — observe, don't block
			spool(gate+".would_block", in)
			return ExitAllow
		}
	}

	// (7) Allow.
	return ExitAllow
}

// failsOpen reports whether gate should ALLOW when it cannot be evaluated
// (daemon unreachable). guard-deploy is the ONLY gate that fails closed --
// see the package doc.
func failsOpen(gate string) bool { return gate != "guard-deploy" }

// evaluate is a thin dispatcher. A registered gate (via registerGate) wins;
// otherwise this falls back to what needs neither a DB nor the daemon
// (guard-git's stateless checks) or, for anything else not yet implemented,
// asks the daemon so Run's fail-open/fail-closed policy has a real error to
// act on. The full gates (Tasks 8-11) register themselves under their
// canonical names and this fallback stops being reached for them.
func evaluate(gate string, in In) (Decision, error) {
	registryMu.RLock()
	fn, ok := registry[gate]
	registryMu.RUnlock()
	if ok {
		return fn(in)
	}

	switch gate {
	case "guard-git":
		cmd, _ := in.ToolInput["command"].(string)
		return StatelessGit(cmd), nil
	default:
		if err := postDaemon(in); err != nil {
			return Decision{}, err
		}
		return Decision{}, nil
	}
}

func emit(w io.Writer, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fewaflow: failed to encode hook output: %v\n", err)
		return
	}
	fmt.Fprintln(w, string(b))
}
