package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ncruces/go-sqlite3"
	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/auth"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/ssewire"
)

// failingProjects answers err, after leave ran.
type failingProjects struct {
	httpapi.NotImplemented
	leave func()
	err   error
}

func (p failingProjects) ListProjects(w http.ResponseWriter, _ *http.Request) {
	p.leave()
	httpapi.WriteError(w, p.err)
}

// logLine is a line of the server's own log format, as far as the test reads it.
type logLine struct {
	Level   string `json:"log.level"`
	Message string `json:"message"`
	Trace   string `json:"trace.id"`
	Labels  struct {
		Status    int  `json:"status"`
		Cancelled bool `json:"cancelled"`
	} `json:"labels"`
}

// What a failed call logs, through the server's own chain and guard: only a call its client gave up is no error, and
// the line naming the cause carries the access line's request id. A response writer without Unwrap in between would
// cut WriteError off from both without a sound.
func TestFailedCallInTheLog(t *testing.T) {
	def := slog.Default()
	t.Cleanup(func() { slog.SetDefault(def) })
	interrupted := fmt.Errorf("list: %w", sqlite3.INTERRUPT)
	for _, c := range []struct {
		name      string
		left      bool
		err       error
		level     string
		message   string
		status    int
		cancelled bool
	}{
		{"interrupted, the client left", true, interrupted, "info", "call interrupted", 499, true},
		{"interrupted, the client is there", false, interrupted, "error", "unhandled", 500, false},
		{"a fault, the client left", true, errors.New("disk full"), "error", "unhandled", 500, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			if _, err := logging.Setup(logging.Options{Writer: &out, Format: logging.ECS, Service: "flow"}); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			leave := func() {}
			if c.left {
				leave = cancel
			}
			h := httpapi.New(httpapi.Options{Static: http.NotFoundHandler(), Guard: auth.Dev{},
				Areas: httpapi.Areas{Projects: failingProjects{leave: leave, err: c.err}}})
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/projects", nil)
			h.ServeHTTP(httptest.NewRecorder(), req)

			text := out.String()
			var cause, access logLine
			dec := json.NewDecoder(&out)
			if err := errors.Join(dec.Decode(&cause), dec.Decode(&access)); err != nil || dec.More() {
				t.Fatalf("want the cause's line and the access line (%v):\n%s", err, text)
			}
			if cause.Message != c.message || cause.Level != c.level {
				t.Errorf("cause %+v, want %q at %s", cause, c.message, c.level)
			}
			if access.Message != "http_request" || access.Level != c.level || access.Labels.Status != c.status ||
				access.Labels.Cancelled != c.cancelled {
				t.Errorf("access line %+v, want %d cancelled=%t at %s", access, c.status, c.cancelled, c.level)
			}
			if cause.Trace == "" || cause.Trace != access.Trace {
				t.Errorf("request id %q on the cause, %q on the access line", cause.Trace, access.Trace)
			}
		})
	}
}

// stream opens an event stream as the timeline does.
type stream struct {
	httpapi.NotImplemented
	err error
}

func (s *stream) StreamAppEvents(w http.ResponseWriter, _ *http.Request) { _, s.err = ssewire.Open(w) }

// A flush gets through every writer between an API handler and the connection, or no event stream opens.
func TestEventStreamFlushes(t *testing.T) {
	s := &stream{}
	h := httpapi.New(httpapi.Options{Static: http.NotFoundHandler(), Guard: auth.Dev{}, Areas: httpapi.Areas{Timeline: s}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://localhost/api/events", nil))
	if s.err != nil || !rec.Flushed {
		t.Errorf("open: %v, flushed %t", s.err, rec.Flushed)
	}
}
