package hook

import (
	"bytes"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
)

func touchPanicFile(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(capfile.Root(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(capfile.Root(), "PANIC"), []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
}

func stdinFor(body string) *strings.Reader { return strings.NewReader(body) }

// pointDaemonAtDeadPort overrides the package-level daemonURL so postDaemon's
// HTTP POST reliably fails: it binds an ephemeral port, closes it immediately
// (so nothing is listening and the connection refuses), and points daemonURL
// there instead of assuming the real daemon's port 4601 happens to be free --
// on a dev box running the real fewaflow.service, it never is (see the same
// idiom in internal/daemon/preflight_test.go's mustListen callers). The
// original value is restored via t.Cleanup.
//
// Invariant, not a nicety: tests in this package must never call
// t.Parallel(). This mutates a shared package var (daemonURL) with no
// synchronization -- a concurrently running test would race the write here
// against the read in doPostDaemon, and could also observe the dead URL and
// fail for the wrong reason.
func pointDaemonAtDeadPort(t *testing.T) {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unreachable := "http://" + ln.Addr().String() + "/hook"
	ln.Close() // free the port again; nothing will be listening on it

	orig := daemonURL
	daemonURL = unreachable
	t.Cleanup(func() { daemonURL = orig })
}

// THE most important test in the repo.
// Only exit 2 blocks. Any OTHER non-zero exit is a NON-BLOCKING error and the
// tool STILL RUNS. So an internal failure (panic, DB locked, timeout, bad
// JSON) must exit 2 -- otherwise the safety system's failure mode is
// "disable the safety".
func TestInternalErrorExitsTwoNotOne(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	code := Run("guard-git", strings.NewReader("this is not json"), &bytes.Buffer{})
	if code != 2 {
		t.Fatalf("internal error exit = %d, want 2 (any other non-zero FAILS OPEN)", code)
	}
}

func TestPanicInGateExitsTwo(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	registerGate("boom", func(In) (Decision, error) { panic("kaboom") })
	code := Run("boom", strings.NewReader(`{"tool_name":"Bash"}`), &bytes.Buffer{})
	if code != 2 {
		t.Fatalf("panic exit = %d, want 2", code)
	}
}

// The panic switch must be the FIRST thing checked, before any I/O, so a
// wedged gate can never stop the owner working -- with no daemon, no DB, no
// systemd.
func TestPanicFileDisablesAllGatesImmediately(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	touchPanicFile(t)
	code := Run("guard-git", strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"git add -A"}}`), &bytes.Buffer{})
	if code != 0 {
		t.Fatalf("with PANIC set, gates must no-op: got %d, want 0", code)
	}
}

// Daemon down: everything except guard-deploy FAILS OPEN. A false positive
// that blocks all git at 3am is the outage that gets the plugin deleted.
//
// "Daemon down" must be guaranteed, not assumed: port 4601 is also what the
// real fewaflow.service listens on, and on a dev box that daemon is normally
// running. A bare Run() here would hit that live daemon's /hook endpoint
// instead of exercising the fail-open path -- and since handleHook's request
// struct shares no field names with what this package sends, the daemon
// would decode a blank payload and commit a junk row to the real
// ~/.fewaflow/fewaflow.db on every run of this test, while the test itself
// stayed green for the wrong reason (a live 200 and a fail-open timeout both
// end in ExitAllow, so it can't tell them apart). See
// pointDaemonAtDeadPort's doc for why this must point at a guaranteed-dead
// port instead.
func TestFailsOpenWhenDaemonDown(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	pointDaemonAtDeadPort(t)
	code := Run("guard-worktree", stdinFor(`{"tool_name":"Edit","tool_input":{"file_path":"/x"}}`), &bytes.Buffer{})
	if code != 0 {
		t.Fatalf("guard-worktree with daemon down must ALLOW, got %d", code)
	}
}

// ...except deploy, which fails CLOSED. A missed deploy gate pushes an
// unreviewed migration to prod, and that is not recoverable by redeploy.
func TestDeployFailsClosedWhenDaemonDown(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	pointDaemonAtDeadPort(t)

	code := Run("guard-deploy", stdinFor(`{"tool_name":"Bash","tool_input":{"command":"./deploy.sh"}}`), &bytes.Buffer{})
	if code != 2 {
		t.Fatalf("guard-deploy with daemon down must DENY, got %d", code)
	}
}

// Positive control for TestDeployFailsClosedWhenDaemonDown: exit 2 is also
// returned by a panic in gate logic, malformed stdin JSON, and a missing
// tool_name (see TestPanicInGateExitsTwo, TestInternalErrorExitsTwoNotOne,
// TestMissingToolNameFailsClosedEvenOnFailOpenGate), so that test alone
// cannot tell "failed closed because the daemon is unreachable" apart from
// "failed closed on some unrelated contract break". Stand up a fake daemon
// that answers 200 and prove guard-deploy ALLOWS when it's actually
// reachable -- that's what pins the DENY-on-unreachable test to the
// behaviour it claims to cover.
func TestGuardDeployAllowsWhenDaemonReachable(t *testing.T) {
	capfile.SetRoot(t.TempDir())

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	orig := daemonURL
	daemonURL = ts.URL + "/hook"
	t.Cleanup(func() { daemonURL = orig })

	code := Run("guard-deploy", stdinFor(`{"tool_name":"Bash","tool_input":{"command":"./deploy.sh"}}`), &bytes.Buffer{})
	if code != 0 {
		t.Fatalf("guard-deploy with daemon reachable must ALLOW, got %d", code)
	}
}

// A missing critical field (tool_name) is a contract break, not a reason to
// allow -- it must fail closed unconditionally, even for a gate that
// otherwise fails open.
func TestMissingToolNameFailsClosedEvenOnFailOpenGate(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	code := Run("guard-worktree", strings.NewReader(`{"session_id":"s1"}`), &bytes.Buffer{})
	if code != 2 {
		t.Fatalf("missing tool_name = %d, want 2 (contract break, not daemon-down)", code)
	}
}

// A rewrite beats a deny: when a gate returns UpdatedInput, Run must emit the
// updatedInput hookSpecificOutput and allow -- never deny alongside a
// rewrite.
func TestUpdatedInputAllowsAndEmitsRewrite(t *testing.T) {
	capfile.SetRoot(t.TempDir())
	registerGate("rewriter", func(In) (Decision, error) {
		return Decision{UpdatedInput: map[string]any{"command": "git add a.php"}}, nil
	})
	var out bytes.Buffer
	code := Run("rewriter", strings.NewReader(`{"tool_name":"Bash","tool_input":{"command":"git add -A"}}`), &out)
	if code != 0 {
		t.Fatalf("updatedInput must ALLOW, got %d", code)
	}
	if !strings.Contains(out.String(), "updatedInput") {
		t.Fatalf("expected updatedInput in hook output, got %q", out.String())
	}
}

// A block must emit BOTH deny mechanisms (JSON + stderr) so a change to
// either one alone does not disarm the gate.
func TestBlockEnforcedEmitsJSONDenyAndExitsTwo(t *testing.T) {
	root := t.TempDir()
	capfile.SetRoot(root)
	// A Block only actually blocks in ENFORCE mode. Publish it.
	if err := os.WriteFile(filepath.Join(root, "gates.json"),
		[]byte(`{"blocker":"enforce"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	registerGate("blocker", func(In) (Decision, error) {
		return Decision{Block: true, Reason: "no"}, nil
	})
	var out bytes.Buffer
	code := Run("blocker", strings.NewReader(`{"tool_name":"Bash"}`), &out)
	if code != 2 {
		t.Fatalf("an ENFORCED block must exit 2, got %d", code)
	}
	if !strings.Contains(out.String(), `"permissionDecision":"deny"`) {
		t.Fatalf("expected permissionDecision deny in hook output, got %q", out.String())
	}
}

// The rollout safety property: a Block in SHADOW mode (the default for any
// unpublished gate) does NOT block — it logs a would_block and allows. This is
// what makes a false positive a log line instead of a 3am outage.
func TestBlockInShadowModeAllows(t *testing.T) {
	capfile.SetRoot(t.TempDir()) // no gates.json -> default shadow
	registerGate("shadowed", func(In) (Decision, error) {
		return Decision{Block: true, Reason: "would block"}, nil
	})
	var out bytes.Buffer
	code := Run("shadowed", strings.NewReader(`{"tool_name":"Bash"}`), &out)
	if code != 0 {
		t.Fatalf("a shadow-mode block must ALLOW (exit 0), got %d", code)
	}
}
