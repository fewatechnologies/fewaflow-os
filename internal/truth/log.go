package truth

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// SQLite is a PROJECTION. These append-only fsync'd logs are the TRUTH, so a
// corrupt DB is a rebuild and not a loss. Volume is a few hundred lines/month.
var (
	mu   sync.Mutex
	root = filepath.Join(os.Getenv("HOME"), ".fewaflow", "log")
)

func SetRoot(p string) { mu.Lock(); root = p; mu.Unlock() }

func Append(kind string, rec any) error {
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	mu.Lock()
	defer mu.Unlock()
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(root, kind+".jsonl"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	return f.Sync() // fsync: this is the truth, it must survive a power cut
}

// Replay tolerates a truncated final line -- a crash mid-append must cost one
// record, never the whole log.
func Replay(kind string, fn func(json.RawMessage) error) error {
	f, err := os.Open(filepath.Join(root, kind+".jsonl"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		if !json.Valid(line) {
			continue // truncated tail; skip, don't fail
		}
		cp := make([]byte, len(line))
		copy(cp, line)
		if err := fn(cp); err != nil {
			return err
		}
	}
	return sc.Err()
}
