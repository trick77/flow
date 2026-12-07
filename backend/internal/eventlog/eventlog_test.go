package eventlog

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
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
	if _, err := w.Append(e); err == nil {
		t.Error("append after close succeeded")
	}
	if err := w.Close(); err != nil {
		t.Error(err)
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
	for i, e := range got {
		if e.Seq != int64(i+1) {
			t.Errorf("event %d has seq %d", i, e.Seq)
		}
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

func TestOpen_cutsGarbage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w, _, _ := Open(path)
	_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "idle"}))
	_ = w.Close()
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	_, _ = f.WriteString("not json\n")
	_ = f.Close()
	w, evs, err := Open(path)
	if err != nil || len(evs) != 1 {
		t.Fatalf("Open = %d, %v", len(evs), err)
	}
	_ = w.Close()
	if _, _, err := Open(filepath.Join(path, "x")); err == nil {
		t.Error("opened a log below a file")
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
	if got, _ := r.Read(0, 0); len(got) != 600 {
		t.Fatalf("full read: %d", len(got))
	}
	if len(r.index) != 3 {
		t.Errorf("index has %d entries, want 3", len(r.index))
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

func TestFollow_waitsForTheFileAndStopsWithTheContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan int64, 4)
	caught := make(chan int64, 4)
	done := make(chan error, 1)
	go func() {
		done <- NewReader(path).Follow(ctx, 0, nil, func(e event.Event) bool { got <- e.Seq; return true },
			func(last int64) { caught <- last })
	}()
	// An absent log is read to its end: caughtUp fires before the file exists.
	select {
	case l := <-caught:
		if l != 0 {
			t.Errorf("caughtUp(%d) on an absent log, want 0", l)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("no caughtUp while the log is absent")
	}
	w, _, _ := Open(path)
	defer w.Close()
	_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "idle"}))
	select {
	case s := <-got:
		if s != 1 {
			t.Errorf("seq %d", s)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("no event from a file created after Follow started")
	}
	// The first read of the file that appeared reaches its end too: no second caughtUp.
	time.Sleep(2 * PollInterval)
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
	close(caught)
	for l := range caught {
		t.Errorf("caughtUp(%d) again once the file appeared", l)
	}
}

// A read that fails (here: the path is a directory) is an error of Read, never a short result that looks complete.
// Follow passes it over and looks again at its next poll, until maxReadFailures in a row end it with the read's error.
func TestReader_failedRead(t *testing.T) {
	dir := t.TempDir()
	if evs, err := NewReader(dir).Read(0, 0); err == nil {
		t.Fatalf("Read of an unreadable log: %v, no error", evs)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*PollInterval)
	defer cancel()
	if err := NewReader(dir).Follow(ctx, 0, nil, func(event.Event) bool { return true }, nil); err != nil {
		t.Errorf("Follow ended on a failed read: %v", err)
	}
	// A closed wake makes every look come at once: the streak reaches its bound without the polls' wait.
	wake := make(chan struct{})
	close(wake)
	done := make(chan error, 1)
	go func() {
		done <- NewReader(dir).Follow(t.Context(), 0, wake, func(event.Event) bool { return true }, func(int64) {
			t.Error("caughtUp on a log that never read to its end")
		})
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errRead) {
			t.Errorf("Follow after failed reads in a row: %v, want a read error", err)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("Follow kept retrying a read that always fails")
	}
}

// A reader made with NewReaderOpen opens the log only through its opener: a refusal fails Read and ends Follow at
// once (no retry), a not-exist error is a log not there yet, and a file it returns is read and followed.
func TestNewReaderOpen_opensThroughTheOpener(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "idle"}))

	refused := errors.New("refused")
	calls := 0
	r := NewReaderOpen(path, func() (*os.File, error) { calls++; return nil, refused })
	if evs, err := r.Read(0, 0); !errors.Is(err, refused) || evs != nil {
		t.Errorf("Read through a refusing opener: %v, %v", evs, err)
	}
	if err := r.Follow(t.Context(), 0, nil, func(event.Event) bool {
		t.Error("event from a refused log")
		return true
	}, nil); !errors.Is(err, refused) {
		t.Errorf("Follow through a refusing opener: %v", err)
	}
	if calls != 2 {
		t.Errorf("opener called %d times, want 2", calls)
	}

	absent := NewReaderOpen(path, func() (*os.File, error) { return nil, os.ErrNotExist })
	if evs, err := absent.Read(0, 0); err != nil || evs != nil {
		t.Errorf("Read of an absent log: %v, %v", evs, err)
	}

	ok := NewReaderOpen(path, func() (*os.File, error) { return os.Open(path) })
	if evs, err := ok.Read(0, 0); err != nil || len(evs) != 1 {
		t.Errorf("Read through os.Open: %d events, %v", len(evs), err)
	}
}

// caughtUp fires once, after the events in the log past the position were yielded, with the last one's seq; later
// polls and appends do not fire it again.
func TestFollow_caughtUpOnceAtTheEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	w, _, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	for range 5 {
		_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "working"}))
	}
	ctx, cancel := context.WithCancel(t.Context())
	wake := make(chan struct{}, 1)
	got := make(chan string, 16)
	done := make(chan error, 1)
	go func() {
		done <- NewReader(path).Follow(ctx, 2, wake,
			func(e event.Event) bool { got <- "e" + strconv.FormatInt(e.Seq, 10); return true },
			func(last int64) { got <- "c" + strconv.FormatInt(last, 10) })
	}()
	next := func() string {
		t.Helper()
		select {
		case s := <-got:
			return s
		case <-time.After(waittest.HangGuard):
			t.Fatal("Follow yielded nothing")
			return ""
		}
	}
	var seen []string
	for range 4 {
		seen = append(seen, next())
	}
	for range 2 {
		_, _ = w.Append(ev(t, event.KindSessionStatus, event.SessionStatusChanged{Status: "idle"}))
		wake <- struct{}{}
		seen = append(seen, next())
	}
	time.Sleep(2 * PollInterval)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	close(got)
	for s := range got {
		seen = append(seen, s)
	}
	if want := "e3 e4 e5 c5 e6 e7"; strings.Join(seen, " ") != want {
		t.Errorf("followed %q, want %q", strings.Join(seen, " "), want)
	}

	// Nothing past the position: caughtUp names the position itself.
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	last := make(chan int64, 1)
	go func() {
		done <- NewReader(path).Follow(ctx, 7, nil, func(event.Event) bool { return true },
			func(l int64) { last <- l })
	}()
	select {
	case l := <-last:
		if l != 7 {
			t.Errorf("caughtUp(%d) at the end, want 7", l)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("no caughtUp from a follow at the end of the log")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
