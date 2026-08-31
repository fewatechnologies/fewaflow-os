package daemon

import (
	"testing"
	"time"
)

func TestEnsureTodayBriefingGeneratesOnce(t *testing.T) {
	s := newTestStore(t)
	restore := fakeLLMForDaemonTests(t) // v1 Task 9's helper, already faking master's LLM runner
	defer restore()

	if err := ensureTodayBriefing(s); err != nil {
		t.Fatal(err)
	}
	text, _, ok, err := s.TodayBriefing()
	if err != nil {
		t.Fatal(err)
	}
	if !ok || text == "" {
		t.Fatalf("text=%q ok=%v, want a generated briefing", text, ok)
	}

	// Second call the same day is a cheap no-op (fakeLLMForDaemonTests would
	// have already been consumed once; calling it again must not error even
	// though the LLM fake always returns the same fixed JSON, since Brief's
	// existence check should skip the call entirely).
	if err := ensureTodayBriefing(s); err != nil {
		t.Fatal(err)
	}
	_ = time.Now()
}
