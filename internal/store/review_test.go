package store

import (
	"database/sql"
	"testing"
)

func TestGetReviewConfigMissingReturnsNotOk(t *testing.T) {
	s, p := newStoreWithProject(t)
	_, ok, err := s.GetReviewConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected ok=false when no config row exists")
	}
}

func TestGetReviewConfigReturnsStoredValues(t *testing.T) {
	s, p := newStoreWithProject(t)
	err := s.Write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO project_review_config(project_id,check_type,local_target,prod_target)
			VALUES(?,'browser','http://local:3000','https://prod.example.com')`, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	cfg, ok, err := s.GetReviewConfig(p)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected ok=true")
	}
	if cfg.CheckType != "browser" || cfg.LocalTarget != "http://local:3000" || cfg.ProdTarget != "https://prod.example.com" {
		t.Fatalf("got %+v", cfg)
	}
}

func TestTaskProjectReturnsProjectAndDeployed(t *testing.T) {
	s, p := newStoreWithProject(t)
	taskID, err := s.CreateTask(NewTask{ProjectID: p, Title: "t", Gear: 2, RiskTier: "green", Source: "dashboard"})
	if err != nil {
		t.Fatal(err)
	}
	gotP, deployed, err := s.TaskProject(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if gotP != p || deployed {
		t.Fatalf("got project=%d deployed=%v, want project=%d deployed=false", gotP, deployed, p)
	}
}
