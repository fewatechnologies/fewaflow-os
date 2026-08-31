// internal/daemon/auto_review.go
package daemon

import (
	"log"
	"net/http"
	"os/exec"
	"strconv"
	"time"

	"github.com/fewatechnologies/fewaflow-os/internal/store"
)

// POST /api/task/{id}/auto-review — kicks off the project's configured
// check and returns immediately; the job calls Verdict itself when it
// finishes (reviewer:"auto"). A real HTTP round-trip or an emulator script
// can take longer than an HTTP request should block for.
func (d *daemon) handleAutoReview(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id == 0 {
		http.Error(w, "bad task id", http.StatusBadRequest)
		return
	}
	projectID, deployed, err := d.store.TaskProject(id)
	if err != nil {
		http.Error(w, "task not found", http.StatusNotFound)
		return
	}
	cfg, ok, err := d.store.GetReviewConfig(projectID)
	if err != nil {
		log.Printf("api/task/%d/auto-review: config lookup: %v", id, err)
		http.Error(w, "lookup failed", http.StatusInternalServerError)
		return
	}
	if !ok || cfg.CheckType == "none" || cfg.CheckType == "" {
		http.Error(w, "no auto-review configured for this project", http.StatusBadRequest)
		return
	}
	d.runAutoReview(id, cfg, deployed)
	w.WriteHeader(http.StatusAccepted)
}

// runAutoReview executes the configured check in its own goroutine and
// reports the result via Verdict, exactly as if reviewer:"auto" had called
// POST /api/task/{id}/verdict.
//
// v1 scope: "browser" is an HTTP reachability check (GET target, 2xx/3xx =
// pass) against LocalTarget or ProdTarget depending on deployed — not full
// in-browser rendering/interaction. A true headless-browser check (chromedp)
// is a natural fast-follow once this path is proven; adding that dependency
// now would be new, undiscussed scope.
func (d *daemon) runAutoReview(taskID int64, cfg store.ReviewConfig, deployed bool) {
	go func() {
		var pass bool
		var reason string
		switch cfg.CheckType {
		case "browser":
			target := cfg.LocalTarget
			if deployed {
				target = cfg.ProdTarget
			}
			pass, reason = httpReachable(target)
		case "emulator":
			pass, reason = runShellCheck(cfg.EmulatorCmd)
		default:
			reason = "no check configured for check_type " + cfg.CheckType
		}
		result := "fail"
		if pass {
			result = "pass"
		}
		if err := d.store.Verdict(taskID, result, reason, "auto"); err != nil {
			log.Printf("auto-review: task %d verdict: %v", taskID, err)
		}
	}()
}

func httpReachable(target string) (bool, string) {
	if target == "" {
		return false, "no target configured"
	}
	client := http.Client{Timeout: 15 * time.Second}
	resp, err := client.Get(target)
	if err != nil {
		return false, "GET " + target + ": " + err.Error()
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		return true, "GET " + target + " -> " + resp.Status
	}
	return false, "GET " + target + " -> " + resp.Status
}

// runShellCheck runs the project owner's own configured emulator command.
// sh -c is intentional and safe HERE ONLY because emulator_cmd is not
// attacker-reachable input: this plan adds no HTTP endpoint that writes
// project_review_config (it's set by direct DB access by the owner, who
// already has full shell access to this single-owner, 127.0.0.1-bound
// daemon — no privilege boundary is crossed). It also needs real shell
// features (&&, cd, env vars) to be useful as "run this test/build command,"
// the same trust model as a Makefile target or CI YAML step. If a future
// sub-project adds a write API for project_review_config, that endpoint
// MUST reconsider this trust boundary before accepting emulator_cmd from
// any caller that isn't already the machine's owner.
func runShellCheck(cmd string) (bool, string) {
	if cmd == "" {
		return false, "no emulator command configured"
	}
	out, err := exec.Command("sh", "-c", cmd).CombinedOutput()
	if err != nil {
		return false, string(out) + "\n" + err.Error()
	}
	return true, string(out)
}
