package supervisor

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/layout"
)

// logReadRig is a supervisor on a temporary root with the logs directory and a directory outside the volumes.
type logReadRig struct {
	root, outside string
	s             *Supervisor
}

func newLogReadRig(t *testing.T) *logReadRig {
	t.Helper()
	root := t.TempDir()
	r := &logReadRig{root: root, outside: filepath.Join(root, "outside")}
	for _, d := range []string{filepath.Join(root, layout.Logs), r.outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r.s = New(Options{Root: root, Run: &fakeRun{}, Log: slog.New(slog.DiscardHandler)})
	return r
}

// writeLog writes a log at p holding one event of session id and returns its writer, still open.
func writeLog(t *testing.T, p, id string) *eventlog.Writer {
	t.Helper()
	w, _, err := eventlog.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	appendStatus(t, w, id)
	return w
}

func appendStatus(t *testing.T, w *eventlog.Writer, id string) {
	t.Helper()
	e, err := event.New(id, event.KindSessionStatus, time.Unix(0, 0), event.SessionStatusChanged{Status: "idle"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Append(e); err != nil {
		t.Fatal(err)
	}
}

// refused checks that both reads of session id's log fail and yield no event: with errEventLog for a refused file,
// with anchor's error (not a missing log) for a refused directory.
func (r *logReadRig) refused(t *testing.T, id string, file bool) {
	t.Helper()
	isRefusal := func(err error) bool {
		if file {
			return errors.Is(err, errEventLog)
		}
		return err != nil && !errors.Is(err, os.ErrNotExist)
	}
	if evs, err := r.s.eventLogReader(id).Read(0, 0); !isRefusal(err) || len(evs) != 0 {
		t.Errorf("Read = %d events, %v; want a refusal", len(evs), err)
	}
	done := make(chan error, 1)
	go func() {
		done <- r.s.eventLogReader(id).Follow(t.Context(), 0, nil, func(event.Event) bool {
			t.Error("Follow yielded an event of a refused log")
			return true
		}, nil)
	}()
	select {
	case err := <-done:
		if !isRefusal(err) {
			t.Errorf("Follow = %v, want a refusal", err)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("Follow kept going on a refused log")
	}
}

// The host's live.snapshot comes after the read-back: a replayed turn.ended behind it would end the block being
// written. Several streams over a longer log, so that a subscription opened with the stream overtakes at least one.
func TestEvents_liveFramesFollowTheReadBack(t *testing.T) {
	root, err := os.MkdirTemp("", "ev") // unix socket paths are short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	const id = "s1"
	writeSpecFile(t, root, id)
	w := writeLog(t, filepath.Join(root, layout.EventLog(id)), id)
	for range 400 {
		appendStatus(t, w, id)
	}
	snap, err := event.New(id, event.KindLiveSnapshot, time.Unix(0, 0),
		event.LiveSnapshot{Blocks: []event.OpenBlock{{BlockID: "b9", Text: "half"}}})
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(root, layout.HostSocket(id))
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				var req hostproto.Request
				dec := json.NewDecoder(conn)
				if dec.Decode(&req) != nil {
					return
				}
				enc := json.NewEncoder(conn)
				_ = enc.Encode(hostproto.Response{ID: req.ID})
				_ = enc.Encode(hostproto.Frame{Live: &snap})
				_ = dec.Decode(&req) // until the subscriber hangs up
			}()
		}
	}()
	s := New(Options{Root: root, Run: &fakeRun{}, Log: slog.New(slog.DiscardHandler)})
	srv := httptest.NewServer(s.Handler("t"))
	t.Cleanup(srv.Close)

	for range 5 {
		ctx, cancel := context.WithCancel(waittest.Context(t))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/v1/sessions/"+id+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer t")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		caughtUp, snapshot := false, false
		for sc := bufio.NewScanner(resp.Body); !snapshot && sc.Scan(); {
			switch line := sc.Text(); {
			case strings.Contains(line, string(event.KindStreamCaughtUp)):
				caughtUp = true
			case strings.Contains(line, string(event.KindLiveSnapshot)):
				snapshot = true
			}
		}
		cancel()
		_ = resp.Body.Close()
		if !snapshot {
			t.Fatal("the stream ended without a live.snapshot")
		}
		if !caughtUp {
			t.Fatal("live.snapshot came before stream.caught_up")
		}
	}
}

// A stream that ends at an unreadable line says so in the journal: once for all reconnects, and without the line's
// content, which a parse error quotes.
func TestEvents_unreadableLineIsLogged(t *testing.T) {
	root := t.TempDir()
	const id = "s1"
	writeSpecFile(t, root, id)
	p := filepath.Join(root, layout.EventLog(id))
	w := writeLog(t, p, id)
	appendStatus(t, w, id)
	b, err := os.ReadFile(p) //nolint:gosec // test file
	if err != nil {
		t.Fatal(err)
	}
	first, rest, _ := strings.Cut(string(b), "\n")
	if err := os.WriteFile(p, []byte(first+"\n"+`{"ts":"s3cret"}`+"\n"+rest), 0o600); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
	logged := &lockedBuffer{}
	s := New(Options{Root: root, Run: &fakeRun{}, Log: slog.New(slog.NewTextHandler(logged, nil))})
	srv := httptest.NewServer(s.Handler("t"))
	t.Cleanup(srv.Close)
	for range 2 {
		req, err := http.NewRequestWithContext(waittest.Context(t), http.MethodGet, srv.URL+"/v1/sessions/"+id+"/events", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer t")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body) // to the stream's end
		_ = resp.Body.Close()
		if err != nil || !strings.Contains(string(body), "id: 1\n") || strings.Contains(string(body), "id: 2\n") {
			t.Fatalf("stream %q, %v; want the first event alone", body, err)
		}
	}
	got := logged.String()
	if n := strings.Count(got, "level=WARN"); n != 1 || !strings.Contains(got, "session="+id) ||
		!strings.Contains(got, errUnreadableLine.Error()) {
		t.Errorf("journal %q: %d warnings, want one naming the session and the unreadable line", got, n)
	}
	if strings.Contains(got, "s3cret") {
		t.Errorf("the journal quotes the log: %q", got)
	}
}

// A missing log directory is a log not there yet.
func TestEventLogReader_missingLog(t *testing.T) {
	r := newLogReadRig(t)
	if evs, err := r.s.eventLogReader("s0").Read(0, 0); err != nil || evs != nil {
		t.Fatalf("missing log: %v, %v", evs, err)
	}
}

// events.jsonl replaced by a link to a valid log outside the session directory is refused, never read.
func TestEventLogReader_refusesALinkedLog(t *testing.T) {
	r := newLogReadRig(t)
	target := filepath.Join(r.outside, "events.jsonl")
	writeLog(t, target, "s1")
	p := r.s.p(layout.EventLog("s1"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Fatal(err)
	}
	r.refused(t, "s1", true)
}

// A log with a second name (a hard link to a file root can read) is refused.
func TestEventLogReader_refusesAHardLink(t *testing.T) {
	r := newLogReadRig(t)
	target := filepath.Join(r.outside, "events.jsonl")
	writeLog(t, target, "s1")
	p := r.s.p(layout.EventLog("s1"))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(target, p); err != nil {
		t.Fatal(err)
	}
	r.refused(t, "s1", true)
}
