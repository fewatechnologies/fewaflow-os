package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

func TestMigration004AddsLifecycleSchema(t *testing.T) {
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

	err = s.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES(1,'p','/p',1,1,'P')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO tasks(project_id,title,gear,risk_tier,status,source,deployed,tests_passed) VALUES(1,'t',2,'green','unclaimed','dashboard',1,1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO agents(task_id,sid,role,name) VALUES(1,'s1','implementer','impl-1')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO project_review_config(project_id,check_type,local_target,prod_target,emulator_cmd) VALUES(1,'browser','http://local','http://prod','')`)
		return err
	})
	if err != nil {
		t.Fatalf("insert against migration 004 schema: %v", err)
	}
}

func TestMigration005AddsAgentStepsSchema(t *testing.T) {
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

	err = s.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES(1,'p','/p',1,1,'P')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO tasks(project_id,title,gear,risk_tier,status,source) VALUES(1,'t',2,'green','unclaimed','dashboard')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO agents(task_id,sid,role,name,steps_json,steps_done,branch)
			VALUES(1,'s1','implementer','impl-1','["a","b"]',1,'feature/x')`)
		return err
	})
	if err != nil {
		t.Fatalf("insert against migration 005 schema: %v", err)
	}
}

func TestMigration006AddsOrgChartColumns(t *testing.T) {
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
		t.Fatalf("user_version=%d, want %d", v, SchemaVersion)
	}

	err = s.Read(func(db *sql.DB) error {
		if _, err := db.Exec(`SELECT complexity, restart_count, restart_window_start FROM agents LIMIT 0`); err != nil {
			return fmt.Errorf("agents columns: %w", err)
		}
		if _, err := db.Exec(`SELECT expected_output, review_round FROM tasks LIMIT 0`); err != nil {
			return fmt.Errorf("tasks columns: %w", err)
		}
		if _, err := db.Exec(`SELECT id, task_id, at, decision_kind, input_summary, output_summary, model_used FROM master_log LIMIT 0`); err != nil {
			return fmt.Errorf("master_log table: %w", err)
		}
		var mode string
		if err := db.QueryRow(`SELECT mode FROM gates WHERE name='supervisor-revive'`).Scan(&mode); err != nil {
			return fmt.Errorf("supervisor-revive gate row: %w", err)
		}
		if mode != "shadow" {
			t.Fatalf("supervisor-revive mode=%q, want shadow", mode)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMigration007AddsSupervisorExtensionColumns(t *testing.T) {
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
		t.Fatalf("user_version=%d, want %d", v, SchemaVersion)
	}

	err = s.Read(func(db *sql.DB) error {
		if _, err := db.Exec(`SELECT outcome FROM master_log LIMIT 0`); err != nil {
			return fmt.Errorf("master_log.outcome: %w", err)
		}
		if _, err := db.Exec(`SELECT last_stall_signature FROM agents LIMIT 0`); err != nil {
			return fmt.Errorf("agents.last_stall_signature: %w", err)
		}
		if _, err := db.Exec(`SELECT date, text, generated_at FROM briefings LIMIT 0`); err != nil {
			return fmt.Errorf("briefings table: %w", err)
		}
		var tripCount, tripped int
		if err := db.QueryRow(`SELECT trip_count, tripped FROM master_breaker WHERE id=1`).Scan(&tripCount, &tripped); err != nil {
			return fmt.Errorf("master_breaker singleton row: %w", err)
		}
		if tripCount != 0 || tripped != 0 {
			t.Fatalf("master_breaker initial state = (%d,%d), want (0,0)", tripCount, tripped)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMigration008AddsProviderNeutralAgentColumns(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	err = s.Read(func(db *sql.DB) error {
		if _, err := db.Exec(`SELECT provider, activity_source, last_activity, last_activity_at FROM agents LIMIT 0`); err != nil {
			return fmt.Errorf("provider-neutral agent columns: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMigration009AddsSessionProvider(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	err = s.Read(func(db *sql.DB) error {
		if _, err := db.Exec(`SELECT provider FROM sessions LIMIT 0`); err != nil {
			return fmt.Errorf("session provider column: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMigration010DoesNotGuessFromUserControlledTaskTitles(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	err = s.Write(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO projects(id,tag,root_path,root_dev,root_ino,name) VALUES(1,'p','/p',1,1,'P')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO tasks(id,project_id,title,status,source,owner_sid) VALUES
			(1,1,'Here is the last 24h of task activity: generated','orphaned','chat:brief','brief'),
			(2,1,'Real user work','in_progress','chat:real','real')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO agents(task_id,sid,role,state) VALUES(1,'brief','primary','running'),(2,'real','primary','running')`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	// Replay v10 against current data. The migration must never infer that a
	// user task is internal solely from its title or chat source.
	if err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(migration010)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var fakeTask, fakeAgent, realTask, realAgent string
	if err := s.Read(func(db *sql.DB) error {
		if err := db.QueryRow(`SELECT t.status,a.state FROM tasks t JOIN agents a ON a.task_id=t.id WHERE t.id=1`).Scan(&fakeTask, &fakeAgent); err != nil {
			return err
		}
		return db.QueryRow(`SELECT t.status,a.state FROM tasks t JOIN agents a ON a.task_id=t.id WHERE t.id=2`).Scan(&realTask, &realAgent)
	}); err != nil {
		t.Fatal(err)
	}
	if fakeTask != "orphaned" || fakeAgent != "running" {
		t.Fatalf("matching-title task=%q agent=%q, want untouched", fakeTask, fakeAgent)
	}
	if realTask != "in_progress" || realAgent != "running" {
		t.Fatalf("real task=%q agent=%q, want untouched", realTask, realAgent)
	}
}
