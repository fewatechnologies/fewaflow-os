package daemon

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// GET /api/agent?id=<agentId> returns the recent activity of a running subagent,
// read straight from its transcript — real actions, never invented. This is the
// "track progress per agent" surface: the owner clicks an active agent and sees
// exactly what it is doing.
func (d *daemon) handleAgentProgress(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "id required", http.StatusBadRequest)
		return
	}
	path := findAgentTranscript(id)
	if path == "" {
		writeJSON(w, map[string]any{"id": id, "steps": []any{}, "found": false})
		return
	}
	steps := agentSteps(path, 18)
	writeJSON(w, map[string]any{"id": id, "steps": steps, "found": true, "path": path})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// findAgentTranscript locates ~/.claude/projects/**/subagents/agent-<id>.jsonl.
func findAgentTranscript(id string) string {
	root := claudeProjectsDir()
	var found string
	_ = filepath.WalkDir(root, func(path string, de os.DirEntry, err error) error {
		if err != nil || de.IsDir() {
			return nil
		}
		if strings.Contains(path, "/subagents/agent-"+id) && strings.HasSuffix(path, ".jsonl") {
			found = path
			return filepath.SkipAll
		}
		return nil
	})
	return found
}

// agentSteps reads the last n meaningful steps (tool uses + short text) from an
// agent transcript, newest last. A step is what the agent DID, summarised.
func agentSteps(path string, n int) []map[string]any {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	var all []map[string]any
	for sc.Scan() {
		var rec struct {
			Type      string `json:"type"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				Content json.RawMessage `json:"content"`
				Role    string          `json:"role"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil {
			continue
		}
		// content can be a string or an array of blocks
		var blocks []struct {
			Type  string          `json:"type"`
			Name  string          `json:"name"`
			Text  string          `json:"text"`
			Input json.RawMessage `json:"input"`
		}
		if json.Unmarshal(rec.Message.Content, &blocks) != nil {
			continue
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_use":
				all = append(all, map[string]any{"kind": "tool", "name": b.Name, "at": rec.Timestamp, "detail": briefInput(b.Name, b.Input)})
			case "text":
				t := strings.TrimSpace(b.Text)
				if len(t) > 0 {
					if len(t) > 140 {
						t = t[:140] + "…"
					}
					all = append(all, map[string]any{"kind": "text", "at": rec.Timestamp, "detail": t})
				}
			}
		}
	}
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return all
}

// briefInput extracts a one-line hint from a tool input (the command, the file).
func briefInput(name string, raw json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	for _, k := range []string{"command", "file_path", "path", "pattern", "url", "description"} {
		if v, ok := m[k].(string); ok && v != "" {
			v = strings.ReplaceAll(v, "\n", " ")
			if len(v) > 100 {
				v = v[:100] + "…"
			}
			return v
		}
	}
	return ""
}
