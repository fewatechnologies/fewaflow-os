package daemon

import (
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// POST /api/task/{id}/archive removes an unstarted backlog item from the
// active board. The task record remains available in the archive.
func (d *daemon) handleArchiveBacklogTask(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "bad task id", http.StatusBadRequest)
		return
	}
	if err := d.store.ArchiveBacklogTask(id); err != nil {
		if errors.Is(err, store.ErrInvalidTransition) {
			http.Error(w, "only an unstarted backlog task can be archived", http.StatusBadRequest)
			return
		}
		log.Printf("api/task/%d/archive: %v", id, err)
		http.Error(w, "archive failed", http.StatusInternalServerError)
		return
	}
	d.writer.Enqueue(Event{Kind: "task.archived", TaskID: &id})
	w.WriteHeader(http.StatusOK)
}

// POST /api/task/{id}/restore returns an archived backlog task to Backlog or
// a cleared finished task to Done.
func (d *daemon) handleRestoreArchivedTask(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "bad task id", http.StatusBadRequest)
		return
	}
	if err := d.store.RestoreArchivedTask(id); err != nil {
		if errors.Is(err, store.ErrInvalidTransition) {
			http.Error(w, "only an archived or cleared task can be restored", http.StatusBadRequest)
			return
		}
		log.Printf("api/task/%d/restore: %v", id, err)
		http.Error(w, "restore failed", http.StatusInternalServerError)
		return
	}
	d.writer.Enqueue(Event{Kind: "task.restored", TaskID: &id})
	w.WriteHeader(http.StatusOK)
}

// POST /api/task/{id}/clear removes a finished item from the Done column. It
// is recoverable from Task archive; no task history is deleted.
func (d *daemon) handleClearDoneTask(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad task id", http.StatusBadRequest)
		return
	}
	if err := d.store.ClearDoneTask(id); err != nil {
		if errors.Is(err, store.ErrInvalidTransition) {
			http.Error(w, "only a finished task can be cleared", http.StatusBadRequest)
			return
		}
		log.Printf("api/task/%d/clear: %v", id, err)
		http.Error(w, "clear failed", http.StatusInternalServerError)
		return
	}
	d.writer.Enqueue(Event{Kind: "task.cleared", TaskID: &id})
	w.WriteHeader(http.StatusOK)
}
