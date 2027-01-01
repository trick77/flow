package flowdclient

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
)

// A target is forgotten once its window closed with nothing held back: a session's never fails again after its delete.
func TestProxyThrottle_forgetsQuietTargets(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &proxyThrottle{}
		targets := func() int {
			synctest.Wait()
			p.mu.Lock()
			defer p.mu.Unlock()
			return len(p.targets)
		}
		refused := errors.New("refused")
		p.failed(t.Context(), "files of session s1", refused)
		p.failed(t.Context(), "files of session s2", refused)
		p.failed(t.Context(), "files of session s2", refused)
		if n := targets(); n != 2 {
			t.Fatalf("%d targets in their window, want 2", n)
		}
		time.Sleep(proxyThrottleEvery)
		if n := targets(); n != 1 {
			t.Errorf("%d targets after the window, want the one whose held line opened another", n)
		}
		time.Sleep(proxyThrottleEvery)
		if n := targets(); n != 0 {
			t.Errorf("%d targets after a window with no failure, want none", n)
		}
	})
}

// Proxy failures warn once per window across dials; the next admitted line reports how many were held.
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
	d.proxyLog.afterFunc = func(time.Duration, func()) *time.Timer {
		return time.NewTimer(time.Hour) // never fires within the test
	}
	// Each hit dials anew, as a bring-up does: the throttle is the Dialer's.
	hit := func() {
		t.Helper()
		rec := httptest.NewRecorder()
		d.Dial(flowdproto.Endpoint{Address: addr, Token: "t"}).Port(5173).
			ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/src/main.tsx", nil))
		if rec.Code != http.StatusBadGateway {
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

	hit()
	now = now.Add(10 * time.Second)
	hit()
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], "level=WARN") {
		t.Fatalf("within the window: %q", got)
	}
	now = now.Add(proxyThrottleEvery)
	hit()
	if got := lines(); len(got) != 2 || !strings.Contains(got[1], "suppressed=1") {
		t.Fatalf("after the window: %q", got)
	}
}
