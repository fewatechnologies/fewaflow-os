package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
)

// daemonURL is the ONE place the hook talks to the daemon. Never :4600
// (bridge.mjs) and never :80 (nginx) -- see spec Global Constraints.
//
// This is a var, not a const, solely so tests can point it at a guaranteed-
// unreachable address to simulate "daemon down" (see
// TestDeployFailsClosedWhenDaemonDown in decide_test.go) instead of relying
// on port 4601 happening to be free -- on a dev machine running the real
// fewaflow.service, it never is. Production code must never reassign this.
var daemonURL = "http://127.0.0.1:4601/hook"

// httpClient carries the short budget from spec §5.3: "POST daemon (250ms
// budget, 1 retry)". A subprocess that opens SQLite and waits on the WAL
// write lock serialises the entire fleet; this client must never do that --
// it is a pure HTTP round trip.
var httpClient = &http.Client{Timeout: 250 * time.Millisecond}

// postDaemon POSTs the hook payload to the daemon: 250ms per attempt, one
// retry. Returning an error here is not itself a bug -- it is the signal
// evaluate()/Run() use to apply the fail-open/fail-closed policy per gate.
func postDaemon(in In) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ { // 1 initial + 1 retry
		if lastErr = doPostDaemon(body); lastErr == nil {
			return nil
		}
	}
	return fmt.Errorf("post daemon: %w", lastErr)
}

func doPostDaemon(body []byte) error {
	req, err := http.NewRequest(http.MethodPost, daemonURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("daemon returned %s", resp.Status)
	}
	return nil
}

// spooled is what a spooled hook payload looks like on disk -- enough for the
// daemon to reconcile it on recovery.
type spooled struct {
	Gate string `json:"gate"`
	In   In     `json:"in"`
	At   int64  `json:"at"`
}

// spool appends the payload as JSONL to the spool directory so the daemon can
// reconcile it once it comes back. Every hook invocation is a fresh process,
// so a nanosecond timestamp + pid is unique enough without extra bookkeeping;
// O_APPEND+fsync means a spool file is safe to share across the rare case of
// two writes landing in the same process.
func spool(gate string, in In) error {
	dir := filepath.Join(capfile.Root(), "spool")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	name := fmt.Sprintf("%d-%d.jsonl", time.Now().UnixNano(), os.Getpid())
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	rec := spooled{Gate: gate, In: in, At: time.Now().Unix()}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	return f.Sync() // this is what the daemon reconciles from; it must survive a crash
}

// ReadCapability is a thin wrapper over capfile.Read so gates in this package
// (and the future internal/gates package) have one obvious entry point.
func ReadCapability(sid string) (capfile.Capability, error) {
	return capfile.Read(sid)
}
