package logstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/logging"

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

// rows reads every stored record, oldest first.
func rows(t *testing.T, db *sql.DB) []Record {
	t.Helper()
	rs, err := db.QueryContext(t.Context(), `SELECT id, at, level, area, msg, attrs, project, sandbox, session
		FROM log_records ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()
	var out []Record
	for rs.Next() {
		var r Record
		var at, attrs string
		var project, sandbox, session sql.NullString
		if err := rs.Scan(&r.ID, &at, &r.Level, &r.Area, &r.Msg, &attrs, &project, &sandbox, &session); err != nil {
			t.Fatal(err)
		}
		r.At = store.Parse(at)
		r.Attrs = map[string]string{}
		if err := json.Unmarshal([]byte(attrs), &r.Attrs); err != nil {
			t.Fatal(err)
		}
		r.Project, r.Sandbox, r.Session = ptr(project), ptr(sandbox), ptr(session)
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func ptr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}

func str(p *string) string {
	if p == nil {
		return "<nil>"
	}
	return *p
}

// rig is a store whose handler tees into a text buffer at debug level.
type rig struct {
	s   *Store
	out *bytes.Buffer
	log *slog.Logger
}

func newRig(o Options) *rig {
	s := New(o)
	out := &bytes.Buffer{}
	next := slog.NewTextHandler(out, &slog.HandlerOptions{Level: slog.LevelDebug})
	return &rig{s: s, out: out, log: slog.New(s.Handler(next))}
}

// queued takes everything queued so far without a writer.
func (r *rig) queued() []Record {
	var out []Record
	for {
		select {
		case p := <-r.s.queue:
			out = append(out, p.rec)
		default:
			return out
		}
	}
}

func TestHandler_levelAndAccessFilter(t *testing.T) {
	r := newRig(Options{})
	r.log.Debug("debug")
	r.log.Info("info")
	r.log.Warn("warn")
	r.log.Error("error")
	r.log.Log(context.Background(), slog.LevelError+4, "above error")
	r.log.Info("http_request", "status", 200)
	r.log.Warn("http_request", "status", 502)
	got := r.queued()
	var summary []string
	for _, rec := range got {
		summary = append(summary, rec.Level+" "+rec.Msg)
	}
	want := []string{"INFO info", "WARN warn", "ERROR error", "ERROR above error", "WARN http_request"}
	if !slices.Equal(summary, want) {
		t.Errorf("stored %q, want %q", summary, want)
	}
	// Every record reaches next unchanged, the filtered ones included.
	for _, m := range []string{"msg=debug", "msg=http_request status=200", "msg=http_request status=502"} {
		if !strings.Contains(r.out.String(), m) {
			t.Errorf("next missed %q:\n%s", m, r.out.String())
		}
	}
}

// Stderr output with the tee is byte for byte what next writes alone.
func TestHandler_nextUnchanged(t *testing.T) {
	at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	emit := func(h slog.Handler) {
		l := slog.New(h).With("area", "x", "n", 1).WithGroup("g")
		rec := slog.NewRecord(at, slog.LevelInfo, "hello", 0)
		rec.AddAttrs(slog.String("k", "Bearer secret"), slog.Group("sub", slog.Int("a", 1)))
		_ = l.Handler().Handle(context.Background(), rec)
	}
	var plain, teed bytes.Buffer
	emit(slog.NewJSONHandler(&plain, nil))
	emit(New(Options{}).Handler(slog.NewJSONHandler(&teed, nil)))
	if plain.String() != teed.String() {
		t.Errorf("tee changed the output:\n%s\n%s", plain.String(), teed.String())
	}
}

// A next handler above info still has info records stored; its own filter holds for its output.
func TestHandler_storesInfoUnderAHigherStderrLevel(t *testing.T) {
	s := New(Options{})
	var out bytes.Buffer
	log := slog.New(s.Handler(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelWarn})))
	log.Info("quiet")
	if out.Len() != 0 {
		t.Errorf("next wrote below its level: %s", out.String())
	}
	if p := <-s.queue; p.rec.Msg != "quiet" {
		t.Errorf("stored %+v", p.rec)
	}
}

func TestHandler_areaAndColumns(t *testing.T) {
	r := newRig(Options{})
	r.log.Info("no area")
	r.log.With("area", "sandboxes").Info("from with")
	r.log.With("area", "sandboxes").Info("overridden", "area", "janitor")
	r.log.Info("inline", "area", "github")
	r.log.WithGroup("g").Info("grouped", "area", "nested")
	r.log.With("project", "p1").Info("cols", "sandbox", "flow-p1", "session", "s1", "other", "x")
	got := r.queued()
	wantAreas := []string{"server", "sandboxes", "janitor", "github", "server", "server"}
	for i, rec := range got {
		if rec.Area != wantAreas[i] {
			t.Errorf("%s: area %q, want %q", rec.Msg, rec.Area, wantAreas[i])
		}
	}
	if got[4].Attrs["g.area"] != "nested" {
		t.Errorf("grouped attrs %+v", got[4].Attrs)
	}
	c := got[5]
	if str(c.Project) != "p1" || str(c.Sandbox) != "flow-p1" || str(c.Session) != "s1" {
		t.Errorf("columns %s %s %s", str(c.Project), str(c.Sandbox), str(c.Session))
	}
	if len(c.Attrs) != 1 || c.Attrs["other"] != "x" {
		t.Errorf("attrs %+v", c.Attrs)
	}
	if got[0].Project != nil || got[0].Sandbox != nil || got[0].Session != nil {
		t.Errorf("columns set without attrs: %+v", got[0])
	}
}

// Attrs bound to the context (kit's logging.With: the request_id) are stored; the record's own beat them.
func TestHandler_contextBoundAttrs(t *testing.T) {
	r := newRig(Options{})
	ctx := logging.With(context.Background(), "request_id", "r1", "k", "bound")
	ctx = logging.With(ctx, "request_id", "r2", "project", "p1")
	r.log.InfoContext(ctx, "served", "k", "own")
	r.log.Info("plain")
	got := r.queued()
	if len(got) != 2 {
		t.Fatalf("queued %d", len(got))
	}
	if got[0].Attrs["request_id"] != "r2" || got[0].Attrs["k"] != "own" || str(got[0].Project) != "p1" {
		t.Errorf("bound attrs %+v, project %s", got[0].Attrs, str(got[0].Project))
	}
	if _, ok := got[1].Attrs["request_id"]; ok {
		t.Errorf("request_id without a bound context: %+v", got[1].Attrs)
	}
}

// A record's own area beats the one its logger carries, through every layer of With: the janitor logs area=janitor
// on the manager's logger, which carries area=sandboxes.
func TestHandler_recordAreaWinsOverWithAttrs(t *testing.T) {
	r := newRig(Options{})
	manager := r.log.With("area", "sandboxes").With("component", "manager")
	manager.Log(context.Background(), slog.LevelWarn, "janitor", "area", "janitor", "run", "r1",
		"sandbox", "flow-p1", "project", "p1")
	manager.With("area", "sandboxes").Info("plain")
	got := r.queued()
	if len(got) != 2 {
		t.Fatalf("queued %d", len(got))
	}
	if got[0].Area != "janitor" || got[1].Area != "sandboxes" {
		t.Errorf("areas %q, %q; want janitor, sandboxes", got[0].Area, got[1].Area)
	}
	if _, ok := got[0].Attrs["area"]; ok || got[0].Attrs["component"] != "manager" || got[0].Attrs["run"] != "r1" {
		t.Errorf("attrs %+v", got[0].Attrs)
	}
	if str(got[0].Sandbox) != "flow-p1" || str(got[0].Project) != "p1" {
		t.Errorf("columns %s %s", str(got[0].Sandbox), str(got[0].Project))
	}
	// The derived logger keeps its own area.
	manager.Info("again")
	if rec := r.queued()[0]; rec.Area != "sandboxes" {
		t.Errorf("logger area changed to %q", rec.Area)
	}
}

// SetOnStored after Attach takes effect for the next batch.
func TestSetOnStored_afterAttach(t *testing.T) {
	db := openDB(t)
	r := newRig(Options{})
	r.s.Attach(t.Context(), db)
	got := make(chan slog.Level, 4)
	r.s.SetOnStored(func(_ int64, l slog.Level) { got <- l })
	r.log.Error("late")
	r.s.Close()
	select {
	case l := <-got:
		if l != slog.LevelError {
			t.Errorf("level %v", l)
		}
	default:
		t.Error("OnStored not called")
	}
}

func TestHandler_flattenAndRedact(t *testing.T) {
	r := newRig(Options{})
	long := strings.Repeat("é", maxValue) // 2 bytes each: the cap lands on a rune boundary or drops a half
	r.log.WithGroup("req").With("id", 7).Info("token ghp_abcdef sent",
		"err", errors.New("clone https://u:pw@github.com/o/r failed"),
		slog.Group("auth", slog.String("header", "Bearer xyz"), slog.Group("", slog.Bool("inline", true))),
		"long", long, "dur", time.Second)
	rec := r.queued()[0]
	if rec.Msg != "token [redacted] sent" {
		t.Errorf("msg %q", rec.Msg)
	}
	want := map[string]string{
		"req.id":          "7",
		"req.err":         "clone https://[redacted]@github.com/o/r failed",
		"req.auth.header": "[redacted]",
		"req.auth.inline": "true",
		"req.dur":         "1s",
	}
	for k, v := range want {
		if rec.Attrs[k] != v {
			t.Errorf("%s = %q, want %q", k, rec.Attrs[k], v)
		}
	}
	if l := rec.Attrs["req.long"]; len(l) > maxValue || len(l) < maxValue-1 || !strings.HasPrefix(long, l) {
		t.Errorf("long value %d bytes", len(l))
	}
}

// With the queue full the handler drops and counts, never waits.
func TestHandler_dropsOnAFullQueue(t *testing.T) {
	r := newRig(Options{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range queueSize + 10 {
			r.log.Info("m", "i", i)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the handler blocked on a full queue")
	}
	if n := r.s.dropped.Load(); n != 10 {
		t.Errorf("dropped %d, want 10", n)
	}
}

// The writer stores records queued before Attach, then a drop record, and calls OnStored once per batch with its
// highest id and level.
func TestAttach_batchInsertAndDrops(t *testing.T) {
	db := openDB(t)
	var mu sync.Mutex
	var stored []int64
	var levels []slog.Level
	r := newRig(Options{OnStored: func(id int64, l slog.Level) {
		mu.Lock()
		defer mu.Unlock()
		stored = append(stored, id)
		levels = append(levels, l)
	}})
	for i := range queueSize - 1 {
		r.log.Info("before attach", "i", i)
	}
	r.log.Error("last queued", "project", "p")
	for range 3 {
		r.log.Info("dropped")
	}
	r.s.Attach(t.Context(), db)
	r.s.Close()
	got := rows(t, db)
	if len(got) != queueSize+1 {
		t.Fatalf("stored %d, want %d", len(got), queueSize+1)
	}
	if got[0].Msg != "before attach" || got[0].Attrs["i"] != "0" || got[0].Level != "INFO" || got[0].Area != "server" {
		t.Errorf("first %+v", got[0])
	}
	var drop, after *Record
	for i := range got {
		switch got[i].Msg {
		case "log records dropped":
			drop = &got[i]
		case "last queued":
			after = &got[i]
		}
	}
	if drop == nil || drop.Level != "WARN" || drop.Area != "server" || drop.Attrs["count"] != "3" {
		t.Errorf("drop record %+v", drop)
	}
	if after == nil || after.Level != "ERROR" || str(after.Project) != "p" {
		t.Errorf("last queued %+v", after)
	}
	mu.Lock()
	defer mu.Unlock()
	// One call per batch: queueSize records in batches of batchSize (one more when Close cuts into the first), the drop
	// record riding along with the first.
	if n := queueSize / batchSize; len(stored) != n && len(stored) != n+1 {
		t.Fatalf("OnStored %d times for %d rows, want %d or %d", len(stored), len(got), n, n+1)
	}
	if !slices.IsSorted(stored) || stored[len(stored)-1] != got[len(got)-1].ID {
		t.Errorf("OnStored ids %v, last row id %d", stored, got[len(got)-1].ID)
	}
	// The first batch holds the drop record (warn), the last the error.
	if levels[0] != slog.LevelWarn || levels[len(levels)-1] != slog.LevelError {
		t.Errorf("levels %v", levels)
	}
	for _, l := range levels[1 : len(levels)-1] {
		if l != slog.LevelInfo {
			t.Errorf("levels %v", levels)
			break
		}
	}
}

// The writer inserts on its tick without Close.
func TestAttach_flushesOnTheTick(t *testing.T) {
	db := openDB(t)
	r := newRig(Options{})
	r.s.Attach(t.Context(), db)
	t.Cleanup(r.s.Close)
	r.log.Warn("ticked", "area", "helper")
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := rows(t, db); len(got) == 1 {
			if got[0].Area != "helper" || got[0].Msg != "ticked" {
				t.Errorf("row %+v", got[0])
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("nothing stored within 5s")
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func insertRow(t *testing.T, db *sql.DB, at time.Time) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), `INSERT INTO log_records (at, level, area, msg) VALUES (?, 'INFO', 'x', ?)`,
		store.Format(at), fmt.Sprint(at)); err != nil {
		t.Fatal(err)
	}
}

func TestAttach_prunesByAgeAndCount(t *testing.T) {
	db := openDB(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	insertRow(t, db, now.Add(-15*24*time.Hour))
	insertRow(t, db, now.Add(-14*24*time.Hour-time.Minute))
	for i := range 5 {
		insertRow(t, db, now.Add(-time.Duration(5-i)*time.Hour))
	}
	s := New(Options{Keep: 14 * 24 * time.Hour, MaxRows: 3, Now: func() time.Time { return now }})
	s.Attach(t.Context(), db)
	s.Close()
	got := rows(t, db)
	if len(got) != 3 {
		t.Fatalf("kept %d rows: %+v", len(got), got)
	}
	for i, rec := range got {
		if want := now.Add(-time.Duration(3-i) * time.Hour); !rec.At.Equal(want) {
			t.Errorf("row %d at %s, want %s", i, rec.At, want)
		}
	}
}

func TestAttach_insertErrorGoesToStderrOnce(t *testing.T) {
	db := openDB(t)
	var buf bytes.Buffer
	prev := errOut
	errOut = &buf
	t.Cleanup(func() { errOut = prev })
	r := newRig(Options{})
	r.log.Info("a")
	r.log.Info("b")
	if _, err := db.ExecContext(t.Context(), `DROP TABLE log_records`); err != nil {
		t.Fatal(err)
	}
	r.s.Attach(t.Context(), db)
	r.s.Close()
	if n := strings.Count(buf.String(), "log records not stored"); n != 1 {
		t.Errorf("stderr:\n%s", buf.String())
	}
}

func TestClose_withoutAttach(t *testing.T) {
	s := New(Options{})
	done := make(chan struct{})
	go func() {
		s.Close()
		s.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Close blocked without Attach")
	}
}

func TestRing(t *testing.T) {
	r := NewRing(3)
	if got := r.Lines(0); len(got) != 0 {
		t.Errorf("empty ring %q", got)
	}
	_, _ = r.Write([]byte("one\ntw"))
	if got := r.Lines(0); !slices.Equal(got, []string{"one"}) {
		t.Errorf("partial shown: %q", got)
	}
	_, _ = r.Write([]byte("o Bearer abc\n"))
	_, _ = r.Write([]byte("three\nfour\n"))
	if got := r.Lines(0); !slices.Equal(got, []string{"two [redacted]", "three", "four"}) {
		t.Errorf("all %q", got)
	}
	if got := r.Lines(2); !slices.Equal(got, []string{"three", "four"}) {
		t.Errorf("last 2 %q", got)
	}
	if got := r.Lines(10); len(got) != 3 {
		t.Errorf("more than held %q", got)
	}
}

func TestRing_concurrentWrites(t *testing.T) {
	r := NewRing(100)
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			for i := range 50 {
				_, _ = fmt.Fprintf(r, "g%d line %d\n", g, i)
			}
		})
	}
	wg.Wait()
	got := r.Lines(0)
	if len(got) != 100 {
		t.Fatalf("held %d", len(got))
	}
	for _, l := range got {
		if !strings.HasPrefix(l, "g") || !strings.Contains(l, " line ") {
			t.Errorf("torn line %q", l)
		}
	}
}

// A message is capped like an attr value.
func TestHandler_capsTheMessage(t *testing.T) {
	r := newRig(Options{})
	long := strings.Repeat("é", maxValue)
	r.log.Info(long)
	rec := r.queued()[0]
	if len(rec.Msg) > maxValue || len(rec.Msg) < maxValue-1 || !strings.HasPrefix(long, rec.Msg) {
		t.Errorf("message %d bytes", len(rec.Msg))
	}
	if !strings.Contains(r.out.String(), long) {
		t.Error("next got the message capped")
	}
}

// A failed insert puts the drop count back: the next flush that succeeds reports it.
func TestFlush_failedInsertKeepsTheDropCount(t *testing.T) {
	prev := errOut
	errOut = io.Discard
	t.Cleanup(func() { errOut = prev })
	s := New(Options{})
	s.dropped.Store(5)
	broken := openDB(t)
	if _, err := broken.ExecContext(t.Context(), `DROP TABLE log_records`); err != nil {
		t.Fatal(err)
	}
	s.flush(t.Context(), broken, nil)
	if n := s.dropped.Load(); n != 5 {
		t.Fatalf("dropped %d after a failed insert, want 5", n)
	}
	db := openDB(t)
	s.flush(t.Context(), db, nil)
	got := rows(t, db)
	if len(got) != 1 || got[0].Msg != "log records dropped" || got[0].Attrs["count"] != "5" || s.dropped.Load() != 0 {
		t.Errorf("rows %+v, dropped %d", got, s.dropped.Load())
	}
}
