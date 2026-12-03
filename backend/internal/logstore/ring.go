package logstore

import (
	"bytes"
	"sync"

	"github.com/trick77/flow/internal/redact"
)

// maxPartial caps a line still waiting for its newline: a writer that never ends one cannot grow the buffer forever;
// past it the text so far is kept as a line of its own.
const maxPartial = 64 << 10

// Ring holds the last lines written to it, redacted: the server's raw stderr, every level included. Safe for
// concurrent use.
type Ring struct {
	mu      sync.Mutex
	lines   []string
	next    int // where the next line goes
	full    bool
	partial []byte
}

// NewRing is a ring of size lines (at least 1).
func NewRing(size int) *Ring {
	return &Ring{lines: make([]string, max(size, 1))}
}

// Write implements io.Writer: every complete line is kept, a trailing partial one waits for its newline.
func (r *Ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(p)
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			r.partial = append(r.partial, p...)
			if len(r.partial) > maxPartial {
				r.add(string(r.partial))
				r.partial = r.partial[:0]
			}
			break
		}
		line := p[:i]
		if len(r.partial) > 0 {
			line = append(r.partial, line...)
			r.partial = r.partial[:0]
		}
		r.add(string(line))
		p = p[i+1:]
	}
	return n, nil
}

func (r *Ring) add(line string) {
	r.lines[r.next] = redact.String(line)
	r.next++
	if r.next == len(r.lines) {
		r.next, r.full = 0, true
	}
}

// Lines returns the last n lines, oldest first; n <= 0 or more than held returns all held.
func (r *Ring) Lines(n int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	held := r.next
	if r.full {
		held = len(r.lines)
	}
	if n <= 0 || n > held {
		n = held
	}
	out := make([]string, n)
	start := r.next - n
	if start < 0 {
		start += len(r.lines)
	}
	for i := range out {
		out[i] = r.lines[(start+i)%len(r.lines)]
	}
	return out
}
