// internal/daemon/master_review_api.go
package daemon

import (
	"log"
	"net/http"
	"strconv"

	"github.com/fewatechnologies/fewaflow-os/internal/master"
)

// POST /api/task/{id}/master-review -- kicks off master.Review for a task
// that's already in_review. Runs synchronously: unlike auto_review.go's
// browser/emulator checks (which can take as long as a real HTTP round trip
// or an emulator boot), master.Review's LLM call is bounded the same way
// every other internal/llm caller's is, so there's no need to
// accept-and-return-immediately here. If that assumption stops holding once
// this is exercised against real load, move this to a goroutine matching
// runAutoReview's pattern exactly -- the handler's request/response shape
// does not need to change either way.
func (d *daemon) handleMasterReview(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "bad task id", http.StatusBadRequest)
		return
	}
	pass, err := master.Review(d.store, id)
	if err != nil {
		log.Printf("api/task/%d/master-review: %v", id, err)
		http.Error(w, "master review failed: "+err.Error(), http.StatusInternalServerError)
		return
	}
	kind := "task.done"
	if !pass {
		kind = "task.rework"
	}
	d.writer.Enqueue(Event{Kind: kind, TaskID: &id})
	w.WriteHeader(http.StatusAccepted)
}
