package main

import (
	"fmt"
	"os"

	"github.com/fewatechnologies/fewaflow-os/internal/gitid"
	"github.com/fewatechnologies/fewaflow-os/internal/index"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
	"github.com/fewatechnologies/fewaflow-os/internal/worktree"
)

// fwIndex refreshes and reports the repo map for the current repo. The daemon
// pre-warms this continuously; this is for manual inspection.
func fwIndex() int {
	cwd, _ := os.Getwd()
	s, err := openStore()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw index: %v\n", err)
		return 1
	}
	defer s.Close()
	pid, ok, err := store.ResolveProjectByCwd(s, cwd)
	if err != nil || !ok {
		fmt.Fprintf(os.Stderr, "fw index: no registered project for %s\n", cwd)
		return 1
	}
	gcd, err := gitid.CommonDir(cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw index: not in a git repo: %v\n", err)
		return 1
	}
	repoID, err := store.EnsureRepo(s, pid, gcd, cwd, "") // idempotent — returns existing id
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw index: %v\n", err)
		return 1
	}
	st, err := index.Refresh(s, repoID, cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw index: %v\n", err)
		return 1
	}
	fmt.Printf("indexed: %d tracked, %d parsed, %d removed\n", st.Tracked, st.Parsed, st.Removed)
	return 0
}

// openStore opens the real DB for a one-shot CLI command.
func openStore() (*store.Store, error) { return store.Open(dbPath()) }

// fwWorktreeAdd creates a tracked worktree: the row lands before the tree, so a
// crash between the two leaves a reconcilable row, never an invisible tree.
func fwWorktreeAdd(path, branch string) int {
	cwd, _ := os.Getwd()
	repo, err := gitid.CommonDir(cwd)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw worktree: not inside a git repo (%s): %v\n", cwd, err)
		return 1
	}
	s, err := openStore()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw worktree: open store: %v\n", err)
		return 1
	}
	defer s.Close()

	// Resolve the project that owns this repo, so the worktree row is attributed.
	pid, ok, err := store.ResolveProjectByCwd(s, cwd)
	if err != nil || !ok {
		fmt.Fprintf(os.Stderr, "fw worktree: no registered project for %s — run a session here first\n", cwd)
		return 1
	}
	row, err := worktree.Add(s, pid, nil, "", repo, path, branch)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw worktree add: %v\n", err)
		return 1
	}
	fmt.Printf("worktree ready: %s  (branch %s, state %s)\n", row.Path, branch, row.State)
	return 0
}

func fwWorktreeList(repoDir string) int {
	s, err := openStore()
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw worktree: open store: %v\n", err)
		return 1
	}
	defer s.Close()
	rep, err := worktree.Reconcile(s, 0, repoDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fw worktree list: %v\n", err)
		return 1
	}
	fmt.Printf("worktrees for %s: %+v\n", repoDir, rep)
	return 0
}
