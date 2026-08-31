package daemon

import (
	"errors"
	"testing"
)

func TestNotifyOwnerUsesHeadlessClaudeWhenItSucceeds(t *testing.T) {
	origLLM, origShell := llmNotify, shellNotify
	defer func() { llmNotify, shellNotify = origLLM, origShell }()

	called := false
	llmNotify = func(message string) error { called = true; return nil }
	shellNotify = func(message string) error { t.Fatal("should not fall back when the headless path succeeds"); return nil }

	if err := notifyOwner("task 42 escalated: 3 revivals in 10 min"); err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("expected llmNotify to be called")
	}
}

func TestNotifyOwnerFallsBackToShellOnHeadlessFailure(t *testing.T) {
	origLLM, origShell := llmNotify, shellNotify
	defer func() { llmNotify, shellNotify = origLLM, origShell }()

	llmNotify = func(message string) error { return errors.New("headless claude unreachable") }
	fellBack := false
	shellNotify = func(message string) error { fellBack = true; return nil }

	if err := notifyOwner("task 42 escalated"); err != nil {
		t.Fatal(err)
	}
	if !fellBack {
		t.Fatal("expected the notify-send fallback to run")
	}
}
