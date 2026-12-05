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
	c := NewDialer().Dial(flowdproto.Endpoint{Address: addr, Token: "t"}).(*Client)
	now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	hit := func() {
		t.Helper()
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

	hit()
	now = now.Add(10 * time.Second)
	hit()
	got := lines()
	if len(got) != 1 || !strings.Contains(got[0], "level=WARN") || !strings.Contains(got[0], `target="port 5173"`) ||
		!strings.Contains(got[0], "err=") || strings.Contains(got[0], "suppressed") {
		t.Fatalf("within 30 s: %q", got)
	}

	now = now.Add(proxyThrottleEvery)
	hit()
	got = lines()
	if len(got) != 2 || !strings.Contains(got[1], "level=WARN") || !strings.Contains(got[1], "suppressed=1") {
		t.Errorf("after 30 s: %q", got)
	}
}
