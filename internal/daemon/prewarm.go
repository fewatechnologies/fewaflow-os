package daemon

import (
	"database/sql"
	"log"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/index"
)

// startPrewarm keeps every registered repo's repo_map warm at LOW priority, so
// /fw-start is a SELECT (never a 3-15s tree-sitter parse). It refreshes one repo
// per tick, incrementally (only changed blobs re-parse), so it never spikes CPU.
// GetMap at session start reads the result; it never triggers a build.
func (d *daemon) startPrewarm(stop <-chan struct{}) {
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	d.prewarmOnce() // once at boot so commits/index populate immediately
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			d.prewarmOnce()
		}
	}
}

func (d *daemon) prewarmOnce() {
	type repo struct {
		id  int64
		gcd string
	}
	var repos []repo
	err := d.store.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT id, git_common_dir FROM repos`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r repo
			if err := rows.Scan(&r.id, &r.gcd); err != nil {
				return err
			}
			repos = append(repos, r)
		}
		return rows.Err()
	})
	if err != nil {
		return
	}
	var dirs []string
	for _, r := range repos {
		// git_common_dir is <repo>/.git; index the working tree (its parent).
		dir := r.gcd
		if len(dir) > 5 && dir[len(dir)-5:] == "/.git" {
			dir = dir[:len(dir)-5]
		}
		dirs = append(dirs, dir)
		if _, err := index.Refresh(d.store, r.id, dir); err != nil {
			log.Printf("prewarm: repo %d (%s): %v", r.id, dir, err)
		}
	}
	d.tel.refreshCommits(dirs, time.Now())
}
