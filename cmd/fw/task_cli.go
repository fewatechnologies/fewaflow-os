package main

import (
	"database/sql"
	"fmt"
	"os"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
	"github.com/fewatechnologies/fewaflow-os/internal/sessionstart"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// fwTaskStart is what guard-task's message tells a Claude agent to run:
// `fw task start "<title>"`. It creates+claims a task in one step and binds
// it to THIS session, so the board shows the edit under a real task.
//
// The hard part: a bare CLI call from Bash has no session_id (the harness
// only puts that in hook payloads, never in a subprocess's environment). This
// reuses the exact technique session registration already relies on: walk up
// the process tree to find the owning Claude process, then look up which
// registered session has that (pid, starttime) — sessions.pid/pid_starttime
// were recorded at registration time for precisely this purpose.
func fwTaskStart(title string) int { return fwTaskStartForSession(title, "") }

// parseTaskStartArgs keeps the original `fw task start "title"` form and
// adds an explicit session form for harnesses such as Codex. A Codex hook can
// expose its stable session id as context, while a later shell command has no
// portable way to rediscover it from its process tree.
func parseTaskStartArgs(args []string) (title, sessionID string) {
	if len(args) > 0 && args[0] == "--session" {
		if len(args) < 3 {
			return "", ""
		}
		return args[2], args[1]
	}
	if len(args) >= 1 {
		return args[0], ""
	}
	return "", ""
}

func fwTaskStartForSession(title, requestedSID string) int {
	if title == "" {
		fmt.Fprintln(os.Stderr, "usage: fw task start [--session <session-id>] \"<short title>\"")
		return 64
	}
	s, err := openStore()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw task start: %v\n", err)
		return 1
	}
	defer s.Close()

	var sid string
	var projectID int64
	if requestedSID != "" {
		err = s.Read(func(db *sql.DB) error {
			return db.QueryRow(`SELECT sid, project_id FROM sessions WHERE sid=? AND state='live'`, requestedSID).Scan(&sid, &projectID)
		})
	} else {
		pid, starttime := sessionstart.ClaudeAncestor()
		if pid == 0 {
			fmt.Fprintln(os.Stderr, "fw task start: could not identify the owning session (detached process) — use --session <id> when your harness provides one")
			return 1
		}
		err = s.Read(func(db *sql.DB) error {
			return db.QueryRow(`SELECT sid, project_id FROM sessions WHERE pid=? AND pid_starttime=? AND state='live'`,
				pid, starttime).Scan(&sid, &projectID)
		})
	}
	if err != nil {
		if requestedSID != "" {
			fmt.Fprintf(os.Stderr, "fw task start: no live session found for id %q (was the Codex hook registered?): %v\n", requestedSID, err)
		} else {
			fmt.Fprintf(os.Stderr, "fw task start: no live session found for this process (was this session registered?): %v\n", err)
		}
		return 1
	}

	clean, override := store.ParseGearOverride(title)
	gear, risk := store.SuggestGearRisk(clean)
	if override != 0 {
		gear = override
	}
	taskID, err := s.CreateTask(store.NewTask{ProjectID: projectID, Title: clean, Gear: gear, RiskTier: risk, Source: "chat:" + sid})
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw task start: create: %v\n", err)
		return 1
	}
	// claim it directly for this session (bypass the queue — the agent that
	// asked for it is the one doing it)
	if err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE tasks SET owner_sid=?, status='in_progress', claim_seq=claim_seq+1, claimed_at=unixepoch() WHERE id=?`, sid, taskID)
		return err
	}); err != nil {
		fmt.Fprintf(os.Stderr, "fw task start: claim: %v\n", err)
		return 1
	}

	// Bind it into the capability file NOW (don't wait for the 15s refresher)
	// so guard-task sees it on the very next tool call.
	cap, err := capfile.Read(sid)
	if err != nil {
		cap = capfile.Capability{ProjectID: projectID}
	}
	cap.SID = sid
	tid := taskID
	cap.TaskID = &tid
	cap.ExpiresAt = time.Now().Add(capfile.TTL) // valid immediately; the daemon's refresher extends it from here
	if err := capfile.Write(cap); err != nil {
		fmt.Fprintf(os.Stderr, "fw task start: warning: could not update capability: %v\n", err)
	}

	fmt.Printf("T-%d bound to this session · gear %d · %s\n", taskID, gear, risk)
	return 0
}
