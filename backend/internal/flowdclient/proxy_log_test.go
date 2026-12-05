package flowdclient

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
)

func TestProxyFailureIsThrottledWarn(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	gone := httptest.NewServer(http.NotFoundHandler())
	addr := strings.TrimPrefix(gone.URL, "http://")
	gone.Close()
	d := NewDialer()
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	d.proxyLog.now = func() time.Time { return now }
	var fire []func()
	var waits []time.Duration
	d.proxyLog.afterFunc = func(wait time.Duration, f func()) *time.Timer {
		waits, fire = append(waits, wait), append(fire, f)
		return time.NewTimer(time.Hour) // never fires on its own; the test calls f
	}
	// Each hit dials anew, as a bring-up does: the throttle is the Dialer's.
	hit := func() {
		t.Helper()
		c := d.Dial(flowdproto.Endpoint{Address: addr, Token: "t"})
		rec := httptest.NewRecorder()
		c.Port(5173).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/src/main.tsx", nil))
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "flowd unreachable") {
			t.Errorf("answer %d %q", rec.Code, rec.Body)
		}
	}
	lines := func() []string {
		var out []string
		for _, l := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
			if strings.Contains(l, `msg="flowd proxy"`) {
				out = append(out, l)
			}
		}
		return out
	}

	// Window 1: a held line is reported by the next admitted one; its timer then writes nothing.
	hit()
	now = now.Add(10 * time.Second)
	hit()
	got := lines()
	if len(got) != 1 || !strings.Contains(got[0], "level=WARN") || !strings.Contains(got[0], `target="port 5173"`) ||
		!strings.Contains(got[0], "err=") || strings.Contains(got[0], "suppressed") {
		t.Fatalf("within 30 s: %q", got)
	}
	if len(fire) != 1 || waits[0] != 20*time.Second {
		t.Fatalf("timer armed %d times, waits %v", len(fire), waits)
	}
	now = now.Add(proxyThrottleEvery)
	hit()
	got = lines()
	if len(got) != 2 || !strings.Contains(got[1], "level=WARN") || !strings.Contains(got[1], "suppressed=1") {
		t.Fatalf("after 30 s: %q", got)
	}
	fire[0]()
	if got = lines(); len(got) != 2 {
		t.Fatalf("stale timer wrote: %q", got)
	}

	// Window 2: held lines and no later failure; the timer reports them with the last error.
	now = now.Add(time.Second)
	hit()
	hit()
	if len(fire) != 2 {
		t.Fatalf("timer armed %d times, want 2", len(fire))
	}
	now = now.Add(proxyThrottleEvery)
	fire[1]()
	got = lines()
	if len(got) != 3 || !strings.Contains(got[2], "level=WARN") || !strings.Contains(got[2], `target="port 5173"`) ||
		!strings.Contains(got[2], "err=") || !strings.Contains(got[2], "suppressed=2") {
		t.Fatalf("window closed: %q", got)
	}
	fire[1]()
	if got = lines(); len(got) != 3 {
		t.Errorf("timer wrote twice: %q", got)
	}
}
