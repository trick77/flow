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

// Window is half-open and ordered by at, whatever the insert order; every column comes back.
func TestSQL_window(t *testing.T) {
	s := SQL{DB: openDB(t)}
	for _, m := range []int{3, 0, 2, 1} {
		insert(t, s, Sample{At: at(m), CPUSomeAvg10: 1.5, CPUFullAvg10: 0.25, MemCurrent: 1 << 30, MemMax: 4 << 30,
			Processes: 12, ProcessLimit: 4096})
	}
	got, err := s.Window(t.Context(), at(1), at(3))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].At.Equal(at(1)) || !got[1].At.Equal(at(2)) {
		t.Fatalf("window [1, 3) = %v, want minutes 1 and 2", ats(got))
	}
	want := Sample{At: at(1), CPUSomeAvg10: 1.5, CPUFullAvg10: 0.25, MemCurrent: 1 << 30, MemMax: 4 << 30,
		Processes: 12, ProcessLimit: 4096}
	if g := got[0]; !g.At.Equal(want.At) || g.CPUSomeAvg10 != want.CPUSomeAvg10 || g.CPUFullAvg10 != want.CPUFullAvg10 ||
		g.MemCurrent != want.MemCurrent || g.MemMax != want.MemMax || g.Processes != want.Processes ||
		g.ProcessLimit != want.ProcessLimit {
		t.Errorf("row = %+v, want %+v", g, want)
	}
	if got, err := s.Window(t.Context(), at(4), at(10)); err != nil || len(got) != 0 {
		t.Errorf("empty window = %v, %v; want none", ats(got), err)
	}
}

// A second sample at the same at leaves the first.
func TestSQL_insertDuplicate(t *testing.T) {
	s := SQL{DB: openDB(t)}
	insert(t, s, Sample{At: at(0), MemCurrent: 1})
	insert(t, s, Sample{At: at(0), MemCurrent: 2})
	got, err := s.Window(t.Context(), at(0), at(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MemCurrent != 1 {
		t.Fatalf("rows = %+v, want the first only", got)
	}
}

// Prune deletes the rows strictly before its bound and counts them.
func TestSQL_prune(t *testing.T) {
	s := SQL{DB: openDB(t)}
	for m := range 4 {
		insert(t, s, Sample{At: at(m)})
	}
	n, err := s.Prune(t.Context(), at(2))
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("pruned %d, want 2", n)
	}
	got, err := s.Window(t.Context(), at(-10), at(10))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || !got[0].At.Equal(at(2)) || !got[1].At.Equal(at(3)) {
		t.Errorf("left %v, want minutes 2 and 3", ats(got))
	}
}
