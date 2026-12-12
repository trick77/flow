package system

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/flow/internal/store"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

var t0 = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func insert(t *testing.T, s Store, x Sample) {
	t.Helper()
	if err := s.Insert(t.Context(), x); err != nil {
		t.Fatal(err)
	}
}

func ats(xs []Sample) []time.Time {
	out := make([]time.Time, len(xs))
	for i, x := range xs {
		out[i] = x.At
	}
	return out
}

// Window is half-open and ordered by at; Prune deletes the rows strictly before its bound and counts them.
func TestSQL_windowAndPrune(t *testing.T) {
	s := SQL{DB: openDB(t)}
	for _, m := range []int{3, 0, 2, 1} {
		insert(t, s, Sample{At: at(m), CPUSomeAvg10: 1.5, MemCurrent: 1 << 30, Processes: 12})
	}
	got, err := s.Window(t.Context(), at(1), at(3))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].At.Equal(at(1)) || !got[1].At.Equal(at(2)) || got[0].MemCurrent != 1<<30 {
		t.Fatalf("window [1, 3) = %+v, want minutes 1 and 2", got)
	}
	if n, err := s.Prune(t.Context(), at(2)); err != nil || n != 2 {
		t.Errorf("pruned %d, %v; want 2", n, err)
	}
	if got, _ := s.Window(t.Context(), at(-10), at(10)); len(got) != 2 || !got[0].At.Equal(at(2)) {
		t.Errorf("left %v, want minutes 2 and 3", ats(got))
	}
}
