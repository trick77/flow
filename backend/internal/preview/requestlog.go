package preview

import (
	"crypto/rand"
	hexenc "encoding/hex"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// A Vite page load alone is 60-100 requests: allCap holds a few dozen loads.
const allCap = 5000

// Errors get their own ring so an asset flood never pushes a 5xx out of the log.
const errCap = 1000

// maxRead bounds one read; defaultTail is a read's size when it names neither after nor tail.
const (
	maxRead     = 1000
	defaultTail = 200
)

// maxPath bounds a stored path in bytes: 5000 entries per session stay small whatever a client sends.
const maxPath = 2048

// opaqueMin is the shortest path segment, or dot-separated part of one, masked as opaque (a token, a signed id): 32
// characters.
const opaqueMin = 32

// previewRequest is one request through a session's preview host.
type previewRequest struct {
	seq          int64
	at           time.Time
	method, path string // path without the query: a token can sit in it
	port, status int
	dur          time.Duration
}

// ring keeps the last size entries, oldest overwritten first; entries ascend by seq.
type ring struct {
	buf  []previewRequest
	next int // where the next entry goes once buf is full
	size int
}

func (r *ring) push(e previewRequest) {
	if len(r.buf) < r.size {
		r.buf = append(r.buf, e)
		return
	}
	r.buf[r.next] = e
	r.next = (r.next + 1) % r.size
}

// at is the ring's i-th entry, oldest first.
func (r *ring) at(i int) previewRequest {
	return r.buf[(r.next+i)%len(r.buf)]
}

// window copies only what a read needs: with after > 0 the first n entries after it, otherwise the last n.
func (r *ring) window(after int64, n int) []previewRequest {
	size := len(r.buf)
	from, to := max(size-n, 0), size
	if after > 0 {
		from = sort.Search(size, func(i int) bool { return r.at(i).seq > after })
		to = min(from+n, size)
	}
	out := make([]previewRequest, 0, to-from)
	for i := from; i < to; i++ {
		out = append(out, r.at(i))
	}
	return out
}

// requestLog is a session's preview requests: the recent ones and, apart, the recent errors. Its own lock keeps a
// read's copy off the Service's lock, which every proxied request takes.
type requestLog struct {
	// id is random per log: a reader holding seqs of another one (a restart, a log forgotten and made again, whose
	// seqs start over) sees the change and reads the tail again.
	id string

	mu        sync.Mutex
	all, errs ring
	seq       int64
	written   time.Time // the last add, for the idle sweep
}

func newRequestLog(now time.Time) *requestLog {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return &requestLog{id: hexenc.EncodeToString(b[:]), all: ring{size: allCap}, errs: ring{size: errCap},
		written: now}
}

// add numbers e and keeps it.
func (l *requestLog) add(e previewRequest, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	e.seq = l.seq
	l.written = now
	l.all.push(e)
	if e.status >= 400 {
		l.errs.push(e)
	}
}

// idleSince reports whether nothing was added since t.
func (l *requestLog) idleSince(t time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.written.Before(t)
}

// read answers both rings merged by seq, each entry once, or with errs the errors ring alone (an error the
// recent ring lost stays reachable): with after > 0 the first maxRead entries after it, otherwise the last tail
// (defaultTail when tail is 0, at most maxRead).
func (l *requestLog) read(after int64, tail int, errs bool) []previewRequest {
	n := maxRead
	if after <= 0 {
		if tail <= 0 {
			tail = defaultTail
		}
		n = min(tail, maxRead)
	}
	l.mu.Lock()
	b := l.errs.window(after, n)
	var a []previewRequest
	if !errs {
		a = l.all.window(after, n)
	}
	l.mu.Unlock()
	if errs {
		return b
	}
	// Each ring's window holds the union's: the first n after after, or the last n, come from those of each.
	m := merge(a, b)
	if len(m) > n {
		if after > 0 {
			m = m[:n]
		} else {
			m = m[len(m)-n:]
		}
	}
	return m
}

// merge is a and b (each ascending by seq) by seq, an entry in both once.
func merge(a, b []previewRequest) []previewRequest {
	merged := make([]previewRequest, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) || j < len(b) {
		switch {
		case j == len(b) || (i < len(a) && a[i].seq < b[j].seq):
			merged = append(merged, a[i])
			i++
		case i == len(a) || b[j].seq < a[i].seq:
			merged = append(merged, b[j])
			j++
		default: // the same entry in both
			merged = append(merged, a[i])
			i++
			j++
		}
	}
	return merged
}

// storedPath is the path as the log keeps it: opaque segments masked, at most maxPath bytes.
func storedPath(p string) string {
	return clipTo(maskPath(p), maxPath)
}

// maskPath replaces each opaque segment, or opaque dot-separated part of one (opaqueMin or more of [A-Za-z0-9_-], a
// letter and a digit among them: a token, a JWT's parts or a signed id in the path, as a query's would be) with "…".
func maskPath(p string) string {
	if len(p) < opaqueMin {
		return p
	}
	segs := strings.Split(p, "/")
	masked := false
	for i, s := range segs {
		parts := strings.Split(s, ".")
		hit := false
		for j, part := range parts {
			if opaque(part) {
				parts[j], hit = "…", true
			}
		}
		if hit {
			segs[i], masked = strings.Join(parts, "."), true
		}
	}
	if !masked {
		return p
	}
	return strings.Join(segs, "/")
}

func opaque(s string) bool {
	if len(s) < opaqueMin {
		return false
	}
	letter, digit := false, false
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			letter = true
		case c >= '0' && c <= '9':
			digit = true
		case c == '_', c == '-':
		default:
			return false
		}
	}
	return letter && digit
}

// clipTo cuts p longer than n bytes at a rune boundary and marks the cut.
func clipTo(p string, n int) string {
	if len(p) <= n {
		return p
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(p[cut]) {
		cut--
	}
	return p[:cut] + "…"
}
