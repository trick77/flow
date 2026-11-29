package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const fixtureStream = "../../../contract/fixtures/opencode/text-turn.sse"

const fixtureSession = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"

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

// The recorded turn is the parse's contract: a real stream, its heartbeats and its frames of other sessions and of
// no session at all.
func TestStream_recordedTextTurn(t *testing.T) {
	raw, err := os.ReadFile(filepath.Clean(fixtureStream))
	if err != nil {
		t.Fatal(err)
	}
	frames := collect(t, openStream(t, string(raw)))
	if len(frames) != 29 {
		t.Fatalf("%d frames, want 29", len(frames))
	}
	if frames[0].Type != "server.connected" || frames[0].ID == "" {
		t.Errorf("first frame = %+v", frames[0])
	}
	var types []string
	seq := map[string]int64{}
	var session []Envelope
	for _, f := range frames {
		if f.SessionID != fixtureSession {
			continue
		}
		session = append(session, f)
		types = append(types, f.Type)
		seq[f.Type] = f.Seq
	}
	want := []string{
		"session.created", "session.inbox.enqueued", "session.execution.started", "session.instructions.updated",
		"session.inbox.delivered", "session.step.started", "session.step.first-token", "session.text.started",
		"session.text.delta", "session.text.ended", "session.step.streamed", "session.step.ended",
		"session.usage.updated", "session.execution.succeeded",
	}
	if fmt.Sprint(types) != fmt.Sprint(want) {
		t.Errorf("session frames = %v, want %v", types, want)
	}
	for _, f := range session {
		// The session's workdir rides on the frame's location, except where opencode serve sends none.
		if f.Type == "session.execution.started" || f.Type == "session.usage.updated" ||
			f.Type == "session.execution.succeeded" {
			if f.Directory != "" {
				t.Errorf("%s: directory %q, want none", f.Type, f.Directory)
			}
			continue
		}
		if f.Directory != "/home/flow/work/.sessions/wal" {
			t.Errorf("%s: directory %q", f.Type, f.Directory)
		}
	}
	if seq["session.text.delta"] != 0 || seq["session.text.ended"] != 8 {
		t.Errorf("seq: delta %d, ended %d", seq["session.text.delta"], seq["session.text.ended"])
	}
	var delta struct {
		Delta string `json:"delta"`
	}
	var ended struct {
		Text string `json:"text"`
	}
	for _, f := range session {
		switch f.Type {
		case "session.text.delta":
			if err := json.Unmarshal(f.Data, &delta); err != nil {
				t.Fatal(err)
			}
		case "session.text.ended":
			if err := json.Unmarshal(f.Data, &ended); err != nil {
				t.Fatal(err)
			}
		}
	}
	if delta.Delta != "pong" || ended.Text != "pong" {
		t.Errorf("delta %q, text ended %q", delta.Delta, ended.Text)
	}
}

func TestStream_crlf(t *testing.T) {
	frames := collect(t, openStream(t, "data: {\"id\":\"evt_1\",\"type\":\"a\"}\r\n\r\n\r\n: heartbeat\r\n\r\n"))
	if len(frames) != 1 || frames[0].ID != "evt_1" || frames[0].Type != "a" {
		t.Errorf("frames = %+v", frames)
	}
}

func TestStream_dataLinesAreJoined(t *testing.T) {
	frames := collect(t, openStream(t, "event: ignored\nid: 7\nretry: 10\ndata: {\"type\":\"a\",\ndata: \"data\":{\"sessionID\":\"ses_1\"}}\n\n"))
	if len(frames) != 1 || frames[0].Type != "a" || frames[0].SessionID != "ses_1" {
		t.Fatalf("frames = %+v", frames)
	}
	if !strings.Contains(string(frames[0].Raw), "\n\"data\"") {
		t.Errorf("raw = %s", frames[0].Raw)
	}
}

func TestStream_frameOverMaxFrame(t *testing.T) {
	max := MaxFrame
	MaxFrame = 64
	t.Cleanup(func() { MaxFrame = max })
	s := openStream(t, "data: {\"type\":\"a\",\"data\":\""+strings.Repeat("x", 128)+"\"}\n\n")
	if _, err := s.Next(); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("a frame over MaxFrame: %v", err)
	}
}

// A frame whose envelope does not decode is reported and skipped: the stream keeps its next frames, and the error
// never quotes the frame.
func TestStream_badFrameKeepsStream(t *testing.T) {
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

func TestStream_nextEndsOnCancel(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"type\":\"a\"}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, err := NewClient(srv.URL, "pw").Events(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err := s.Next(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := s.Next()
		done <- err
	}()
	time.Sleep(20 * time.Millisecond) // let the read block
	cancel()
	select {
	case err := <-done:
		if err == nil || errors.Is(err, io.EOF) {
			t.Fatalf("Next after cancel: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Next did not return after its context ended")
	}
}

func TestEvents_unauthorized(t *testing.T) {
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
