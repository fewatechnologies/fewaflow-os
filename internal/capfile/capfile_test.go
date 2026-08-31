package capfile

import (
	"errors"
	"os"
	"testing"
	"time"
)

func TestWriteReadRoundTrip(t *testing.T) {
	SetRoot(t.TempDir())
	repo := int64(3)
	task := int64(412)
	in := Capability{
		SID: "s-abc", ProjectID: 7, RepoID: &repo, TaskID: &task,
		Branch: "fw/412/x", Worktree: "/w/x", ClaimSeq: 3,
		DeployLocks: []string{}, ExpiresAt: time.Now().Add(TTL),
	}
	if err := Write(in); err != nil {
		t.Fatal(err)
	}
	got, err := Read("s-abc")
	if err != nil {
		t.Fatal(err)
	}
	if got.ProjectID != 7 || got.Branch != "fw/412/x" || got.ClaimSeq != 3 || *got.RepoID != 3 {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestExpiredLeaseRejected(t *testing.T) {
	SetRoot(t.TempDir())
	if err := Write(Capability{SID: "s-old", ExpiresAt: time.Now().Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	_, err := Read("s-old")
	if !errors.Is(err, ErrExpired) {
		t.Fatalf("an expired lease must be rejected, got %v", err)
	}
}

func TestMissingIsNotExist(t *testing.T) {
	SetRoot(t.TempDir())
	_, err := Read("nope")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing capability should be os.ErrNotExist, got %v", err)
	}
}

// A reader must never observe a half-written file. Write goes through a temp +
// rename, so even under contention the target is always a complete object.
func TestConcurrentWriteReadNeverPartial(t *testing.T) {
	SetRoot(t.TempDir())
	done := make(chan struct{})
	go func() {
		for i := 0; i < 200; i++ {
			_ = Write(Capability{SID: "s-x", ProjectID: int64(i), ExpiresAt: time.Now().Add(TTL)})
		}
		close(done)
	}()
	for {
		select {
		case <-done:
			return
		default:
			if c, err := Read("s-x"); err == nil {
				_ = c // a successful read must be a complete, parseable object
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("reader saw a corrupt/partial file: %v", err)
			}
		}
	}
}
