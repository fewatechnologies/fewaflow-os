package proc

import "testing"

func TestSelfIsAlive(t *testing.T) {
	boot, pid, st, _, err := Self()
	if err != nil {
		t.Fatal(err)
	}
	alive, err := Alive(boot, pid, st)
	if err != nil {
		t.Fatal(err)
	}
	if !alive {
		t.Fatal("this process reports itself dead")
	}
}

// The defence against pid reuse. Every Claude session has a near-identical
// cmdline, so a recycled pid landing on ANOTHER Claude process is the modal
// outcome -- a cmdline check would pass and we would believe a dead session
// is alive, wedging its locks forever. starttime makes (pid,starttime) unique
// per pid incarnation.
func TestWrongStarttimeIsNotAlive(t *testing.T) {
	boot, pid, st, _, _ := Self()
	alive, err := Alive(boot, pid, st+1)
	if err != nil {
		t.Fatal(err)
	}
	if alive {
		t.Fatal("a mismatched starttime must NOT be reported alive")
	}
}

func TestDifferentBootIDIsNotAlive(t *testing.T) {
	_, pid, st, _, _ := Self()
	alive, _ := Alive("00000000-0000-0000-0000-000000000000", pid, st)
	if alive {
		t.Fatal("a different boot_id means the machine rebooted; nothing is alive")
	}
}
