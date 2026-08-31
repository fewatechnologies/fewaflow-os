package doctor

import (
	"os/exec"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
)

// TestSelftestGatesStillBlock is a REAL end-to-end test, not a mock: it
// drives the actual guard-git / guard-secret / guard-deploy gates
// (registered via this package's blank import of internal/gates) through
// hook.Evaluate against a throwaway sandbox repo, exactly the way a live
// PreToolUse hook would. This is spec §13's whole point -- a gate that
// silently stops blocking must be CAUGHT, not assumed away -- so if any
// Check comes back false, this test fails and prints the Detail explaining
// which gate stopped blocking and why.
func TestSelftestGatesStillBlock(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	if _, err := exec.LookPath("gitleaks"); err != nil {
		t.Skip("gitleaks not on PATH -- guard-secret's live-key assertion needs it")
	}

	// Selftest builds its own isolated capability root internally (see
	// useSandboxCapabilityRoot in selftest.go), but tests must still isolate
	// themselves per the package convention -- capfile.Root() defaults to the
	// real ~/.fewaflow, and nothing here should ever touch that.
	capfile.SetRoot(t.TempDir())

	r := Selftest()
	if len(r.Checks) == 0 {
		t.Fatal("Selftest returned no checks")
	}
	if len(r.Checks) < 4 {
		t.Fatalf("Selftest returned %d checks, want at least 4 (one per gate assertion): %+v", len(r.Checks), r.Checks)
	}
	for _, c := range r.Checks {
		if !c.OK {
			t.Errorf("%s: gate did not prove it still blocks -- %s", c.Name, c.Detail)
		}
	}
}

// TestSelftestIsolatesCapabilityRoot proves Selftest restores capfile's
// root when it's done, rather than leaving the process pointed at its own
// throwaway sandbox -- a leak here would mean every gate call AFTER a
// Selftest run silently reads capability files from the wrong directory.
func TestSelftestIsolatesCapabilityRoot(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}

	sandboxRoot := t.TempDir()
	capfile.SetRoot(sandboxRoot)

	_ = Selftest()

	if got := capfile.Root(); got != sandboxRoot {
		t.Fatalf("capfile.Root() after Selftest = %q, want restored to %q", got, sandboxRoot)
	}
}
