package daemon

import (
	"database/sql"
	"sync"
	"testing"
)

// events.text is hard-capped at 2KB. Unbounded tool payloads would reach
// ~88GB over 3 years on a disk that is already 90% full (spec §10, §11).
func TestWriterTruncatesEventText(t *testing.T) {
	d := newTestDaemon(t)
	d.writer.Enqueue(Event{Kind: "test", Text: string(make([]byte, 8192))})
	d.writer.Flush()

	var n int
	err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT length(text) FROM events WHERE kind='test'`).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n > 2048 {
		t.Fatalf("events.text = %d bytes, want <= 2048", n)
	}
}

// A short Text must survive untouched -- truncation is a cap, not a
// mangling of every row.
func TestWriterPassesShortTextThrough(t *testing.T) {
	d := newTestDaemon(t)
	d.writer.Enqueue(Event{Kind: "short", Text: "git status"})
	d.writer.Flush()

	var text string
	err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT text FROM events WHERE kind='short'`).Scan(&text)
	})
	if err != nil {
		t.Fatal(err)
	}
	if text != "git status" {
		t.Fatalf("text = %q, want %q", text, "git status")
	}
}

// Batching: more than one Enqueue before Flush must land as more than one
// row, not be collapsed or dropped by the batching itself.
func TestWriterBatchesMultipleEvents(t *testing.T) {
	d := newTestDaemon(t)
	for i := 0; i < 5; i++ {
		d.writer.Enqueue(Event{Kind: "batch"})
	}
	d.writer.Flush()

	var n int
	err := d.store.Read(func(db *sql.DB) error {
		return db.QueryRow(`SELECT count(*) FROM events WHERE kind='batch'`).Scan(&n)
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("events rows for batch = %d, want 5", n)
	}
}

// onFlush is the narration rail's feed: it must fire once per successfully
// committed event, carrying the same Event that was written.
func TestWriterCallsOnFlushForEachEvent(t *testing.T) {
	d := newTestDaemon(t)

	var mu sync.Mutex
	var got []Event
	d.writer.onFlush = func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, e)
	}

	d.writer.Enqueue(Event{SID: "sid-1", Kind: "tool_use", Text: "editing file"})
	d.writer.Flush()

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("onFlush calls=%d, want 1", len(got))
	}
	if got[0].SID != "sid-1" || got[0].Kind != "tool_use" {
		t.Fatalf("got=%+v", got[0])
	}
}
