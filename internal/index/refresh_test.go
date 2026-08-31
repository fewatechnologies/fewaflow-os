package index

import (
	"testing"
)

// Incremental by git blob SHA: a typical commit changes 5 files -> 5
// re-parses. This is the whole ballgame (spec §6.2) -- an unchanged file's
// blob SHA is identical across commits (git content-addresses blobs), so
// Refresh must skip re-parsing it entirely.
func TestRefreshReparsesOnlyChangedBlobs(t *testing.T) {
	s := openTestStore(t)
	repo := initGitRepo(t)
	repoID := seedRepo(t, s, repo)

	writeAndCommit(t, repo, "a.go", "package main\nfunc A() {}\n")
	writeAndCommit(t, repo, "b.go", "package main\nfunc B() {}\n")
	writeAndCommit(t, repo, "c.go", "package main\nfunc C() {}\n")

	stats, err := Refresh(s, repoID, repo)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Tracked != 3 || stats.Parsed != 3 {
		t.Fatalf("first Refresh = %+v, want Tracked=3 Parsed=3 (cold cache)", stats)
	}

	// Change ONLY b.go's content -- its blob SHA changes; a.go and c.go's
	// content, and therefore their blob SHAs, do not.
	writeAndCommit(t, repo, "b.go", "package main\nfunc B() { /* changed */ }\n")

	stats, err = Refresh(s, repoID, repo)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Tracked != 3 {
		t.Fatalf("second Refresh Tracked = %d, want 3", stats.Tracked)
	}
	if stats.Parsed != 1 {
		t.Fatalf("second Refresh Parsed = %d, want exactly 1 (only b.go changed)", stats.Parsed)
	}

	// A third, no-op pass over an unchanged tree must re-parse nothing.
	stats, err = Refresh(s, repoID, repo)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Parsed != 0 {
		t.Fatalf("no-op Refresh Parsed = %d, want 0", stats.Parsed)
	}
}

// A file that is deleted (and the deletion committed) must be removed from
// repo_map, not left behind as a stale entry pointing at nothing.
func TestRefreshRemovesFilesNoLongerTracked(t *testing.T) {
	s := openTestStore(t)
	repo := initGitRepo(t)
	repoID := seedRepo(t, s, repo)

	writeAndCommit(t, repo, "keep.go", "package main\nfunc Keep() {}\n")
	writeAndCommit(t, repo, "gone.go", "package main\nfunc Gone() {}\n")
	if _, err := Refresh(s, repoID, repo); err != nil {
		t.Fatal(err)
	}
	if n := repoMapRowCount(t, s, repoID); n != 2 {
		t.Fatalf("rows after first Refresh = %d, want 2", n)
	}

	gitRun(t, repo, "rm", "-q", "gone.go")
	gitRun(t, repo, "commit", "-q", "-m", "remove gone.go")

	stats, err := Refresh(s, repoID, repo)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Removed != 1 {
		t.Fatalf("Removed = %d, want 1", stats.Removed)
	}
	if n := repoMapRowCount(t, s, repoID); n != 1 {
		t.Fatalf("rows after removal = %d, want 1", n)
	}
	m, err := GetMap(s, repoID)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "keep.go" {
		t.Fatalf("map after removal = %+v, want only keep.go", m.Files)
	}
}

// Refresh is driven by gitid.TrackedBlobs (`git ls-files -s`), never
// `git status` (measured 618ms on a large repo -- never on a hot path,
// spec §6.2). An UNTRACKED file must never appear in the map: `git status`
// would surface it, `git ls-files -s` does not.
func TestRefreshNeverIndexesUntrackedFiles(t *testing.T) {
	s := openTestStore(t)
	repo := initGitRepo(t)
	repoID := seedRepo(t, s, repo)

	writeAndCommit(t, repo, "tracked.go", "package main\nfunc Tracked() {}\n")
	if err := writeUntracked(repo, "untracked.go", "package main\nfunc Untracked() {}\n"); err != nil {
		t.Fatal(err)
	}

	stats, err := Refresh(s, repoID, repo)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Tracked != 1 {
		t.Fatalf("Tracked = %d, want 1 (the untracked file must not count)", stats.Tracked)
	}
	m, err := GetMap(s, repoID)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range m.Files {
		if f.Path == "untracked.go" {
			t.Fatal("an untracked file leaked into the repo map")
		}
	}
}

// A file that Refresh cannot read off disk (deleted from the working tree
// without `git rm`, so it is still tracked in git's index and still shows
// up in TrackedBlobs) must not abort the whole pass -- it degrades to an
// empty symbol set for that one file, and every OTHER file is still
// indexed normally.
func TestRefreshToleratesAnUnreadableFile(t *testing.T) {
	s := openTestStore(t)
	repo := initGitRepo(t)
	repoID := seedRepo(t, s, repo)
	writeAndCommit(t, repo, "ok.go", "package main\nfunc OK() {}\n")
	writeAndCommit(t, repo, "vanishing.go", "package main\nfunc Vanishing() {}\n")

	if err := removeFromDiskOnly(repo, "vanishing.go"); err != nil {
		t.Fatal(err)
	}

	stats, err := Refresh(s, repoID, repo)
	if err != nil {
		t.Fatalf("Refresh must tolerate an unreadable tracked file, got error: %v", err)
	}
	if stats.Tracked != 2 {
		t.Fatalf("Tracked = %d, want 2 (git's index still lists both)", stats.Tracked)
	}
	if stats.Parsed != 2 {
		t.Fatalf("Parsed = %d, want 2 -- the missing file degrades to empty symbols, it doesn't abort the pass", stats.Parsed)
	}

	m, err := GetMap(s, repoID)
	if err != nil {
		t.Fatal(err)
	}
	var okSymbols, vanishingSymbols string
	for _, f := range m.Files {
		switch f.Path {
		case "ok.go":
			okSymbols = f.SymbolsJSON
		case "vanishing.go":
			vanishingSymbols = f.SymbolsJSON
		}
	}
	if okSymbols == "[]" || okSymbols == "" {
		t.Fatal("the readable file's symbols were lost alongside the unreadable one")
	}
	if vanishingSymbols != "[]" {
		t.Fatalf("unreadable file's symbols = %q, want \"[]\"", vanishingSymbols)
	}
}
