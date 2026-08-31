package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestBumpMasterBreakerWindowAndTrip(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for i, wantTripped := range []bool{false, false, true} {
		tripped, err := s.BumpMasterBreaker("error")
		if err != nil {
			t.Fatal(err)
		}
		if tripped != wantTripped {
			t.Fatalf("bump %d: tripped=%v, want %v", i, tripped, wantTripped)
		}
	}

	stillTripped, err := s.MasterBreakerTripped()
	if err != nil {
		t.Fatal(err)
	}
	if !stillTripped {
		t.Fatal("expected breaker to remain tripped")
	}

	if err := s.ResetMasterBreaker(); err != nil {
		t.Fatal(err)
	}
	afterReset, err := s.MasterBreakerTripped()
	if err != nil {
		t.Fatal(err)
	}
	if afterReset {
		t.Fatal("expected breaker to be clear after ResetMasterBreaker")
	}
}

func TestBumpMasterBreakerOkOutcomeDoesNotBump(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	tripped, err := s.BumpMasterBreaker("ok")
	if err != nil {
		t.Fatal(err)
	}
	if tripped {
		t.Fatal("an 'ok' outcome must never bump the breaker")
	}
}

// TestBumpMasterBreakerStaysTrippedAcrossWindowExpiry guards against a bug
// where a bump landing in a fresh window (after the old window "expired")
// could silently clear an already-tripped breaker: the expired branch
// resets trip_count to 1 without touching tripped, and a SUBSEQUENT bump
// in that fresh window (count=2, still below threshold=3) would then
// overwrite tripped=1 with trip=0 -- un-tripping a breaker that was never
// reset. Only ResetMasterBreaker may ever clear tripped state.
func TestBumpMasterBreakerStaysTrippedAcrossWindowExpiry(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	for i := 0; i < MasterBreakerTripThreshold; i++ {
		if _, err := s.BumpMasterBreaker("error"); err != nil {
			t.Fatal(err)
		}
	}
	tripped, err := s.MasterBreakerTripped()
	if err != nil {
		t.Fatal(err)
	}
	if !tripped {
		t.Fatal("expected breaker to be tripped after 3 bumps")
	}

	// Backdate window_start to simulate the window having expired, WITHOUT
	// touching tripped -- same technique as agents_test.go's
	// TestBumpRestartCountWindowExpiry.
	err = s.Write(func(tx *sql.Tx) error {
		_, e := tx.Exec(`UPDATE master_breaker SET window_start=window_start-700 WHERE id=1`)
		return e
	})
	if err != nil {
		t.Fatal(err)
	}

	// First post-expiry bump: takes the expired branch, resets trip_count
	// to 1. tripped must still be true.
	if _, err := s.BumpMasterBreaker("error"); err != nil {
		t.Fatal(err)
	}
	tripped, err = s.MasterBreakerTripped()
	if err != nil {
		t.Fatal(err)
	}
	if !tripped {
		t.Fatal("breaker must remain tripped after the first post-expiry bump")
	}

	// Second post-expiry bump: takes the non-expired branch with count=2,
	// below threshold=3 -- this is exactly the case that used to silently
	// write tripped=0.
	if _, err := s.BumpMasterBreaker("error"); err != nil {
		t.Fatal(err)
	}
	tripped, err = s.MasterBreakerTripped()
	if err != nil {
		t.Fatal(err)
	}
	if !tripped {
		t.Fatal("breaker must remain tripped after the second post-expiry bump -- only ResetMasterBreaker may clear it")
	}
}
