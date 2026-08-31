package index

import (
	"testing"
	"time"
)

// The whole point of splitting GetMap from Refresh (spec §6.2): a cold
// cache must be served INSTANTLY, marked stale -- never built inline. A
// 3,378-file repo is a 3-15s tree-sitter-class job; that is the entire
// /fw-start budget, spent before a task is even claimed.
func TestGetMapNeverBuildsSynchronously(t *testing.T) {
	s := openTestStore(t)
	repoID := seedRepo(t, s, "/repo/.git")

	start := time.Now()
	m, err := GetMap(s, repoID)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("GetMap took %v -- it must never build inline", d)
	}
	if !m.Stale {
		t.Fatal("a cold map (zero indexed files) must be returned marked Stale")
	}
	if len(m.Files) != 0 {
		t.Fatalf("cold map has %d files, want 0", len(m.Files))
	}
}

// Once Refresh has populated repo_map, GetMap must serve it (not stale)
// and remain a fast, pure DB read.
func TestGetMapServesAWarmCache(t *testing.T) {
	s := openTestStore(t)
	repo := initGitRepo(t)
	repoID := seedRepo(t, s, repo)
	writeAndCommit(t, repo, "main.go", "package main\n\nfunc main() {}\n")

	if _, err := Refresh(s, repoID, repo); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	m, err := GetMap(s, repoID)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Fatalf("GetMap took %v on a warm cache", d)
	}
	if m.Stale {
		t.Fatal("a map with indexed files must not be reported Stale")
	}
	if len(m.Files) != 1 || m.Files[0].Path != "main.go" {
		t.Fatalf("Files = %+v, want [main.go]", m.Files)
	}
}

// A repo_map row's PRIMARY KEY is (repo_id, file_path) -- GetMap must
// never leak another repo's files into this one's map.
func TestGetMapIsScopedToItsRepo(t *testing.T) {
	s := openTestStore(t)
	repoA := seedRepo(t, s, "/a/.git")
	repoB := seedRepo(t, s, "/b/.git")

	if err := upsertFile(s, repoA, "a.go", "sha-a", "[]"); err != nil {
		t.Fatal(err)
	}
	if err := upsertFile(s, repoB, "b.go", "sha-b", "[]"); err != nil {
		t.Fatal(err)
	}

	m, err := GetMap(s, repoA)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "a.go" {
		t.Fatalf("GetMap(repoA) = %+v, want only a.go", m.Files)
	}
}
