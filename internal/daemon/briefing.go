package daemon

import (
	"log"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/master"
	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// briefingTickInterval is how often startBriefingTicker re-checks whether
// today's briefing exists. Cheap (a single indexed SELECT on a cache hit)
// and frequent enough that the briefing is ready well before the owner's
// first Workspace open of the day, without needing to reason about
// timezone-exact midnight scheduling.
const briefingTickInterval = 10 * time.Minute

// ensureTodayBriefing is a thin wrapper around master.Brief for the daily
// ticker (serve.go) to call. master.Brief already does the cheap
// existence-check-first work; this wrapper exists only so the ticker call
// site reads as daemon-level intent, not a direct cross-package master.Brief
// call sprinkled into serve.go.
func ensureTodayBriefing(s *store.Store) error {
	return master.Brief(s)
}

// startBriefingTicker checks once every briefingTickInterval -- see its doc
// comment for why that cadence is fine.
func startBriefingTicker(s *store.Store, stop <-chan struct{}) {
	tick := func() {
		if err := ensureTodayBriefing(s); err != nil {
			log.Printf("fw serve: briefing: %v", err)
		}
	}
	tick()
	ticker := time.NewTicker(briefingTickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			tick()
		}
	}
}
