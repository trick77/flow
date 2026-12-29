package land

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// queue is the landings of one clone in the order they came: a directory with a numbered ticket file per landing.
// Every session's worktree of a project hangs on the same clone, so its git directory is the place they all see.
// A ticket counts while its process holds the file's flock: the kernel drops that with the process, however it ends,
// so no landing blocks the others for good and nothing needs a timeout.
type queue struct{ dir string }

// entry is what a ticket says about its landing.
type entry struct {
	PR    int      `json:"pr"`
	Files []string `json:"files"`
	PID   int      `json:"pid,omitempty"`
	// Since is when its turn came, zero while it waits: a long wait is no sign that it hangs.
	Since time.Time `json:"since,omitzero"`
}

// ticket is this process's place.
type ticket struct {
	q   queue
	n   int
	e   entry
	f   *os.File
	own string
}

const ticketExt = ".json"

// locked runs f alone among the processes that use the queue.
func (q queue) locked(f func() error) error {
	if err := os.MkdirAll(q.dir, 0o750); err != nil {
		return err
	}
	l, err := os.OpenFile(filepath.Join(q.dir, "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	if err := flock(l, syscall.LOCK_EX); err != nil {
		return err
	}
	return f()
}

// flock retries what a signal interrupted.
func flock(f *os.File, how int) error {
	for {
		err := syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// enter takes the next place.
func (q queue) enter(e entry) (*ticket, error) {
	t := &ticket{q: q, e: e}
	err := q.locked(func() error {
		names, err := q.numbers()
		if err != nil {
			return err
		}
		t.n = 1
		if len(names) > 0 {
			t.n = names[len(names)-1] + 1
		}
		t.own = q.file(t.n)
		if t.f, err = os.OpenFile(t.own, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
			return err
		}
		if err := flock(t.f, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return err
		}
		return json.NewEncoder(t.f).Encode(e)
	})
	if err != nil {
		if t.f != nil {
			t.leave()
		}
		return nil, fmt.Errorf("landing queue: %w", err)
	}
	return t, nil
}

// starts writes down that the landing's turn came.
func (t *ticket) starts(now time.Time) error {
	t.e.Since = now
	b, err := json.Marshal(t.e)
	if err != nil {
		return err
	}
	// In place, the flock hangs on this file; the entry only grew, so nothing of the old one is left behind it.
	err = t.q.locked(func() error {
		_, err := t.f.WriteAt(b, 0)
		return err
	})
	if err != nil {
		return fmt.Errorf("landing queue: %w", err)
	}
	return nil
}

// leave gives the place up.
func (t *ticket) leave() {
	_ = os.Remove(t.own)
	_ = t.f.Close()
}

// ahead are the landings this one waits for, in order: those that came before it and share something with it.
func (t *ticket) ahead() ([]entry, error) {
	var out []entry
	err := t.q.locked(func() error {
		numbers, err := t.q.numbers()
		if err != nil {
			return err
		}
		for _, n := range numbers {
			if n >= t.n {
				break
			}
			e, alive, err := t.q.read(n)
			if err != nil {
				return err
			}
			if alive && len(shared(e.Files, t.e.Files)) > 0 {
				out = append(out, e)
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("landing queue: %w", err)
	}
	return out, nil
}

// read is ticket n and whether its process lives; one whose process is gone is removed. Under the queue's lock.
func (q queue) read(n int) (entry, bool, error) {
	f, err := os.Open(q.file(n))
	if errors.Is(err, os.ErrNotExist) {
		return entry{}, false, nil // left meanwhile: leaving takes no lock
	}
	if err != nil {
		return entry{}, false, err
	}
	defer func() { _ = f.Close() }()
	switch err := flock(f, syscall.LOCK_SH|syscall.LOCK_NB); {
	case err == nil:
		_ = os.Remove(f.Name())
		return entry{}, false, nil
	case !errors.Is(err, syscall.EWOULDBLOCK):
		return entry{}, false, err
	}
	var e entry
	if err := json.NewDecoder(f).Decode(&e); err != nil {
		return entry{}, false, fmt.Errorf("ticket %s: %w", f.Name(), err)
	}
	return e, true, nil
}

func (q queue) file(n int) string { return filepath.Join(q.dir, fmt.Sprintf("%08d%s", n, ticketExt)) }

// numbers are the tickets there are, lowest first.
func (q queue) numbers() ([]int, error) {
	dir, err := os.ReadDir(q.dir)
	if err != nil {
		return nil, err
	}
	var out []int
	for _, d := range dir {
		if s, ok := strings.CutSuffix(d.Name(), ticketExt); ok {
			if n, err := strconv.Atoi(s); err == nil {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}
