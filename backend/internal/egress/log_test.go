package egress

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/store"
	"github.com/trick77/ship/kit/waittest"
)

type failingStore struct {
	fail bool
	got  [][]LogRow
}

func (f *failingStore) Add(_ context.Context, rows []LogRow) error {
	if f.fail {
		return errors.New("disk full")
	}
	f.got = append(f.got, rows)
	return nil
}

func (f *failingStore) Prune(context.Context, string) (int64, error) { return 0, nil }

func TestRecorder_aggregatesPerDayHostPortVerdictProject(t *testing.T) {
	st := &failingStore{}
	r := &Recorder{Store: st, Log: slog.New(slog.DiscardHandler)}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, ProjectID: "p", At: t0.Add(time.Minute)})
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, ProjectID: "p", At: t0})
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, ProjectID: "p", At: t0.Add(2 * time.Minute)})
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, At: t0})                // no project
	r.Record(Entry{Host: "a.example", Port: 80, Verdict: Unlisted, ProjectID: "p", At: t0}) // other port
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, ProjectID: "p", At: t0.Add(24 * time.Hour)})
	st.fail = true
	if err := r.Flush(t.Context()); err == nil {
		t.Fatal("flush into a failing store succeeded")
	}
	st.fail = false
	if err := r.Flush(t.Context()); err != nil { // the failed batch is written now
		t.Fatal(err)
	}
	if len(st.got) != 1 || len(st.got[0]) != 4 {
		t.Fatalf("batches %+v", st.got)
	}
	i := slices.IndexFunc(st.got[0], func(x LogRow) bool {
		return x.Day == "2026-12-11" && x.Port == 443 && x.ProjectID == "p"
	})
	if i < 0 {
		t.Fatal("aggregated row missing")
	}
	row := st.got[0][i]
	if row.Count != 3 || !row.FirstSeen.Equal(t0) || !row.LastSeen.Equal(t0.Add(2*time.Minute)) {
		t.Errorf("row %+v", row)
	}
	if err := r.Flush(t.Context()); err != nil || len(st.got) != 1 {
		t.Errorf("an empty flush wrote: %v %d", err, len(st.got))
	}
}

// chanStore reports each Add and Prune on a channel.
type chanStore struct {
	added  chan []LogRow
	pruned chan string
	fail   bool
}

func (c *chanStore) Add(_ context.Context, rows []LogRow) error {
	c.added <- rows
	if c.fail {
		return errors.New("disk full")
	}
	return nil
}

func (c *chanStore) Prune(_ context.Context, before string) (int64, error) {
	c.pruned <- before
	return 1, nil
}

func TestRecorder_runFlushesPrunesOnceADayAndFlushesOnStop(t *testing.T) {
	st := &chanStore{added: make(chan []LogRow, 64), pruned: make(chan string, 64)}
	r := &Recorder{Store: st, Log: slog.New(slog.DiscardHandler), Every: time.Millisecond}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, At: time.Now()})
	go func() { r.Run(ctx); close(done) }()

	if rows := waittest.Recv(t, "first flush", st.added); len(rows) != 1 || rows[0].Host != "a.example" {
		t.Errorf("first flush wrote %+v", rows)
	}
	cut := waittest.Recv(t, "prune", st.pruned)
	if want := time.Now().UTC().Add(-LogKeep).Format(time.DateOnly); cut != want {
		t.Errorf("pruned before %s, want %s", cut, want)
	}
	// Later ticks in the same day flush but do not prune again: wait for a tick after the prune, then check.
	r.Record(Entry{Host: "b.example", Port: 443, Verdict: Unlisted, At: time.Now()})
	waittest.Recv(t, "second flush", st.added)
	select {
	case c := <-st.pruned:
		if c != cut {
			t.Errorf("second prune on another day: %s", c) // only possible across midnight UTC
		}
	default:
	}

	r.Record(Entry{Host: "c.example", Port: 443, Verdict: Unlisted, At: time.Now()})
	cancel()
	waittest.Done(t, "run returns", done)
	var hosts []string
	for len(st.added) > 0 {
		for _, row := range <-st.added {
			hosts = append(hosts, row.Host)
		}
	}
	if !slices.Contains(hosts, "c.example") {
		t.Errorf("the final flush lost c.example: %v", hosts)
	}
}

func TestRecorder_failedFlushKeepsRowsAndMergesNewOnes(t *testing.T) {
	st := &chanStore{added: make(chan []LogRow, 4), pruned: make(chan string, 4), fail: true}
	r := &Recorder{Store: st, Log: slog.New(slog.DiscardHandler)}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, At: t0})
	if err := r.Flush(t.Context()); err == nil {
		t.Fatal("flush into a failing store succeeded")
	}
	<-st.added
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, At: t0.Add(time.Hour)})
	st.fail = false
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows := <-st.added
	if len(rows) != 1 || rows[0].Count != 2 || !rows[0].FirstSeen.Equal(t0) || !rows[0].LastSeen.Equal(t0.Add(time.Hour)) {
		t.Errorf("after a failed write got %+v, want one row counted twice spanning both times", rows)
	}
}

func TestRecorder_boundsPendingRows(t *testing.T) {
	st := &failingStore{}
	r := &Recorder{Store: st, Log: slog.New(slog.DiscardHandler)}
	for i := range maxPending + 5 {
		r.Record(Entry{Host: "h" + string(rune('a'+i%26)) + time.Duration(i).String(), Port: 443, Verdict: Unlisted,
			At: time.Now()})
	}
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := len(st.got[0]); n != maxPending {
		t.Errorf("%d rows, want the cap %d", n, maxPending)
	}
}

func TestSQL_addsToTheRowOfItsKeyAndSurvivesAProjectDelete(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.ExecContext(ctx, `INSERT INTO projects (id, name) VALUES ('p1', 'one')`); err != nil {
		t.Fatal(err)
	}
	s := SQL{DB: db}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	batch := []LogRow{
		{Day: "2026-12-11", Host: "a.example", Port: 443, Verdict: Unlisted, Count: 2, FirstSeen: t0, LastSeen: t0},
		{Day: "2026-12-11", Host: "a.example", Port: 443, Verdict: Unlisted, ProjectID: "p1", Count: 1,
			FirstSeen: t0, LastSeen: t0},
		{Day: "2026-12-11", Host: "b.example", Port: 443, Verdict: Deny, ProjectID: "gone", Count: 1,
			FirstSeen: t0, LastSeen: t0},
	}
	if err := s.Add(ctx, batch); err != nil {
		t.Fatal(err)
	}
	later := t0.Add(time.Hour)
	if err := s.Add(ctx, []LogRow{{Day: "2026-12-11", Host: "a.example", Port: 443, Verdict: Unlisted, Count: 3,
		FirstSeen: later, LastSeen: later}}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Rows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("rows %+v", rows)
	}
	if r := rows[0]; r.Host != "a.example" || r.ProjectID != "" || r.Count != 5 || !r.FirstSeen.Equal(t0) ||
		!r.LastSeen.Equal(later) {
		t.Errorf("no-project row %+v: a NULL project must add to its row", r)
	}
	if r := rows[2]; r.Host != "b.example" || r.ProjectID != "" {
		t.Errorf("row of a missing project %+v, want none", r)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatalf("project delete with log rows: %v", err)
	}
	// The deleted project's row joined the no-project row of its key: one row, the counts added.
	rows, _ = s.Rows(ctx)
	if len(rows) != 2 || rows[0].Host != "a.example" || rows[0].ProjectID != "" || rows[0].Count != 6 {
		t.Fatalf("after the delete %+v", rows)
	}
	// A flush after the delete counts once, into that row.
	if err := s.Add(ctx, []LogRow{{Day: "2026-12-11", Host: "a.example", Port: 443, Verdict: Unlisted, Count: 1,
		FirstSeen: later, LastSeen: later}}); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.Rows(ctx)
	if len(rows) != 2 || rows[0].Count != 7 {
		t.Errorf("after a flush %+v", rows)
	}
	// A project whose key has no no-project row yet moves over.
	if _, err := db.ExecContext(ctx, `INSERT INTO projects (id, name) VALUES ('p2', 'two')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(ctx, []LogRow{{Day: "2026-12-11", Host: "c.example", Port: 80, Verdict: Allow, ProjectID: "p2",
		Count: 4, FirstSeen: t0, LastSeen: t0}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM projects WHERE id = 'p2'`); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.Rows(ctx)
	if len(rows) != 3 || rows[2].Host != "c.example" || rows[2].ProjectID != "" || rows[2].Count != 4 {
		t.Errorf("moved row %+v", rows)
	}
	if n, err := s.Prune(ctx, "2026-12-12"); err != nil || n != 3 {
		t.Errorf("prune %d %v", n, err)
	}
}
