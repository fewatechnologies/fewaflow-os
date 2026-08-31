package hook

import (
	"encoding/json"
	"os"
	"path/filepath"

	"github.com/fewatechnologies/fewaflow-os/internal/capfile"
)

// Register plugs a gate into the hook registry by name. It is the EXPORTED
// entry point the internal/gates package uses from each gate's init(). A
// registered gate takes precedence over evaluate()'s built-in dispatch.
//
// A gate func returns a RAW Decision — Block or allow, purely on the merits.
// Whether a Block actually blocks the tool call is decided centrally by the
// gate's MODE (shadow/enforce/disabled, see Mode), NOT by the gate itself.
// This keeps every gate mode-agnostic and testable in isolation.
func Register(name string, fn func(In) (Decision, error)) { registerGate(name, fn) }

// Evaluate runs one gate against one input and returns its raw Decision. It is
// exported for the replay harness (Task 7), which must see what a gate WOULD
// decide against the real corpus, independent of shadow/enforce mode.
func Evaluate(gate string, in In) (Decision, error) { return evaluate(gate, in) }

// GateMode is a gate's enforcement level.
type GateMode string

const (
	ModeShadow   GateMode = "shadow"   // a Block is logged as would_block, then ALLOWED
	ModeEnforce  GateMode = "enforce"  // a Block actually blocks
	ModeDisabled GateMode = "disabled" // the gate never blocks
)

// Mode returns a gate's current mode. The daemon publishes modes to
// ~/.fewaflow/gates.json so the hook never opens SQLite (spec §3.1). A gate
// with no published mode defaults to shadow — nothing ever enforces until it
// has been explicitly promoted (spec §5.4: no gate ships straight to enforce).
func Mode(gate string) GateMode {
	b, err := os.ReadFile(filepath.Join(capfile.Root(), "gates.json"))
	if err != nil {
		return ModeShadow
	}
	var modes map[string]GateMode
	if err := json.Unmarshal(b, &modes); err != nil {
		return ModeShadow
	}
	if m, ok := modes[gate]; ok {
		switch m {
		case ModeEnforce, ModeDisabled, ModeShadow:
			return m
		}
	}
	return ModeShadow
}
