package daemon

import (
	"database/sql"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func openOnboardTestStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// runGit runs a git command in dir with a fixed committer identity, so
// commits succeed even in a sandbox with no global git config.
func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.local",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.local",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// initGitRepo creates a git repo at dir with one commit, so it has a real
// HEAD (required for `git worktree add` in the worktree test below).
func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "commit", "--allow-empty", "-q", "-m", "init")
}

// A cwd with no .git anywhere above it (a repo-less project, like
// notes-lab) is a VALID first-class project, not an error (spec §4.0).
func TestOnboardRepolessProject(t *testing.T) {
	s := openOnboardTestStore(t)
	dir := t.TempDir()

	projectID, repoID, err := OnboardFromCwd(s, dir)
	if err != nil {
		t.Fatalf("OnboardFromCwd on a repo-less dir must not error: %v", err)
	}
	if projectID == 0 {
		t.Fatal("expected a project to be created for a repo-less cwd")
	}
	if repoID != nil {
		t.Fatalf("repoID = %v, want nil for a cwd with no git repo", *repoID)
	}

	var count int
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*) FROM projects WHERE id=?`, projectID).Scan(&count)
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("projects rows for id=%d = %d, want 1", projectID, count)
	}
}

// A cwd inside a real git repo must get BOTH a project and a repo, the repo
// keyed on git-common-dir.
func TestOnboardGitRepo(t *testing.T) {
	s := openOnboardTestStore(t)
	dir := t.TempDir()
	initGitRepo(t, dir)

	projectID, repoID, err := OnboardFromCwd(s, dir)
	if err != nil {
		t.Fatal(err)
	}
	if projectID == 0 {
		t.Fatal("expected a project to be created")
	}
	if repoID == nil {
		t.Fatal("expected a repo to be linked for a cwd inside a git repo")
	}

	var gotProjectID int64
	var gcd string
	err = s.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT project_id, git_common_dir FROM repos WHERE id=?`, *repoID).Scan(&gotProjectID, &gcd)
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotProjectID != projectID {
		t.Fatalf("repo's project_id = %d, want %d", gotProjectID, projectID)
	}
	wantSuffix := ".git"
	if filepath.Base(gcd) != wantSuffix {
		t.Fatalf("git_common_dir = %q, want it to end in %q", gcd, wantSuffix)
	}

	// Idempotent re-run (SessionStart re-fires on /clear): same ids, no
	// duplicate rows.
	projectID2, repoID2, err := OnboardFromCwd(s, dir)
	if err != nil {
		t.Fatal(err)
	}
	if projectID2 != projectID || *repoID2 != *repoID {
		t.Fatalf("second OnboardFromCwd call = (project=%d, repo=%v), want (project=%d, repo=%v)",
			projectID2, *repoID2, projectID, *repoID)
	}
}

func TestBroadHomeProjectDoesNotSwallowNestedRepo(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(home, "Projects", "fewa-technologies", "example")
	if !shouldSplitBroadHomeProject(home, nested) {
		t.Fatal("home project should yield to a nested repository project")
	}
	if shouldSplitBroadHomeProject(filepath.Join(home, "Projects", "fewa-technologies"), nested) {
		t.Fatal("a specific registered project must not be split")
	}
	if shouldSplitBroadHomeProject(home, home) {
		t.Fatal("work in the home project itself must stay there")
	}
}

func TestDetectLaravel(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "composer.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "artisan"), []byte("#!/usr/bin/env php\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	info := detect(dir)
	if info["kind"] != "laravel" {
		t.Fatalf("detect kind = %q, want %q", info["kind"], "laravel")
	}
	if info["test"] != "php artisan test" {
		t.Fatalf("detect test = %q, want %q", info["test"], "php artisan test")
	}
}

func TestDetectNodePackageJSON(t *testing.T) {
	dir := t.TempDir()
	pkg := `{"scripts":{"test":"jest --ci"}}`
	if err := os.WriteFile(filepath.Join(dir, "package.json"), []byte(pkg), 0o644); err != nil {
		t.Fatal(err)
	}

	info := detect(dir)
	if info["kind"] != "node" {
		t.Fatalf("detect kind = %q, want %q", info["kind"], "node")
	}
	if info["test"] != "jest --ci" {
		t.Fatalf("detect test = %q, want %q (verbatim scripts.test)", info["test"], "jest --ci")
	}
}

// The tricky case spec §6.1 calls out by name: "a worktree of project A can
// physically live inside project B's tree." Project resolution (cwd
// ancestry) and repo resolution (git-common-dir) are INDEPENDENT, so a
// session in that worktree must resolve to project B (its physical
// location) while still landing on repo A's own, already-registered repo
// row -- never a second, spurious repo row scoped to B.
func TestWorktreeInsideAnotherProjectResolvesOwnRepo(t *testing.T) {
	s := openOnboardTestStore(t)

	repoADir := filepath.Join(t.TempDir(), "repoA")
	if err := os.MkdirAll(repoADir, 0o755); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, repoADir)

	projectAID, repoAID, err := OnboardFromCwd(s, repoADir)
	if err != nil {
		t.Fatal(err)
	}
	if repoAID == nil {
		t.Fatal("expected repo A to be registered")
	}

	projectBDir := t.TempDir() // plain dir, no git -- a repo-less project.
	projectBID, repoBID, err := OnboardFromCwd(s, projectBDir)
	if err != nil {
		t.Fatal(err)
	}
	if repoBID != nil {
		t.Fatal("project B has no git repo of its own yet")
	}
	if projectAID == projectBID {
		t.Fatal("project A and project B must be distinct")
	}

	// A worktree of repo A, physically nested inside project B's directory
	// tree.
	worktreeDir := filepath.Join(projectBDir, "worktree-of-A")
	runGit(t, repoADir, "worktree", "add", "-q", worktreeDir, "-b", "wt-branch")

	gotProjectID, gotRepoID, err := OnboardFromCwd(s, worktreeDir)
	if err != nil {
		t.Fatal(err)
	}
	if gotProjectID != projectBID {
		t.Fatalf("project resolved for the worktree = %d, want %d (project B, by cwd ancestry)", gotProjectID, projectBID)
	}
	if gotRepoID == nil || *gotRepoID != *repoAID {
		t.Fatalf("repo resolved for the worktree = %v, want %d (repo A's own git-common-dir)", gotRepoID, *repoAID)
	}

	// And repo A's row must still be the ONE row scoped to project A -- the
	// worktree session must not have reassigned or duplicated it.
	var count int
	var repoProjectID int64
	err = s.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT count(*) FROM repos WHERE id=?`, *repoAID).Scan(&count); err != nil {
			return err
		}
		return db.QueryRow(`SELECT project_id FROM repos WHERE id=?`, *repoAID).Scan(&repoProjectID)
	})
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("repos rows for repo A's id = %d, want 1", count)
	}
	if repoProjectID != projectAID {
		t.Fatalf("repo A's project_id = %d, want %d (unchanged)", repoProjectID, projectAID)
	}
}

// Integration check for the new POST /session contract: a request with NO
// project_id, only root_path, must onboard automatically -- and stay
// idempotent across the SessionStart re-fire on `/clear` (same sid, same
// root_path, twice).
func TestSessionOnboardsViaRootPath(t *testing.T) {
	d := newTestDaemon(t)
	dir := t.TempDir()
	initGitRepo(t, dir)

	body := fmt.Sprintf(`{"sid":"sidRP","boot_id":"b","pid":1,"pid_starttime":1,"pgid":1,"host":"h","root_path":%q}`, dir)
	var lastProjectID, lastRepoID int64
	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/session", strings.NewReader(body))
		d.mux.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("POST /session attempt %d = %d, want 200: %s", i, rec.Code, rec.Body.String())
		}

		var projectID int64
		var repoID sql.NullInt64
		err := d.store.Read(func(db *sql.DB) error {
			return db.QueryRow(`SELECT project_id, repo_id FROM sessions WHERE sid='sidRP'`).Scan(&projectID, &repoID)
		})
		if err != nil {
			t.Fatal(err)
		}
		if projectID == 0 {
			t.Fatalf("attempt %d: sessions.project_id = 0, want auto-onboarded project", i)
		}
		if !repoID.Valid {
			t.Fatalf("attempt %d: sessions.repo_id is NULL, want a repo (root_path is a git repo)", i)
		}
		if i == 1 {
			if projectID != lastProjectID || repoID.Int64 != lastRepoID {
				t.Fatalf("re-fire onboarded to a DIFFERENT project/repo: (%d,%d) -> (%d,%d), want stable ids",
					lastProjectID, lastRepoID, projectID, repoID.Int64)
			}
		}
		lastProjectID, lastRepoID = projectID, repoID.Int64
	}

	var sessionCount, projectCount int
	err := d.store.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT count(*) FROM sessions WHERE sid='sidRP'`).Scan(&sessionCount); err != nil {
			return err
		}
		return db.QueryRow(`SELECT count(*) FROM projects`).Scan(&projectCount)
	})
	if err != nil {
		t.Fatal(err)
	}
	if sessionCount != 1 {
		t.Fatalf("sessions rows for sidRP = %d, want exactly 1", sessionCount)
	}
	if projectCount != 1 {
		t.Fatalf("projects rows = %d, want exactly 1 (re-fire must not duplicate)", projectCount)
	}
}

// Neither project_id, root_path, nor cwd -- the request is unresolvable, so
// the daemon must reject it with 400 (a useful client error), not attempt a
// nonsensical onboard or fail with a bare 500.
func TestSessionMissingRootPathAndProjectIDReturns400(t *testing.T) {
	d := newTestDaemon(t)
	body := `{"sid":"sidBad","boot_id":"b","pid":1,"pid_starttime":1,"pgid":1,"host":"h"}`
	rec := httptest.NewRecorder()
	d.mux.ServeHTTP(rec, httptest.NewRequest("POST", "/session", strings.NewReader(body)))
	if rec.Code != 400 {
		t.Fatalf("POST /session with no project_id/root_path/cwd = %d, want 400", rec.Code)
	}
}
