package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func allowLowDiskForPreflightTest(t *testing.T) {
	t.Helper()
	original := diskFreeBytes
	diskFreeBytes = func(string) (uint64, error) { return minFreeDiskBytes + 1, nil }
	t.Cleanup(func() { diskFreeBytes = original })
}

// A port conflict must FAIL LOUDLY at preflight. If it doesn't,
// Restart=always burns its 5 restarts and systemd leaves the unit `failed`
// and SILENT -- the worst outcome for a service whose promise is that you
// never think about it (spec §10).
func TestPreflightFailsOnPortConflict(t *testing.T) {
	allowLowDiskForPreflightTest(t)
	ln := mustListen(t, "127.0.0.1:0")
	defer ln.Close()
	err := Preflight(Config{Addr: ln.Addr().String(), DBPath: filepath.Join(t.TempDir(), "t.db")})
	if err == nil {
		t.Fatal("preflight must fail when the port is already bound")
	}
	if !errors.Is(err, ErrAddrInUse) {
		t.Fatalf("got %v, want ErrAddrInUse", err)
	}
}

// A DB file that does not exist yet is a fresh DB, not corruption --
// store.Open will create and migrate it normally.
func TestPreflightPassesOnFreshDB(t *testing.T) {
	allowLowDiskForPreflightTest(t)
	ln := mustListen(t, "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close() // free the port again so Preflight's own bind can succeed

	err := Preflight(Config{Addr: addr, DBPath: filepath.Join(t.TempDir(), "does-not-exist.db")})
	if err != nil {
		t.Fatalf("preflight on a nonexistent DB must not fail: %v", err)
	}
}

// Preflight must NEVER panic on a corrupt DB -- it returns the ErrCorruptDB
// sentinel so serve can start in read-only degraded mode.
func TestPreflightDetectsCorruptDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "corrupt.db")
	if err := os.WriteFile(dbPath, []byte("this is not a sqlite database"), 0o644); err != nil {
		t.Fatal(err)
	}
	ln := mustListen(t, "127.0.0.1:0")
	addr := ln.Addr().String()
	ln.Close()

	err := Preflight(Config{Addr: addr, DBPath: dbPath})
	if !errors.Is(err, ErrCorruptDB) {
		t.Fatalf("preflight on a corrupt DB: got %v, want ErrCorruptDB", err)
	}
}
