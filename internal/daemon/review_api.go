package daemon

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// POST /api/task/{id}/submit-review — in_progress|rework -> in_review. Body:
// {tests_passed, notes}. tests_passed is NOT a gate (see Store.SubmitReview
// doc) — it drives a warning badge on the dashboard for the human reviewer.
func (d *daemon) handleSubmitReview(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "bad task id", http.StatusBadRequest)
		return
	}
	var req struct {
		TestsPassed bool   `json:"tests_passed"`
		Notes       string `json:"notes"`
	}
	if jerr := json.NewDecoder(r.Body).Decode(&req); jerr != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := d.store.SubmitReview(id, req.TestsPassed); err != nil {
		if errors.Is(err, store.ErrInvalidTransition) {
			http.Error(w, "task is not in_progress or rework", http.StatusBadRequest)
			return
		}
		log.Printf("api/task/%d/submit-review: %v", id, err)
		http.Error(w, "submit-review failed", http.StatusInternalServerError)
		return
	}
	d.writer.Enqueue(Event{Kind: "task.in_review", TaskID: &id})
	w.WriteHeader(http.StatusOK)
}

// POST /api/task/{id}/verdict — the single choke point into done/rework.
// Body: {result: "pass"|"fail", reason, reviewer}. Called by the dashboard's
// Passed/Feedback buttons (reviewer:"owner") and by the Auto Review job
// (reviewer:"auto").
func (d *daemon) handleVerdict(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "bad task id", http.StatusBadRequest)
		return
	}
	var req struct {
		Result   string `json:"result"`
		Reason   string `json:"reason"`
		Reviewer string `json:"reviewer"`
	}
	if jerr := json.NewDecoder(r.Body).Decode(&req); jerr != nil || (req.Result != "pass" && req.Result != "fail") {
		http.Error(w, `result must be "pass" or "fail"`, http.StatusBadRequest)
		return
	}
	if err := d.applyVerdict(id, req.Result, req.Reason, req.Reviewer); err != nil {
		if errors.Is(err, store.ErrInvalidTransition) {
			http.Error(w, "task is not in_review", http.StatusBadRequest)
			return
		}
		log.Printf("api/task/%d/verdict: %v", id, err)
		http.Error(w, "verdict failed", http.StatusInternalServerError)
		return
	}
	if req.Result == "fail" && req.Reviewer == "owner" {
		d.queueOwnerFeedback(id, req.Reason)
	}
	w.WriteHeader(http.StatusOK)
}

// applyVerdict keeps every owner/automatic review path on Store.Verdict, the
// single lifecycle choke point, and emits the same event regardless of whether
// the verdict came from the dashboard or a tracked terminal prompt.
func (d *daemon) applyVerdict(id int64, result, reason, reviewer string) error {
	if err := d.store.Verdict(id, result, reason, reviewer); err != nil {
		return err
	}
	kind := "task.done"
	if result == "fail" {
		kind = "task.rework"
	}
	d.writer.Enqueue(Event{Kind: kind, TaskID: &id})
	return nil
}
