package daemon

import (
	"bufio"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// The global inbox: ~/.fewaflow/inbox.md. The owner drops tasks here as
// `[tag] title [gear:N]` lines from anywhere; the daemon routes each to that
// project's queue and marks the source line consumed (it is NEVER deleted — the
// inbox is the only copy of the task TEXT). This is the ONE file the daemon
// watches (spec §10: not the repos — PostToolUse already reports file changes).
//
// A single file is cheap to poll; we re-read it on a 3s ticker rather than take
// on an fsnotify dependency for one path.

func inboxPath() string {
	return filepath.Join(os.Getenv("HOME"), ".fewaflow", "inbox.md")
}

var inboxLine = regexp.MustCompile(`^\s*\[([a-z0-9_.-]+)\]\s+(.*\S)\s*$`)

// startInbox runs the inbox poller until stop is closed.
func (d *daemon) startInbox(stop <-chan struct{}) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	d.drainInbox() // once at boot
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			d.drainInbox()
		}
	}
}

// drainInbox reads the inbox, creates a task for every unconsumed `[tag] title`
// line whose tag matches a registered project, and rewrites those lines as
// consumed. Lines that are already consumed, blank, or comments are left as-is;
// a `[tag]` with no matching project is left untouched (the project may register
// later).
func (d *daemon) drainInbox() {
	path := inboxPath()
	f, err := os.Open(path)
	if err != nil {
		return // no inbox yet is normal
	}
	lines := []string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	f.Close()

	changed := false
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "#") { // consumed/comment
			continue
		}
		m := inboxLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		tag, title := m[1], m[2]
		projectID, ok := d.projectByTag(tag)
		if !ok {
			continue // unknown project — leave for later
		}
		clean, override := store.ParseGearOverride(title)
		gear, risk := store.SuggestGearRisk(clean)
		if override != 0 {
			gear = override
		}
		id, err := d.store.CreateTask(store.NewTask{
			ProjectID: projectID, Title: clean, Gear: gear, RiskTier: risk, Source: "inbox.md",
		})
		if err != nil {
			log.Printf("inbox: create task for [%s]: %v", tag, err)
			continue
		}
		lines[i] = fmt.Sprintf("# T-%d consumed: %s", id, line)
		changed = true
		d.writer.Enqueue(Event{Kind: "task.created", Text: clean})
	}

	if changed {
		// rewrite atomically: temp + rename
		tmp := path + ".tmp"
		if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			log.Printf("inbox: rewrite: %v", err)
			return
		}
		_ = os.Rename(tmp, path)
	}
}

func (d *daemon) projectByTag(tag string) (int64, bool) {
	var id int64
	err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT id FROM projects WHERE tag=?`, tag).Scan(&id)
	})
	if err != nil {
		return 0, false
	}
	return id, true
}
