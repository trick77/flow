package logstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/logging"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/store/storetest"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	return storetest.Open(t)
}

// rows reads every stored record, oldest first.
func rows(t *testing.T, db *sql.DB) []Record {
	t.Helper()
	rs, err := db.QueryContext(t.Context(), `SELECT id, at, level, area, msg, attrs, project FROM log_records ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rs.Close() }()
	var out []Record
	for rs.Next() {
		var r Record
		var at, attrs string
		var project sql.NullString
		if err := rs.Scan(&r.ID, &at, &r.Level, &r.Area, &r.Msg, &attrs, &project); err != nil {
			t.Fatal(err)
		}
		r.At = store.Parse(at)
		r.Attrs = map[string]string{}
		if err := json.Unmarshal([]byte(attrs), &r.Attrs); err != nil {
			t.Fatal(err)
		}
		if project.Valid {
			r.Project = &project.String
		}
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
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

// Info and up is stored, successful access lines are not; every record reaches next.
func TestHandler_levelAndAccessFilter(t *testing.T) {
	r := newRig(Options{})
	r.log.Debug("debug")
	r.log.Info("info")
	r.log.Error("error")
	r.log.Info("http_request", "status", 200)
	r.log.Warn("http_request", "status", 502)
	var summary []string
	for _, rec := range r.queued() {
		summary = append(summary, rec.Level+" "+rec.Msg)
	}
	if want := []string{"INFO info", "ERROR error", "WARN http_request"}; !slices.Equal(summary, want) {
		t.Errorf("stored %q, want %q", summary, want)
	}
	for _, m := range []string{"msg=debug", "msg=http_request status=200"} {
		if !strings.Contains(r.out.String(), m) {
			t.Errorf("next missed %q:\n%s", m, r.out.String())
		}
	}
}

// The area comes from the record, else the logger, else server; project, sandbox and session are columns; attrs
// bound to the context (the request_id) are stored, the record's own beating them.
func TestHandler_areaColumnsAndContext(t *testing.T) {
	r := newRig(Options{})
	r.log.Info("no area")
	r.log.With("area", "sandboxes").Info("overridden", "area", "janitor")
	r.log.With("project", "p1").Info("cols", "sandbox", "flow-p1", "session", "s1", "other", "x")
	ctx := logging.With(context.Background(), "request_id", "r1", "k", "bound")
	r.log.InfoContext(ctx, "served", "k", "own")
	got := r.queued()
	if got[0].Area != "server" || got[1].Area != "janitor" {
		t.Errorf("areas %q, %q", got[0].Area, got[1].Area)
	}
	c := got[2]
	if str(c.Project) != "p1" || str(c.Sandbox) != "flow-p1" || str(c.Session) != "s1" || len(c.Attrs) != 1 {
		t.Errorf("columns %s %s %s, attrs %+v", str(c.Project), str(c.Sandbox), str(c.Session), c.Attrs)
	}
	if got[3].Attrs["request_id"] != "r1" || got[3].Attrs["k"] != "own" {
		t.Errorf("bound attrs %+v", got[3].Attrs)
	}
}

func TestHandler_flattenAndRedact(t *testing.T) {
	r := newRig(Options{})
	long := strings.Repeat("é", maxValue) // 2 bytes each: the cap lands on a rune boundary or drops a half
	r.log.WithGroup("req").With("id", 7).Info("token ghp_abcdef sent",
		"err", errors.New("clone https://u:pw@github.com/o/r failed"),
		slog.Group("auth", slog.String("header", "Bearer xyz")), "long", long)
	rec := r.queued()[0]
	if rec.Msg != "token [redacted] sent" {
		t.Errorf("msg %q", rec.Msg)
	}
	for k, v := range map[string]string{
		"req.id":          "7",
		"req.err":         "clone https://[redacted]@github.com/o/r failed",
		"req.auth.header": "[redacted]",
	} {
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
	waittest.Done(t, "the handler on a full queue", done)
	if n := r.s.dropped.Load(); n != 10 {
		t.Errorf("dropped %d, want 10", n)
	}
}

// The writer stores records queued before Attach, then a drop record, and calls OnStored with the highest id.
func TestAttach_batchInsertAndDrops(t *testing.T) {
	db := openDB(t)
	var mu sync.Mutex
	var stored []int64
	r := newRig(Options{OnStored: func(id int64, _ slog.Level) {
		mu.Lock()
		defer mu.Unlock()
		stored = append(stored, id)
	}})
	for i := range queueSize - 1 {
		r.log.Info("before attach", "i", i)
	}
	r.log.Error("last queued", "project", "p")
	for range 3 {
		r.log.Info("dropped")
	}
	r.s.Attach(t.Context(), db)
	// All of it stored before Close, which gives the final flush only closeTimeout.
	waittest.For(t, "every queued record and the drop record stored", func() bool {
		var n int
		if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM log_records`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n >= queueSize+1
	})
	r.s.Close()
	got := rows(t, db)
	if len(got) != queueSize+1 {
		t.Fatalf("stored %d, want %d", len(got), queueSize+1)
	}
	var drop *Record
	for i := range got {
		if got[i].Msg == "log records dropped" {
			drop = &got[i]
		}
	}
	if drop == nil || drop.Level != "WARN" || drop.Attrs["count"] != "3" {
		t.Errorf("drop record %+v", drop)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(stored) == 0 || stored[len(stored)-1] != got[len(got)-1].ID {
		t.Errorf("OnStored ids %v, last row id %d", stored, got[len(got)-1].ID)
	}
}

// A database that takes nothing: the writer says so behind the tee, and none of it is queued for the writer again.
func TestWriter_ownFailuresGoPastTheTee(t *testing.T) {
	db := openDB(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	r := newRig(Options{})
	r.log.Info("lost")
	r.s.Attach(t.Context(), db)
	r.s.Close() // the writer has ended: out is ours again
	out := r.out.String()
	for _, want := range []string{`level=ERROR msg="log records not stored" area=logs count=1 err=`,
		`level=ERROR msg="pruning log records by age" area=logs err=`} {
		if strings.Count(out, want) != 1 {
			t.Errorf("no single %q in:\n%s", want, out)
		}
	}
	if q := r.queued(); len(q) != 0 {
		t.Errorf("queued again: %+v", q)
	}
}

func TestAttach_prunesByAgeAndCount(t *testing.T) {
	db := openDB(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{now.Add(-15 * 24 * time.Hour), now.Add(-3 * time.Hour), now.Add(-2 * time.Hour),
		now.Add(-time.Hour)} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO log_records (at, level, area, msg) VALUES (?, 'INFO', 'x', ?)`,
			store.Format(at), fmt.Sprint(at)); err != nil {
			t.Fatal(err)
		}
	}
	s := New(Options{Keep: 14 * 24 * time.Hour, MaxRows: 2, Now: func() time.Time { return now }})
	s.Attach(t.Context(), db)
	s.Close()
	got := rows(t, db)
	if len(got) != 2 || !got[0].At.Equal(now.Add(-2*time.Hour)) || !got[1].At.Equal(now.Add(-time.Hour)) {
		t.Fatalf("kept %+v", got)
	}
}
