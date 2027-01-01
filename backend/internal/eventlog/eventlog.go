// Package eventlog writes and reads a session's append-only event log (layout.EventLog): one event.Event per line,
// seq from 1 without gaps, a single writer holding an exclusive flock, a torn last line truncated by the writer on
// open, readers that seek by a sparse seq index and follow by polling, woken early by the host's appended frames.
// docs/events.md has the format. Owner: flowd runtime area.
package eventlog

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/event"
)

// ErrLocked is Open's refusal when another writer holds the log.
var ErrLocked = errors.New("eventlog: held by another writer")

// ErrCorrupt is Open's refusal of a log with an unreadable line before its last one: cutting there would drop the
// valid events after it, skipping it would break the gapless seqs every reader relies on. The log stays untouched for
// the owner to look at.
var ErrCorrupt = errors.New("eventlog: unreadable line inside the log")

// SyncInterval bounds how long an appended line may wait for its fsync while a turn runs.
const SyncInterval = time.Second

// Writer is the one writer of a log.
type Writer struct {
	mu   sync.Mutex
	f    logFile
	last int64
	// end is the offset after the last complete line: a failed write is cut back to it.
	end    int64
	dirty  bool
	synced time.Time
	// syncFailed: the last sync failed; a streak is logged once, at its first.
	syncFailed bool
}

// logFile is what the Writer needs of its file (an *os.File; tests put a failing one in).
type logFile interface {
	io.Writer
	Truncate(size int64) error
	Seek(offset int64, whence int) (int64, error)
	Sync() error
	Close() error
}

// Open opens or creates the log at path for appending, takes the exclusive lock, cuts a torn last line and returns
// every complete event in it, so the caller can rebuild its state. Directories are created as needed.
func Open(path string) (*Writer, []event.Event, error) {
	path = filepath.Clean(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, nil, err
	}
	// 0644: flowd (root) and Flow's readers only read it; the log is the conversation, not a secret beyond the
	// sandbox. The session host masks known secrets in content events before it appends them; the writer writes
	// what it is given.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644) //nolint:gosec // see above
	if err != nil {
		return nil, nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, nil, fmt.Errorf("%w: %s", ErrLocked, path)
		}
		return nil, nil, err
	}
	events, good, err := scan(f)
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if err := f.Truncate(good); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if _, err := f.Seek(good, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	w := &Writer{f: f, end: good, synced: time.Now()}
	if n := len(events); n > 0 {
		w.last = events[n-1].Seq
	}
	return w, events, nil
}

// scan reads complete lines from the start; good is the offset after the last complete, parseable line. An
// unparseable line is cut (Open truncates to good) only when nothing complete follows it: that is a torn tail. One
// with complete lines after it is ErrCorrupt.
func scan(r io.ReadSeeker) ([]event.Event, int64, error) {
	if _, err := r.Seek(0, io.SeekStart); err != nil {
		return nil, 0, err
	}
	br := bufio.NewReaderSize(r, 64<<10)
	var events []event.Event
	var good int64
	bad := -1 // number of the first unparseable line, -1 for none
	for n := 1; ; n++ {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			if bad >= 0 {
				return nil, 0, fmt.Errorf("%w: line %d", ErrCorrupt, bad)
			}
			e, perr := event.ParseLine(line)
			if perr != nil {
				bad = n
			} else {
				events = append(events, e)
				good += int64(len(line))
			}
		}
		if err == io.EOF {
			return events, good, nil
		}
		if err != nil {
			return nil, 0, err
		}
	}
}

// LastSeq is the seq of the last event written.
func (w *Writer) LastSeq() int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last
}

// Append numbers e with the next seq and writes it as one line. A turn.ended is synced at once; other lines within
// SyncInterval (Sync is called by the writer's owner on a ticker).
func (w *Writer) Append(e event.Event) (event.Event, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return event.Event{}, os.ErrClosed
	}
	e.Seq = w.last + 1
	line, err := e.Line()
	if err != nil {
		return event.Event{}, err
	}
	if n, err := w.f.Write(line); err != nil || n != len(line) {
		if err == nil {
			err = io.ErrShortWrite
		}
		// A fragment left in the file would glue the next line onto itself and stop every reader there. Cut it;
		// if even that fails, close: the next Open truncates the torn tail.
		if terr := w.cut(); terr != nil {
			_ = w.f.Close()
			w.f = nil
			return event.Event{}, errors.Join(err, terr)
		}
		return event.Event{}, err
	}
	w.end += int64(len(line))
	w.last = e.Seq
	w.dirty = true
	if e.Kind == event.KindTurnEnded || time.Since(w.synced) >= SyncInterval {
		w.syncLocked()
	}
	return e, nil
}

// cut drops whatever follows the last complete line; callers hold mu.
func (w *Writer) cut() error {
	if err := w.f.Truncate(w.end); err != nil {
		return err
	}
	_, err := w.f.Seek(w.end, io.SeekStart)
	return err
}

// Sync flushes appended lines to disk if any are pending.
func (w *Writer) Sync() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.syncLocked()
}

func (w *Writer) syncLocked() {
	if w.dirty && w.f != nil {
		err := w.f.Sync()
		if err != nil && !w.syncFailed {
			slog.Error("event log sync failed, its last lines may be lost", "last", w.last, logging.Err(err))
		}
		// Not tried again for the same lines: the kernel reports lost pages once, the next fsync passes without them.
		w.dirty, w.syncFailed = false, err != nil
	}
	w.synced = time.Now()
}

// Close syncs and releases the lock.
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	w.syncLocked()
	err := w.f.Close()
	w.f = nil
	return err
}

// indexEvery is the sparse index's stride: one offset per this many lines.
const indexEvery = 256

// Reader reads one log by seq. It keeps a sparse index (seq -> offset) built as it reads, so a later read from a
// high seq seeks instead of rescanning.
type Reader struct {
	path  string
	open  func() (*os.File, error)
	mu    sync.Mutex
	index []int64 // index[i] is the offset of the line with seq i*indexEvery+1
}

// NewReader returns a reader of the log at path, opened with os.Open.
func NewReader(path string) *Reader {
	return NewReaderOpen(path, func() (*os.File, error) { return os.Open(path) }) //nolint:gosec // caller's path
}

// NewReaderOpen returns a reader of the log at path (named in logs only) that opens it with open each time it reads:
// a reader in a directory another user owns supplies one that follows no link. An error open returns that matches
// os.ErrNotExist is a log not there yet; any other ends Follow and fails Read.
func NewReaderOpen(path string, open func() (*os.File, error)) *Reader {
	return &Reader{path: path, open: open, index: []int64{0}}
}

// PollInterval is how often Follow looks for new lines when nothing wakes it.
const PollInterval = 250 * time.Millisecond

// maxReadFailures is how many failed reads in a row Follow passes over before it ends with the read's error: a
// descriptor that keeps failing is not read again for good, the caller dials anew.
const maxReadFailures = 10

// Follow yields the events after seq after in order, then every new one as it is appended, until ctx ends or
// yield returns false, or, read to its end, the file it follows is removed (an archived session's log): a caller that
// wants more opens anew. wake (may be nil) makes it look at once. A missing file is waited for. caughtUp (may be nil) is
// called once, the first time a read reaches the end of the log or finds no log, with the log's last seq (0 for no
// log): below after when a crash lost lines the caller has seen.
func (r *Reader) Follow(ctx context.Context, after int64, wake <-chan struct{}, yield func(event.Event) bool,
	caughtUp func(last int64)) error {
	var f *os.File
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	var offset int64
	var last int64
	track := func(e event.Event) bool {
		last = e.Seq
		return e.Seq <= after || yield(e)
	}
	failed := 0 // failed reads in a row: the streak is logged once, at its first
	for {
		if f == nil {
			var err error
			f, err = r.open()
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if f != nil {
				offset = r.seek(after)
			} else if caughtUp != nil {
				// An absent log is read to its end.
				caughtUp(0)
				caughtUp = nil
			}
		}
		if f != nil {
			var stop bool
			var err error
			offset, stop, err = r.readFrom(f, offset, 0, track) // every line: last counts those before after too
			if err == nil && !stop && caughtUp != nil {
				caughtUp(last)
				caughtUp = nil
			}
			// A failed read of the file is passed over: the next look reads again from the last complete line, up to
			// maxReadFailures in a row, then the follow ends with it. An unreadable line or a failed seek ends the
			// follow. Logged at the first failure of a streak only: a read that keeps failing would else log every
			// PollInterval.
			if errors.Is(err, errRead) {
				if failed == 0 {
					slog.Warn("event log read failed, retrying", "path", r.path, logging.Err(err))
				}
				if failed++; failed < maxReadFailures {
					err = nil
				}
			} else {
				failed = 0
			}
			if err != nil || stop {
				return err
			}
			if failed == 0 && removed(f) {
				return nil
			}
		}
		t := time.NewTimer(PollInterval)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil
		case <-wake:
		case <-t.C:
		}
		t.Stop()
	}
}

// removed reports whether f has no name left in any directory.
func removed(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	return ok && st.Nlink == 0
}

// Read returns the events after seq after that are in the log now (at most limit, 0 for all).
func (r *Reader) Read(after int64, limit int) ([]event.Event, error) {
	f, err := r.open()
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []event.Event
	_, _, err = r.readFrom(f, r.seek(after), after, func(e event.Event) bool {
		out = append(out, e)
		return limit <= 0 || len(out) < limit
	})
	return out, err
}

// seek returns the indexed offset at or before the line after seq after.
func (r *Reader) seek(after int64) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.index[min(int(after/indexEvery), len(r.index)-1)]
}

// errRead marks a failed read of the log file, as opposed to an unreadable line in it.
var errRead = errors.New("eventlog: reading the log")

// readFrom reads complete lines from offset, a line's start, and yields those after seq after. It returns the offset
// after the last complete line read and stop, true when yield returned false. A failed read (errRead) returns the
// offset of the line it cut, to read again from.
func (r *Reader) readFrom(f *os.File, offset, after int64, yield func(event.Event) bool) (int64, bool, error) {
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return offset, false, err
	}
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		// ReadBytes fails exactly when the line does not end in '\n': at the end (io.EOF, or a line still being
		// written) or on a failed read.
		line, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			return offset, false, nil
		}
		if err != nil {
			return offset, false, fmt.Errorf("%w: %w", errRead, err)
		}
		e, perr := event.ParseLine(bytes.Clone(line))
		if perr != nil {
			return offset, false, perr
		}
		r.note(e.Seq, offset)
		offset += int64(len(line))
		if e.Seq > after && !yield(e) {
			return offset, true, nil
		}
	}
}

func (r *Reader) note(seq, offset int64) {
	if (seq-1)%indexEvery != 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if i := int((seq - 1) / indexEvery); i == len(r.index) {
		r.index = append(r.index, offset)
	}
}
