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
