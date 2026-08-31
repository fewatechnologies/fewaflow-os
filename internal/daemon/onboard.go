package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// OnboardFromCwd resolves the project (and, if any, repo) for a session's
// cwd, auto-registering a provisional project when the cwd isn't already
// bound to one. This is what makes onboarding cost ZERO commands (spec
// §6.3): session-start calls this on every session, and it must be
// idempotent -- SessionStart re-fires on `/clear`, so the same cwd arriving
// twice has to resolve to the SAME project/repo, never create duplicates.
//
// Project and repo are resolved INDEPENDENTLY, on purpose (spec §4.0/§6.1):
//   - project_id comes from walking cwd's ancestors for a registered
//     root_path (ResolveProjectByCwd), falling back to a freshly computed
//     root (projectRootFor) and a new provisional EnsureProject.
//   - repo_id comes from gitid.CommonDir(cwd), which is correct even from
//     inside a linked worktree, REGARDLESS of which project directory that
//     worktree happens to physically sit inside (spec §6.1: "a worktree of
//     project A can physically live inside project B's tree").
//
// A cwd outside any git repo (gitid.CommonDir fails) is not an error: a
// repo-less project (notes-lab) is first-class, so repoID is simply nil.
func OnboardFromCwd(s *store.Store, cwd string) (projectID int64, repoID *int64, err error) {
	dev, ino, canonical, err := gitid.Identify(cwd)
	if err != nil {
		return 0, nil, fmt.Errorf("onboard: resolve cwd %q: %w", cwd, err)
	}

	gcd, gitErr := gitid.CommonDir(canonical)
	inRepo := gitErr == nil

	projectID, found, err := store.ResolveProjectByCwd(s, canonical)
	if err != nil {
		return 0, nil, fmt.Errorf("onboard: resolve project for %q: %w", canonical, err)
	}
	var splitFromProjectID int64
	if found && inRepo {
		project, projectErr := store.ProjectByID(s, projectID)
		if projectErr != nil {
			return 0, nil, fmt.Errorf("onboard: read project %d: %w", projectID, projectErr)
		}
		if shouldSplitBroadHomeProject(project.RootPath, canonical) {
			splitFromProjectID = projectID
			found = false
		}
	}
	if !found {
		root := projectRootFor(canonical)

		// root is derived from an already-canonicalized cwd, so re-stat-ing
		// it should not fail in practice -- but if it does (raced deletion,
		// permissions), fall back to cwd's own (dev,ino) rather than
		// failing the whole session onboard over a cosmetic root choice.
		rootDev, rootIno, rootCanonical := dev, ino, canonical
		if root != canonical {
			if d, i, c, e := gitid.Identify(root); e == nil {
				rootDev, rootIno, rootCanonical = d, i, c
			}
		}

		tag := filepath.Base(rootCanonical)
		name := tag
		if info := detect(rootCanonical); info["kind"] != "" {
			name = fmt.Sprintf("%s (%s)", tag, info["kind"])
		}

		projectID, err = store.EnsureProject(s, rootCanonical, rootDev, rootIno, tag, name)
		if err != nil {
			return 0, nil, fmt.Errorf("onboard: ensure project for %q: %w", rootCanonical, err)
		}
	}

	if !inRepo {
		return projectID, nil, nil
	}

	// repos.path is the MAIN repo's working directory (parent of its
	// git-common-dir), not cwd -- cwd can be a linked worktree, and
	// worktree paths are tracked separately (the worktrees table), keyed
	// on their own (dev,ino). The repo's identity/path must stay stable
	// regardless of which worktree a given session happens to be in.
	repoPath := filepath.Dir(gcd)
	rid, err := store.EnsureRepo(s, projectID, gcd, repoPath, filepath.Base(repoPath))
	if err != nil {
		return 0, nil, fmt.Errorf("onboard: ensure repo for %q: %w", gcd, err)
	}
	if splitFromProjectID != 0 {
		if err := store.MoveRepoProjectIfCurrent(s, rid, splitFromProjectID, projectID); err != nil {
			return 0, nil, fmt.Errorf("onboard: repair broad project assignment for %q: %w", gcd, err)
		}
	}
	return projectID, &rid, nil
}

// A project rooted at the owner's home is a useful fallback for genuine
// home-folder work, but it must not absorb every nested Git repository.
// More specific registered projects still win before this check.
func shouldSplitBroadHomeProject(registeredRoot, cwd string) bool {
	home, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		return false
	}
	return filepath.Clean(registeredRoot) == filepath.Clean(home) && filepath.Clean(cwd) != filepath.Clean(home)
}

// projectRootFor applies the owner's ~/Projects convention to pick a
// project's root directory from a cwd that isn't inside any registered
// project yet. Most of the owner's work lives directly under
// ~/Projects/<name>/... (notes-lab, warehouse-suite's sibling checkouts, etc), but
// "fewa-technologies" is itself an org directory holding MANY separate
// projects (warehouse-suite, commerce-platform, fewaflow-os, ...), so a path under it
// needs one extra path component to land on the actual project, not the
// org directory. Anything outside ~/Projects entirely (a scratch clone in
// /tmp, a dotfiles repo in $HOME, or -- practically -- every test in this
// package, since t.TempDir() is never under ~/Projects) falls back to cwd
// itself, per spec §6.3's documented "else cwd" case.
//
// This heuristic is intentionally simple and kept in exactly one place: it
// only has to be good enough that a provisional project's root is sane,
// never perfect -- the owner can always fix it up, and a wrong provisional
// root costs nothing (spec §6.3: provisional projects are excluded from
// `fw doctor` nagging until confirmed).
func projectRootFor(cwd string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		return cwd
	}
	projectsRoot := filepath.Join(home, "Projects")

	rel, err := filepath.Rel(projectsRoot, cwd)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return cwd // not under ~/Projects at all.
	}

	parts := strings.Split(rel, string(filepath.Separator))
	if parts[0] == "fewa-technologies" && len(parts) >= 2 {
		return filepath.Join(projectsRoot, parts[0], parts[1])
	}
	return filepath.Join(projectsRoot, parts[0])
}

// detect performs best-effort, MECHANICAL stack detection (spec §6.3) --
// file-existence checks only, never an LLM call. Used to enrich a newly
// auto-registered provisional project's name; a miss (empty map) is not an
// error -- notes-lab, for instance, has no build manifest at all.
func detect(rootPath string) map[string]string {
	info := map[string]string{}
	has := func(name string) bool {
		_, err := os.Stat(filepath.Join(rootPath, name))
		return err == nil
	}
	switch {
	case has("composer.json") && has("artisan"):
		info["kind"] = "laravel"
		info["test"] = "php artisan test"
	case has("pubspec.yaml"):
		info["kind"] = "flutter"
		info["test"] = "flutter test"
	case has("package.json"):
		info["kind"] = "node"
		if script, ok := packageJSONTestScript(filepath.Join(rootPath, "package.json")); ok {
			info["test"] = script
		}
	case has("go.mod"):
		info["kind"] = "go"
		info["test"] = "go test ./..."
	}
	return info
}

// packageJSONTestScript reads scripts.test out of package.json VERBATIM
// (spec §6.3) -- no interpretation of what it runs, just pass it through.
func packageJSONTestScript(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var pkg struct {
		Scripts map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &pkg); err != nil {
		return "", false
	}
	script, ok := pkg.Scripts["test"]
	return script, ok
}
