package proc

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// Self returns this process's identity triple.
func Self() (bootID string, pid int, starttime uint64, pgid int, err error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", 0, 0, 0, err
	}
	pid = os.Getpid()
	starttime, err = Starttime(pid)
	if err != nil {
		return "", 0, 0, 0, err
	}
	pgid, err = syscall.Getpgid(pid)
	if err != nil {
		return "", 0, 0, 0, err
	}
	return strings.TrimSpace(string(b)), pid, starttime, pgid, nil
}

// Starttime reads field 22 of /proc/<pid>/stat -- the process start time in
// clock ticks since boot. (pid, starttime) is unique per pid INCARNATION,
// which is what makes pid reuse detectable.
func Starttime(pid int) (uint64, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	s := string(b)
	// comm (field 2) may contain spaces AND parens; everything after the LAST
	// ')' is safely space-delimited.
	i := strings.LastIndex(s, ")")
	if i < 0 {
		return 0, fmt.Errorf("malformed /proc/%d/stat", pid)
	}
	f := strings.Fields(s[i+2:]) // f[0] is field 3 (state)
	if len(f) < 20 {
		return 0, fmt.Errorf("short /proc/%d/stat", pid)
	}
	return strconv.ParseUint(f[19], 10, 64) // field 22
}

// Alive reports whether the exact process incarnation is still running.
//
// Deliberately NOT checked: the cmdline. Every Claude session on this box has a
// near-identical cmdline, so a recycled pid landing on another Claude process
// would pass a cmdline check -- and we would hold a dead session's locks forever.
//
// A boot_id mismatch means the machine rebooted, so every recorded pid is
// meaningless and nothing is alive.
func Alive(bootID string, pid int, starttime uint64) (bool, error) {
	cur, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return false, err
	}
	if strings.TrimSpace(string(cur)) != bootID {
		return false, nil
	}

	st, err := Starttime(pid)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		// /proc unreadable (hidepid, container, permissions). We do NOT know.
		// The caller MUST treat this as "unknown" and never as "dead" --
		// reaping everything you cannot see is the worst possible behaviour.
		return false, err
	}
	return st == starttime, nil
}
