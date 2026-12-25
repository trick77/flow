package opencode

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// openStream serves body as the event stream and returns a Stream over it.
func openStream(t *testing.T, body string) *Stream {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	s, err := NewClient(srv.URL, "pw").Events(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func collect(t *testing.T, s *Stream) []Envelope {
	t.Helper()
	var got []Envelope
	for {
		env, err := s.Next()
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatalf("frame %d: %v", len(got), err)
		}
		got = append(got, env)
	}
}

func TestStream_dataLinesAreJoined(t *testing.T) {
	t.Parallel()
	frames := collect(t, openStream(t, "event: ignored\nid: 7\nretry: 10\ndata: {\"type\":\"a\",\ndata: \"data\":{\"sessionID\":\"ses_1\"}}\n\n"))
	if len(frames) != 1 || frames[0].Type != "a" || frames[0].SessionID != "ses_1" {
		t.Fatalf("frames = %+v", frames)
	}
	if !strings.Contains(string(frames[0].Raw), "\n\"data\"") {
		t.Errorf("raw = %s", frames[0].Raw)
	}
}

func TestStream_frameOverMaxFrame(t *testing.T) {
	t.Parallel()
	s := openStream(t, "data: {\"type\":\"a\",\"data\":\""+strings.Repeat("x", 128)+"\"}\n\n")
	s.maxFrame = 64
	if _, err := s.Next(); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("a frame over MaxFrame: %v", err)
	}
}

// A frame whose envelope does not decode is reported and skipped: the stream keeps its next frames, and the error
// never quotes the frame.
func TestStream_badFrameKeepsStream(t *testing.T) {
	t.Parallel()
	const marker = "MARKER-frame-bytes"
	s := openStream(t, "data: {\"type\":\"a\",\"created\":\"x\",\"marker\":\""+marker+"\"}\n\n"+
		"data: {\"id\":\"evt_2\",\"type\":\"b\"}\n\n")
	_, err := s.Next()
	if err == nil || !errors.Is(err, ErrBadFrame) || errors.Is(err, io.EOF) {
		t.Fatalf("bad frame: %v", err)
	}
	if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), "created") {
		t.Errorf("the error carries frame bytes: %v", err)
	}
	env, err := s.Next()
	if err != nil || env.Type != "b" {
		t.Fatalf("frame after the bad one: %+v %v", env, err)
	}
}

func TestEvents_unauthorized(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"_tag":"UnauthorizedError","message":"no password"}`)
	}))
	defer srv.Close()
	_, err := NewClient(srv.URL, "pw").Events(t.Context())
	var e *APIError
	if !errors.As(err, &e) || e.Status != http.StatusUnauthorized {
		t.Fatalf("Events on 401: %v", err)
	}
}
