package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ncruces/go-sqlite3"

	"github.com/trick77/flow/internal/auth"
	"github.com/trick77/flow/internal/httpapi"
)

// interruptedProjects answers an interrupted database call, after leave ran.
type interruptedProjects struct {
	httpapi.NotImplemented
	leave func()
}

func (p interruptedProjects) ListProjects(w http.ResponseWriter, _ *http.Request) {
	p.leave()
	httpapi.WriteError(w, fmt.Errorf("list: %w", sqlite3.INTERRUPT))
}

// WriteError's mark reaches the access log through the server's own chain and guard: a response writer without Unwrap
// between them would cut it off without a sound.
func TestInterruptedCallInTheAccessLog(t *testing.T) {
	def := slog.Default()
	t.Cleanup(func() { slog.SetDefault(def) })
	for _, c := range []struct {
		name      string
		left      bool
		status    int
		cancelled bool
		level     string
	}{
		{"the client left", true, 499, true, "INFO"},
		{"the client is there", false, 500, false, "ERROR"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			slog.SetDefault(slog.New(slog.NewJSONHandler(&out, nil)))
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			leave := func() {}
			if c.left {
				leave = cancel
			}
			h := httpapi.New(httpapi.Options{Static: http.NotFoundHandler(), Guard: auth.Dev{},
				Areas: httpapi.Areas{Projects: interruptedProjects{leave: leave}}})
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/projects", nil)
			h.ServeHTTP(httptest.NewRecorder(), req)

			lines := 0
			for dec := json.NewDecoder(&out); dec.More(); {
				var line struct {
					Level, Msg string
					Status     int
					Cancelled  bool
				}
				if err := dec.Decode(&line); err != nil {
					t.Fatal(err)
				}
				if line.Msg != "http_request" {
					continue
				}
				lines++
				if line.Status != c.status || line.Cancelled != c.cancelled || line.Level != c.level {
					t.Errorf("access line %+v, want %d cancelled=%t at %s", line, c.status, c.cancelled, c.level)
				}
			}
			if lines != 1 {
				t.Errorf("%d access lines, want 1", lines)
			}
		})
	}
}
