package daemon

import (
	"bufio"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

const codexResponsePollInterval = 4 * time.Second

type codexResponseCandidate struct {
	taskID       int64
	sid          string
	after        int64
	lastResponse string
}

type codexRolloutLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexMessagePayload struct {
	Type    string `json:"type"`
	Role    string `json:"role"`
	Phase   string `json:"phase"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

func (d *daemon) runCodexResponseReconciler(stop <-chan struct{}) {
	home, err := os.UserHomeDir()
	if err != nil {
		log.Printf("fw serve: Codex response tracking disabled: %v", err)
		return
	}
	root := filepath.Join(home, ".codex", "sessions")
	tick := func() {
		if _, err := d.reconcileCodexResponses(root); err != nil {
			log.Printf("fw serve: collect Codex final replies: %v", err)
		}
	}
	tick()
	ticker := time.NewTicker(codexResponsePollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			tick()
		case <-stop:
			return
		}
	}
}

// reconcileCodexResponses is one deterministic scan, kept separate from the
// ticker so tests can verify the lifecycle without sleeping.
func (d *daemon) reconcileCodexResponses(root string) (int, error) {
	candidates, err := codexResponseCandidates(d.store)
	if err != nil {
		return 0, err
	}
	completed := 0
	for _, candidate := range candidates {
		path, err := codexRolloutPath(root, candidate.sid)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return completed, err
		}
		response, _, err := latestCodexFinal(path, candidate.after, candidate.lastResponse)
		if err != nil {
			return completed, fmt.Errorf("task %d: %w", candidate.taskID, err)
		}
		if response == "" {
			continue
		}
		if err := d.store.RecordAgentFinal(candidate.taskID, candidate.sid, response); err != nil {
			if errors.Is(err, store.ErrInvalidTransition) {
				continue
			}
			return completed, fmt.Errorf("task %d: %w", candidate.taskID, err)
		}
		id := candidate.taskID
		d.writer.Enqueue(Event{Kind: "task.ready", TaskID: &id, SID: candidate.sid, Text: "Final reply is ready for you to check"})
		completed++
	}
	return completed, nil
}

func codexResponseCandidates(s *store.Store) ([]codexResponseCandidate, error) {
	var out []codexResponseCandidate
	err := s.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT t.id,t.owner_sid,
			COALESCE((SELECT a.last_activity_at FROM agents a WHERE a.task_id=t.id AND a.sid=t.owner_sid ORDER BY a.id DESC LIMIT 1),t.claimed_at,t.created_at),
			COALESCE((SELECT a.result FROM agents a WHERE a.task_id=t.id AND a.sid=t.owner_sid ORDER BY a.id DESC LIMIT 1),'')
			FROM tasks t JOIN sessions s ON s.sid=t.owner_sid
			WHERE t.status IN ('in_progress','rework') AND s.provider IN ('codex','openai','chatgpt')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var candidate codexResponseCandidate
			if err := rows.Scan(&candidate.taskID, &candidate.sid, &candidate.after, &candidate.lastResponse); err != nil {
				return err
			}
			out = append(out, candidate)
		}
		return rows.Err()
	})
	return out, err
}

func codexRolloutPath(root, sid string) (string, error) {
	if strings.TrimSpace(sid) == "" || strings.ContainsAny(sid, `/\\`) {
		return "", os.ErrNotExist
	}
	matches, err := filepath.Glob(filepath.Join(root, "*", "*", "*", "*"+sid+"*.jsonl"))
	if err != nil {
		return "", err
	}
	if len(matches) == 0 {
		return "", os.ErrNotExist
	}
	return matches[len(matches)-1], nil
}

// latestCodexFinal returns the newest assistant final_answer after the task's
// latest prompt. Commentary and intermediate agent messages are ignored.
func latestCodexFinal(path string, afterUnix int64, lastResponse string) (string, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}, err
	}
	defer f.Close()

	var latest string
	var latestAt time.Time
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		var line codexRolloutLine
		if json.Unmarshal(scanner.Bytes(), &line) != nil || line.Type != "response_item" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, line.Timestamp)
		if err != nil || at.Unix() < afterUnix {
			continue
		}
		var payload codexMessagePayload
		if json.Unmarshal(line.Payload, &payload) != nil || payload.Type != "message" {
			continue
		}
		// A later user message invalidates every final answer seen before it,
		// including the rare case where both events share one Unix second.
		// JSONL order is the authoritative turn order here.
		if payload.Role == "user" {
			latest, latestAt = "", time.Time{}
			continue
		}
		if payload.Role != "assistant" || payload.Phase != "final_answer" {
			continue
		}
		var parts []string
		for _, content := range payload.Content {
			if content.Type == "output_text" && strings.TrimSpace(content.Text) != "" {
				parts = append(parts, content.Text)
			}
		}
		response := strings.TrimSpace(strings.Join(parts, "\n"))
		if response == "" || response == strings.TrimSpace(lastResponse) || at.Before(latestAt) {
			continue
		}
		latest, latestAt = response, at
	}
	if err := scanner.Err(); err != nil {
		return "", time.Time{}, err
	}
	return latest, latestAt, nil
}
