package gitid

import (
	"path/filepath"
	"syscall"
)

// Identify returns the kernel's identity for a path. The kernel has already
// resolved symlinks, bind mounts, "..", trailing slashes, case-folding and
// NFC/NFD -- so (dev,ino) collapses all of them. A path STRING does not.
//
// This function is the ONLY way a path identity may be produced. A normalizer
// used on the write side but not the gate side is worse than none.
func Identify(p string) (dev uint64, ino uint64, canonical string, err error) {
	canonical, err = filepath.EvalSymlinks(p)
	if err != nil {
		return 0, 0, "", err
	}
	canonical, err = filepath.Abs(filepath.Clean(canonical))
	if err != nil {
		return 0, 0, "", err
	}
	var st syscall.Stat_t
	if err = syscall.Stat(canonical, &st); err != nil {
		return 0, 0, "", err
	}
	return uint64(st.Dev), st.Ino, canonical, nil
}
