// Package sessionstart implements the two client-side halves of the
// "all sessions aware" milestone (spec §6): the SessionStart and SessionEnd
// hook clients that the plugin (plugin/hooks/hooks.json) wires up as
// `fw hook session-start` / `fw hook session-end`.
//
// Both entry points obey one rule above all else: THEY MUST NEVER FAIL THE
// CHAT. session-start does mechanical registration only -- it never claims
// work (spec §6.2) -- and session-end is explicitly a fast-path optimisation
// that nothing load-bearing may depend on, because its hook budget (1.5s) is
// fixed by the harness and a plugin cannot raise it (spec §5.5). So every
// error path here is a stderr note and exit 0, never a non-zero exit.
package sessionstart

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/proc"
)

// daemonSessionURL / daemonSessionEndURL are the ONE place this package talks
// to the daemon. Never :4600 (bridge.mjs) and never :80 (nginx) -- see spec
// Global Constraints / §12.1 blocker #1.
const (
	daemonSessionURL    = "http://127.0.0.1:4601/session"
	daemonSessionEndURL = "http://127.0.0.1:4601/session-end"
)

// startHTTPClient bounds the RunStart daemon round trip. SessionStart's hook
// budget is 10s (plugin/hooks/hooks.json); a few seconds of headroom keeps a
// slow or unreachable daemon from ever making the chat visibly hang.
var startHTTPClient = &http.Client{Timeout: 3 * time.Second}

// endHTTPClient is deliberately tighter: SessionEnd's budget is 1.5s and a
// plugin cannot raise it (spec §5.5), so this call must return well inside
// that even on a slow loopback hop.
var endHTTPClient = &http.Client{Timeout: 1 * time.Second}

// maxAncestorWalk bounds claudeAncestor's PPID walk so a malformed /proc
// tree (a ppid cycle, a container weirdness) can never loop forever.
const maxAncestorWalk = 32

// startIn is the subset of the SessionStart stdin payload this package cares
// about. Per the harness contract the payload carries at least
// {session_id, cwd, hook_event_name, source}; unknown fields are ignored
// (encoding/json's default) and any of these may be absent -- a hook that
// cannot fully parse its own contract still must not fail the chat, so every
// field is read defensively below.
type startIn struct {
	SessionID     string `json:"session_id"`
	Cwd           string `json:"cwd"`
	HookEventName string `json:"hook_event_name"`
	Source        string `json:"source"`
	Model         string `json:"model"`
}

// promptIn is the documented UserPromptSubmit payload subset. The prompt is
// used solely to title the first task for a session; FewaFlow never reads a
// provider transcript to infer work.
type promptIn struct {
	startIn
	Prompt string `json:"prompt"`
}

// sessionPostBody mirrors the daemon's POST /session contract
// (internal/daemon/serve.go: sessionRequest) -- NOT imported directly,
// because this package must stay an HTTP client only (spec §3.1) and must
// not gain a compile-time dependency on internal/daemon.
type sessionPostBody struct {
	SID          string `json:"sid"`
	Provider     string `json:"provider"`
	BootID       string `json:"boot_id"`
	PID          int    `json:"pid"`
	PIDStarttime uint64 `json:"pid_starttime"`
	PGID         int    `json:"pgid"`
	Host         string `json:"host"`
	RootPath     string `json:"root_path"`
	Cwd          string `json:"cwd"`
}

// sessionPostResponse is read best-effort. The daemon does not yet return an
// unclaimed-task count (Phase 1 stub) but this tolerates it arriving later
// without a client-side change: a missing/absent field just means the
// context line below stays generic.
type sessionPostResponse struct {
	UnclaimedTasks *int `json:"unclaimed_tasks"`
}

type promptPostBody struct {
	SID      string `json:"sid"`
	Prompt   string `json:"prompt"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

// RunStart is the `fw hook session-start` entry point. It parses the
// SessionStart payload, resolves a best-effort (pid, starttime) for the
// owning chat process, and registers the session with the daemon. It ALWAYS
// returns 0: SessionStart hook output can inject context, but its exit code
// never blocks the chat, and this package treats every failure -- a
// malformed payload, an unreachable daemon, a proc/2 read error -- as
// "note it on stderr and move on", never as a reason to stop.
func RunStart(stdin io.Reader) (code int) {
	return runStart(stdin, "claude", true)
}

// RunCodexStart registers a Codex session through the same daemon contract as
// Claude. Codex's documented SessionStart payload supplies a stable session
// id and cwd, so no transcript parsing or private-file dependency is needed.
// The returned context explains the automatic prompt tracking and owner-facing
// language rule; the first normal prompt creates the task itself.
func RunCodexStart(stdin io.Reader) (code int) {
	return runStart(stdin, "codex", true)
}

// RunCodexHeartbeat refreshes a session when Codex completes a local tool.
// PostToolUse supplies the same stable session_id and cwd as SessionStart,
// but supports no SessionStart context output, so this intentionally writes
// nothing to stdout. It remains non-blocking just like every lifecycle hook.
func RunCodexHeartbeat(stdin io.Reader) (code int) {
	return runStart(stdin, "codex", false)
}

// RunPrompt automatically creates and claims the first work card for a
// session. Later prompts keep that same card active until it is reviewed or
// completed, so ordinary back-and-forth does not create a task flood.
func RunPrompt(stdin io.Reader, provider string) (code int) {
	var in promptIn
	if err := json.NewDecoder(stdin).Decode(&in); err != nil || in.SessionID == "" || strings.TrimSpace(in.Prompt) == "" {
		return 0
	}
	if _, err := registerSession(in.startIn, provider); err != nil {
		fmt.Fprintf(os.Stderr, "fewaflow: prompt hook: %v (chat continues untracked)\n", err)
		return 0
	}
	if err := postPrompt(promptPostBody{SID: in.SessionID, Prompt: in.Prompt, Provider: provider, Model: in.Model}); err != nil {
		fmt.Fprintf(os.Stderr, "fewaflow: prompt hook: %v (chat continues untracked)\n", err)
	}
	return 0
}

func runStart(stdin io.Reader, provider string, emitSessionContext bool) (code int) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "fewaflow: session-start recovered from a panic: %v (chat continues unregistered)\n", r)
			code = 0
		}
	}()

	var in startIn
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		fmt.Fprintf(os.Stderr, "fewaflow: session-start: cannot parse hook payload: %v (skipping registration)\n", err)
		return 0
	}
	if in.SessionID == "" {
		fmt.Fprintln(os.Stderr, "fewaflow: session-start: payload has no session_id (skipping registration)")
		return 0
	}

	resp, err := registerSession(in, provider)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fewaflow: session-start: %v (daemon may be down; chat continues unregistered)\n", err)
		return 0
	}

	if emitSessionContext {
		emitContext(registeredContextLine(provider, in.SessionID, resp.UnclaimedTasks))
	}
	return 0
}

func registerSession(in startIn, provider string) (sessionPostResponse, error) {
	bootID, _, _, pgid, err := proc.Self()
	if err != nil {
		return sessionPostResponse{}, fmt.Errorf("proc.Self: %w", err)
	}

	// THE PID PROBLEM: this hook is its own process, spawned by the chat, and
	// the chat's pid is not in the stdin payload. Best-effort recovery is to
	// walk up the PPID chain until a "claude" ancestor is found; a detached
	// hook (no such ancestor) records pid=0/starttime=0 and the daemon/reaper
	// falls back to seen_at freshness. See claudeAncestor's doc comment.
	pid, starttime := HarnessAncestor(provider)

	host, _ := os.Hostname() // best-effort; empty host is not fatal to onboarding

	body := sessionPostBody{
		SID:          in.SessionID,
		Provider:     provider,
		BootID:       bootID,
		PID:          pid,
		PIDStarttime: starttime,
		PGID:         pgid,
		Host:         host,
		// RootPath and Cwd both carry cwd: session-start has no better signal
		// for root_path than cwd, and the daemon's OnboardFromCwd prefers Cwd
		// when both are present anyway (spec §6.3).
		RootPath: in.Cwd,
		Cwd:      in.Cwd,
	}

	return postSession(body)
}

// endIn is the subset of the SessionEnd stdin payload this package cares
// about.
type endIn struct {
	SessionID string `json:"session_id"`
}

// sessionEndBody is the best-effort POST /session-end body. This endpoint
// may not exist yet -- the reaper is the authoritative cleanup path (spec
// §5.5) -- so RunEnd treats "the daemon returned 404" identically to "the
// daemon is unreachable": both are fine, both exit 0.
type sessionEndBody struct {
	SID string `json:"sid"`
}

// RunEnd is the `fw hook session-end` entry point: a best-effort, fire-and-
// forget notification with a 1s budget (SessionEnd's overall hook budget is
// 1.5s and a plugin cannot raise it -- spec §5.5). It ALWAYS returns 0.
func RunEnd(stdin io.Reader) (code int) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "fewaflow: session-end recovered from a panic: %v\n", r)
			code = 0
		}
	}()

	var in endIn
	if err := json.NewDecoder(stdin).Decode(&in); err != nil {
		fmt.Fprintf(os.Stderr, "fewaflow: session-end: cannot parse hook payload: %v (nothing load-bearing depends on this; the reaper is authoritative)\n", err)
		return 0
	}
	if in.SessionID == "" {
		return 0 // nothing to report; not an error worth a stderr note
	}

	b, err := json.Marshal(sessionEndBody{SID: in.SessionID})
	if err != nil {
		return 0
	}
	req, err := http.NewRequest(http.MethodPost, daemonSessionEndURL, bytes.NewReader(b))
	if err != nil {
		return 0
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := endHTTPClient.Do(req)
	if err != nil {
		// Daemon down, or /session-end simply doesn't exist as a route yet --
		// either way this is a fast-path optimisation only. Say so once, on
		// stderr, and move on; the reaper is authoritative.
		fmt.Fprintf(os.Stderr, "fewaflow: session-end: best-effort notify failed: %v (reaper will reap)\n", err)
		return 0
	}
	defer resp.Body.Close()
	// A non-2xx (e.g. 404 because the route doesn't exist yet) is expected
	// and fine -- see the type doc above.
	return 0
}

// postSession POSTs body to the daemon's /session endpoint and returns its
// (best-effort-decoded) response. A non-2xx status or a transport error is
// returned as an error; RunStart is the sole caller and it always converts
// that into "log and exit 0", never into a blocked chat.
func postSession(body sessionPostBody) (sessionPostResponse, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return sessionPostResponse{}, fmt.Errorf("encode session payload: %w", err)
	}

	req, err := http.NewRequest(http.MethodPost, daemonSessionURL, bytes.NewReader(b))
	if err != nil {
		return sessionPostResponse{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := startHTTPClient.Do(req)
	if err != nil {
		return sessionPostResponse{}, fmt.Errorf("daemon unreachable: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return sessionPostResponse{}, fmt.Errorf("daemon returned %s", resp.Status)
	}

	var out sessionPostResponse
	_ = json.NewDecoder(resp.Body).Decode(&out) // best-effort; today's daemon sends no body at all
	return out, nil
}

func postPrompt(body promptPostBody) error {
	b, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("encode prompt payload: %w", err)
	}
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:4601/session/prompt", bytes.NewReader(b))
	if err != nil {
		return fmt.Errorf("build prompt request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := startHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("prompt daemon unreachable: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("prompt daemon returned %s", resp.Status)
	}
	return nil
}

// registeredContextLine builds the SessionStart additionalContext line. A
// simple confirmation is enough for Phase 1 (per the task); once the daemon
// starts returning unclaimed_tasks, the count is folded in automatically.
func registeredContextLine(provider, sid string, unclaimed *int) string {
	if provider == "codex" {
		return "fewaflow: this Codex chat is tracked automatically. Your first normal prompt creates its work card. When a card is ready to check, an owner reply of 'approve' or 'request changes: <reason>' updates it automatically. Keep owner questions and updates short and easy to understand."
	}
	if unclaimed != nil {
		return fmt.Sprintf(
			"fewaflow: this chat is tracked automatically. %d task(s) are waiting in this project. When a card is ready to check, an owner reply of 'approve' or 'request changes: <reason>' updates it automatically. Keep owner questions and updates short and easy to understand.",
			*unclaimed,
		)
	}
	return "fewaflow: this chat is tracked automatically. When a card is ready to check, an owner reply of 'approve' or 'request changes: <reason>' updates it automatically. Keep owner questions and updates short and easy to understand."
}

// emitContext writes the SessionStart hookSpecificOutput envelope carrying
// additionalContext, per the harness's SessionStart output contract. A
// marshal failure here is not worth stopping over -- it just means no
// context line was injected this session, which is a strict no-op compared
// to today's un-instrumented sessions.
func emitContext(line string) {
	out := map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     "SessionStart",
			"additionalContext": line,
		},
	}
	b, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fewaflow: session-start: failed to encode context output: %v\n", err)
		return
	}
	fmt.Println(string(b))
}

// claudeAncestor walks up the hook's own PPID chain looking for the Claude
// Code CLI process, so a usable (pid, starttime) can be recorded for the
// daemon's reaper.
//
// THE PID PROBLEM: the hook runs as its own process, spawned by the Claude
// chat, and the chat's pid is never present in the stdin payload -- the
// harness gives no pid at all. The pragmatic answer is to read
// /proc/self/stat field 4 (ppid), then /proc/<ppid>/stat, and so on, until a
// process whose /proc/<pid>/cmdline mentions "claude" (the CLI) is found;
// that process IS the chat, and its (pid, starttime) is what the reaper
// needs. This is a best-effort heuristic, not a guarantee: a detached hook
// (backgrounded, reparented to init before this runs) has no such ancestor,
// and claudeAncestor returns (0, 0) in that case -- the daemon/reaper then
// falls back to seen_at freshness for that session, per the task brief.
func ClaudeAncestor() (pid int, starttime uint64) { return HarnessAncestor("claude") }

// HarnessAncestor walks the hook process's parents until it finds the named
// harness. It is deliberately a best-effort liveness hint only: Codex and
// Claude both expose stable hook session ids, while process ancestry can be
// absent for detached hooks.
func HarnessAncestor(harness string) (pid int, starttime uint64) {
	cur := os.Getpid()
	for i := 0; i < maxAncestorWalk; i++ {
		ppid, err := readPPID(cur)
		if err != nil || ppid <= 1 {
			return 0, 0 // reached init (or an unreadable/racy /proc entry): give up
		}
		if isHarnessProcess(ppid, harness) {
			st, err := proc.Starttime(ppid)
			if err != nil {
				// The process we just identified vanished between the
				// cmdline read and the starttime read (a race, not a bug).
				// Nothing left to walk toward; report "not found" rather
				// than a stale/wrong pid.
				return 0, 0
			}
			return ppid, st
		}
		cur = ppid
	}
	return 0, 0
}

// isClaudeProcess reports whether pid's cmdline mentions "claude" -- the
// heuristic identifying the Claude Code CLI process among the hook's
// ancestors. A read failure (the process exited mid-walk, hidepid,
// permissions) is treated as "not it", never as an error worth surfacing --
// callers already handle "not found" as a graceful (0, 0).
func isClaudeProcess(pid int) bool { return isHarnessProcess(pid, "claude") }

func isHarnessProcess(pid int, harness string) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	// /proc/<pid>/cmdline is NUL-separated argv; a space-joined lowercase
	// scan is enough to catch "claude" as either the binary name or an
	// argument, without needing to parse argv[0] precisely.
	s := strings.ToLower(strings.ReplaceAll(string(b), "\x00", " "))
	return strings.Contains(s, strings.ToLower(harness))
}

// readPPID reads field 4 (ppid) of /proc/<pid>/stat. It mirrors
// internal/proc.Starttime's parsing of field 22 -- same comm-may-contain-
// anything handling (skip to the LAST ')', then split on whitespace) -- kept
// local to this package rather than added to internal/proc, since this task
// is scoped to internal/sessionstart only.
func readPPID(pid int) (int, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	s := string(b)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return 0, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	f := strings.Fields(s[i+2:]) // f[0] is field 3 (state); f[1] is field 4 (ppid)
	if len(f) < 2 {
		return 0, fmt.Errorf("short /proc/%d/stat", pid)
	}
	return strconv.Atoi(f[1])
}
