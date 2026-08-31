package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func TestParseAgentRegisterArgs(t *testing.T) {
	in, ok := parseAgentRegisterArgs([]string{
		"--task", "42", "--name", "ui-worker", "--role", "implementer",
		"--sid", "codex-run", "--provider", "Codex", "--model", "gpt-5.6",
	})
	if !ok {
		t.Fatal("valid registration was rejected")
	}
	if in.taskID != 42 || in.name != "ui-worker" || in.role != "implementer" || in.sid != "codex-run" || in.provider != "codex" || in.model != "gpt-5.6" {
		t.Fatalf("unexpected parsed registration: %#v", in)
	}
	for _, args := range [][]string{
		{"--task", "0", "--name", "n", "--role", "r"},
		{"--task", "1", "--name", "n"},
		{"--task", "1", "--name", "n", "--role", "r", "--unknown", "x"},
	} {
		if _, ok := parseAgentRegisterArgs(args); ok {
			t.Fatalf("invalid registration accepted: %q", args)
		}
	}
}

func TestParseAgentReportArgs(t *testing.T) {
	in, ok := parseAgentReportArgs([]string{"7", "checking mobile layout", "--branch", "feature/ui"})
	if !ok || in.agentID != 7 || in.summary != "checking mobile layout" || in.branch != "feature/ui" {
		t.Fatalf("unexpected parsed report: %#v, ok=%v", in, ok)
	}
	for _, args := range [][]string{{}, {"0", "x"}, {"7"}, {"7", "x", "--bad", "y"}} {
		if _, ok := parseAgentReportArgs(args); ok {
			t.Fatalf("invalid report accepted: %q", args)
		}
	}
}

func TestAgentCLIRegistersAndReportsAgainstLocalStore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.Mkdir(filepath.Join(home, ".fewaflow"), 0o755); err != nil {
		t.Fatalf("make test state directory: %v", err)
	}
	s, err := openStore()
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	projectID, err := store.EnsureProject(s, "/tmp/agent-cli", 401, 402, "agent-cli", "Agent CLI")
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	taskID, err := s.CreateTask(store.NewTask{ProjectID: projectID, Title: "verify agent cli", Gear: 1, RiskTier: "green", Source: "test"})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	if code := fwAgentRegister(agentRegisterArgs{taskID: taskID, sid: "codex-test", name: "worker", role: "tester", provider: "codex", model: "gpt-5.6"}); code != 0 {
		t.Fatalf("register exit code = %d", code)
	}
	s, err = openStore()
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer s.Close()
	var agentID int64
	var provider, model string
	if err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT id, provider, model FROM agents WHERE task_id=?`, taskID).Scan(&agentID, &provider, &model)
	}); err != nil {
		t.Fatalf("read registered agent: %v", err)
	}
	if provider != "codex" || model != "gpt-5.6" {
		t.Fatalf("registered identity = (%q, %q), want codex/gpt-5.6", provider, model)
	}
	if code := fwAgentReport(agentReportArgs{agentID: agentID, summary: "tests complete", branch: "feature/ui"}); code != 0 {
		t.Fatalf("report exit code = %d", code)
	}
	var summary, branch, source string
	if err := s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT last_activity, branch, activity_source FROM agents WHERE id=?`, agentID).Scan(&summary, &branch, &source)
	}); err != nil {
		t.Fatalf("read agent report: %v", err)
	}
	if summary != "tests complete" || branch != "feature/ui" || source != "reported" {
		t.Fatalf("unexpected report: summary=%q branch=%q source=%q", summary, branch, source)
	}
}
