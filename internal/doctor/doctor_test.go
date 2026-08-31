package doctor

import (
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// TestPreflightOnFreshDB proves a MISSING db file is reported OK -- not
// corrupt -- since store.Open will create and migrate it normally the first
// time the daemon actually starts (spec §10: "a missing file is not
// corruption"). Also proves Preflight never crashes on a fresh install
// where the db directory itself doesn't exist yet.
func TestPreflightOnFreshDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "not-yet-created", "fewaflow.db")

	r := Preflight(dbPath, "127.0.0.1:0") // :0 == "give me any free ephemeral port"
	if len(r.Checks) == 0 {
		t.Fatal("Preflight returned no checks")
	}

	found := false
	for _, c := range r.Checks {
		if c.Name != "db-integrity" {
			continue
		}
		found = true
		if !c.OK {
			t.Fatalf("a missing DB file must be reported OK (nothing to check yet), got: %+v", c)
		}
	}
	if !found {
		t.Fatal(`Preflight report is missing the "db-integrity" check`)
	}
}

// TestPreflightPortConflictWithoutHealthzFails proves a port genuinely held
// by something else (that does NOT answer /healthz 200) is reported as a
// real conflict -- the failure mode ExecStartPre exists to catch loudly
// (spec §10).
func TestPreflightPortConflictWithoutHealthzFails(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	addr := ln.Addr().String()

	dbPath := filepath.Join(t.TempDir(), "fewaflow.db")
	r := Preflight(dbPath, addr)

	for _, c := range r.Checks {
		if c.Name == "port-bindable" && c.OK {
			t.Fatalf("a port held by something that is NOT our healthy daemon must be reported as a conflict, got: %+v", c)
		}
	}
}

// TestPreflightPortHeldByHealthyDaemonIsOK proves the documented exception:
// a port already held by OUR OWN daemon (proven by a 200 from /healthz) is
// health, not a conflict -- otherwise a routine restart would make
// ExecStartPre fight a not-yet-exited previous instance.
func TestPreflightPortHeldByHealthyDaemonIsOK(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	addr := srv.Listener.Addr().String()
	dbPath := filepath.Join(t.TempDir(), "fewaflow.db")
	r := Preflight(dbPath, addr)

	for _, c := range r.Checks {
		if c.Name == "port-bindable" && !c.OK {
			t.Fatalf("a port held by a healthy /healthz must be reported OK, got: %+v", c)
		}
	}
}

// TestAuditEmptyDB proves Audit does not crash against a freshly-migrated,
// entirely empty database, and that every check reports clean (there is
// nothing in an empty DB to be an orphan, a stalled task, or a dead
// session's lock).
func TestAuditEmptyDB(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "fresh.db")
	s, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	r := Audit(s)
	if len(r.Checks) == 0 {
		t.Fatal("Audit returned no checks")
	}
	for _, c := range r.Checks {
		if !c.OK {
			t.Fatalf("Audit on an empty DB must report every check OK, got: %+v", c)
		}
	}
}
