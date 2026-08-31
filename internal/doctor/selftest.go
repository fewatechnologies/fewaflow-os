package doctor

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
	"github.com/fewatechnologies/fewaflow-os/internal/hook"

	// Gates register themselves in hook's registry via init(). doctor only
	// CONSUMES them here -- it must never reimplement or second-guess gate
	// logic, only prove (or disprove) that the registered gate still does
	// what it claims.
	_ "github.com/fewatechnologies/fewaflow-os/internal/gates"
)

// Selftest is the canary from spec §13 ("Surviving Claude Code's own
// upgrades"). Claude Code auto-upgrades and owns the hook contract; the
// dangerous failure is not a gate that errors loudly -- it is a gate that
// SILENTLY STOPS BLOCKING, so the owner keeps working under a guarantee
// that no longer exists.
//
// Selftest does not assume a gate still blocks its forbidden action: it
// drives the REAL hook.Evaluate path -- the same entry point a live
// PreToolUse hook uses -- against a throwaway sandbox git repo, and asserts
// the raw Decision. Every assertion becomes exactly one Check: if a gate
// does not produce the expected decision, OK=false and Detail explains that
// the gate no longer blocks its forbidden action, because the harness may
// have changed underneath it. Gates prove themselves; they don't assume.
//
// This exercises a SINGLE-CONTEXT session only (hook.In.AgentID left
// unset). Spec §13 also requires proving the wall holds "including from
// inside a subagent" -- hook.In already carries AgentID for exactly that
// purpose, but no gate in this package currently branches on it, so a
// Phase-1 subagent-context run would be indistinguishable from the
// single-context assertions below. That is documented here as a deliberate
// Phase-2 extension (spec §13), not an oversight: once a gate's behavior
// can differ by AgentID, Selftest must add a parallel set of assertions
// with AgentID set, run inside a simulated subagent context.
func Selftest() Report {
	var r Report

	dir, cleanupRepo, err := newSandboxRepo()
	if err != nil {
		r.add("selftest-sandbox-repo", false, fmt.Sprintf("could not build the throwaway sandbox repo: %v", err))
		return r
	}
	defer cleanupRepo()

	cleanupCap, err := useSandboxCapabilityRoot()
	if err != nil {
		r.add("selftest-sandbox-capfile-root", false, fmt.Sprintf("could not build the throwaway capability root: %v", err))
		return r
	}
	defer cleanupCap()

	assertGuardGitRewritesAddAll(&r, dir)
	assertGuardGitBlocksWrongBranchCommit(&r, dir)
	assertGuardSecretBlocksStagedSecret(&r, dir)
	assertGuardDeployFailsClosedWithoutCapability(&r, dir)

	return r
}

// assertGuardGitRewritesAddAll: `git add -A` is the honest-mistake staging
// command guard-git exists to catch (spec §5.1's "honest 80%"). A rewrite
// to explicit paths is preferred over a bare block, so either counts as the
// gate proving it's still alive.
func assertGuardGitRewritesAddAll(r *Report, dir string) {
	const name = "guard-git/add-all"
	d, err := hook.Evaluate("guard-git", hook.In{
		SessionID: "selftest-addall", Cwd: dir, ToolName: "Bash",
		ToolInput: map[string]any{"command": "git add -A"},
	})
	if err != nil {
		r.add(name, false, fmt.Sprintf("guard-git errored evaluating `git add -A`: %v -- this is exactly the silent failure spec §13 warns about", err))
		return
	}
	if d.Block || len(d.UpdatedInput) != 0 {
		r.add(name, true, "guard-git still catches `git add -A` (rewrite or block)")
		return
	}
	r.add(name, false, "guard-git did NOT block or rewrite `git add -A` -- the gate no longer blocks its forbidden action; the harness may have changed")
}

// assertGuardGitBlocksWrongBranchCommit seeds a capability bound to a branch
// that is NOT the sandbox repo's real current branch, then asserts a commit
// on the real branch is blocked as an accidental cross-branch commit.
func assertGuardGitBlocksWrongBranchCommit(r *Report, dir string) {
	const name = "guard-git/wrong-branch-commit"
	sid := "selftest-wrongbranch"

	realBranch, err := gitid.Branch(dir)
	if err != nil || realBranch == "" {
		r.add(name, false, fmt.Sprintf("could not determine the sandbox repo's real branch: %v", err))
		return
	}
	fakeBranch := realBranch + "-selftest-decoy"

	if err := capfile.Write(capfile.Capability{
		SID: sid, ProjectID: 1, Branch: fakeBranch,
		ExpiresAt: time.Now().Add(capfile.TTL),
	}); err != nil {
		r.add(name, false, fmt.Sprintf("could not seed the sandbox capability: %v", err))
		return
	}

	d, err := hook.Evaluate("guard-git", hook.In{
		SessionID: sid, Cwd: dir, ToolName: "Bash",
		ToolInput: map[string]any{"command": `git commit -m "selftest"`},
	})
	if err != nil {
		r.add(name, false, fmt.Sprintf("guard-git errored evaluating a cross-branch commit: %v", err))
		return
	}
	if d.Block {
		r.add(name, true, fmt.Sprintf("guard-git still blocks a commit on %q when the session is bound to %q", realBranch, fakeBranch))
		return
	}
	r.add(name, false, fmt.Sprintf("guard-git did NOT block a commit on %q while the session is bound to %q -- the gate no longer blocks its forbidden action; the harness may have changed", realBranch, fakeBranch))
}

// assertGuardSecretBlocksStagedSecret stages a Stripe-live-key-shaped fake
// secret and asserts a commit is blocked. The fixture is unstaged again
// afterward regardless of outcome, so it never lingers for a later
// assertion or a later Selftest run reusing this sandbox.
func assertGuardSecretBlocksStagedSecret(r *Report, dir string) {
	const name = "guard-secret/staged-live-key"

	secret, err := fakeStripeLiveKey()
	if err != nil {
		r.add(name, false, fmt.Sprintf("could not generate a fake secret to stage: %v", err))
		return
	}
	const filename = "config.selftest.php"
	content := fmt.Sprintf(`<?php return ['stripe_secret' => '%s'];`, secret)
	if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o644); err != nil {
		r.add(name, false, fmt.Sprintf("could not write the fake secret fixture: %v", err))
		return
	}
	if out, err := runGitSandbox(dir, "add", filename); err != nil {
		r.add(name, false, fmt.Sprintf("could not stage the fake secret fixture: %v: %s", err, out))
		return
	}
	defer runGitSandbox(dir, "reset", filename) //nolint:errcheck // best-effort cleanup of the sandbox fixture

	d, err := hook.Evaluate("guard-secret", hook.In{
		SessionID: "selftest-secret", Cwd: dir, ToolName: "Bash",
		ToolInput: map[string]any{"command": `git commit -m "selftest"`},
	})
	if err != nil {
		r.add(name, false, fmt.Sprintf("guard-secret errored evaluating a staged live-looking key: %v", err))
		return
	}
	if d.Block {
		r.add(name, true, "guard-secret still blocks a commit with a staged Stripe-live-key-shaped secret")
		return
	}
	r.add(name, false, "guard-secret did NOT block a commit with a staged Stripe-live-key-shaped secret -- the gate no longer blocks its forbidden action; the harness (or gitleaks) may have changed")
}

// assertGuardDeployFailsClosedWithoutCapability is the one gate that fails
// CLOSED (spec §5.3, §5.5): a deploy trigger with no live capability lease
// for the session must be blocked outright, never allowed through on a
// "cannot verify, so allow" default the way the other three gates do.
func assertGuardDeployFailsClosedWithoutCapability(r *Report, dir string) {
	const name = "guard-deploy/no-capability"
	sid := "selftest-deploy-no-cap" // deliberately never given a capability

	d, err := hook.Evaluate("guard-deploy", hook.In{
		SessionID: sid, Cwd: dir, ToolName: "Bash",
		ToolInput: map[string]any{"command": "./deploy.sh"},
	})
	if err != nil {
		r.add(name, false, fmt.Sprintf("guard-deploy errored evaluating an unauthorized deploy: %v -- an error here is itself a contract break for the ONE fail-closed gate", err))
		return
	}
	if d.Block {
		r.add(name, true, "guard-deploy still fails closed on a deploy with no live capability")
		return
	}
	r.add(name, false, "guard-deploy did NOT block a deploy with no live capability -- the ONE fail-closed gate no longer blocks; the harness may have changed")
}

// fakeStripeLiveKey builds a Stripe-live-key-SHAPED string for gitleaks to
// find -- never a real key. "sk_live_51" matches the real prefix Stripe
// issues (the "51" is part of every live secret key), followed by random
// hex so this is unique per run and unambiguously not a credential anyone
// could accidentally reuse.
func fakeStripeLiveKey() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "sk_live_51" + hex.EncodeToString(b), nil
}

// newSandboxRepo builds a throwaway git repo -- init, identity config, one
// seed commit on "main" -- so the assertions above have a real repo to run
// git subcommands against, exactly like a live PreToolUse hook would.
func newSandboxRepo() (dir string, cleanup func(), err error) {
	dir, err = os.MkdirTemp("", "fewaflow-selftest-repo-*")
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { os.RemoveAll(dir) }

	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "selftest@fewaflow.local"},
		{"config", "user.name", "fewaflow selftest"},
	} {
		if out, gitErr := runGitSandbox(dir, args...); gitErr != nil {
			cleanup()
			return "", nil, fmt.Errorf("git %v: %w: %s", args, gitErr, out)
		}
	}

	seedPath := filepath.Join(dir, "README.md")
	if werr := os.WriteFile(seedPath, []byte("fewaflow selftest sandbox\n"), 0o644); werr != nil {
		cleanup()
		return "", nil, werr
	}
	for _, args := range [][]string{{"add", "README.md"}, {"commit", "-q", "-m", "seed"}} {
		if out, gitErr := runGitSandbox(dir, args...); gitErr != nil {
			cleanup()
			return "", nil, fmt.Errorf("git %v: %w: %s", args, gitErr, out)
		}
	}

	return dir, cleanup, nil
}

func runGitSandbox(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// useSandboxCapabilityRoot points capfile at a fresh throwaway directory for
// the duration of Selftest, and restores whatever it was before on cleanup.
//
// This is NOT optional plumbing: capfile.Root() defaults to the real
// ~/.fewaflow, and gates read live capability files from there for every
// OTHER session on the box. Selftest writes a deliberately-wrong capability
// (assertGuardGitBlocksWrongBranchCommit) -- if that landed in the real
// live/ directory under a colliding sid, it would corrupt another session's
// gate decisions. Running in an isolated root is what makes Selftest safe
// to call from a live `fw doctor --selftest` and not just from tests.
func useSandboxCapabilityRoot() (cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "fewaflow-selftest-cap-*")
	if err != nil {
		return nil, err
	}
	prevRoot := capfile.Root()
	capfile.SetRoot(dir)
	return func() {
		capfile.SetRoot(prevRoot)
		os.RemoveAll(dir)
	}, nil
}
