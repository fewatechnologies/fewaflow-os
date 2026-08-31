package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
)

// sessionContext derives (branch, worktree) from a session's cwd. worktree is
// the cwd path when it sits inside a linked worktree (git-common-dir differs
// from <cwd>/.git), else "".
func sessionContext(cwd string) (branch, worktree string) {
	if cwd == "" {
		return "", ""
	}
	branch = strings.TrimSpace(gitOut(cwd, "branch", "--show-current"))
	gitDir := strings.TrimSpace(gitOut(cwd, "rev-parse", "--git-dir"))
	commonDir := strings.TrimSpace(gitOut(cwd, "rev-parse", "--git-common-dir"))
	if gitDir != "" && commonDir != "" && gitDir != commonDir {
		worktree = strings.TrimSpace(gitOut(cwd, "rev-parse", "--show-toplevel"))
	}
	return branch, worktree
}

func gitOut(dir string, args ...string) string {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return string(out)
}

// commitsByDay counts commits reachable from locally available refs in every
// registered repo, grouped by each commit's local calendar day. This matches
// Git's date filtering and makes a commit show once on the day it landed.
func commitsByDay(repoDirs []string, now time.Time) map[string]int {
	start := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()).AddDate(0, 0, -365)
	end := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, now.Location())
	counts := map[string]int{}
	for _, dir := range repoDirs {
		out := gitOut(dir, "log", "--all", "--format=%cI", "--since="+start.Format(time.RFC3339), "--until="+end.Format(time.RFC3339))
		for day, n := range commitCountsFromLog(out, start, end) {
			counts[day] += n
		}
	}
	return counts
}

func commitCountsFromLog(out string, start, end time.Time) map[string]int {
	counts := map[string]int{}
	for _, line := range strings.Fields(out) {
		at, err := time.Parse(time.RFC3339, line)
		if err != nil {
			continue
		}
		at = at.In(start.Location())
		if at.Before(start) || !at.Before(end) {
			continue
		}
		counts[at.Format("2006-01-02")]++
	}
	return counts
}

// commitsToday keeps the compact footer count available to existing callers.
func commitsToday(repoDirs []string) int {
	now := time.Now()
	return commitsByDay(repoDirs, now)[now.Format("2006-01-02")]
}

// telemetry reads the truth that already exists on disk — Claude Code's own
// transcripts under ~/.claude/projects — rather than waiting for fewaflow to
// accumulate its own data. Two signals:
//
//   - token usage per day, from each assistant message's `usage` field, for the
//     GitHub-style contribution graph;
//   - active subagents, from `subagents/agent-*.jsonl` files modified in the
//     last few minutes (a running subagent is writing to its transcript). This
//     is a filesystem liveness signal that needs no new hook and works now.
//
// workItem is one active subagent, with the branch and worktree IT is actually
// working in (read from the subagent transcript's own cwd — the parent session
// sits in a container dir and cannot tell us this) and the task prompt it was
// given (the first user-role message in its transcript — that IS its task
// title; there is no separate fewaflow task for it, so this is the real answer
// to "what is it running for").
type workItem struct {
	Agent    string `json:"agent"`
	Title    string `json:"title"`
	Project  string `json:"project"`
	Cwd      string `json:"cwd"`
	Branch   string `json:"branch"`
	Worktree string `json:"worktree"`
	AgeSec   int    `json:"age"`
}

// dayUsage is one day's rollup: every token class added together (what the
// heatmap colours by) plus what those tokens priced out to.
type dayUsage struct {
	Tok         int64
	USD         float64
	UnpricedTok int64
}

type telemetry struct {
	mu           sync.RWMutex
	daily        map[string]dayUsage            // "2026-07-14" -> tokens + API-equivalent cost
	byModel      map[string]dayUsage            // "claude-sonnet-5" -> tokens + API-equivalent cost, same rollup shape
	modelDaily   map[string]map[string]dayUsage // model -> calendar day -> token rollup
	effortBySID  map[string]string              // Codex session id -> current reasoning effort
	commitDaily  map[string]int                 // local day -> commits across registered repos
	commitsAt    time.Time                      // last full Git history scan
	activeAgents int                            // subagent transcripts touched recently, total
	byProject    map[string]int                 // project tag -> active subagent count
	commits      int                            // commits recorded today across all repos
	work         []workItem                     // one per active subagent, with real branch/worktree
}

// SetCommits records today's commit count (computed by the prewarm loop, which
// already holds the repo list).
func (t *telemetry) SetCommits(n int) { t.mu.Lock(); t.commits = n; t.mu.Unlock() }

func (t *telemetry) SetCommitDaily(days map[string]int) {
	copyDays := make(map[string]int, len(days))
	for day, count := range days {
		copyDays[day] = count
	}
	today := time.Now().Format("2006-01-02")
	t.mu.Lock()
	t.commitDaily = copyDays
	t.commits = copyDays[today]
	t.mu.Unlock()
}

const commitRefreshInterval = time.Minute

// refreshCommits keeps Git history scans out of the 20-second prewarm loop.
// A newly created commit appears within a minute without repeatedly walking
// every local ref in every registered repository.
func (t *telemetry) refreshCommits(repoDirs []string, now time.Time) {
	t.mu.RLock()
	recent := !t.commitsAt.IsZero() && now.Sub(t.commitsAt) < commitRefreshInterval
	t.mu.RUnlock()
	if recent {
		return
	}
	days := commitsByDay(repoDirs, now)
	t.mu.Lock()
	if !t.commitsAt.IsZero() && now.Sub(t.commitsAt) < commitRefreshInterval {
		t.mu.Unlock()
		return
	}
	t.commitDaily = days
	t.commits = days[now.Format("2006-01-02")]
	t.commitsAt = now
	t.mu.Unlock()
}

func newTelemetry() *telemetry {
	return &telemetry{daily: map[string]dayUsage{}, byModel: map[string]dayUsage{}, modelDaily: map[string]map[string]dayUsage{}, effortBySID: map[string]string{}, commitDaily: map[string]int{}, byProject: map[string]int{}}
}

func claudeProjectsDir() string {
	return filepath.Join(os.Getenv("HOME"), ".claude", "projects")
}

func codexSessionsDir() string {
	return filepath.Join(os.Getenv("HOME"), ".codex", "sessions")
}

// startTelemetry refreshes the fast signal (active subagents) every 15s and the
// slow one (daily tokens, a full transcript scan) every 10 minutes.
func (t *telemetry) start(stop <-chan struct{}) {
	t.refreshAgents()
	t.refreshDaily()
	fast := time.NewTicker(15 * time.Second)
	slow := time.NewTicker(10 * time.Minute)
	defer fast.Stop()
	defer slow.Stop()
	for {
		select {
		case <-stop:
			return
		case <-fast.C:
			t.refreshAgents()
		case <-slow.C:
			t.refreshDaily()
		}
	}
}

// refreshAgents counts subagent transcripts modified within the last 2 minutes,
// grouped by the encoded project directory they live under.
func (t *telemetry) refreshAgents() {
	root := claudeProjectsDir()
	cutoff := time.Now().Add(-2 * time.Minute)
	byProj := map[string]int{}
	var work []workItem
	_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !strings.Contains(path, "/subagents/") || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil || info.ModTime().Before(cutoff) {
			return nil
		}
		enc := projectTagFromTranscriptPath(path) // encoded tail, e.g. fewa-technologies-commerce-platform
		byProj[enc]++
		// read the subagent's own cwd from its transcript, then derive branch/worktree
		cwd := lastCwd(path)
		branch, worktree := "", ""
		if cwd != "" {
			branch, worktree = sessionContext(cwd)
		}
		base := filepath.Base(path) // agent-<id>.jsonl
		work = append(work, workItem{
			Agent:    strings.TrimSuffix(strings.TrimPrefix(base, "agent-"), ".jsonl"),
			Title:    firstUserPrompt(path),
			Project:  enc,
			Cwd:      cwd,
			Branch:   branch,
			Worktree: worktree,
			AgeSec:   int(time.Since(info.ModTime()).Seconds()),
		})
		return nil
	})
	t.mu.Lock()
	t.activeAgents = len(work)
	t.byProject = byProj
	t.work = work
	t.mu.Unlock()
}

// firstUserPrompt reads the first user-role text block from a subagent
// transcript. That message IS the task the subagent was dispatched with — the
// orchestrating agent writes the full instructions there. This is the real
// "task title" when no formal fewaflow task exists for the work.
func firstUserPrompt(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	for sc.Scan() {
		var rec struct {
			Type    string `json:"type"`
			Message struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) != nil || rec.Message.Role != "user" {
			continue
		}
		text := extractText(rec.Message.Content)
		if text == "" {
			continue
		}
		// use the first sentence/line as the title — the prompt itself is often
		// paragraphs long, and only the opening states the task.
		text = strings.TrimSpace(text)
		if i := strings.IndexAny(text, "\n."); i > 10 {
			text = text[:i]
		}
		if len(text) > 90 {
			text = text[:90] + "…"
		}
		return text
	}
	return ""
}

// extractText pulls plain text out of a message content field, which is either
// a bare string or an array of {type,text} blocks.
func extractText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) == nil {
		for _, b := range blocks {
			if b.Type == "text" && b.Text != "" {
				return b.Text
			}
		}
	}
	return ""
}

// lastCwd reads the most recent `cwd` field from a transcript file. Each line
// carries the cwd the agent was in for that step; the last one is where it is now.
func lastCwd(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	cwd := ""
	for sc.Scan() {
		var rec struct {
			Cwd string `json:"cwd"`
		}
		if json.Unmarshal(sc.Bytes(), &rec) == nil && rec.Cwd != "" {
			cwd = rec.Cwd
		}
	}
	return cwd
}

// refreshDaily streams every transcript and sums tokens per calendar day. It is
// the expensive scan (thousands of files), so it runs only every 10 minutes on
// a background goroutine.
func (t *telemetry) refreshDaily() {
	daily := map[string]dayUsage{}
	byModel := map[string]dayUsage{}
	modelDaily := map[string]map[string]dayUsage{}
	effortBySID := map[string]string{}
	unpriced := map[string]int64{}
	add := func(day, model string, u usage) {
		cost := priceUSD(model, u)
		_, known := lookupRate(model)
		e := daily[day]
		e.Tok += u.total()
		e.USD += cost
		if !known {
			e.UnpricedTok += u.total()
			unpriced[model] += u.total()
		}
		daily[day] = e

		m := byModel[model]
		m.Tok += u.total()
		m.USD += cost
		if !known {
			m.UnpricedTok += u.total()
		}
		byModel[model] = m

		if modelDaily[model] == nil {
			modelDaily[model] = map[string]dayUsage{}
		}
		md := modelDaily[model][day]
		md.Tok += u.total()
		md.USD += cost
		if !known {
			md.UnpricedTok += u.total()
		}
		modelDaily[model][day] = md
	}
	_ = filepath.WalkDir(claudeProjectsDir(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return nil
		}
		defer f.Close()
		sc := bufio.NewReader(f)
		for {
			line, err := sc.ReadString('\n')
			if len(line) > 0 {
				if day, model, u, ok := lineUsage(line); ok {
					add(day, model, u)
				}
			}
			if err != nil {
				break
			}
		}
		return nil
	})
	_ = filepath.WalkDir(codexSessionsDir(), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		if effort := scanCodexUsageFile(path, func(day, model string, _ time.Time, u usage) {
			add(day, model, u)
		}); effort != "" {
			effortBySID[codexSessionID(path)] = effort
		}
		return nil
	})
	// Never let an unknown model silently read as a free one — a new model id
	// would otherwise just make the cost line drift low with no signal.
	if len(unpriced) > 0 {
		ids := make([]string, 0, len(unpriced))
		for m := range unpriced {
			ids = append(ids, m)
		}
		sort.Strings(ids)
		for _, m := range ids {
			log.Printf("fw serve: telemetry: no price for model %q (%d tokens; price unavailable)", m, unpriced[m])
		}
	}
	t.mu.Lock()
	t.daily = daily
	t.byModel = byModel
	t.modelDaily = modelDaily
	t.effortBySID = effortBySID
	t.mu.Unlock()
	// The history scan intentionally touches gigabytes of local rollout data.
	// Return its transient buffers to the OS so the always-on daemon does not
	// sit against systemd's 1 GiB MemoryMax between 10-minute refreshes.
	debug.FreeOSMemory()
}

// scanCodexUsageFile keeps memory bounded even when a rollout contains a
// multi-megabyte session_meta/tool record. token_count records are small; for
// an oversized turn_context line, the model field is near the start and can be
// read from a fragment without retaining the rest of the line.
func scanCodexUsageFile(path string, add func(day, model string, at time.Time, u usage)) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	const fragmentSize = 256 * 1024
	reader := bufio.NewReaderSize(f, fragmentSize)
	model := "codex-unknown"
	effort := ""
	turnContextLine := false
	oversizedLine := false
	turnTag := []byte(`"type":"turn_context"`)
	usageTag := []byte(`"type":"token_count"`)
	for {
		fragment, readErr := reader.ReadSlice('\n')
		if bytes.Contains(fragment, turnTag) {
			turnContextLine = true
		}
		if turnContextLine {
			if next, ok := codexModelFromFragment(fragment); ok {
				model = next
			}
		}
		if next, ok := codexReasoningEffort(fragment); ok {
			effort = next
		}
		if !oversizedLine && readErr != bufio.ErrBufferFull && bytes.Contains(fragment, usageTag) {
			if day, at, u, ok := codexLineUsageAt(string(fragment)); ok {
				add(day, model, at, u)
			}
		}
		if readErr == bufio.ErrBufferFull {
			oversizedLine = true
			continue
		}
		turnContextLine = false
		oversizedLine = false
		if readErr != nil {
			return effort
		}
	}
}

// codexSessionID extracts the stable UUID suffix from a Codex rollout file.
// Other file shapes are intentionally ignored; effort is supplemental data.
func codexSessionID(path string) string {
	name := strings.TrimSuffix(filepath.Base(path), ".jsonl")
	if len(name) >= 36 {
		return name[len(name)-36:]
	}
	return ""
}

func codexReasoningEffort(line []byte) (string, bool) {
	if !bytes.Contains(line, []byte(`"reasoning_effort"`)) {
		return "", false
	}
	var rec struct {
		Payload struct {
			ReasoningEffort   string `json:"reasoning_effort"`
			CollaborationMode struct {
				Settings struct {
					ReasoningEffort string `json:"reasoning_effort"`
				} `json:"settings"`
			} `json:"collaboration_mode"`
			ThreadSettings struct {
				ReasoningEffort   string `json:"reasoning_effort"`
				CollaborationMode struct {
					Settings struct {
						ReasoningEffort string `json:"reasoning_effort"`
					} `json:"settings"`
				} `json:"collaboration_mode"`
			} `json:"thread_settings"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return "", false
	}
	for _, effort := range []string{
		rec.Payload.ReasoningEffort,
		rec.Payload.CollaborationMode.Settings.ReasoningEffort,
		rec.Payload.ThreadSettings.ReasoningEffort,
		rec.Payload.ThreadSettings.CollaborationMode.Settings.ReasoningEffort,
	} {
		if effort != "" {
			return effort, true
		}
	}
	return "", false
}

func codexModelFromFragment(fragment []byte) (string, bool) {
	marker := []byte(`"model":"`)
	start := bytes.Index(fragment, marker)
	if start < 0 {
		return "", false
	}
	start += len(marker)
	end := bytes.IndexByte(fragment[start:], '"')
	if end <= 0 {
		return "", false
	}
	return strings.TrimSpace(string(fragment[start : start+end])), true
}

// usage is one request's token spend, split by the classes that price
// differently. Summing them is fine for "how much work happened" but useless
// for "what did it cost": output runs 50x a cache read, so two days with the
// same total can differ several-fold in price.
type usage struct {
	In, Out, Read, W5m, W1h int64
}

func (u usage) total() int64 { return u.In + u.Out + u.Read + u.W5m + u.W1h }

// rate is a model's per-million-token price for the two base classes. Every
// other class is a fixed multiple of input: a cache read is 0.1x, a 5-minute
// cache write 1.25x, a 1-hour cache write 2x.
type rate struct{ in, out float64 }

// A model absent here is carried as unpriced and logged rather than guessed at
// — a wrong rate is worse than a visibly missing one. Provider/date notes live
// beside the relevant entries.
var rates = map[string]rate{
	// Anthropic rates checked 2026-06-24.
	"claude-fable-5":    {10, 50},
	"claude-opus-4-8":   {5, 25},
	"claude-opus-4-7":   {5, 25},
	"claude-opus-4-6":   {5, 25},
	"claude-opus-4-5":   {5, 25},
	"claude-sonnet-5":   {2, 10}, // introductory rate, through 2026-08-31
	"claude-sonnet-4-6": {3, 15},
	"claude-sonnet-4-5": {3, 15},
	"claude-haiku-4-5":  {1, 5},
	// OpenAI standard short-context API-equivalent rates checked against the
	// official pricing page on 2026-08-31. ChatGPT/Codex subscriptions are not
	// billed per token; the dashboard labels this as an estimate.
	// GPT-5.6 Sol's promotional rate is published through 2026-11-21; refresh
	// these figures when that promotion ends.
	"gpt-5.6":       {4, 20}, // official alias for gpt-5.6-sol
	"gpt-5.6-sol":   {4, 20},
	"gpt-5.6-terra": {2, 12},
	"gpt-5.6-luna":  {0.2, 1.2},
	"gpt-5.5":       {5, 30},
}

// lookupRate resolves a transcript's model id to a rate, tolerating the dated
// snapshot suffix ("claude-haiku-4-5-20251001").
func lookupRate(model string) (rate, bool) {
	// Claude Code's marker for a message it synthesised locally: no API call
	// behind it, so genuinely free rather than unpriced.
	if model == "<synthetic>" {
		return rate{}, true
	}
	if r, ok := rates[model]; ok {
		return r, true
	}
	var best rate
	bestLen := 0
	for id, r := range rates {
		if len(id) > bestLen && strings.HasPrefix(model, id) {
			best, bestLen = r, len(id)
		}
	}
	return best, bestLen > 0
}

// priceUSD converts one request's usage to its API-equivalent dollar cost.
func priceUSD(model string, u usage) float64 {
	r, ok := lookupRate(model)
	if !ok {
		return 0
	}
	inputRate, outputRate := r.in, r.out
	// Official OpenAI pricing applies the long-context multiplier to the full
	// request when input exceeds 272K tokens.
	if strings.HasPrefix(model, "gpt-") && u.In+u.Read+u.W5m+u.W1h > 272_000 {
		inputRate *= 2
		outputRate *= 1.5
	}
	const perMillion = 1_000_000
	return (float64(u.In)*inputRate +
		float64(u.Out)*outputRate +
		float64(u.Read)*inputRate*0.1 +
		float64(u.W5m)*inputRate*1.25 +
		float64(u.W1h)*inputRate*2) / perMillion
}

// lineUsage extracts (YYYY-MM-DD, model, usage) from one transcript line.
// ok is false for lines that carry no usage at all.
func lineUsage(line string) (day, model string, u usage, ok bool) {
	var rec struct {
		Timestamp string `json:"timestamp"`
		Message   struct {
			Model string `json:"model"`
			Usage struct {
				Input         int64 `json:"input_tokens"`
				Output        int64 `json:"output_tokens"`
				CacheRead     int64 `json:"cache_read_input_tokens"`
				CacheWrite    int64 `json:"cache_creation_input_tokens"`
				CacheCreation struct {
					E5m int64 `json:"ephemeral_5m_input_tokens"`
					E1h int64 `json:"ephemeral_1h_input_tokens"`
				} `json:"cache_creation"`
			} `json:"usage"`
		} `json:"message"`
	}
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return "", "", usage{}, false
	}
	x := rec.Message.Usage
	w5m, w1h := x.CacheCreation.E5m, x.CacheCreation.E1h
	if w5m+w1h == 0 {
		// Older records predate the TTL split and only carry the total. The
		// 5-minute cache is the default, so bill the cheaper of the two rather
		// than inflate history we can't actually attribute.
		w5m = x.CacheWrite
	}
	u = usage{In: x.Input, Out: x.Output, Read: x.CacheRead, W5m: w5m, W1h: w1h}
	day, ok = localUsageDay(rec.Timestamp)
	if u.total() == 0 || !ok {
		return "", "", usage{}, false
	}
	return day, rec.Message.Model, u, true
}

func codexTurnModel(line string) (string, bool) {
	var rec struct {
		Type    string `json:"type"`
		Payload struct {
			Model string `json:"model"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(line), &rec) != nil || rec.Type != "turn_context" || strings.TrimSpace(rec.Payload.Model) == "" {
		return "", false
	}
	return strings.TrimSpace(rec.Payload.Model), true
}

// codexLineUsage reads the per-call delta, never total_token_usage (which is
// cumulative within a rollout and would multiply-count earlier turns).
// Codex input_tokens includes cached/cache-write input, so those subsets are
// removed from In before pricing while total() still equals input+output.
func codexLineUsage(line string) (day string, u usage, ok bool) {
	day, _, u, ok = codexLineUsageAt(line)
	return day, u, ok
}

func codexLineUsageAt(line string) (day string, at time.Time, u usage, ok bool) {
	var rec struct {
		Timestamp string `json:"timestamp"`
		Type      string `json:"type"`
		Payload   struct {
			Type string `json:"type"`
			Info struct {
				Last struct {
					Input      int64 `json:"input_tokens"`
					Cached     int64 `json:"cached_input_tokens"`
					CacheWrite int64 `json:"cache_write_input_tokens"`
					Output     int64 `json:"output_tokens"`
				} `json:"last_token_usage"`
			} `json:"info"`
		} `json:"payload"`
	}
	if json.Unmarshal([]byte(line), &rec) != nil || rec.Type != "event_msg" || rec.Payload.Type != "token_count" {
		return "", time.Time{}, usage{}, false
	}
	x := rec.Payload.Info.Last
	if x.Input < 0 || x.Cached < 0 || x.CacheWrite < 0 || x.Output < 0 {
		return "", time.Time{}, usage{}, false
	}
	cached := min(x.Cached, x.Input)
	cacheWrite := min(x.CacheWrite, x.Input-cached)
	u = usage{In: x.Input - cached - cacheWrite, Out: x.Output, Read: cached, W5m: cacheWrite}
	at, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
	if err != nil {
		return "", time.Time{}, usage{}, false
	}
	day = at.Local().Format("2006-01-02")
	ok = true
	if u.total() == 0 || !ok {
		return "", time.Time{}, usage{}, false
	}
	return day, at, u, true
}

func usageTimestamp(line string) (time.Time, bool) {
	var rec struct {
		Timestamp string `json:"timestamp"`
	}
	if json.Unmarshal([]byte(line), &rec) != nil {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
	return at, err == nil
}

func localUsageDay(timestamp string) (string, bool) {
	at, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil {
		return "", false
	}
	return at.Local().Format("2006-01-02"), true
}

// projectTagFromTranscriptPath maps a transcript path back to a project tag.
// The dir is encoded like "-home-developer-Projects-fewa-technologies-commerce-platform";
// the tag is the last path segment of the real project.
func projectTagFromTranscriptPath(path string) string {
	// .../projects/<encoded>/<uuid>/subagents/agent-x.jsonl
	rel := strings.TrimPrefix(path, claudeProjectsDir()+"/")
	enc := rel
	if i := strings.IndexByte(rel, '/'); i >= 0 {
		enc = rel[:i]
	}
	// the encoded dir is the abs path with '/' -> '-'; the project tag is the
	// last hyphen-group, but names contain hyphens too, so just take the last
	// segment after the final "Projects-" marker if present.
	if i := strings.LastIndex(enc, "Projects-"); i >= 0 {
		tail := enc[i+len("Projects-"):]
		// strip a leading org group like "fewa-technologies-" heuristically is
		// unreliable; return the whole tail — the UI matches loosely.
		return tail
	}
	return enc
}

// snapshot returns a copy of the current telemetry for /api/state.
func (t *telemetry) snapshot() (daily, commitDaily []map[string]any, activeAgents, commits int, byProject map[string]int, work []workItem, byModel, modelPeriods []map[string]any) {
	t.mu.RLock()
	defer t.mu.RUnlock()
	for day, e := range t.daily {
		daily = append(daily, map[string]any{"d": day, "tok": e.Tok, "usd": e.USD, "unpriced_tok": e.UnpricedTok})
	}
	for day, count := range t.commitDaily {
		commitDaily = append(commitDaily, map[string]any{"d": day, "count": count})
	}
	for model, e := range t.byModel {
		byModel = append(byModel, map[string]any{"model": model, "tok": e.Tok, "usd": e.USD, "unpriced_tok": e.UnpricedTok})
	}
	modelPeriods = modelUsagePeriods(t.modelDaily, time.Now())
	sort.Slice(commitDaily, func(i, j int) bool { return commitDaily[i]["d"].(string) < commitDaily[j]["d"].(string) })
	bp := make(map[string]int, len(t.byProject))
	for k, v := range t.byProject {
		bp[k] = v
	}
	w := make([]workItem, len(t.work))
	copy(w, t.work)
	return daily, commitDaily, t.activeAgents, t.commits, bp, w, byModel, modelPeriods
}

func (t *telemetry) reasoningEfforts() map[string]string {
	t.mu.RLock()
	defer t.mu.RUnlock()
	out := make(map[string]string, len(t.effortBySID))
	for sid, effort := range t.effortBySID {
		out[sid] = effort
	}
	return out
}

// activityWindows emits daemon-local calendar keys so a browser in another
// timezone never drops the daemon's current day from the heatmap or summary.
func activityWindows(now time.Time) map[string]string {
	today := now.Format("2006-01-02")
	weekStart := now.AddDate(0, 0, -((int(now.Weekday()) + 6) % 7)).Format("2006-01-02")
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
	return map[string]string{"today": today, "week_start": weekStart, "month_start": monthStart}
}

// modelUsagePeriods provides the owner-facing calendar windows for the Models
// view. Today is the current local day; week and month are calendar-to-date.
func modelUsagePeriods(modelDaily map[string]map[string]dayUsage, now time.Time) []map[string]any {
	today := now.Format("2006-01-02")
	weekStart := now.AddDate(0, 0, -((int(now.Weekday()) + 6) % 7)).Format("2006-01-02")
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).Format("2006-01-02")
	out := make([]map[string]any, 0, len(modelDaily))
	for model, days := range modelDaily {
		var todayTok, weekTok, monthTok int64
		for day, usage := range days {
			if day == today {
				todayTok += usage.Tok
			}
			if day >= weekStart && day <= today {
				weekTok += usage.Tok
			}
			if day >= monthStart && day <= today {
				monthTok += usage.Tok
			}
		}
		out = append(out, map[string]any{"model": model, "today": todayTok, "week": weekTok, "month": monthTok})
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["model"].(string) < out[j]["model"].(string) })
	return out
}
