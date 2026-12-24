package gate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/trick77/ship/kit/logging"
)

// entry is what the table knows of a key: the CPU time its runs use (EWMA) and when one last ended.
type entry struct {
	CoreSeconds float64   `json:"coreSeconds"`
	Seen        time.Time `json:"seen"`
}

type tableFile struct {
	Entries map[string]entry `json:"entries"`
}

// loadTable reads the table; whatever cannot be read is an empty table, which only means every command is light
// until it runs again.
func loadTable(path string, maxEntries int) map[string]entry {
	t := map[string]entry{}
	b, err := os.ReadFile(path) //nolint:gosec // flowd's own state file
	if err != nil {
		return t
	}
	var f tableFile
	if json.Unmarshal(b, &f) != nil {
		return t
	}
	for k, e := range f.Entries {
		if k != "" && e.CoreSeconds >= 0 {
			t[k] = e
		}
	}
	trimTable(t, maxEntries)
	return t
}

// trimTable drops the entries seen longest ago until at most max are left.
func trimTable(t map[string]entry, maxEntries int) {
	if maxEntries <= 0 || len(t) <= maxEntries {
		return
	}
	keys := make([]string, 0, len(t))
	for k := range t {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(x, y string) int { return t[x].Seen.Compare(t[y].Seen) })
	for _, k := range keys[:len(keys)-maxEntries] {
		delete(t, k)
	}
}

// persist writes the table atomically (a new file renamed over the old). A failed write is logged: the table in
// memory stays right, the file catches up with the next change.
func (a *Admitter) persist() {
	a.persistMu.Lock()
	defer a.persistMu.Unlock()
	a.mu.Lock()
	b, err := json.Marshal(tableFile{Entries: a.table})
	a.mu.Unlock()
	if err == nil {
		err = writeAtomic(a.path, b)
	}
	if err != nil {
		a.log.Warn("gate table not written", "path", a.path, logging.Err(err))
	}
}

func writeAtomic(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".gate-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		_ = os.Remove(tmp)
	}
	return err
}
