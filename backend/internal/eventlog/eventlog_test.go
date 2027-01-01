package eventlog

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
)

func ev(t *testing.T, kind event.EventKind, payload any) event.Event {
	t.Helper()
	e, err := event.New("s1", kind, time.Unix(0, 0), payload)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestWriter_numbersLocksAndCutsATornLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s1", "events.jsonl")
	w, evs, err := Open(path)
	if err != nil || len(evs) != 0 {
		t.Fatalf("Open = %v, %d events", err, len(evs))
	}
	for range 3 {
		if _, err := w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "working"})); err != nil {
			t.Fatal(err)
		}
	}
	e, err := w.Append(ev(t, event.KindTurnEnded, event.TurnEnded{Outcome: "completed"}))
	if err != nil || e.Seq != 4 || w.LastSeq() != 4 {
		t.Fatalf("Append = %d, %v; last %d", e.Seq, err, w.LastSeq())
	}
	if _, _, err := Open(path); !errors.Is(err, ErrLocked) {
		t.Errorf("second writer: %v, want ErrLocked", err)
	}
	w.Sync()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// A crash mid-write leaves half a line.
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"v":1,"seq":5,"ki`)
	_ = f.Close()

	w, evs, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	if len(evs) != 4 || w.LastSeq() != 4 {
		t.Fatalf("reopen: %d events, last %d", len(evs), w.LastSeq())
	}
	e, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "done"}))
	if e.Seq != 5 {
		t.Errorf("seq after the torn line = %d, want 5", e.Seq)
	}
	got, err := NewReader(path).Read(0, 0)
	if err != nil || len(got) != 5 {
		t.Fatalf("Read = %d, %v", len(got), err)
	}
}

// halfWriter writes half of the next line and fails, as a full disk does.
type halfWriter struct {
	logFile
	failed bool
}

func (h *halfWriter) Write(p []byte) (int, error) {
	if h.failed {
		return h.logFile.Write(p)
	}
	h.failed = true
	n, _ := h.logFile.Write(p[:len(p)/2])
	return n, errors.New("no space left on device")
}

// A failed write leaves no fragment: the next line starts clean and every reader keeps reading.
func TestWriter_cutsAFailedWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "idle"}))
	w.f = &halfWriter{logFile: w.f}
	if _, err := w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "working"})); err == nil {
		t.Fatal("a failed write reported success")
	}
	e, err := w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "done"}))
	if err != nil || e.Seq != 2 {
		t.Fatalf("append after the failure: seq %d, %v (the failed one must not use a seq)", e.Seq, err)
	}
	got, err := NewReader(path).Read(0, 0)
	if err != nil || len(got) != 2 || got[1].Seq != 2 {
		t.Fatalf("read after a failed write: %d events, %v", len(got), err)
	}
}

// unsynced is a log file whose Sync fails while fail is on.
type unsynced struct {
	logFile
	fail bool
}

func (u *unsynced) Sync() error {
	if u.fail {
		return errors.New("input/output error")
	}
	return u.logFile.Sync()
}

// The kernel reports lost pages to one fsync only: a failed sync is logged, a streak of them once.
func TestWriter_logsAFailedSync(t *testing.T) {
	var logged bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(prev)
	w, _, err := Open(filepath.Join(t.TempDir(), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	f := &unsynced{logFile: w.f}
	w.f = f
	for i, step := range []struct {
		fail bool
		want int // lines logged by then
	}{{true, 1}, {true, 1}, {false, 1}, {true, 2}} {
		f.fail = step.fail
		if _, err := w.Append(ev(t, event.KindTurnEnded, event.TurnEnded{Outcome: "completed"})); err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(logged.String(), "input/output error"); got != step.want {
			t.Errorf("sync %d: %d lines logged, want %d:\n%s", i+1, got, step.want, logged.String())
		}
	}
}

// syncCounter counts the syncs of a log file.
type syncCounter struct {
	logFile
	syncs int
}

func (c *syncCounter) Sync() error {
	c.syncs++
	return c.logFile.Sync()
}

// A turn's end is on disk when Append returns, not only at the owner's next tick.
func TestWriter_syncsATurnsEndAtOnce(t *testing.T) {
	w, _, err := Open(filepath.Join(t.TempDir(), "events.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	c := &syncCounter{logFile: w.f}
	w.f = c
	w.synced = time.Now().Add(time.Hour) // the interval never asks for the sync
	if _, err := w.Append(ev(t, event.KindTurnEnded, event.TurnEnded{Outcome: "completed"})); err != nil {
		t.Fatal(err)
	}
	if c.syncs != 1 {
		t.Errorf("%d syncs after turn.ended, want 1", c.syncs)
	}
}

// Damage in the middle of a log is refused, never repaired by cutting: the valid events after it stay on disk.
func TestOpen_refusesDamageInTheMiddle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w, _, _ := Open(path)
	for range 3 {
		_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "working"}))
	}
	_ = w.Close()
	b, _ := os.ReadFile(path)
	lines := strings.SplitAfter(string(b), "\n")
	damaged := lines[0] + strings.Repeat("x", len(lines[1])-1) + "\n" + lines[2]
	if err := os.WriteFile(path, []byte(damaged), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(path); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Open over damage in the middle: %v, want ErrCorrupt", err)
	}
	if after, _ := os.ReadFile(path); string(after) != damaged {
		t.Error("Open changed a log with damage in the middle")
	}
}

func TestReader_seeksAndFollows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r := NewReader(path)
	if got, err := r.Read(0, 0); err != nil || got != nil {
		t.Fatalf("missing log: %v, %v", got, err)
	}
	w, _, _ := Open(path)
	defer w.Close()
	for range 600 {
		_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "working"}))
	}
	if got, _ := r.Read(0, 10); len(got) != 10 || got[9].Seq != 10 {
		t.Fatalf("limited read: %d", len(got))
	}
	got, _ := r.Read(590, 0)
	if len(got) != 10 || got[0].Seq != 591 {
		t.Fatalf("read after 590: %d from %d", len(got), got[0].Seq)
	}

	ctx, cancel := context.WithTimeout(context.Background(), waittest.HangGuard)
	defer cancel()
	wake := make(chan struct{}, 1)
	var seen []int64
	caught := make(chan int64, 1)
	done := make(chan error, 1)
	go func() {
		done <- r.Follow(ctx, 598, wake, func(e event.Event) bool {
			seen = append(seen, e.Seq)
			return e.Seq < 602
		}, func(last int64) { caught <- last })
	}()
	if last := waittest.Recv(t, "Follow caught up", caught); last != 600 {
		t.Errorf("caughtUp(%d), want 600", last)
	}
	_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "done"}))
	wake <- struct{}{}
	_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "done"}))
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(seen) != 4 || seen[0] != 599 || seen[3] != 602 {
		t.Errorf("followed %v", seen)
	}
}

// A follow from a seq the log does not reach any more (a crash lost its last lines) names the log's real end, not the
// seq asked for; without a log, 0.
func TestReader_followNamesTheLogsRealEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	end := func(after int64) int64 {
		ctx, cancel := context.WithCancel(t.Context())
		got := int64(-1)
		if err := NewReader(path).Follow(ctx, after, nil, func(e event.Event) bool {
			t.Errorf("seq %d yielded after %d", e.Seq, after)
			return false
		}, func(last int64) { got = last; cancel() }); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := end(7); got != 0 {
		t.Errorf("no log: end %d, want 0", got)
	}
	w, _, _ := Open(path)
	defer w.Close()
	for range 2*indexEvery + 3 {
		_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "working"}))
	}
	for _, after := range []int64{w.LastSeq(), w.LastSeq() + 1, 10 * indexEvery} {
		if got := end(after); got != w.LastSeq() {
			t.Errorf("after %d: end %d, want %d", after, got, w.LastSeq())
		}
	}
}

// A follow of a log that is removed (an archived session's) ends, after the events it has not yielded yet.
func TestReader_followEndsOnceTheLogIsRemoved(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "s1")
		path := filepath.Join(dir, "events.jsonl")
		w, _, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var seen []int64
		done := make(chan error, 1)
		go func() {
			done <- NewReader(path).Follow(ctx, 0, nil, func(e event.Event) bool {
				seen = append(seen, e.Seq)
				return true
			}, nil)
		}()
		time.Sleep(time.Minute) // a quiet log is no removed one
		synctest.Wait()
		if len(done) != 0 {
			t.Fatalf("follow of a quiet log ended: %v", <-done)
		}
		_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "idle"}))
		_ = w.Close()
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		select {
		case err := <-done:
			if err != nil || len(seen) != 1 {
				t.Errorf("follow ended with %v after events %v, want nil after event 1", err, seen)
			}
		default:
			t.Error("still following a minute after the log was removed")
		}
	})
}

// A reader made with NewReaderOpen opens the log only through its opener: a refusal fails Read and ends Follow at
// once (no retry).
func TestNewReaderOpen_opensThroughTheOpener(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	refused := errors.New("refused")
	r := NewReaderOpen(path, func() (*os.File, error) { return nil, refused })
	if evs, err := r.Read(0, 0); !errors.Is(err, refused) || evs != nil {
		t.Errorf("Read through a refusing opener: %v, %v", evs, err)
	}
	if err := r.Follow(t.Context(), 0, nil, func(event.Event) bool { return true }, nil); !errors.Is(err, refused) {
		t.Errorf("Follow through a refusing opener: %v", err)
	}
}
