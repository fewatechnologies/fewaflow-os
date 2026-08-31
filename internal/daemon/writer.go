package daemon

import (
	"database/sql"
	"sync/atomic"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

const (
	// eventQueueCap bounds Enqueue's channel. On overflow we DROP -- an event
	// row is worth strictly less than a stalled caller (an agent, a gate, an
	// HTTP handler).
	eventQueueCap = 4096
	// maxBatchSize is the most events committed in a single store.Write txn.
	maxBatchSize = 100
	// flushInterval collapses up to ~300 txn/s of arrival into ~20 txn/s of
	// commit.
	flushInterval = 50 * time.Millisecond
	// maxEventTextBytes hard-caps events.text. Unbounded tool payloads would
	// reach ~88 GB over 3 years on a disk that is already 90% full.
	maxEventTextBytes = 2048
)

// Event is one row destined for the events table.
type Event struct {
	ProjectID *int64
	TaskID    *int64
	SID       string
	Kind      string
	Text      string
}

// Writer is the SINGLE goroutine that ever calls store.Write for the events
// table -- the daemon is the only DB writer, and within the daemon this is
// the only path that writes events. Enqueue is non-blocking; the run loop
// batches up to maxBatchSize rows per transaction on a flushInterval timer.
type Writer struct {
	store   *store.Store
	events  chan Event
	flushCh chan chan struct{}
	stop    chan struct{}
	done    chan struct{}
	dropped atomic.Uint64

	// onFlush, if set, fires once per event immediately after a successful
	// commit -- the daemon wires this to broadcastEvent so the dashboard's
	// narration rail only ever sees events that actually landed in the DB.
	onFlush func(Event)
}

// NewWriter starts the writer goroutine immediately.
func NewWriter(s *store.Store) *Writer {
	w := &Writer{
		store:   s,
		events:  make(chan Event, eventQueueCap),
		flushCh: make(chan chan struct{}),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	go w.run()
	return w
}

// Enqueue is NON-BLOCKING: on a full queue the event is dropped and the
// dropped counter increments, rather than stalling the caller.
func (w *Writer) Enqueue(e Event) {
	select {
	case w.events <- e:
	default:
		w.dropped.Add(1)
	}
}

// Dropped returns the number of events dropped so far due to a full queue.
func (w *Writer) Dropped() uint64 { return w.dropped.Load() }

// Flush blocks until every event enqueued strictly before this call has been
// committed (or has failed and been discarded by store.Write's own retry
// exhaustion). Used by tests and by graceful shutdown.
func (w *Writer) Flush() {
	ack := make(chan struct{})
	w.flushCh <- ack
	<-ack
}

// Stop flushes and stops the writer goroutine. Safe to call once.
func (w *Writer) Stop() {
	close(w.stop)
	<-w.done
}

func (w *Writer) run() {
	defer close(w.done)
	ticker := time.NewTicker(flushInterval)
	defer ticker.Stop()

	var batch []Event
	commitIfAny := func() {
		if len(batch) == 0 {
			return
		}
		w.commit(batch)
		batch = batch[:0]
	}
	// drainNonBlocking pulls everything currently queued without waiting --
	// used before a flush/stop/timer commit so we don't leave events sitting
	// in the channel just because they arrived a moment late.
	drainNonBlocking := func() {
		for {
			select {
			case e := <-w.events:
				batch = append(batch, e)
				if len(batch) >= maxBatchSize {
					commitIfAny()
				}
			default:
				return
			}
		}
	}

	for {
		select {
		case e := <-w.events:
			batch = append(batch, e)
			if len(batch) >= maxBatchSize {
				commitIfAny()
			}
		case <-ticker.C:
			drainNonBlocking()
			commitIfAny()
		case ack := <-w.flushCh:
			drainNonBlocking()
			commitIfAny()
			close(ack)
		case <-w.stop:
			drainNonBlocking()
			commitIfAny()
			return
		}
	}
}

func (w *Writer) commit(batch []Event) {
	// Best-effort: store.Write already retries BUSY internally. An error here
	// (e.g. retries exhausted) drops this batch rather than blocking the
	// writer loop or crashing the daemon -- events are diagnostic, not truth.
	// onFlush only fires when the batch actually committed -- broadcasting an
	// event that was never persisted would mislead a live dashboard.
	err := w.store.Write(func(tx *sql.Tx) error {
		stmt, err := tx.Prepare(`INSERT INTO events(project_id, task_id, sid, kind, text) VALUES(?,?,?,?,?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, e := range batch {
			if _, err := stmt.Exec(nullableInt64(e.ProjectID), nullableInt64(e.TaskID), e.SID, e.Kind, truncateText(e.Text)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || w.onFlush == nil {
		return
	}
	for _, e := range batch {
		w.onFlush(e)
	}
}

// nullableInt64 converts a possibly-nil *int64 into a value database/sql can
// bind directly, explicitly, rather than relying on driver-specific pointer
// handling.
func nullableInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// truncateText hard-caps Text at maxEventTextBytes. This is a byte-length
// cut, not rune-aware -- acceptable for a diagnostic/log column where the
// worst case is a split multi-byte rune at the tail, and simplicity here
// matters more than perfect UTF-8 hygiene on an already-truncated string.
func truncateText(s string) string {
	if len(s) <= maxEventTextBytes {
		return s
	}
	return s[:maxEventTextBytes]
}
