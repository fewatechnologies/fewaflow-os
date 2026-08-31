package store

import "database/sql"

// ReviewConfig is a project's Auto Review setup (spec: set once per project,
// not per task; a project with no row just shows Auto Review disabled).
type ReviewConfig struct {
	CheckType   string // "browser" | "emulator" | "none"
	LocalTarget string // browser: URL to hit when the task isn't deployed yet
	ProdTarget  string // browser: URL to hit when the task IS deployed
	EmulatorCmd string // emulator: shell command; exit 0 = pass
}

// GetReviewConfig returns ok=false if the project has no configured check —
// callers must treat that as "Auto Review unavailable," not an error.
func (s *Store) GetReviewConfig(projectID int64) (cfg ReviewConfig, ok bool, err error) {
	err = s.Read(func(db *sql.DB) error {
		var localTarget, prodTarget, emulatorCmd sql.NullString
		e := db.QueryRow(`SELECT check_type, local_target, prod_target, emulator_cmd
			FROM project_review_config WHERE project_id=?`, projectID).
			Scan(&cfg.CheckType, &localTarget, &prodTarget, &emulatorCmd)
		if e == sql.ErrNoRows {
			return nil
		}
		if e != nil {
			return e
		}
		cfg.LocalTarget = localTarget.String
		cfg.ProdTarget = prodTarget.String
		cfg.EmulatorCmd = emulatorCmd.String
		ok = true
		return nil
	})
	return cfg, ok, err
}

// TaskProject returns a task's project_id and deployed flag — Auto Review
// uses deployed to pick LocalTarget vs ProdTarget for a browser check.
func (s *Store) TaskProject(taskID int64) (projectID int64, deployed bool, err error) {
	err = s.Read(func(db *sql.DB) error {
		var d int
		e := db.QueryRow(`SELECT project_id, deployed FROM tasks WHERE id=?`, taskID).Scan(&projectID, &d)
		deployed = d == 1
		return e
	})
	return projectID, deployed, err
}
