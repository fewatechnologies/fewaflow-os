package daemon

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// reapInterval is how often the tri-state reaper ticks in production.
const reapInterval = 30 * time.Second

// supervisorStaleWindow is how long an agent may go without producing an
// events row before it's considered not-ready (default: 8 minutes, chosen
// to clear a normal long tool call without false-triggering).
const supervisorStaleWindow = 8 * 60

// sseKeepalive is how often an idle SSE client gets a keepalive comment.
const sseKeepalive = 15 * time.Second

// sseClientBuffer bounds each SSE client's outgoing channel. A slow client
// is dropped rather than allowed to grow the daemon's heap (spec §9.5).
const sseClientBuffer = 32

// daemon holds every long-lived component `fw serve` starts. newDaemon is
// the TESTABLE constructor: it wires routes onto an already-open store and
// starts NO background goroutines, so tests can drive .mux directly via
// httptest without a real port and without ticker leakage between tests.
// Call start() (only from Run) to bring up the reaper and capability
// refresher.
type daemon struct {
	cfg       Config
	store     *store.Store
	writer    *Writer
	refresher *CapabilityRefresher
	mux       *http.ServeMux
	degraded  bool

	sseMu      sync.Mutex
	sseClients map[chan string]struct{}

	tel      *telemetry
	lim      *limits
	codexLim *codexLimits

	reapStop chan struct{}
	reapDone chan struct{}

	supervisorStop chan struct{}
	supervisorDone chan struct{}
}

func newDaemon(s *store.Store, cfg Config) *daemon {
	d := &daemon{
		cfg:        cfg,
		store:      s,
		writer:     NewWriter(s),
		refresher:  NewCapabilityRefresher(s),
		sseClients: make(map[chan string]struct{}),
		tel:        newTelemetry(),
		lim:        newLimits(),
		codexLim:   newCodexLimits(),
	}
	d.writer.onFlush = d.broadcastEvent
	d.mux = http.NewServeMux()
	d.routes()
	return d
}

func (d *daemon) routes() {
	d.mux.HandleFunc("GET /healthz", d.handleHealthz)
	d.mux.HandleFunc("POST /hook", d.handleHook)
	d.mux.HandleFunc("POST /session", d.handleSession)
	d.mux.HandleFunc("POST /session-end", d.handleSessionEnd)
	d.mux.HandleFunc("POST /session/prompt", d.handleSessionPrompt)
	d.mux.HandleFunc("POST /api/session/{sid}/project", d.handleMoveSessionProject)
	d.mux.HandleFunc("GET /events", d.handleEvents)
	d.mux.HandleFunc("GET /api/state", d.handleAPIState)
	d.mux.HandleFunc("POST /api/project", d.handleRegisterProject)
	d.mux.HandleFunc("POST /api/task", d.handleCreateTask)
	d.mux.HandleFunc("POST /api/task/{id}/archive", d.handleArchiveBacklogTask)
	d.mux.HandleFunc("POST /api/task/{id}/restore", d.handleRestoreArchivedTask)
	d.mux.HandleFunc("POST /api/task/{id}/clear", d.handleClearDoneTask)
	d.mux.HandleFunc("POST /api/question", d.handleCreateQuestion)
	d.mux.HandleFunc("POST /api/question/answer", d.handleAnswerQuestion)
	d.mux.HandleFunc("GET /api/agent", d.handleAgentProgress)
	d.mux.HandleFunc("POST /api/agent/register", d.handleRegisterAgent)
	d.mux.HandleFunc("POST /api/agent/{id}/steps", d.handleSetAgentSteps)
	d.mux.HandleFunc("POST /api/agent/{id}/advance", d.handleAdvanceAgentStep)
	d.mux.HandleFunc("POST /api/agent/{id}/activity", d.handleReportAgentActivity)
	d.mux.HandleFunc("POST /api/task/{id}/submit-review", d.handleSubmitReview)
	d.mux.HandleFunc("POST /api/task/{id}/verdict", d.handleVerdict)
	d.mux.HandleFunc("POST /api/task/{id}/auto-review", d.handleAutoReview)
	d.mux.HandleFunc("POST /api/task/{id}/master-review", d.handleMasterReview)
	d.mux.HandleFunc("POST /api/master/reset", d.handleMasterReset)
	d.mux.HandleFunc("POST /api/command/plan", d.handleCommandPlan)
	d.mux.HandleFunc("GET /", d.handleDashboard)
}

// ---- GET /healthz ----

type healthzResponse struct {
	SchemaVersion int    `json:"schema_version"`
	Addr          string `json:"addr"`
	Degraded      bool   `json:"degraded"`
}

func (d *daemon) handleHealthz(w http.ResponseWriter, r *http.Request) {
	resp := healthzResponse{Addr: d.cfg.Addr, Degraded: d.degraded}
	if d.store != nil {
		if v, err := d.store.UserVersion(); err == nil {
			resp.SchemaVersion = v
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(resp)
}

// ---- POST /hook ----

// hookRequest is the stub body for POST /hook. Phase 1 only needs it to
// accept, enqueue an event, and return 200; gates call this asynchronously
// later (spec §5, §10 observability / denial feed).
type hookRequest struct {
	ProjectID *int64 `json:"project_id"`
	TaskID    *int64 `json:"task_id"`
	SID       string `json:"sid"`
	Kind      string `json:"kind"`
	Text      string `json:"text"`
}

func (d *daemon) handleHook(w http.ResponseWriter, r *http.Request) {
	var req hookRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	kind := req.Kind
	if kind == "" {
		kind = "hook"
	}
	d.writer.Enqueue(Event{
		ProjectID: req.ProjectID,
		TaskID:    req.TaskID,
		SID:       req.SID,
		Kind:      kind,
		Text:      req.Text,
	})
	w.WriteHeader(http.StatusOK)
}

// ---- POST /session ----

type sessionRequest struct {
	SID          string `json:"sid"`
	Provider     string `json:"provider"`
	BootID       string `json:"boot_id"`
	PID          int    `json:"pid"`
	PIDStarttime uint64 `json:"pid_starttime"`
	PGID         int    `json:"pgid"`
	Host         string `json:"host"`

	// Onboarding inputs (spec §6.3: onboarding costs ZERO commands). The
	// client sends where the session is running -- RootPath is the normal
	// field; Cwd is an optional, more precise hint (e.g. the session is
	// actually inside a linked worktree) that OnboardFromCwd uses instead
	// when present, since it can resolve a more specific repo than a
	// coarser root_path would. At least one of the two is required unless
	// ProjectID is set explicitly.
	RootPath string `json:"root_path"`
	Cwd      string `json:"cwd"`

	// Back-compat / explicit override: a caller that already knows its
	// project_id (and optionally repo_id) skips onboarding entirely.
	ProjectID int64  `json:"project_id"`
	RepoID    *int64 `json:"repo_id"`
}

// handleSession upserts a sessions row. It MUST be idempotent: SessionStart
// re-fires on `/clear` (spec §12.1 blocker #5), so the same sid arriving
// twice must not error or duplicate -- it refreshes seen_at and flips the
// session back to 'live'.
//
// project_id/repo_id are resolved BEFORE the session insert: if the request
// didn't already carry an explicit project_id, OnboardFromCwd resolves (and,
// for an unknown cwd, auto-registers a provisional) project/repo from
// root_path/cwd (spec §6.3). OnboardFromCwd is itself idempotent by
// (dev,ino)/git_common_dir, so re-running it on every SessionStart -- including
// the `/clear` re-fire -- never duplicates a project or repo row.
func (d *daemon) handleSession(w http.ResponseWriter, r *http.Request) {
	var req sessionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if req.SID == "" {
		http.Error(w, "sid required", http.StatusBadRequest)
		return
	}
	req.Provider = strings.ToLower(strings.TrimSpace(req.Provider))
	if req.Provider == "" {
		req.Provider = "unknown"
	}
	if len(req.Provider) > 64 {
		http.Error(w, "provider too long", http.StatusBadRequest)
		return
	}

	projectID := req.ProjectID
	repoID := req.RepoID
	if projectID == 0 {
		onboardFrom := req.Cwd
		if onboardFrom == "" {
			onboardFrom = req.RootPath
		}
		if onboardFrom == "" {
			http.Error(w, "root_path or cwd required when project_id is not set", http.StatusBadRequest)
			return
		}
		pid, rid, err := OnboardFromCwd(d.store, onboardFrom)
		if err != nil {
			log.Printf("fw serve: POST /session: onboard sid=%s from=%q: %v", req.SID, onboardFrom, err)
			http.Error(w, "onboarding failed: "+err.Error(), http.StatusBadRequest)
			return
		}
		projectID = pid
		repoID = rid
	}

	// Capture what the session is actually working on: its cwd, the branch, and
	// the worktree (if it's inside a linked one), so the board shows real work.
	cwd := req.Cwd
	if cwd == "" {
		cwd = req.RootPath
	}
	branch, worktree := sessionContext(cwd)

	err := d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO sessions(sid, provider, boot_id, pid, pid_starttime, pgid, host, project_id, repo_id, state, suspect_ticks, seen_at, cwd, branch, worktree)
			VALUES(?,?,?,?,?,?,?,?,?, 'live', 0, unixepoch(), ?,?,?)
			ON CONFLICT(sid) DO UPDATE SET
				provider=excluded.provider,
				boot_id=excluded.boot_id, pid=excluded.pid, pid_starttime=excluded.pid_starttime,
				pgid=excluded.pgid, host=excluded.host, project_id=excluded.project_id,
				repo_id=excluded.repo_id, state='live', suspect_ticks=0, seen_at=unixepoch(),
				cwd=excluded.cwd, branch=excluded.branch, worktree=excluded.worktree
		`, req.SID, req.Provider, req.BootID, req.PID, req.PIDStarttime, req.PGID, req.Host, projectID, nullableInt64(repoID),
			cwd, branch, worktree)
		if err != nil {
			return err
		}
		// If onboarding corrected an old broad-home assignment, keep the
		// session's currently owned work card with the session immediately.
		if _, err := tx.Exec(`UPDATE tasks SET project_id=?, repo_id=?
			WHERE owner_sid=? AND status IN ('in_progress','in_review','rework','blocked')`, projectID, nullableInt64(repoID), req.SID); err != nil {
			return err
		}
		// A provider hook observing local activity is factual liveness for a
		// task-bound agent. Keep this separate from the agent's own report so
		// the UI can distinguish hook-observed work from a written checkpoint.
		_, err = tx.Exec(`UPDATE agents SET activity_source='hook', last_activity='Work is active', last_activity_at=unixepoch()
			WHERE sid=? AND state='running'`, req.SID)
		return err
	})
	if err != nil {
		log.Printf("fw serve: POST /session: store write failed sid=%s: %v", req.SID, err)
		http.Error(w, "write failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// handleSessionPrompt is the automatic work-card bridge. Codex/Claude send
// the user's first prompt through a documented lifecycle hook; FewaFlow uses
// it to create exactly one in-progress task and one named primary agent per
// live session. Further prompts only refresh the existing card.
func (d *daemon) handleSessionPrompt(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SID      string `json:"sid"`
		Prompt   string `json:"prompt"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	req.SID = strings.TrimSpace(req.SID)
	rawPrompt := strings.TrimSpace(req.Prompt)
	verdictResult, verdictReason, verdictPrompt, verdictErr := terminalReviewDirective(rawPrompt)
	req.Prompt = taskTitleFromPrompt(rawPrompt)
	req.Provider = strings.ToLower(strings.TrimSpace(req.Provider))
	req.Model = strings.TrimSpace(req.Model)
	if req.SID == "" || req.Prompt == "" {
		http.Error(w, "sid and prompt required", http.StatusBadRequest)
		return
	}
	if req.Provider == "" {
		req.Provider = "unknown"
	}
	if len(req.Provider) > 64 || len(req.Model) > 128 {
		http.Error(w, "provider or model too long", http.StatusBadRequest)
		return
	}
	if verdictErr != nil {
		http.Error(w, verdictErr.Error(), http.StatusBadRequest)
		return
	}
	if verdictPrompt {
		taskID, err := d.terminalReviewTask(req.SID)
		if err != nil {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		if err := d.applyVerdict(taskID, verdictResult, verdictReason, "owner-terminal"); err != nil {
			if errors.Is(err, store.ErrInvalidTransition) {
				http.Error(w, "review card is no longer ready to check", http.StatusConflict)
				return
			}
			log.Printf("fw serve: terminal verdict task=%d sid=%s: %v", taskID, req.SID, err)
			http.Error(w, "verdict failed", http.StatusInternalServerError)
			return
		}
		if verdictResult == "fail" {
			if err := d.resumeTerminalReworkAgent(taskID, req.SID); err != nil {
				// The verdict is authoritative and already persisted. A reporting
				// refresh failure must not make the hook retry the lifecycle change.
				log.Printf("fw serve: resume terminal rework agent task=%d sid=%s: %v", taskID, req.SID, err)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"task_id": taskID, "reviewed": true, "result": verdictResult})
		return
	}

	var taskID int64
	var created bool
	err := d.store.Write(func(tx *sql.Tx) error {
		var projectID int64
		var repoID sql.NullInt64
		if err := tx.QueryRow(`SELECT project_id,repo_id FROM sessions WHERE sid=? AND state='live'`, req.SID).Scan(&projectID, &repoID); err != nil {
			return err
		}
		// A session owns one active work card. This makes repeated prompts
		// idempotent while allowing the next prompt after completion to start
		// the next task automatically.
		err := tx.QueryRow(`SELECT id FROM tasks WHERE owner_sid=? AND status IN ('in_progress','in_review','rework','blocked') ORDER BY id DESC LIMIT 1`, req.SID).Scan(&taskID)
		if err == nil {
			_, err = tx.Exec(`UPDATE agents SET state='running', ended_at=NULL, result=NULL, activity_source='hook', last_activity='Working on your latest message', last_activity_at=unixepoch() WHERE task_id=? AND sid=?`, taskID, req.SID)
			return err
		}
		if err != sql.ErrNoRows {
			return err
		}
		gear, risk := store.SuggestGearRisk(req.Prompt)
		res, err := tx.Exec(`INSERT INTO tasks(project_id,repo_id,title,gear,risk_tier,status,source,owner_sid,claim_seq,claimed_at)
			VALUES(?,?,?,?,?, 'in_progress', ?, ?, 1, unixepoch())`, projectID, repoID, req.Prompt, gear, risk, "chat:"+req.SID, req.SID)
		if err != nil {
			return err
		}
		taskID, err = res.LastInsertId()
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO agents(task_id,sid,name,role,provider,model,activity_source,last_activity,last_activity_at,state,started_at)
			VALUES(?,?,?,?,?, ?, 'hook', 'Work started', unixepoch(), 'running', unixepoch())`, taskID, req.SID, providerChatName(req.Provider), "primary", req.Provider, req.Model)
		created = err == nil
		return err
	})
	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "no live session found", http.StatusConflict)
		} else {
			log.Printf("fw serve: POST /session/prompt sid=%s: %v", req.SID, err)
			http.Error(w, "write failed", http.StatusInternalServerError)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"task_id": taskID, "created": created})
}

func (d *daemon) resumeTerminalReworkAgent(taskID int64, sid string) error {
	return d.store.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE agents
			SET state='running', ended_at=NULL, result=NULL, activity_source='hook',
				last_activity='Working on your requested changes', last_activity_at=unixepoch()
			WHERE task_id=? AND sid=?`, taskID, sid)
		return err
	})
}

func (d *daemon) terminalReviewTask(sid string) (int64, error) {
	var ids []int64
	err := d.store.Read(func(db *sql.DB) error {
		rows, err := db.Query(`SELECT t.id
			FROM tasks t JOIN sessions s ON s.sid=t.owner_sid
			WHERE t.owner_sid=? AND t.status='in_review' AND s.state='live'
			ORDER BY t.id DESC LIMIT 2`, sid)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, errors.New("no review card is ready to check for this terminal chat")
	}
	if len(ids) > 1 {
		return 0, errors.New("more than one review card matches this terminal chat")
	}
	return ids[0], nil
}

// terminalReviewDirective intentionally recognises only explicit owner
// language. It must never turn a sentence that merely discusses approvals
// into a lifecycle change.
func terminalReviewDirective(prompt string) (result, reason string, matched bool, err error) {
	clean := strings.TrimSpace(prompt)
	approval := strings.ToLower(strings.TrimSpace(strings.TrimRight(clean, ".!")))
	switch approval {
	case "approve", "approved", "/fw approve", "lgtm", "looks good", "looks good to me", "accept", "accepted", "yes approve", "ok approve", "okay approve":
		return "pass", "", true, nil
	}

	lower := strings.ToLower(clean)
	for _, directive := range []struct {
		prefix         string
		requireSpacing bool
	}{
		{prefix: "request changes:"},
		{prefix: "request change:"},
		{prefix: "changes requested:"},
		{prefix: "/fw request-changes", requireSpacing: true},
	} {
		if !strings.HasPrefix(lower, directive.prefix) {
			continue
		}
		rest := clean[len(directive.prefix):]
		if directive.requireSpacing && rest != "" && !unicode.IsSpace(firstRune(rest)) {
			continue
		}
		reason = strings.TrimSpace(strings.TrimLeftFunc(rest, func(r rune) bool {
			return unicode.IsSpace(r) || r == ':' || r == '-' || r == '—'
		}))
		if reason == "" {
			return "", "", true, errors.New("request changes needs a reason")
		}
		return "fail", reason, true, nil
	}
	return "", "", false, nil
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func taskTitleFromPrompt(prompt string) string {
	trimmed := strings.TrimSpace(prompt)
	lower := strings.ToLower(trimmed)
	const idePrefix = "# context from my ide setup:"
	const requestMarker = "## my request:"
	if strings.HasPrefix(lower, idePrefix) {
		if i := strings.LastIndex(lower, requestMarker); i >= 0 {
			prompt = trimmed[i+len(requestMarker):]
		}
	}
	clean := strings.Join(strings.Fields(strings.TrimSpace(prompt)), " ")
	const maxTitle = 180
	if len(clean) > maxTitle {
		clean = strings.TrimSpace(clean[:maxTitle-1]) + "…"
	}
	return clean
}

func providerChatName(provider string) string {
	switch provider {
	case "claude":
		return "Claude chat"
	case "codex", "openai", "chatgpt":
		return "Codex chat"
	default:
		return "Agent chat"
	}
}

// handleSessionEnd records a confirmed harness shutdown immediately. The
// reaper remains the fallback for crashes or missed hooks, but an explicit
// SessionEnd must release task ownership without waiting for a timer.
func (d *daemon) handleSessionEnd(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SID string `json:"sid"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.SID) == "" {
		http.Error(w, "sid required", http.StatusBadRequest)
		return
	}
	if err := markDead(d.store, req.SID); err != nil {
		log.Printf("fw serve: POST /session-end sid=%s: %v", req.SID, err)
		http.Error(w, "write failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// ---- GET /events (SSE) ----

// handleEvents is a minimal, correct SSE stub: it sets the streaming
// headers, registers a bounded per-client channel, and writes a keepalive
// comment every 15s. A slow client is DROPPED rather than allowed to grow
// the daemon's heap (spec §9.5). Full cursor/replay semantics
// (Last-Event-ID, coalesced deltas) are dashboard work (Phase 2); this is
// deliberately just the stub the plan asks for.
func (d *daemon) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ch := make(chan string, sseClientBuffer)
	d.sseMu.Lock()
	d.sseClients[ch] = struct{}{}
	d.sseMu.Unlock()
	defer func() {
		d.sseMu.Lock()
		delete(d.sseClients, ch)
		d.sseMu.Unlock()
	}()

	ticker := time.NewTicker(sseKeepalive)
	defer ticker.Stop()

	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if _, err := fmt.Fprint(w, msg); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// broadcast pushes msg to every connected SSE client, dropping (never
// blocking on) a slow one.
func (d *daemon) broadcast(msg string) {
	d.sseMu.Lock()
	defer d.sseMu.Unlock()
	for ch := range d.sseClients {
		select {
		case ch <- msg:
		default:
		}
	}
}

// broadcastEvent formats e as an SSE frame and pushes it to every connected
// dashboard. Field names are lowercase to match the frontend's expectations
// (Event itself carries no json tags, since it's also the Writer's internal
// batch-insert shape -- this is a deliberate wire-format translation, not
// the same struct reused blindly).
func (d *daemon) broadcastEvent(e Event) {
	payload := map[string]any{
		"sid":  e.SID,
		"kind": e.Kind,
		"text": e.Text,
	}
	if e.TaskID != nil {
		payload["task_id"] = *e.TaskID
	}
	if e.ProjectID != nil {
		payload["project_id"] = *e.ProjectID
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return // best-effort; a malformed event shouldn't break the writer's flush path
	}
	d.broadcast("data: " + string(b) + "\n\n")
}

// ---- lifecycle ----

// start brings up the background goroutines: the capability refresher and
// the 30s reaper ticker. Only called from Run -- newDaemon itself starts no
// goroutines besides the Writer, keeping it safe for tests.
func (d *daemon) start() {
	d.refresher.Start()
	d.reapStop = make(chan struct{})
	d.reapDone = make(chan struct{})
	go d.runReaper()
	d.supervisorStop = make(chan struct{})
	d.supervisorDone = make(chan struct{})
	go d.runSupervisor()
	go d.startInbox(d.reapStop)                 // shares the reaper's stop signal
	go d.startPrewarm(d.reapStop)               // low-priority repo-map pre-warm
	go d.tel.start(d.reapStop)                  // token-per-day + active-subagent telemetry
	go d.lim.start(d.reapStop)                  // Claude Code session/weekly limit poll (/api/oauth/usage)
	go d.codexLim.start(d.reapStop)             // latest Codex local session limit report
	go d.startSessionCtx(d.reapStop)            // keep live sessions' branch/worktree accurate via /proc
	go startBriefingTicker(d.store, d.reapStop) // once-daily "since you've been away" summary, checked every 10min
	go d.runCodexResponseReconciler(d.reapStop) // place completed Codex replies in Ready to check
	go d.resumeFeedbackContinuations()          // restart durable owner-feedback continuations after daemon restarts
}

func (d *daemon) runReaper() {
	defer close(d.reapDone)
	ticker := time.NewTicker(reapInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if _, err := Reap(d.store); err != nil {
				log.Printf("fw serve: reap: %v", err)
			}
		case <-d.reapStop:
			return
		}
	}
}

func (d *daemon) runSupervisor() {
	defer close(d.supervisorDone)
	ticker := time.NewTicker(reapInterval) // same cadence as the liveness reaper
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := d.tickSupervisorOnce(supervisorStaleWindow); err != nil {
				log.Printf("fw serve: supervisor tick: %v", err)
			}
		case <-d.supervisorStop:
			return
		}
	}
}

// tickSupervisorOnce runs one readiness sweep + requeue pass. Exported at
// package level (lowercase, but callable from tests in the same package)
// so tests can drive exactly one tick deterministically instead of racing a
// real ticker.
//
// It runs both halves of the readiness split (Task 2's design): FindStale's
// pure-silence sweep, unchanged from v1, and FindUnhealthy's producing-but-
// stuck sweep, classified and revived via ReviveWithDiagnosis. Neither
// detector subsumes the other, so both must run every tick.
func (d *daemon) tickSupervisorOnce(staleAfterSeconds int64) error {
	stale, err := FindStale(d.store, staleAfterSeconds)
	if err != nil {
		return fmt.Errorf("FindStale: %w", err)
	}
	for _, sa := range stale {
		if _, err := Requeue(d.store, d.writer, sa); err != nil {
			log.Printf("fw serve: supervisor: requeue agent %d: %v", sa.AgentID, err)
		}
	}

	unhealthy, err := FindUnhealthy(d.store, staleAfterSeconds)
	if err != nil {
		return fmt.Errorf("FindUnhealthy: %w", err)
	}
	for _, sa := range unhealthy {
		if _, err := ReviveWithDiagnosis(d.store, d.writer, sa, staleAfterSeconds); err != nil {
			log.Printf("fw serve: supervisor: revive-with-diagnosis agent %d: %v", sa.AgentID, err)
		}
	}
	return nil
}

// shutdown stops the reaper and refresher, then flushes and stops the
// writer -- graceful shutdown flushes the writer, per the plan.
func (d *daemon) shutdown() {
	if d.reapStop != nil {
		close(d.reapStop)
		<-d.reapDone
	}
	if d.supervisorStop != nil {
		close(d.supervisorStop)
		<-d.supervisorDone
	}
	d.refresher.Stop()
	d.writer.Flush()
	d.writer.Stop()
}

// Run is the entry point for `fw serve`. It preflights; opens (and thereby
// migrates) the store BEFORE binding the socket -- only the daemon ever runs
// DDL, and it must do so before anything can reach it over the network;
// starts the writer/reaper/capability-refresher; and serves until the
// listener is closed or ListenAndServe returns.
//
// On ErrCorruptDB, Run does NOT crash: it serves a single read-only
// /healthz page reporting the corruption with restore instructions, per
// "fail visible, never fail dead" (spec §10). Every OTHER preflight failure
// (port conflict, low disk) is returned as a hard error, because those are
// exactly the failures that must fail loudly before systemd burns its
// restart budget into a silent `failed` unit.
func Run(cfg Config) error {
	if err := Preflight(cfg); err != nil {
		if errors.Is(err, ErrCorruptDB) {
			return serveDegraded(cfg, err)
		}
		return fmt.Errorf("preflight: %w", err)
	}

	s, err := store.Open(cfg.DBPath) // Open migrates BEFORE we bind the socket.
	if err != nil {
		return fmt.Errorf("store.Open: %w", err)
	}
	defer s.Close()

	d := newDaemon(s, cfg)
	d.start()
	defer d.shutdown()

	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", cfg.Addr, err)
	}
	log.Printf("fw serve: listening on %s", cfg.Addr)
	return http.Serve(ln, d.mux)
}

// serveDegraded implements "never panic on a corrupt DB": start anyway, in
// read-only mode, serving one page with restore instructions, instead of
// crash-looping systemd into a silent `failed` unit.
func serveDegraded(cfg Config, cause error) error {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "fewaflow: DEGRADED (read-only)\n\n"+
			"The database at %s failed its integrity check:\n  %v\n\n"+
			"The daemon is running read-only and will not write.\n"+
			"To restore: stop fewaflow.service, run `fw rebuild` against the\n"+
			"append-only logs in ~/.fewaflow/log/ (see internal/truth), then\n"+
			"restart the service.\n", cfg.DBPath, cause)
	})
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("listen %s (degraded mode): %w", cfg.Addr, err)
	}
	log.Printf("fw serve: DEGRADED (corrupt DB), listening on %s", cfg.Addr)
	return http.Serve(ln, mux)
}
