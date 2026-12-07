package supervisor

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/layout"
)

// logReadRig is a supervisor on a temporary root with the logs directory and a directory outside the volumes.
type logReadRig struct {
	root, outside string
	s             *Supervisor
}

func newLogReadRig(t *testing.T) *logReadRig {
	t.Helper()
	root := t.TempDir()
	r := &logReadRig{root: root, outside: filepath.Join(root, "outside")}
	for _, d := range []string{filepath.Join(root, layout.Logs), r.outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.s = New(Options{Root: root, Run: &fakeRun{}, Log: slog.New(slog.DiscardHandler)})
	return r
}

// writeLog writes a log at p holding one event of session id and returns its writer, still open.
func writeLog(t *testing.T, p, id string) *eventlog.Writer {
	t.Helper()
	w, _, err := eventlog.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	appendStatus(t, w, id)
	return w
}

func appendStatus(t *testing.T, w *eventlog.Writer, id string) {
	t.Helper()
	e, err := event.New(id, event.KindSessionStatus, time.Unix(0, 0), event.SessionStatusChanged{Status: "idle"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(e); err != nil {
		t.Fatal(err)
	}
}

// refused checks that both reads of session id's log fail and yield no event: with errEventLog for a refused file,
// with anchor's error (not a missing log) for a refused directory.
func (r *logReadRig) refused(t *testing.T, id string, file bool) {
	t.Helper()
	isRefusal := func(err error) bool {
		if file {
			return errors.Is(err, errEventLog)
		}
		return err != nil && !errors.Is(err, os.ErrNotExist)
	}
	if evs, err := r.s.eventLogReader(id).Read(0, 0); !isRefusal(err) || len(evs) != 0 {
		t.Errorf("Read = %d events, %v; want a refusal", len(evs), err)
	}
	done := make(chan error, 1)
	go func() {
		done <- r.s.eventLogReader(id).Follow(t.Context(), 0, nil, func(event.Event) bool {
			t.Error("Follow yielded an event of a refused log")
			return true
		}, nil)
	}()
	select {
	case err := <-done:
		if !isRefusal(err) {
			t.Errorf("Follow = %v, want a refusal", err)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("Follow kept going on a refused log")
	}
}

// The reader reads the log and follows an append; a missing log or directory is a log not there yet.
func TestEventLogReader_readsAndFollows(t *testing.T) {
	r := newLogReadRig(t)
	if evs, err := r.s.eventLogReader("s0").Read(0, 0); err != nil || evs != nil {
		t.Fatalf("missing log: %v, %v", evs, err)
	}
	w := writeLog(t, r.s.p(layout.EventLog("s1")), "s1")
	evs, err := r.s.eventLogReader("s1").Read(0, 0)
	if err != nil || len(evs) != 1 {
		t.Fatalf("Read = %d events, %v", len(evs), err)
	}
	wake := make(chan struct{}, 1)
	got := make(chan int64, 4)
	done := make(chan error, 1)
	go func() {
		done <- r.s.eventLogReader("s1").Follow(t.Context(), 1, wake, func(e event.Event) bool {
			got <- e.Seq
			return false
		}, nil)
	}()
	appendStatus(t, w, "s1")
	wake <- struct{}{}
	select {
	case s := <-got:
		if s != 2 {
			t.Errorf("followed seq %d, want 2", s)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("no event followed across an append")
	}
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// events.jsonl replaced by a link to a valid log outside the session directory is refused, never read.
func TestEventLogReader_refusesALinkedLog(t *testing.T) {
	r := newLogReadRig(t)
	target := filepath.Join(r.outside, "events.jsonl")
	writeLog(t, target, "s1")
	p := r.s.p(layout.EventLog("s1"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	r.refused(t, "s1", true)
}

// The session's log directory replaced by a link to a directory with a valid log is refused, never read.
func TestEventLogReader_refusesALinkedDirectory(t *testing.T) {
	r := newLogReadRig(t)
	writeLog(t, filepath.Join(r.outside, "events.jsonl"), "s1")
	if err := os.Symlink(r.outside, r.s.p(layout.SessionLogDir("s1"))); err != nil {
		t.Fatal(err)
	}
	r.refused(t, "s1", false)
}

// A log with a second name (a hard link to a file root can read) is refused.
func TestEventLogReader_refusesAHardLink(t *testing.T) {
	r := newLogReadRig(t)
	target := filepath.Join(r.outside, "events.jsonl")
	writeLog(t, target, "s1")
	p := r.s.p(layout.EventLog("s1"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, p); err != nil {
		t.Fatal(err)
	}
	r.refused(t, "s1", true)
}
