package daemon

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"syscall"
	"time"
)

// GET /api/state returns the whole dashboard state as ONE JSON object, in the
// exact shape the dashboard's client expects (see plugin/dashboard). It is the
// real-data replacement for the mockup's hardcoded `const DB`. Every count in
// the UI is DERIVED from these arrays, so this endpoint is the single source of
// truth the browser reconciles against.
//
// Timestamps are emitted as absolute milliseconds (unix_seconds*1000) so the
// client's since()/hms() helpers (which do Date.now()-t) work directly.
func (d *daemon) handleAPIState(w http.ResponseWriter, r *http.Request) {
	state := map[string]any{
		"projects":              []any{},
		"repos":                 []any{},
		"sessions":              []any{},
		"tasks":                 []any{},
		"agents":                []any{},
		"questions":             []any{},
		"usage":                 []any{},
		"activity_daily":        []any{},
		"ledger":                []any{},
		"denials":               []any{},
		"gates":                 []any{},
		"project_review_config": []any{},
		"feedback_runs":         []any{},
		"master_breaker":        map[string]any{"trip_count": 0, "tripped": false},
	}

	err := d.store.Read(func(db *sql.DB) error {
		if v, err := scanProjects(db); err != nil {
			return err
		} else {
			state["projects"] = v
		}
		if v, err := scanRepos(db); err != nil {
			return err
		} else {
			state["repos"] = v
		}
		if v, err := scanSessions(db); err != nil {
			return err
		} else {
			state["sessions"] = v
		}
		if v, err := scanTasks(db); err != nil {
			return err
		} else {
			state["tasks"] = v
		}
		if v, err := scanAgents(db); err != nil {
			return err
		} else {
			state["agents"] = v
		}
		if v, err := scanQuestions(db); err != nil {
			return err
		} else {
			state["questions"] = v
		}
		if v, err := scanGates(db); err != nil {
			return err
		} else {
			state["gates"] = v
		}
		if v, err := scanProjectReviewConfig(db); err != nil {
			return err
		} else {
			state["project_review_config"] = v
		}
		if v, err := scanMasterBreaker(db); err != nil {
			return err
		} else {
			state["master_breaker"] = v
		}
		if v, err := scanFeedbackRuns(db); err != nil {
			return err
		} else {
			state["feedback_runs"] = v
		}
		if v, err := scanActivityDaily(db); err != nil {
			return err
		} else {
			state["activity_daily"] = v
		}
		return nil
	})
	if err != nil {
		http.Error(w, "state read failed: "+err.Error(), http.StatusInternalServerError)
		return
	}

	state["health"] = d.health()

	// Telemetry read from Claude Code's own transcripts (real data, now).
	daily, commitDaily, activeAgents, commits, byProject, work, byModel, modelPeriods := d.tel.snapshot()
	if daily == nil {
		daily = []map[string]any{}
	}
	if commitDaily == nil {
		commitDaily = []map[string]any{}
	}
	if work == nil {
		work = []workItem{}
	}
	if byModel == nil {
		byModel = []map[string]any{}
	}
	if modelPeriods == nil {
		modelPeriods = []map[string]any{}
	}
	state["usage_daily"] = daily
	state["commit_daily"] = commitDaily
	now := time.Now()
	state["activity_windows"] = activityWindows(now)
	activityDaily, _ := state["activity_daily"].([]map[string]any)
	state["activity_streak"] = calculateActivityStreak(activityDaily, daily, commitDaily, now)
	state["active_agents"] = activeAgents
	state["agents_by_project"] = byProject
	state["commits_today"] = commits
	state["work"] = work
	state["usage_by_model"] = byModel
	state["usage_by_model_period"] = modelPeriods
	state["reasoning_effort_by_session"] = d.tel.reasoningEfforts()

	// Claude Code session/weekly limit utilisation, polled live from
	// /api/oauth/usage (the only source of a true limit — see limits.go).
	state["claude_limits"] = d.lim.snapshot()
	// Codex writes its account window report to local token_count events. This
	// is provider data, not a token-volume estimate; see codex_limits.go.
	state["codex_limits"] = d.codexLim.snapshot()

	// Today's cached "since you've been away" briefing, if the ticker has
	// already generated one (briefing.go). Deliberately NOT nested inside
	// the d.store.Read(...) block above: TodayBriefing opens its own Read,
	// and calling it as its own independent Read here is simply cleaner than
	// threading it through the outer closure -- not a correctness
	// requirement. The store's read pool allows multiple concurrent
	// connections (store.go's SetMaxOpenConns(4) on the read handle; only the
	// single WRITER connection is capped at 1), so a nested read would work
	// fine too. A read failure here is logged and skipped rather than
	// failing the whole /api/state response -- the dashboard already treats
	// a missing "briefing" key as "no banner", exactly like any other day
	// with nothing cached yet.
	if text, date, ok, err := d.store.TodayBriefing(); err != nil {
		log.Printf("fw serve: GET /api/state: TodayBriefing: %v", err)
	} else if ok {
		state["briefing"] = map[string]any{"text": text, "date": date}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(state)
}

func scanFeedbackRuns(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT id,task_id,status,detail,created_at*1000,COALESCE(started_at,0)*1000,COALESCE(finished_at,0)*1000 FROM feedback_runs ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, taskID, created, started, finished int64
		var status, detail string
		if err := rows.Scan(&id, &taskID, &status, &detail, &created, &started, &finished); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "task_id": taskID, "status": status, "detail": detail, "created": created, "started": started, "finished": finished})
	}
	return out, rows.Err()
}

// scanActivityDaily powers the contribution calendar from FewaFlow's own
// provider-neutral records. Claude token usage is still shown separately,
// but Codex chats/tasks/agents/events now light the calendar too.
func scanActivityDaily(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`
		SELECT day, SUM(n) FROM (
			SELECT date(at,'unixepoch','localtime') day, count(*) n FROM events WHERE at >= unixepoch('now','-365 days') GROUP BY day
			UNION ALL SELECT date(created_at,'unixepoch','localtime'), count(*) FROM tasks WHERE created_at >= unixepoch('now','-365 days') GROUP BY 1
			UNION ALL SELECT date(claimed_at,'unixepoch','localtime'), count(*) FROM tasks WHERE claimed_at >= unixepoch('now','-365 days') GROUP BY 1
			UNION ALL SELECT date(review_at,'unixepoch','localtime'), count(*) FROM tasks WHERE review_at >= unixepoch('now','-365 days') GROUP BY 1
			UNION ALL SELECT date(done_at,'unixepoch','localtime'), count(*) FROM tasks WHERE done_at >= unixepoch('now','-365 days') GROUP BY 1
			UNION ALL SELECT date(started_at,'unixepoch','localtime'), count(*) FROM sessions WHERE started_at >= unixepoch('now','-365 days') GROUP BY 1
			UNION ALL SELECT date(seen_at,'unixepoch','localtime'), count(*) FROM sessions WHERE seen_at >= unixepoch('now','-365 days') GROUP BY 1
			UNION ALL SELECT date(started_at,'unixepoch','localtime'), count(*) FROM agents WHERE started_at >= unixepoch('now','-365 days') GROUP BY 1
			UNION ALL SELECT date(last_activity_at,'unixepoch','localtime'), count(*) FROM agents WHERE last_activity_at >= unixepoch('now','-365 days') GROUP BY 1
			UNION ALL SELECT date(ended_at,'unixepoch','localtime'), count(*) FROM agents WHERE ended_at >= unixepoch('now','-365 days') GROUP BY 1
			UNION ALL SELECT date(at,'unixepoch','localtime'), count(*) FROM master_log WHERE at >= unixepoch('now','-365 days') GROUP BY 1
		) WHERE day IS NOT NULL AND day >= date('now','-365 days','localtime')
		GROUP BY day ORDER BY day`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var day string
		var count int64
		if err := rows.Scan(&day, &count); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"d": day, "count": count})
	}
	return out, rows.Err()
}

// health reports the live daemon/disk/gate status the footer shows.
func (d *daemon) health() map[string]any {
	h := map[string]any{
		"daemon":         "up",
		"port":           4601,
		"schema_version": 1,
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(d.cfg.DBPath, &st); err == nil {
		freeGB := float64(st.Bavail) * float64(st.Bsize) / (1 << 30)
		totalGB := float64(st.Blocks) * float64(st.Bsize) / (1 << 30)
		if totalGB > 0 {
			h["disk_pct"] = int((totalGB - freeGB) / totalGB * 100)
		}
		h["disk_free"] = int(freeGB)
	}
	return h
}

func scanProjects(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT id,tag,root_path,root_dev,root_ino,name,provisional FROM projects ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, dev, ino int64
		var tag, root, name string
		var prov int
		if err := rows.Scan(&id, &tag, &root, &dev, &ino, &name, &prov); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"id": id, "tag": tag, "root": root, "dev": dev, "ino": ino,
			"name": name, "provisional": prov == 1,
		})
	}
	return out, rows.Err()
}

func scanRepos(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT id,project_id,name,git_common_dir,COALESCE(deploy_legs,'—') FROM repos ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, pid int64
		var name, gcd, legs string
		if err := rows.Scan(&id, &pid, &name, &gcd, &legs); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"id": id, "project_id": pid, "name": name, "gcd": gcd, "legs": legs})
	}
	return out, rows.Err()
}

func scanSessions(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT sid,COALESCE(provider,'unknown'),boot_id,pid,pid_starttime,pgid,host,project_id,repo_id,state,
		started_at*1000, seen_at*1000, COALESCE(branch,''), COALESCE(worktree,''), COALESCE(cwd,'') FROM sessions ORDER BY started_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var sid, provider, boot, host, state, branch, worktree, cwd string
		var pid, pgid, projectID, started, seen int64
		var starttime int64
		var repoID sql.NullInt64
		if err := rows.Scan(&sid, &provider, &boot, &pid, &starttime, &pgid, &host, &projectID, &repoID, &state, &started, &seen, &branch, &worktree, &cwd); err != nil {
			return nil, err
		}
		m := map[string]any{
			"sid": sid, "provider": provider, "boot": boot, "pid": pid, "starttime": starttime, "pgid": pgid,
			"host": host, "project_id": projectID, "state": state,
			"started": started, "seen": seen, "mode": "cli",
			"branch": branch, "worktree": worktree, "cwd": cwd,
		}
		if repoID.Valid {
			m["repo_id"] = repoID.Int64
		} else {
			m["repo_id"] = nil
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanTasks(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT id,project_id,status,gear,risk_tier,claim_seq,owner_sid,branch,
		created_at*1000,claimed_at*1000,review_at*1000,done_at*1000,title,COALESCE(source,''),
		COALESCE(body,''),tests_passed,deployed FROM tasks ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, pid, claimSeq int64
		var status, risk, title, source, body string
		var gear, deployed int
		var ownerSid, branch sql.NullString
		var created, claimed, review, done sql.NullInt64
		var testsPassed sql.NullInt64
		if err := rows.Scan(&id, &pid, &status, &gear, &risk, &claimSeq, &ownerSid, &branch,
			&created, &claimed, &review, &done, &title, &source, &body, &testsPassed, &deployed); err != nil {
			return nil, err
		}
		m := map[string]any{
			"id": id, "p": pid, "status": status, "gear": gear, "risk": risk,
			"claim_seq": claimSeq, "title": title, "source": source,
			"body": body, "deployed": deployed == 1,
		}
		if ownerSid.Valid {
			m["sid"] = ownerSid.String
		}
		if branch.Valid {
			m["branch"] = branch.String
		}
		if created.Valid {
			m["created"] = created.Int64
		}
		if claimed.Valid {
			m["claimed"] = claimed.Int64
		}
		if review.Valid {
			m["review_at"] = review.Int64
		}
		if done.Valid {
			m["done"] = done.Int64
		}
		if testsPassed.Valid {
			m["tests_passed"] = testsPassed.Int64 == 1
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanAgents(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT id,task_id,sid,role,COALESCE(provider,'unknown'),COALESCE(model,''),state,started_at*1000,COALESCE(name,''),
		COALESCE(steps_json,''),steps_done,COALESCE(branch,''),COALESCE(activity_source,'unknown'),COALESCE(last_activity,''),last_activity_at*1000 FROM agents ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, taskID, started int64
		var sid, role, provider, model, state, name, stepsJSON, branch, activitySource, lastActivity string
		var stepsDone int
		var activityAt sql.NullInt64
		if err := rows.Scan(&id, &taskID, &sid, &role, &provider, &model, &state, &started, &name, &stepsJSON, &stepsDone, &branch, &activitySource, &lastActivity, &activityAt); err != nil {
			return nil, err
		}
		var steps []string
		if stepsJSON != "" {
			_ = json.Unmarshal([]byte(stepsJSON), &steps)
		}
		m := map[string]any{
			"id": id, "task": taskID, "sid": sid, "role": role,
			"provider": provider, "model": model, "state": state, "started": started, "in": 0, "out": 0,
			"name": name, "steps": steps, "steps_done": stepsDone, "branch": branch,
			"activity_source": activitySource, "last_activity": lastActivity,
		}
		if activityAt.Valid {
			m["last_activity_at"] = activityAt.Int64
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanProjectReviewConfig(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT project_id,check_type,COALESCE(local_target,''),COALESCE(prod_target,''),COALESCE(emulator_cmd,'')
		FROM project_review_config ORDER BY project_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var pid int64
		var checkType, localTarget, prodTarget, emulatorCmd string
		if err := rows.Scan(&pid, &checkType, &localTarget, &prodTarget, &emulatorCmd); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"project_id": pid, "check_type": checkType,
			"local_target": localTarget, "prod_target": prodTarget, "emulator_cmd": emulatorCmd,
		})
	}
	return out, rows.Err()
}

// scanMasterBreaker reads the master_breaker singleton row (migration 007,
// internal/store/master_breaker.go) so the Supervisor tab can show Master's
// own circuit-breaker health without a second endpoint. window_start/
// tripped_at are emitted as absolute milliseconds, matching every other
// timestamp this poll returns, and are omitted entirely while NULL (never
// backfilled to 0, which would read as "epoch").
func scanMasterBreaker(db *sql.DB) (map[string]any, error) {
	var tripCount, tripped int
	var windowStart, trippedAt sql.NullInt64
	err := db.QueryRow(`SELECT trip_count, window_start, tripped, tripped_at FROM master_breaker WHERE id=1`).
		Scan(&tripCount, &windowStart, &tripped, &trippedAt)
	if err != nil {
		return nil, err
	}
	m := map[string]any{"trip_count": tripCount, "tripped": tripped == 1}
	if windowStart.Valid {
		m["window_start"] = windowStart.Int64 * 1000
	}
	if trippedAt.Valid {
		m["tripped_at"] = trippedAt.Int64 * 1000
	}
	return m, nil
}

func scanQuestions(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT id,project_id,task_id,sid,agent_id,asked_at*1000,question,COALESCE(options_json,''),answer
		FROM questions ORDER BY asked_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, pid, taskID, asked int64
		var sid, q string
		var agentID sql.NullString
		var options, answer sql.NullString
		if err := rows.Scan(&id, &pid, &taskID, &sid, &agentID, &asked, &q, &options, &answer); err != nil {
			return nil, err
		}
		m := map[string]any{
			"id": id, "project_id": pid, "task_id": taskID, "sid": sid,
			"asked": asked, "q": q,
		}
		if agentID.Valid {
			m["agent_id"] = agentID.String
		}
		if answer.Valid && answer.String != "" {
			m["answered_at"] = asked
			m["answer"] = answer.String
		}
		var opts []string
		if options.Valid && options.String != "" {
			_ = json.Unmarshal([]byte(options.String), &opts)
		}
		m["options"] = opts
		out = append(out, m)
	}
	return out, rows.Err()
}

func scanGates(db *sql.DB) ([]map[string]any, error) {
	rows, err := db.Query(`SELECT name,mode FROM gates ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var name, mode string
		if err := rows.Scan(&name, &mode); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{"name": name, "mode": mode, "would": 0, "blocked": 0})
	}
	return out, rows.Err()
}

// POST /api/master/reset clears Master's own circuit breaker -- an explicit
// owner action, never automatic (Decompose/Review refuse to call the LLM at
// all while tripped, so nothing else clears it).
func (d *daemon) handleMasterReset(w http.ResponseWriter, r *http.Request) {
	if err := d.store.ResetMasterBreaker(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
