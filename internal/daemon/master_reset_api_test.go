package daemon

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

func TestHandleMasterResetClearsBreaker(t *testing.T) {
	d := newTestDaemon(t)

	for i := 0; i < store.MasterBreakerTripThreshold; i++ {
		if _, err := d.store.BumpMasterBreaker("error"); err != nil {
			t.Fatal(err)
		}
	}
	tripped, err := d.store.MasterBreakerTripped()
	if err != nil {
		t.Fatal(err)
	}
	if !tripped {
		t.Fatal("setup: expected breaker to be tripped before the reset call")
	}

	req := httptest.NewRequest("POST", "/api/master/reset", nil)
	w := httptest.NewRecorder()
	d.mux.ServeHTTP(w, req)

	if w.Code != http.StatusNoContent {
		t.Fatalf("status=%d body=%s, want 204", w.Code, w.Body.String())
	}

	tripped, err = d.store.MasterBreakerTripped()
	if err != nil {
		t.Fatal(err)
	}
	if tripped {
		t.Fatal("expected breaker to be cleared after POST /api/master/reset")
	}
}
