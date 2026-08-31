package store

import (
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
)

func TestMigrateSetsUserVersion(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	v, err := s.UserVersion()
	if err != nil {
		t.Fatal(err)
	}
	if v != SchemaVersion {
		t.Fatalf("user_version = %d, want %d", v, SchemaVersion)
	}
}

// The claim must be atomic: exactly one of N concurrent claimers wins.
// This is the single most important correctness property in the store.
func TestConcurrentClaimExactlyOneWinner(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// A project is a CONTAINER (root_dev,root_ino), not a repo -- seed one
	// first since tasks.project_id references projects(id).
	err = s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES(1,'t','/p',1,1,'t')`)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO tasks(id,project_id,title,status) VALUES(1,1,'x','unclaimed')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wins := make(chan string, 20)
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			sid := string(rune('a' + n))
			_ = s.Write(func(tx *sql.Tx) error {
				res, err := tx.Exec(`UPDATE tasks SET owner_sid=?, status='claimed', claim_seq=claim_seq+1
				                     WHERE id=1 AND owner_sid IS NULL AND status='unclaimed'`, sid)
				if err != nil {
					return err
				}
				if n, _ := res.RowsAffected(); n == 1 {
					wins <- sid
				}
				return nil
			})
		}(i)
	}
	wg.Wait()
	close(wins)
	if got := len(wins); got != 1 {
		t.Fatalf("claim winners = %d, want exactly 1", got)
	}
}

// The no-steal trigger must reject a direct owner->owner handoff.
func TestNoStealTrigger(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	err = s.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES(1,'t','/p',1,1,'t')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO tasks(id,project_id,title,status,owner_sid) VALUES(1,1,'x','claimed','aaa')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	err = s.Write(func(tx *sql.Tx) error {
		_, e := tx.Exec(`UPDATE tasks SET owner_sid='bbb' WHERE id=1`)
		return e
	})
	if err == nil {
		t.Fatal("expected the no-steal trigger to ABORT an owner->owner handoff")
	}
}
