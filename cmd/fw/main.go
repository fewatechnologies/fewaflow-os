package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/fewatechnologies/fewaflow-os/internal/daemon"
	"github.com/fewatechnologies/fewaflow-os/internal/doctor"
	_ "github.com/fewatechnologies/fewaflow-os/internal/gates" // side-effect: registers the four gates
	"github.com/fewatechnologies/fewaflow-os/internal/hook"
	"github.com/fewatechnologies/fewaflow-os/internal/replay"
	"github.com/fewatechnologies/fewaflow-os/internal/sessionstart"
)

func dbPath() string {
	return filepath.Join(os.Getenv("HOME"), ".fewaflow", "fewaflow.db")
}

// panicPath is the daemon-free kill switch. `fw panic` creates it; the hook
// short-circuits on it before any I/O.
func panicPath() string {
	return filepath.Join(os.Getenv("HOME"), ".fewaflow", "PANIC")
}

// Version is the fw build version, independent of the Claude Code harness version.
var Version = "0.1.0-dev"

// dispatch returns the process exit code.
//
// EXIT CODE CONTRACT (load-bearing — see the spec, Global Constraints):
//
//	2  = gate DENY. Claude Code blocks the tool call.
//	0  = allow / success.
//	64 = usage error (EX_USAGE).
//
// Any OTHER non-zero code is treated by Claude Code as a NON-BLOCKING error —
// the tool STILL RUNS. So a gate must never exit 1 on an internal failure; it
// must exit 2. A safety system whose failure mode is "disable the safety" is
// worse than no safety at all. Enforced in internal/hook/decide.go.
func dispatch(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: fw <serve|hook|doctor|task|agent|index|worktree|panic|unpanic|version>")
		return 64
	}
	switch args[1] {
	case "version":
		fmt.Println(Version)
		return 0

	case "serve":
		// The always-on daemon. Returns only on fatal error.
		if err := daemon.Run(daemon.Config{Addr: "127.0.0.1:4601", DBPath: dbPath()}); err != nil {
			fmt.Fprintf(os.Stderr, "fw serve: %v\n", err)
			return 1 // a daemon-start failure is NOT a gate denial; 1 is correct here
		}
		return 0

	case "hook":
		if len(args) < 3 {
			fmt.Fprintln(os.Stderr, "usage: fw hook <gate-name> | fw hook --replay <gate> [globs...]")
			return 64
		}
		// Lifecycle hooks (not gates). These register/deregister the session with
		// the daemon and MUST NEVER block the chat — RunStart/RunEnd always
		// return 0, even when the daemon is down.
		switch args[2] {
		case "session-start":
			return sessionstart.RunStart(os.Stdin)
		case "codex-start":
			return sessionstart.RunCodexStart(os.Stdin)
		case "codex-heartbeat":
			return sessionstart.RunCodexHeartbeat(os.Stdin)
		case "codex-prompt":
			return sessionstart.RunPrompt(os.Stdin, "codex")
		case "claude-prompt":
			return sessionstart.RunPrompt(os.Stdin, "claude")
		case "session-end":
			return sessionstart.RunEnd(os.Stdin)
		case "post-tool":
			return 0 // PostToolUse reconciler is Phase 2; no-op for now
		}
		// `fw hook --replay <gate> [globs...]` — the CI safety check. A gate that
		// blocks ANY real historical call has a false positive; exit non-zero so
		// CI fails and the gate is never promoted to enforce (spec §5.4).
		if args[2] == "--replay" {
			if len(args) < 4 {
				fmt.Fprintln(os.Stderr, "usage: fw hook --replay <gate> [globs...]")
				return 64
			}
			gate := args[3]
			globs := args[4:]
			if len(globs) == 0 {
				globs = []string{"testdata/corpus/*.jsonl"}
			}
			rep, err := replay.Replay(globs, gate)
			if err != nil {
				fmt.Fprintf(os.Stderr, "fw hook --replay: %v\n", err)
				return 1
			}
			fmt.Print(replay.FormatReport(gate, rep))
			if rep.Blocked > 0 || rep.Errors > 0 {
				return 1 // a false positive (or an error) blocks promotion
			}
			return 0
		}
		// A PreToolUse gate. hook.Run OWNS the exit code and guarantees the
		// exit-2-always contract — do not remap it here.
		return hook.Run(args[2], os.Stdin, os.Stdout)

	case "doctor":
		// fw doctor [--selftest|--preflight] — audit the estate; gates prove
		// they still block via the selftest canary (spec §13).
		var reps []doctor.Report
		mode := ""
		if len(args) >= 3 {
			mode = args[2]
		}
		switch mode {
		case "--preflight":
			reps = append(reps, doctor.Preflight(dbPath(), "127.0.0.1:4601"))
		case "--selftest":
			reps = append(reps, doctor.Selftest())
		default:
			reps = append(reps, doctor.Preflight(dbPath(), "127.0.0.1:4601"), doctor.Selftest())
		}
		allOK := true
		for _, rep := range reps {
			for _, c := range rep.Checks {
				mark := "ok"
				if !c.OK {
					mark = "FAIL"
					allOK = false
				}
				fmt.Printf("[%-4s] %s", mark, c.Name)
				if c.Detail != "" {
					fmt.Printf(" — %s", c.Detail)
				}
				fmt.Println()
			}
		}
		if !allOK {
			return 1
		}
		return 0

	case "task":
		if len(args) >= 3 && args[2] == "start" {
			title, sid := parseTaskStartArgs(args[3:])
			return fwTaskStartForSession(title, sid)
		}
		fmt.Fprintln(os.Stderr, "usage: fw task start [--session <session-id>] \"<title>\"")
		return 64

	case "agent":
		return fwAgent(args[2:])

	case "index":
		return fwIndex()

	case "worktree":
		// `fw worktree add <path> <branch>` — the tracked replacement for
		// `git worktree add` (which guard-git blocks). Writes the row BEFORE the
		// tree so an orphan is a harmless row, never an invisible untracked tree.
		if len(args) >= 5 && args[2] == "add" {
			return fwWorktreeAdd(args[3], args[4])
		}
		if len(args) >= 4 && args[2] == "list" {
			return fwWorktreeList(args[3])
		}
		fmt.Fprintln(os.Stderr, "usage: fw worktree add <path> <branch> | fw worktree list <repo-dir>")
		return 64

	case "panic":
		// Disable every gate instantly, with no daemon and no DB.
		if err := os.MkdirAll(filepath.Dir(panicPath()), 0o755); err != nil {
			fmt.Fprintf(os.Stderr, "fw panic: %v\n", err)
			return 1
		}
		if err := os.WriteFile(panicPath(), []byte("gates disabled by `fw panic`\n"), 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "fw panic: %v\n", err)
			return 1
		}
		fmt.Println("PANIC set — every gate is now a no-op. Run `fw unpanic` to restore.")
		return 0

	case "unpanic":
		if err := os.Remove(panicPath()); err != nil && !os.IsNotExist(err) {
			fmt.Fprintf(os.Stderr, "fw unpanic: %v\n", err)
			return 1
		}
		fmt.Println("PANIC cleared — gates re-enabled.")
		return 0

	default:
		fmt.Fprintf(os.Stderr, "fw: unknown command %q\n", args[1])
		return 64
	}
}

func main() { os.Exit(dispatch(os.Args)) }
