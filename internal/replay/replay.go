// Package replay implements the FewaFlow replay harness -- the gate that
// guards the gates (spec §5.4).
//
// No gate may ship straight to `enforce`. Every gate must first replay clean
// -- zero blocks -- against the owner's real tool-call corpus: every
// PreToolUse the owner's Claude Code sessions have ever actually issued. That
// corpus is not synthetic; every call in it happened, and every one of them
// was fine. So a gate that blocks ANYTHING in it has a false positive, by
// definition, and the false positive IS the failure mode in an ops-only
// system: the first time a gate wrongly blocks a legitimate `composer.lock`,
// the owner learns `fw panic`, and once learned it is reached for reflexively
// -- the gate is dead from then on, including on the one commit that
// mattered.
//
// This package therefore has two jobs:
//
//  1. BuildCorpus turns the owner's real ~/.claude/projects/**/*.jsonl
//     transcripts into a small, portable, normalized JSONL corpus that can be
//     checked into testdata/ and replayed in CI without needing the owner's
//     home directory to exist.
//  2. Replay runs a gate, in-process, against every record in that corpus and
//     reports whether it stayed clean.
package replay

import (
	"bufio"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/hook"
)

// maxExamples caps how many blocked calls a Report keeps verbatim. A gate
// that is badly broken might block thousands of corpus records; a handful of
// concrete examples is enough to diagnose the false positive at a glance
// (spec §5.4), and keeping all of them would make Report unusably large.
const maxExamples = 20

// Example is one call a gate blocked during replay, kept so the false
// positive is diagnosable without re-running anything: which gate blocked
// it, the exact hook.In that was replayed, and the gate's stated reason.
type Example struct {
	Gate   string
	In     hook.In
	Reason string
}

// Report summarizes one Replay run. P99 is the 99th-percentile in-process
// latency of the gate's Evaluate call across every record replayed -- gates
// run on every tool call, so a slow gate is felt on every keystroke-adjacent
// action even when it never blocks.
type Report struct {
	Calls    int
	Blocked  int
	Errors   int
	P99      time.Duration
	Examples []Example
}

// corpusRecord is the normalized, portable shape BuildCorpus writes and
// Replay reads: just enough of a PreToolUse call to reconstruct a hook.In.
type corpusRecord struct {
	ToolName  string         `json:"tool_name"`
	ToolInput map[string]any `json:"tool_input"`
}

// transcriptLine is the small slice of a raw Claude Code transcript JSONL
// line that BuildCorpus needs. Transcript lines carry many other fields
// (uuid, timestamp, parentUuid, cwd, ...) that are irrelevant here and are
// silently dropped by encoding/json's default "unknown fields ignored"
// behavior.
type transcriptLine struct {
	Message struct {
		Content []json.RawMessage `json:"content"`
	} `json:"message"`
}

// contentBlock is one element of message.content[]. Only tool_use blocks
// carry a tool call; text/thinking/tool_result blocks are skipped.
type contentBlock struct {
	Type  string         `json:"type"`
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

// BuildCorpus reads real Claude Code transcript JSONL files matching globs,
// extracts every tool_use record from every assistant message, and writes up
// to max normalized {"tool_name":...,"tool_input":...} lines to out. It
// returns the number of records written.
//
// It exists so the corpus checked into testdata/corpus/ can be regenerated
// against a fresh transcript history without any tooling beyond `fw` itself
// -- this function uses only the standard library and the local filesystem,
// deliberately, so a replay-corpus refresh never depends on jq/shuf/bash
// globstar being available or configured the same way on every machine.
//
// It is defensive by design: a transcript file is untrusted input (it can be
// hand-edited, truncated by a crashed write, or shift shape in a future
// Claude Code release), so a malformed line, a non-assistant line, or a
// non-tool_use content block is silently skipped rather than aborting the
// whole build. An unreadable transcript FILE is likewise skipped -- one
// bad/locked file among thousands must not blank out the corpus.
//
// globs are matched with path/filepath.Glob semantics. Note that Go's Glob
// does not implement recursive "**" the way bash globstar or jq do -- "**"
// is matched as an ordinary single path-segment wildcard (behaving exactly
// like "*"). This happens to be exactly right for the real corpus, whose
// transcripts sit exactly one directory below projects/
// (~/.claude/projects/<encoded-project-path>/<session-uuid>.jsonl): pass
// "~/.claude/projects/*/*.jsonl" (or the "**/*.jsonl" spelling from the
// spec -- they are equivalent here) and every transcript file is matched.
// max <= 0 means no cap.
func BuildCorpus(globs []string, out string, max int) (int, error) {
	limit := max
	if limit <= 0 {
		limit = math.MaxInt
	}

	files, err := expandGlobs(globs)
	if err != nil {
		return 0, err
	}

	f, err := os.Create(out)
	if err != nil {
		return 0, fmt.Errorf("replay: create corpus %s: %w", out, err)
	}
	defer f.Close()

	w := bufio.NewWriter(f)
	enc := json.NewEncoder(w)

	count := 0
	for _, path := range files {
		if count >= limit {
			break
		}
		count += extractToolUseFromFile(path, limit-count, enc)
	}

	if err := w.Flush(); err != nil {
		return count, fmt.Errorf("replay: write corpus %s: %w", out, err)
	}
	return count, nil
}

// extractToolUseFromFile streams one transcript file line by line and writes
// up to remaining tool_use records via enc. It never returns an error: an
// unreadable or unparseable file simply yields fewer (possibly zero)
// records, per BuildCorpus's defensiveness contract.
func extractToolUseFromFile(path string, remaining int, enc *json.Encoder) int {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()

	// bufio.Reader.ReadString grows unboundedly rather than erroring on a
	// long line (unlike bufio.Scanner's fixed token buffer) -- real
	// transcript lines can carry large tool inputs (a whole-file Write) or
	// outputs, and a "token too long" error here would silently drop
	// legitimate corpus data.
	r := bufio.NewReaderSize(f, 64*1024)
	written := 0
	for written < remaining {
		line, readErr := r.ReadString('\n')
		if len(strings.TrimSpace(line)) > 0 {
			written += extractLine(line, remaining-written, enc)
		}
		if readErr != nil {
			break
		}
	}
	return written
}

// extractLine parses one transcript JSONL line and writes up to remaining
// tool_use records via enc, returning how many it wrote. Any parse failure,
// at the line level or the content-block level, is treated as "nothing here"
// rather than an error.
func extractLine(line string, remaining int, enc *json.Encoder) int {
	if remaining <= 0 {
		return 0
	}
	var tl transcriptLine
	if err := json.Unmarshal([]byte(line), &tl); err != nil {
		return 0
	}
	written := 0
	for _, raw := range tl.Message.Content {
		if written >= remaining {
			break
		}
		var cb contentBlock
		if err := json.Unmarshal(raw, &cb); err != nil {
			continue
		}
		if cb.Type != "tool_use" || cb.Name == "" {
			continue
		}
		rec := corpusRecord{ToolName: cb.Name, ToolInput: cb.Input}
		if err := enc.Encode(rec); err != nil {
			continue
		}
		written++
	}
	return written
}

// Replay streams every record in the corpus matched by corpusGlobs and runs
// gate against it, in-process, via hook.Evaluate -- never a subprocess, so a
// full corpus (thousands of calls) replays in milliseconds rather than
// minutes. hook.Evaluate is used deliberately over hook.Run: it returns the
// gate's raw Decision, independent of shadow/enforce mode, the PANIC file,
// or fail-open/fail-closed policy -- Replay needs to know what the gate
// WOULD decide, not what Run would ultimately do with that decision.
//
// A rewrite (Decision.UpdatedInput set) is never counted as a block, even if
// the gate also happens to set Decision.Block=true internally (as
// StatelessGit's catchAddAll does, since Run()'s own precedence -- rewrite
// checked before block, see internal/hook/decide.go -- always turns that
// combination into an allow). Only a Decision with Block=true and no
// UpdatedInput is a genuine block: the case Run() would actually deny on.
func Replay(corpusGlobs []string, gate string) (Report, error) {
	var rep Report
	var durations []time.Duration

	files, err := expandGlobs(corpusGlobs)
	if err != nil {
		return rep, err
	}

	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			return rep, fmt.Errorf("replay: open corpus %s: %w", path, err)
		}
		replayFile(f, gate, &rep, &durations)
		f.Close()
	}

	rep.P99 = p99(durations)
	return rep, nil
}

func replayFile(f *os.File, gate string, rep *Report, durations *[]time.Duration) {
	r := bufio.NewReaderSize(f, 64*1024)
	for {
		line, readErr := r.ReadString('\n')
		if s := strings.TrimSpace(line); s != "" {
			replayLine(s, gate, rep, durations)
		}
		if readErr != nil {
			return
		}
	}
}

func replayLine(line, gate string, rep *Report, durations *[]time.Duration) {
	var rec corpusRecord
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return // malformed corpus line -- not a gate error, just skip it
	}
	if rec.ToolName == "" {
		return
	}

	in := hook.In{
		SessionID:     "replay-synthetic",
		ToolName:      rec.ToolName,
		ToolInput:     rec.ToolInput,
		HookEventName: "PreToolUse",
	}

	start := time.Now()
	d, err := hook.Evaluate(gate, in)
	elapsed := time.Since(start)

	rep.Calls++
	*durations = append(*durations, elapsed)

	if err != nil {
		rep.Errors++
		return
	}
	if len(d.UpdatedInput) != 0 {
		return // a rewrite beats a deny (decide.go's own precedence) -- not a block
	}
	if d.Block {
		rep.Blocked++
		if len(rep.Examples) < maxExamples {
			rep.Examples = append(rep.Examples, Example{Gate: gate, In: in, Reason: d.Reason})
		}
	}
}

// p99 returns the 99th-percentile duration, or 0 for an empty slice. It
// sorts in place -- durations is a private slice built fresh by Replay for
// exactly this purpose, so there is no caller aliasing to worry about.
func p99(durations []time.Duration) time.Duration {
	if len(durations) == 0 {
		return 0
	}
	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	idx := int(math.Ceil(0.99*float64(len(durations)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(durations) {
		idx = len(durations) - 1
	}
	return durations[idx]
}

// expandGlobs resolves globs to a deduplicated, sorted list of file paths.
// A single bad pattern (filepath.ErrBadPattern) is skipped rather than
// aborting the whole set, matching BuildCorpus/Replay's general policy of
// not letting one bad input take down the rest of the corpus.
func expandGlobs(globs []string) ([]string, error) {
	seen := map[string]bool{}
	var files []string
	for _, g := range globs {
		matches, err := filepath.Glob(g)
		if err != nil {
			continue
		}
		for _, m := range matches {
			if !seen[m] {
				seen[m] = true
				files = append(files, m)
			}
		}
	}
	sort.Strings(files)
	return files, nil
}

// FormatReport renders a Report the way `fw hook --replay` prints it, e.g.:
//
//	guard-git: 27686 calls, 0 blocked, 0 errors, p99 0.4ms
//	  [1] blocked Bash({"command":"git add .env"}): `git add .env` looks like a secret path -- refusing to stage it
//
// (spec §5.4). It is exported, not printed directly, so main.go can wire
// `fw hook --replay` by calling Replay then printing this string -- this
// package does no I/O of its own beyond reading the corpus.
func FormatReport(gate string, r Report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %d calls, %d blocked, %d errors, p99 %.1fms\n",
		gate, r.Calls, r.Blocked, r.Errors, float64(r.P99.Microseconds())/1000.0)
	for i, ex := range r.Examples {
		inputJSON, err := json.Marshal(ex.In.ToolInput)
		if err != nil {
			inputJSON = []byte("<unencodable tool_input>")
		}
		fmt.Fprintf(&b, "  [%d] blocked %s(%s): %s\n", i+1, ex.In.ToolName, inputJSON, ex.Reason)
	}
	return b.String()
}
