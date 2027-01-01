package preview

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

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
	got := l.read(0, maxRead, false)
	if len(got) != maxRead || got[0].seq != allCap+2-maxRead || got[len(got)-1].seq != allCap+1 {
		t.Fatalf("tail: %d entries %d..%d", len(got), got[0].seq, got[len(got)-1].seq)
	}
	// The recent ring lost it; the errors read still has it.
	if errs := l.read(0, 0, true); len(errs) != 1 || errs[0].seq != 1 || errs[0].path != "/broken" {
		t.Errorf("errors read %+v", errs)
	}
}

// A token-like segment or dot-separated part of one (32+ of [A-Za-z0-9_-], a letter and a digit) is masked; an
// ordinary path, short dotted names and a long path clipped at maxPath are kept.
func TestStoredPath(t *testing.T) {
	long := "/" + strings.Repeat("a", maxPath+100)
	part := strings.Repeat("aB3_", 8) // opaqueMin long
	for in, want := range map[string]string{
		"/reset/eyJhbGciOiJIUzI1NiJ9abcdef0123456789/done": "/reset/…/done",
		"/verify/" + part + ".short." + part + "/done":     "/verify/….short.…/done",
		"/node_modules/.vite/deps/react-dom_client.js":     "/node_modules/.vite/deps/react-dom_client.js",
		"/static/v1.2.3/main.3f9a2c1b.js/app.min.js":       "/static/v1.2.3/main.3f9a2c1b.js/app.min.js",
		long: long[:maxPath] + "…",
	} {
		if got := storedPath(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
