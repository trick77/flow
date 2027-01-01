package egress

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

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

func (f *failingStore) Forget(context.Context, func(string, int) bool, time.Time) (int64, error) {
	return 0, nil
}

// Entries add up per day, host, port, verdict and project; a failed flush keeps them for the next.
func TestRecorder_aggregatesPerDayHostPortVerdictProject(t *testing.T) {
	st := &failingStore{}
	r := &Recorder{Store: st, Log: slog.New(slog.DiscardHandler)}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, ProjectID: "p", At: t0.Add(time.Minute)})
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Unlisted, ProjectID: "p", At: t0})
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
	if row := st.got[0][i]; row.Count != 2 || !row.FirstSeen.Equal(t0) || !row.LastSeen.Equal(t0.Add(time.Minute)) {
		t.Errorf("row %+v", row)
	}
}

func TestRecorder_boundsPendingRows(t *testing.T) {
	st := &failingStore{}
	r := &Recorder{Store: st, Log: slog.New(slog.DiscardHandler)}
	for i := range maxPending + 5 {
		r.Record(Entry{Host: time.Duration(i).String(), Port: 443, Verdict: Unlisted, At: time.Now()})
	}
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if n := len(st.got[0]); n != maxPending {
		t.Errorf("%d rows, want the cap %d", n, maxPending)
	}
}

// chanStore reports each Add on a channel.
type chanStore struct{ added chan []LogRow }

func (c *chanStore) Add(_ context.Context, rows []LogRow) error {
	c.added <- rows
	return nil
}

func (c *chanStore) Prune(context.Context, string) (int64, error) { return 0, nil }

func (c *chanStore) Forget(context.Context, func(string, int) bool, time.Time) (int64, error) {
	return 0, nil
}

// forgetOnce fails its first Forget.
type forgetOnce struct {
	SQL
	failed bool
}

func (f *forgetOnce) Forget(ctx context.Context, match func(string, int) bool, before time.Time) (int64, error) {
	if !f.failed {
		f.failed = true
		return 0, errors.New("disk full")
	}
	return f.SQL.Forget(ctx, match, before)
}

// Forget drops what match takes up to its time, pending and stored, and an entry decided by then that comes late; a
// row seen after it, other hosts and other ports stay. A failed store delete is done at the next flush.
func TestRecorder_forget(t *testing.T) {
	st := &forgetOnce{SQL: SQL{DB: openDB(t)}}
	r := &Recorder{Store: st, Log: slog.New(slog.DiscardHandler)}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	for _, e := range []Entry{
		{Host: "a.example", Port: 443, Verdict: Deny, At: t0},
		{Host: "a.example", Port: 443, Verdict: Allow, ProjectID: "p1", At: t0.Add(-24 * time.Hour)},
		{Host: "a.example", Port: 8443, Verdict: Deny, At: t0},
		{Host: "x.b.example", Port: 80, Verdict: Deny, At: t0},
		{Host: "b.example", Port: 443, Verdict: Deny, At: t0},
	} {
		r.Record(e)
	}
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.Record(Entry{Host: "a.example", Port: 80, Verdict: Deny, At: t0})
	r.Record(Entry{Host: "c.example", Port: 443, Verdict: Deny, At: t0})
	r.Record(Entry{Host: "x.b.example", Port: 443, Verdict: Unlisted, At: t0.Add(time.Minute)}) // after the forget
	gone := Rules{{Pattern: "a.example"}, {Pattern: "*.b.example", Allow: true}}
	at := t0.Add(30 * time.Second)
	if err := r.Forget(t.Context(), gone.match, at); err == nil {
		t.Fatal("forget into a failing store succeeded")
	}
	r.Record(Entry{Host: "a.example", Port: 443, Verdict: Allow, At: t0.Add(10 * time.Second)}) // decided before it
	if err := r.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := st.rows(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, row := range rows {
		left = append(left, row.Host+":"+strconv.Itoa(row.Port))
	}
	slices.Sort(left)
	want := []string{"a.example:8443", "b.example:443", "c.example:443", "x.b.example:443"}
	if !slices.Equal(left, want) {
		t.Errorf("left %v, want %v", left, want)
	}
}

// heldAdd is a LogStore that holds its Add back, before it writes, until release closes.
type heldAdd struct {
	LogStore
	writing, release chan struct{}
}

func (s *heldAdd) Add(ctx context.Context, rows []LogRow) error {
	close(s.writing)
	<-s.release
	return s.LogStore.Add(ctx, rows)
}

// A list read while a flush writes has the new host in it: marked seen up to that read, the host was shown.
func TestRecorder_entriesStayReadableDuringAFlush(t *testing.T) {
	u := newUnRig(t, ModeOff)
	h := &heldAdd{LogStore: u.rec.Store, writing: make(chan struct{}), release: make(chan struct{})}
	u.rec.Store = h
	u.record("new.example", 443, Unlisted, 0)
	u.advance(time.Second)
	done := make(chan error, 1)
	go func() { done <- u.rec.Flush(t.Context()) }()
	waittest.Done(t, "flush writing", h.writing)
	u.record("later.example", 443, Unlisted, 0)
	during := u.unapproved(t)
	close(h.release)
	if err := waittest.Recv(t, "flushed", done); err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for _, e := range during.Entries {
		hosts = append(hosts, e.Host)
	}
	slices.Sort(hosts)
	if want := []string{"later.example", "new.example"}; !slices.Equal(hosts, want) {
		t.Errorf("read during the flush: %v, want %v", hosts, want)
	}
	if left := u.rec.Pending(); len(left) != 1 || left[0].Host != "later.example" {
		t.Errorf("pending after the flush %+v, want later.example alone", left)
	}
}

// What is recorded when Run stops is flushed, not lost.
func TestRecorder_runFlushesOnStop(t *testing.T) {
	st := &chanStore{added: make(chan []LogRow, 64)}
	r := &Recorder{Store: st, Log: slog.New(slog.DiscardHandler), Every: time.Hour}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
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

// tickStore never stores a forget and says so at each try: one per flush, the empty ones included.
type tickStore struct {
	chanStore
	tried chan struct{}
}

func (s *tickStore) Forget(context.Context, func(string, int) bool, time.Time) (int64, error) {
	select {
	case s.tried <- struct{}{}:
	default: // the test has stopped counting
	}
	return 0, errors.New("disk full")
}

// Run tells Flushed after a flush that wrote rows, not after an empty one.
func TestRecorder_runTellsFlushed(t *testing.T) {
	st := &tickStore{chanStore: chanStore{added: make(chan []LogRow, 64)}, tried: make(chan struct{}, 1024)}
	flushed := make(chan struct{}, 64)
	r := &Recorder{Store: st, Log: slog.New(slog.DiscardHandler), Every: time.Millisecond,
		Flushed: func() { flushed <- struct{}{} }}
	_ = r.Forget(t.Context(), func(string, int) bool { return false }, time.Now()) // retried at every flush
	waittest.Recv(t, "forget tried", st.tried)
	r.Record(Entry{Host: "c.example", Port: 443, Verdict: Unlisted, At: time.Now()})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer func() { cancel(); waittest.Done(t, "run returns", done) }()
	waittest.Recv(t, "flushed", flushed)
	if rows := waittest.Recv(t, "added", st.added); len(rows) != 1 || rows[0].Host != "c.example" {
		t.Errorf("added %+v", rows)
	}
	// Tries in order: the writing flush's, the next (empty) flush's, then the one after; with that third one the
	// empty flush is done.
	for range 3 {
		waittest.Recv(t, "forget tried", st.tried)
	}
	if n := len(flushed); n != 0 {
		t.Errorf("Flushed told %d times after empty flushes", n)
	}
}

// A project's delete moves its log rows into the no-project row of their key, counts added.
func TestSQL_logSurvivesAProjectDelete(t *testing.T) {
	ctx := t.Context()
	db := openDB(t)
	s := SQL{DB: db}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	if err := s.Add(ctx, []LogRow{
		{Day: "2026-12-11", Host: "a.example", Port: 443, Verdict: Unlisted, Count: 2, FirstSeen: t0, LastSeen: t0},
		{Day: "2026-12-11", Host: "a.example", Port: 443, Verdict: Unlisted, ProjectID: "p1", Count: 1,
			FirstSeen: t0, LastSeen: t0},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Add(ctx, []LogRow{{Day: "2026-12-11", Host: "a.example", Port: 443, Verdict: Unlisted, Count: 3,
		FirstSeen: t0, LastSeen: t0}}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM projects WHERE id = 'p1'`); err != nil {
		t.Fatalf("project delete with log rows: %v", err)
	}
	rows, err := s.rows(ctx, "")
	if err != nil || len(rows) != 1 || rows[0].ProjectID != "" || rows[0].Count != 6 {
		t.Fatalf("after the delete %+v %v", rows, err)
	}
	if n, err := s.Prune(ctx, "2026-12-12"); err != nil || n != 1 {
		t.Errorf("prune %d %v", n, err)
	}
}
