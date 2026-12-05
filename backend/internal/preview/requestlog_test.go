package preview

import (
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func seqs(es []previewRequest) []int64 {
	out := make([]int64, len(es))
	for i, e := range es {
		out[i] = e.seq
	}
	return out
}

// allCap+1 adds keep allCap in all; an error older than all of them survives in errs, readable on its own.
func TestRequestLog_rings(t *testing.T) {
	l := newRequestLog(t0)
	l.add(previewRequest{path: "/broken", status: http.StatusBadGateway}, t0)
	for range allCap {
		l.add(previewRequest{path: "/asset", status: http.StatusOK}, t0)
	}
	if n := len(l.all.buf); n != allCap {
		t.Fatalf("all holds %d", n)
	}
	if all := l.all.window(0, allCap); all[0].seq != 2 || all[len(all)-1].seq != allCap+1 {
		t.Errorf("all %d..%d", all[0].seq, all[len(all)-1].seq)
	}
	got := l.read(0, maxRead, false)
	if len(got) != maxRead || got[0].seq != allCap+2-maxRead || got[len(got)-1].seq != allCap+1 {
		t.Fatalf("tail: %d entries %d..%d", len(got), got[0].seq, got[len(got)-1].seq)
	}
	// The recent ring lost it; the errors read still has it.
	if errs := l.read(0, 0, true); len(errs) != 1 || errs[0].seq != 1 || errs[0].path != "/broken" {
		t.Errorf("errors read %+v", errs)
	}

	// An error in both rings appears once.
	l.add(previewRequest{status: http.StatusNotFound}, t0)
	got = l.read(allCap, 0, false)
	if s := seqs(got); len(s) != 2 || s[0] != allCap+1 || s[1] != allCap+2 {
		t.Errorf("after: %v", s)
	}
	if s := seqs(l.read(1, 0, true)); len(s) != 1 || s[0] != allCap+2 {
		t.Errorf("errors after 1: %v", s)
	}

	for range errCap {
		l.add(previewRequest{status: http.StatusInternalServerError}, t0)
	}
	if n := len(l.errs.buf); n != errCap {
		t.Errorf("errs holds %d", n)
	}
}

// The rings merge by seq, an entry in both once.
func TestRequestLog_merge(t *testing.T) {
	l := newRequestLog(t0)
	for _, st := range []int{200, 500, 304, 404, 404, 200} {
		l.add(previewRequest{status: st}, t0)
	}
	got := l.read(0, 0, false)
	if s := seqs(got); len(s) != 6 || s[0] != 1 || s[5] != 6 {
		t.Fatalf("merged %v", s)
	}
	for i, e := range got {
		if e.seq != int64(i+1) {
			t.Errorf("at %d: seq %d", i, e.seq)
		}
	}
	if s := seqs(l.read(0, 0, true)); len(s) != 3 || s[0] != 2 || s[1] != 4 || s[2] != 5 {
		t.Errorf("errors %v", s)
	}
}

func TestRequestLog_read(t *testing.T) {
	l := newRequestLog(t0)
	if got := l.read(0, 0, false); len(got) != 0 {
		t.Errorf("empty: %v", seqs(got))
	}
	if got := l.read(5, 0, true); len(got) != 0 {
		t.Errorf("empty errors after 5: %v", seqs(got))
	}
	for i := range 1500 {
		st := http.StatusOK
		if i%10 == 0 {
			st = http.StatusInternalServerError
		}
		l.add(previewRequest{status: st}, t0)
	}
	if got := l.read(0, 0, false); len(got) != defaultTail || got[0].seq != 1301 || got[len(got)-1].seq != 1500 {
		t.Errorf("default tail: %d %d..%d", len(got), got[0].seq, got[len(got)-1].seq)
	}
	if got := l.read(0, 5, false); len(seqs(got)) != 5 || got[0].seq != 1496 {
		t.Errorf("tail 5: %v", seqs(got))
	}
	if got := l.read(100, 0, false); len(got) != maxRead || got[0].seq != 101 || got[len(got)-1].seq != 1100 {
		t.Errorf("after 100: %d %d..%d", len(got), got[0].seq, got[len(got)-1].seq)
	}
	if got := l.read(1500, 0, false); len(got) != 0 {
		t.Errorf("after the last: %v", seqs(got))
	}

	// Errors are seqs 1, 11, ... 1491.
	if got := l.read(0, 0, true); len(got) != 150 || got[0].seq != 1 || got[149].seq != 1491 {
		t.Errorf("errors: %d", len(got))
	}
	if s := seqs(l.read(0, 2, true)); len(s) != 2 || s[0] != 1481 || s[1] != 1491 {
		t.Errorf("errors tail 2: %v", s)
	}
	if s := seqs(l.read(1400, 0, true)); len(s) != 10 || s[0] != 1401 {
		t.Errorf("errors after 1400: %v", s)
	}
}

// The windowed reads answer what reading everything and cutting it would: after and tail, both rings and the
// errors ring, across the rings' wrap.
func TestRequestLog_windowMatchesAll(t *testing.T) {
	l := newRequestLog(t0)
	var every []previewRequest // every request ever added
	rng := rand.New(rand.NewPCG(1, 2))
	add := func(n int) {
		for range n {
			st := http.StatusOK
			if rng.IntN(7) == 0 {
				st = 400 + rng.IntN(200)
			}
			l.add(previewRequest{status: st}, t0)
			every = append(every, previewRequest{seq: l.seq, status: st})
		}
	}
	// kept is what the rings hold: the last allCap, and the last errCap errors.
	kept := func(errs bool) []previewRequest {
		var es []previewRequest
		for _, e := range every {
			if e.status >= 400 {
				es = append(es, e)
			}
		}
		es = es[max(len(es)-errCap, 0):]
		if errs {
			return es
		}
		recent := every[max(len(every)-allCap, 0):]
		out := slices.Clone(recent)
		for _, e := range es {
			if !slices.ContainsFunc(recent, func(r previewRequest) bool { return r.seq == e.seq }) {
				out = append(out, e)
			}
		}
		slices.SortFunc(out, func(a, b previewRequest) int { return int(a.seq - b.seq) })
		return out
	}
	check := func() {
		t.Helper()
		for _, errs := range []bool{false, true} {
			all := kept(errs)
			for _, tail := range []int{0, 1, 7, maxRead} {
				n := tail
				if n == 0 {
					n = defaultTail
				}
				want := seqs(all[max(len(all)-n, 0):])
				if got := seqs(l.read(0, tail, errs)); !slices.Equal(got, want) {
					t.Fatalf("errs %v tail %d: %d entries, want %d", errs, tail, len(got), len(want))
				}
			}
			for _, after := range []int64{1, l.seq / 3, l.seq - 5, l.seq} {
				k := 0
				for k < len(all) && all[k].seq <= after {
					k++
				}
				want := seqs(all[k:min(k+maxRead, len(all))])
				if got := seqs(l.read(after, 0, errs)); !slices.Equal(got, want) {
					t.Fatalf("errs %v after %d: %d entries, want %d", errs, after, len(got), len(want))
				}
			}
		}
	}
	add(300)
	check()
	add(allCap)
	check()
	add(errCap * 9)
	check()
}

func TestStoredPath(t *testing.T) {
	if p := "/src/main.tsx"; storedPath(p) != p {
		t.Errorf("short path changed: %q", storedPath(p))
	}
	for in, want := range map[string]string{
		// A token-like segment: 32+ of [A-Za-z0-9_-], a letter and a digit.
		"/reset/eyJhbGciOiJIUzI1NiJ9abcdef0123456789/done": "/reset/…/done",
		"/a/" + strings.Repeat("ab12", 8):                  "/a/…",
		"/" + strings.Repeat("x", 40) + "/":                "/" + strings.Repeat("x", 40) + "/", // no digit
		"/" + strings.Repeat("7", 40):                      "/" + strings.Repeat("7", 40),       // no letter
		"/" + strings.Repeat("ab1", 10):                    "/" + strings.Repeat("ab1", 10),     // 30 only
		"/node_modules/.vite/deps/react-dom_client.js":     "/node_modules/.vite/deps/react-dom_client.js",
		"/" + strings.Repeat("a1", 16) + ".js":             "/" + strings.Repeat("a1", 16) + ".js", // a dot
	} {
		if got := storedPath(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestClipPath(t *testing.T) {
	exact := "/" + strings.Repeat("a", maxPath-1)
	if clipPath(exact) != exact {
		t.Error("a path of maxPath bytes was cut")
	}
	long := "/" + strings.Repeat("a", maxPath+100)
	if got := clipPath(long); got != long[:maxPath]+"…" {
		t.Errorf("cut to %d bytes", len(got))
	}
	if got := storedPath(long); got != long[:maxPath]+"…" {
		t.Errorf("stored long path %d bytes", len(got))
	}
	// "é" is two bytes: one straddling maxPath is left out whole.
	odd := "/" + strings.Repeat("a", maxPath-2) + "éé"
	got := clipPath(odd)
	if !utf8.ValidString(got) || got != odd[:maxPath-1]+"…" {
		t.Errorf("rune cut: valid %v, %d bytes", utf8.ValidString(got), len(got))
	}
}
