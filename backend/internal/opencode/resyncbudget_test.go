package opencode

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"slices"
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
	// answers are the bodies of the paths answered at once also while stuck; set before the adapter runs.
	answers map[string]string
	// failPath is a path whose next fails answers are a 500 instead; failPath is set before the adapter runs.
	failPath string
	fails    atomic.Int32
	// cancels brings the path of each take-back answered.
	cancels chan string
}

func newStuckServe(t *testing.T) *stuckServe {
	return &stuckServe{t: t, streams: make(chan *io.PipeWriter, 64), release: make(chan struct{}),
		cancels: make(chan string, 64)}
}

func (s *stuckServe) RoundTrip(r *http.Request) (*http.Response, error) {
	if err := r.Context().Err(); err != nil {
		return nil, err // no request goes out on a context that ended
	}
	stream := r.URL.Path == "/api/event"
	answer, answered := s.answers[r.URL.Path]
	if (stream && s.stuckDial.Load()) || (!stream && !answered && s.stuck.Load()) {
		s.held.Add(1)
		select {
		case <-s.release:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
	}
	if !answered {
		answer = `{}`
	}
	if r.Method == http.MethodDelete {
		s.cancels <- r.URL.Path
	}
	res := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Request: r,
		Body: io.NopCloser(strings.NewReader(answer))}
	if r.URL.Path == s.failPath && s.fails.Load() > 0 {
		s.fails.Add(-1)
		res.StatusCode, res.Body = http.StatusInternalServerError, io.NopCloser(strings.NewReader(`{}`))
	}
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

// start runs an adapter against the serve until the test ends: its drafts, and send, which hands it a command and waits
// until the loop is done with it or stuck in it. stop, deferred by the caller inside the bubble, ends the adapter.
func (s *stuckServe) start() (out chan event.EventDraft, send func(id string, kind event.CommandKind, p any), stop func()) {
	s.t.Helper()
	client := NewClient("http://serve.invalid", "pw")
	client.http.Transport = s
	a := New(Config{Client: client, Session: "s1", Dir: s.t.TempDir(), Model: "p/m",
		Log: slog.New(slog.DiscardHandler)})
	out = make(chan event.EventDraft, 1024)
	ctx, cancel := context.WithCancel(s.t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.Run(ctx, out)
	}()
	send = func(id string, kind event.CommandKind, p any) {
		s.t.Helper()
		c, err := event.NewCommand(id, "s1", kind, p)
		if err != nil {
			s.t.Fatal(err)
		}
		if err := a.Send(c); err != nil {
			s.t.Fatal(err)
		}
		synctest.Wait()
	}
	return out, send, func() {
		close(s.release)
		cancel()
		<-done
	}
}

// startChild pushes the frames of a subagent call of the session sid and its child's start.
func (s *stuckServe) startChild(w io.Writer, sid, child string) {
	s.t.Helper()
	call := "call_" + child
	s.push(w, "session.created", map[string]any{"sessionID": child, "parentID": sid})
	s.push(w, "session.tool.input.started", map[string]any{"sessionID": sid, "id": call, "name": "subagent"})
	s.push(w, "session.tool.called", map[string]any{"sessionID": sid, "id": call,
		"input": map[string]any{"description": "work"}})
	s.push(w, "session.tool.progress", map[string]any{"sessionID": sid, "id": call,
		"metadata": map[string]any{"sessionID": child}})
	s.push(w, "session.execution.started", map[string]any{"sessionID": child})
}

// An owner's command that holds the loop past the catch-up's bound and its writes leaves the end its take-backs all
// the same: a message the server keeps would run beside the one the host sends again.
func TestResyncBudget_writesAfterBlockedLoop(t *testing.T) {
	t.Parallel()
	const sid = "ses_s1"
	for name, tc := range map[string]struct {
		steer bool
		taken string
	}{
		"prompt not delivered": {false, "m1"},
		"held steer":           {true, "m2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newStuckServe(t)
				out, send, stop := s.start()
				defer stop()
				w := <-s.streams
				s.push(w, "server.connected", nil)
				send("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go"})
				if tc.steer {
					s.push(w, "session.execution.started", map[string]any{"sessionID": sid})
					s.push(w, "session.inbox.delivered", map[string]any{"sessionID": sid, "inboxID": promptID("m1")})
					send("m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2", Text: "also",
						WhenBusy: event.WhenBusySteer})
				}
				for len(s.cancels) > 0 {
					<-s.cancels
				}

				broke := time.Now()
				s.stuck.Store(true)
				s.stuckDial.Store(true)
				_ = w.Close()
				time.Sleep(ResyncTimeout - 5*time.Second)
				send("c1", event.CmdSettingsSet, event.SettingsSet{Model: "p/other"})
				// The bound is over with the loop in the command; the calls after the one held are answered again.
				time.Sleep(12 * time.Second)
				s.stuck.Store(false)
				guard := time.After(time.Hour) // the bubble's clock
				for {
					select {
					case d := <-out:
						if d.Kind != event.KindTurnEnded {
							continue
						}
						if took := time.Since(broke); took <= ResyncTimeout+giveUpWrites {
							t.Fatalf("the turn ended %s after the break: the command did not hold the loop", took)
						}
						var got []string
						for len(s.cancels) > 0 {
							got = append(got, <-s.cancels)
						}
						if want := "/api/session/" + sid + "/inbox/" + promptID(tc.taken); !slices.Contains(got, want) {
							t.Errorf("take-backs %v, want %s", got, want)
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

// The subagents' records are read before the turn's own and take the whole budget: the turn's own record, which the
// server would give, still decides how the turn ends.
func TestResyncBudget_ownRecordAfterChildren(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const sid, child = "ses_s1", "ses_a"
		s := newStuckServe(t)
		s.answers = map[string]string{"/api/session/" + sid + "/message": `{"data":[` +
			`{"id":"msg_idle","type":"idle","outcome":"succeeded"},` +
			`{"id":"msg_1","type":"assistant","time":{"completed":2},"content":[{"type":"text","text":"done"}]},` +
			`{"id":"` + promptID("m1") + `","type":"user"}]}`}
		out, send, stop := s.start()
		defer stop()
		w := <-s.streams
		s.push(w, "server.connected", nil)
		send("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go"})
		s.push(w, "session.execution.started", map[string]any{"sessionID": sid})
		s.push(w, "session.inbox.delivered", map[string]any{"sessionID": sid, "inboxID": promptID("m1")})
		s.startChild(w, sid, child)

		broke := time.Now()
		s.stuck.Store(true)
		_ = w.Close()
		w = <-s.streams
		// The server is back late: what is left of the budget goes into the subagent's reads.
		time.Sleep(ResyncTimeout - 10*time.Second)
		s.push(w, "server.connected", nil)
		guard := time.After(time.Hour) // the bubble's clock
		text := false
		for {
			select {
			case d := <-out:
				switch d.Kind {
				case event.KindAssistantText:
					text = true
				case event.KindNotice:
					t.Errorf("notice %s", d.Data)
				case event.KindTurnEnded:
					var te event.TurnEnded
					if err := json.Unmarshal(d.Data, &te); err != nil {
						t.Fatal(err)
					}
					if te.Outcome != event.TurnOutcomeCompleted || !text {
						t.Errorf("turn.ended %s, its text shown %v, want the record's", d.Data, text)
					}
					if took := time.Since(broke); took < ResyncTimeout || took > ResyncTimeout+giveUpWrites {
						t.Errorf("the turn ended %s after the break, want it behind the spent budget", took)
					}
					return
				}
			case <-guard:
				t.Fatal("the turn never ended")
			}
		}
	})
}

// The turn's end frame comes while the catch-up still owes the rows the break hid, its first read of the record having
// failed: the record is read before the turn ends, or those rows are lost.
func TestResync_endFrameBeforeTheRecord(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const sid = "ses_s1"
		s := newStuckServe(t)
		s.failPath = "/api/session/" + sid + "/message"
		s.answers = map[string]string{s.failPath: `{"data":[` +
			`{"id":"msg_idle","type":"idle","outcome":"succeeded"},` +
			`{"id":"msg_1","type":"assistant","time":{"completed":2},"content":[{"type":"text","text":"done"}]},` +
			`{"id":"` + promptID("m1") + `","type":"user"}]}`}
		out, send, stop := s.start()
		defer stop()
		w := <-s.streams
		s.push(w, "server.connected", nil)
		send("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go"})
		s.push(w, "session.execution.started", map[string]any{"sessionID": sid})
		s.push(w, "session.inbox.delivered", map[string]any{"sessionID": sid, "inboxID": promptID("m1")})

		s.fails.Store(1)
		_ = w.Close()
		w = <-s.streams
		s.push(w, "server.connected", nil)
		if n := s.fails.Load(); n != 0 {
			t.Fatal("the record was not read after the reconnect")
		}
		// The bubble's clock stands still from here on: the frame comes before the retry of the read is due.
		s.push(w, "session.execution.succeeded", map[string]any{"sessionID": sid})
		var got []event.EventKind
		for len(out) > 0 {
			switch d := <-out; d.Kind {
			case event.KindAssistantText:
				got = append(got, d.Kind)
			case event.KindTurnEnded:
				got = append(got, d.Kind)
				var te event.TurnEnded
				if err := json.Unmarshal(d.Data, &te); err != nil {
					t.Fatal(err)
				}
				if te.Outcome != event.TurnOutcomeCompleted {
					t.Errorf("turn.ended %s, want completed", d.Data)
				}
			}
		}
		if want := []event.EventKind{event.KindAssistantText, event.KindTurnEnded}; !slices.Equal(got, want) {
			t.Errorf("drafts %v, want the record's text once, then the end", got)
		}
	})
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
		// taken is a message whose take-back alone is answered: the last look at the record leaves it time.
		taken string
	}{
		"running subagents":    {delivered: true, children: []string{"ses_a", "ses_b"}},
		"prompt not delivered": {},
		"held steers":          {delivered: true, steers: []string{"m2", "m3", "m4"}},
		"stream not answered":  {delivered: true, dial: true},
		"take-back answered":   {delivered: true, steers: []string{"m2"}, taken: "m2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				s := newStuckServe(t)
				taken := "/api/session/" + sid + "/inbox/" + promptID(tc.taken)
				if tc.taken != "" {
					s.answers = map[string]string{taken: `{}`}
				}
				out, send, stop := s.start()
				defer stop()

				w := <-s.streams
				s.push(w, "server.connected", nil)
				send("m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "go"})
				if tc.delivered {
					s.push(w, "session.execution.started", map[string]any{"sessionID": sid})
					s.push(w, "session.inbox.delivered", map[string]any{"sessionID": sid, "inboxID": promptID("m1")})
				}
				for _, child := range tc.children {
					s.startChild(w, sid, child)
				}
				for _, id := range tc.steers {
					send(id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: "also", WhenBusy: event.WhenBusySteer})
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

				for len(s.cancels) > 0 {
					<-s.cancels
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
						if tc.taken != "" && (len(s.cancels) != 1 || <-s.cancels != taken) {
							t.Errorf("the take-back of %s did not reach the server", tc.taken)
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
