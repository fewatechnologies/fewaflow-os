// Package daemon implements `fw serve`: the single SQLite writer, the
// tri-state session reaper, the capability-file refresher, and the HTTP
// surface hooks talk to. See docs/superpowers/specs/2026-07-14-fewaflow-os-design.md
// §3 (layers), §5.2 (capability file), §5.4 (liveness), §10 (ops).
package daemon

import (
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"

	_ "modernc.org/sqlite"
)

// ErrCorruptDB is returned by Preflight when the database file EXISTS but
// fails PRAGMA quick_check. It is a sentinel (checked with errors.Is) so
// serve.go can distinguish "corrupt" from any other preflight failure and
// start in read-only degraded mode instead of crashing. Never panic on a
// corrupt DB -- fail visible, never fail dead (spec §10).
var ErrCorruptDB = errors.New("database failed quick_check: corrupt")

// ErrLowDisk is returned when free disk on the DB's directory is at or below
// the minimum required. The disk is at 90% full in production; refuse to run
// rather than let an unbounded write fill it (spec §10, §11).
var ErrLowDisk = errors.New("free disk at or below the required minimum (10 GB)")

// ErrAddrInUse is returned when cfg.Addr cannot be bound. This must fail
// LOUDLY at preflight: if it doesn't, Restart=always burns its 5 restarts
// and systemd leaves the unit `failed` and SILENT -- the worst outcome for a
// service whose promise is that you never think about it (spec §10).
var ErrAddrInUse = errors.New("address not bindable")

// minFreeDiskBytes is the floor below which the daemon refuses to start.
const minFreeDiskBytes = 10 * 1024 * 1024 * 1024 // 10 GB

var diskFreeBytes = func(dir string) (uint64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), nil
}

// Config configures the daemon.
type Config struct {
	Addr   string // e.g. "127.0.0.1:4601". Never :4600 (bridge.mjs) or :80 (nginx).
	DBPath string
}

// Preflight runs the ops checks required before the daemon binds its socket,
// IN ORDER, each with a distinct error:
//
//  1. the DB passes PRAGMA quick_check (a MISSING file is fine -- a fresh DB
//     is not corrupt, and store.Open will create + migrate it normally);
//  2. free disk on the DB's directory exceeds the 10 GB floor;
//  3. cfg.Addr is bindable.
//
// Preflight must NEVER panic, including on a corrupt DB.
func Preflight(cfg Config) error {
	if err := checkDB(cfg.DBPath); err != nil {
		return err
	}
	if err := checkDisk(cfg.DBPath); err != nil {
		return err
	}
	if err := checkAddr(cfg.Addr); err != nil {
		return err
	}
	return nil
}

// checkDB opens the database file READ-ONLY and runs PRAGMA quick_check. A
// missing file is not corruption: it's a DB the daemon has not created yet.
func checkDB(path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}

	db, err := sql.Open("sqlite", path+"?mode=ro&_pragma=busy_timeout(2000)")
	if err != nil {
		// Cannot even open it for inspection -- treat as corrupt rather than
		// letting the caller crash-loop trying to Open() it for real.
		return fmt.Errorf("%w: open: %v", ErrCorruptDB, err)
	}
	defer db.Close()

	var result string
	if err := db.QueryRow(`PRAGMA quick_check`).Scan(&result); err != nil {
		return fmt.Errorf("%w: quick_check: %v", ErrCorruptDB, err)
	}
	if result != "ok" {
		return fmt.Errorf("%w: %s", ErrCorruptDB, result)
	}
	return nil
}

// checkDisk statfs's the DB's directory (creating it if needed, same as
// store.Open eventually will) and refuses to proceed below the 10 GB floor.
func checkDisk(dbPath string) error {
	dir := filepath.Dir(dbPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("preflight: cannot prepare db directory %s: %w", dir, err)
	}

	free, err := diskFreeBytes(dir)
	if err != nil {
		return fmt.Errorf("preflight: statfs %s: %w", dir, err)
	}
	if free <= minFreeDiskBytes {
		return fmt.Errorf("%w: %d bytes free on %s", ErrLowDisk, free, dir)
	}
	return nil
}

// checkAddr proves cfg.Addr is bindable by binding it, then releasing it
// immediately. There is a benign TOCTOU window between this check and the
// real bind in Run -- acceptable, because the real failure mode this guards
// against is a STATIC, standing conflict (bridge.mjs on :4600, nginx on
// :80), not a race against another instance of fw itself.
func checkAddr(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("%w: %s: %v", ErrAddrInUse, addr, err)
	}
	return ln.Close()
}
