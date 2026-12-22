package opencode

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// stuckServe is a serve in memory, so a synctest bubble holds it: until stuck it answers every call at once with an
// empty object, from then on it takes each request and holds the answer until release closes or the caller gives up.
type stuckServe struct {
	t *testing.T
	// streams brings the write end of each event stream opened.
	streams chan *io.PipeWriter
	// stuck holds the calls, stuckDial the headers of the event stream too.
	stuck, stuckDial atomic.Bool
	held             atomic.Int32
	release          chan struct{}
}

func (s *stuckServe) RoundTrip(r *http.Request) (*http.Response, error) {
	stream := r.URL.Path == "/api/event"
	if (stream && s.stuckDial.Load()) || (!stream && s.stuck.Load()) {
		s.held.Add(1)
		select {
		case <-s.release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r,
		Body: io.NopCloser(strings.NewReader(`{}`))}
	if stream {
		body, w := io.Pipe()
		res.Body = body
		s.streams <- w
	}
	return res, nil
}

// push writes one frame and waits until the adapter handled it.
func (s *stuckServe) push(w io.Writer, typ string, data map[string]any) {
	s.t.Helper()
	b, err := json.Marshal(map[string]any{"type": typ, "data": data})
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := io.WriteString(w, "data: "+string(b)+"\n\n"); err != nil {
		s.t.Fatal(err)
	}
	synctest.Wait()
}

// A serve that takes requests after a stream break and never answers one holds the open turn no longer than the
// catch-up's bound and the five seconds its take-backs share, however many reads and writes the turn's end needs: the
// bound's timer cannot fire while the loop waits in a call.
func TestResyncBudget(t *testing.T) {
	t.Parallel()
	const sid, bound = "ses_s1", ResyncTimeout + 5*time.Second
	for name, tc := range map[string]struct {
		// delivered: the prompt was seen delivered before the break. dial: the reconnect's own headers are held too.
		delivered, dial  bool
		children, steers []string
	}{
		"running subagents":    {delivered: true, children: []string{"ses_a", "ses_b"}},
		"prompt not delivered": {},
		"held steers":          {delivered: true, steers: []string{"m2", "m3", "m4"}},
		"stream not answered":  {delivered: true, dial: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := &stuckServe{t: t, streams: make(chan *io.PipeWriter, 64), release: make(chan struct{})}
				client := NewClient("http://serve.invalid", "pw")
				client.http.Transport = s
				a := New(Config{Client: client, Session: "s1", Dir: t.TempDir(), Model: "p/m",
					Log: slog.New(slog.DiscardHandler)})
				out := make(chan event.EventDraft, 1024)
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() {
					defer close(done)
					_ = a.Run(ctx, out)
				}()
				defer func() {
					close(s.release)
					cancel()
					<-done
				}()
				send := func(m event.MessageSend) {
					c, err := event.NewCommand(m.MessageID, "s1", event.CmdMessageSend, m)
					if err != nil {
						t.Fatal(err)
					}
					if err := a.Send(c); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}

				w := <-s.streams
				s.push(w, "server.connected", nil)
				send(event.MessageSend{MessageID: "m1", Text: "go"})
				if tc.delivered {
					s.push(w, "session.execution.started", map[string]any{"sessionID": sid})
					s.push(w, "session.inbox.delivered", map[string]any{"sessionID": sid, "inboxID": promptID("m1")})
				}
				for _, child := range tc.children {
					call := "call_" + child
					s.push(w, "session.created", map[string]any{"sessionID": child, "parentID": sid})
					s.push(w, "session.tool.input.started", map[string]any{"sessionID": sid, "id": call, "name": "subagent"})
					s.push(w, "session.tool.called", map[string]any{"sessionID": sid, "id": call,
						"input": map[string]any{"description": "work"}})
					s.push(w, "session.tool.progress", map[string]any{"sessionID": sid, "id": call,
						"metadata": map[string]any{"sessionID": child}})
					s.push(w, "session.execution.started", map[string]any{"sessionID": child})
				}
				for _, id := range tc.steers {
					send(event.MessageSend{MessageID: id, Text: "also", WhenBusy: event.WhenBusySteer})
				}
				tasks := 0
				for len(out) > 0 {
					switch d := <-out; d.Kind {
					case event.KindTurnEnded, event.KindMessageQueued:
						t.Fatalf("%s before the break: %s", d.Kind, d.Data)
					case event.KindTaskStarted:
						tasks++
					}
				}
				if tasks != len(tc.children) {
					t.Fatalf("%d subagents run, want %d", tasks, len(tc.children))
				}

				s.stuck.Store(true)
				s.stuckDial.Store(tc.dial)
				broke := time.Now()
				_ = w.Close()
				if !tc.dial {
					s.push(<-s.streams, "server.connected", nil)
				}
				guard := time.After(time.Hour) // the bubble's clock
				for {
					select {
					case d := <-out:
						if d.Kind != event.KindTurnEnded {
							continue
						}
						if took := time.Since(broke); took > bound {
							t.Errorf("the turn ended %s after the break, want at most %s", took, bound)
						}
						var te event.TurnEnded
						if err := json.Unmarshal(d.Data, &te); err != nil {
							t.Fatal(err)
						}
						if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
							t.Errorf("turn.ended %s, want the end of a catch-up that gave out", d.Data)
						}
						if s.held.Load() == 0 {
							t.Error("no request was held")
						}
						return
					case <-guard:
						t.Fatal("the turn never ended")
					}
				}
			})
		})
	}
}
