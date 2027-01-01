package timeline

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"iter"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/apphub"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/projects"
	sbx "github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/ssewire"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/store/storetest"
)

// flaky wraps the fake flowd: its first event stream breaks after a few events (a flowd restart), and a command
// naming "gone" (a message no longer queued) is refused as not pending.
type flaky struct {
	*flowdfake.Fake
	mu      sync.Mutex
	broken  bool
	dials   []int64
	sent    []event.Command
	attData []byte // Attachment's bytes when set: a sandbox that hands back something else
}

func (f *flaky) Attachment(ctx context.Context, sessionID, attachmentID string) ([]byte, error) {
	f.mu.Lock()
	data := f.attData
	f.mu.Unlock()
	if data != nil {
		return data, nil
	}
	return f.Fake.Attachment(ctx, sessionID, attachmentID)
}

func (f *flaky) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	f.mu.Lock()
	f.dials = append(f.dials, after)
	breakIt := !f.broken
	f.broken = true
	f.mu.Unlock()
	return func(yield func(event.Event, error) bool) {
		n := 0
		for e, err := range f.Fake.Events(ctx, id, after) {
			if breakIt && n == 3 {
				yield(event.Event{}, flowdproto.ErrUnavailable)
				return
			}
			if e.Seq > 0 {
				n++
			}
			if !yield(e, err) {
				return
			}
		}
	}
}

func (f *flaky) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	f.mu.Lock()
	f.sent = append(f.sent, c)
	f.mu.Unlock()
	if strings.Contains(string(c.Data), `"gone"`) {
		return flowdproto.CommandResult{}, flowdproto.ErrNotPending
	}
	return f.Fake.Command(ctx, c)
}

// last is the last command sent to flowd.
func (f *flaky) last() event.Command {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.sent) == 0 {
		return event.Command{}
	}
	return f.sent[len(f.sent)-1]
}

// sandboxes hands out the fake flowd; with stopped set Warm answers not warm (a stopped sandbox), and Ensure counts
// the bring-ups asked for.
type sandboxes struct {
	api     flowdproto.API
	mu      sync.Mutex
	stopped bool
	ensures int
}

func (s *sandboxes) Ensure(context.Context) (flowdproto.API, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensures++
	s.stopped = false
	return s.api, nil
}

func (s *sandboxes) Warm(context.Context) (flowdproto.API, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return nil, sbx.ErrNotWarm
	}
	return s.api, nil
}

func (s *sandboxes) Forget() {}

// set stops or starts the sandbox and returns the bring-ups so far.
func (s *sandboxes) set(stopped bool) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = stopped
	return s.ensures
}

func (s *sandboxes) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensures
}

func demo(t *testing.T) []event.Event {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", "..", "contract", "fixtures", "demo.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []event.Event
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, event.MaxLine)
	for sc.Scan() {
		e, err := event.ParseLine(append(sc.Bytes(), '\n'))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

type rig struct {
	api  *API
	fake *flaky
	sb   *sandboxes
	srv  *httptest.Server
	id   string
	hub  *apphub.Hub[apitypes.AppEvent]
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db := storetest.Open(t)
	ps := projects.SQL{DB: db}
	_ = ps.Create(t.Context(), projects.Project{ID: "p1", Name: "demo"}, []projects.Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}})
	fake := &flaky{Fake: flowdfake.New()}
	fake.Script = flowdfake.Replay(demo(t))
	hub := apphub.New[apitypes.AppEvent](apphub.Options{})
	t.Cleanup(hub.Close)
	sb := &sandboxes{api: fake}
	svc := &sessions.Service{Store: sessions.SQL{DB: db}, Projects: ps, Sandboxes: sb, Hub: hub,
		Log: slog.New(slog.DiscardHandler)}
	s, err := svc.Create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", RepoIds: []string{"r1"}, Provider: "claude",
		Model: "m", Mode: "auto", Title: "t"})
	if err != nil {
		t.Fatal(err)
	}
	a := &API{Sessions: svc, Hub: hub, Retry: 10 * time.Millisecond, Heartbeat: 20 * time.Millisecond}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /s/{sessionId}/events", a.StreamSessionEvents)
	mux.HandleFunc("GET /events", a.StreamAppEvents)
	mux.HandleFunc("POST /s/{sessionId}/messages", a.SendMessage)
	mux.HandleFunc("POST /s/{sessionId}/interrupt", a.InterruptTurn)
	mux.HandleFunc("POST /s/{sessionId}/permissions/{requestId}", a.ReplyPermission)
	mux.HandleFunc("POST /s/{sessionId}/questions/{requestId}", a.ReplyQuestion)
	mux.HandleFunc("POST /s/{sessionId}/plans/{requestId}", a.ReplyPlan)
	mux.HandleFunc("POST /s/{sessionId}/course/override", a.OverrideCourse)
	mux.HandleFunc("POST /s/{sessionId}/secrets/{requestId}", a.ProvideSecret)
	mux.HandleFunc("POST /s/{sessionId}/queue/{messageId}/send-now", a.SendQueuedNow)
	mux.HandleFunc("DELETE /s/{sessionId}/queue/{messageId}", a.RemoveQueued)
	mux.HandleFunc("GET /s/{sessionId}/log", a.ReadSessionLog)
	mux.HandleFunc("PUT /s/{sessionId}/attachments/{attachmentId}", a.UploadAttachment)
	mux.HandleFunc("GET /s/{sessionId}/attachments/{attachmentId}", a.ReadAttachment)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &rig{api: a, fake: fake, sb: sb, srv: srv, id: s.Summary.ID, hub: hub}
}

func (r *rig) post(t *testing.T, path, body string) int {
	t.Helper()
	resp, err := http.Post(r.srv.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestStream_catchUpReplyAndRedial(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), waittest.HangGuard)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", r.srv.URL+"/s/"+r.id+"/events", nil)
	req.Header.Set("Last-Event-ID", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	frames := make(chan ssewire.Frame, 100)
	go func() { _ = ssewire.Parse(resp.Body, func(f ssewire.Frame) bool { frames <- f; return true }) }()
	// read returns the next frame's event, and whether it is a stream.caught_up. Every one (one per dial, no id) must
	// name the last durable seq sent before it: it comes after the replay.
	var lastSeq int64 = 1
	var caughtUp []int64
	read := func() (event.Event, bool) {
		select {
		case f := <-frames:
			var e event.Event
			_ = json.Unmarshal([]byte(f.Data), &e)
			if e.Kind == event.KindStreamCaughtUp {
				p, _ := e.Payload()
				c, _ := p.(*event.StreamCaughtUp)
				if f.Event != "flow" || f.ID != "" || c == nil || c.Seq != lastSeq {
					t.Errorf("caught up frame %+v after seq %d", f, lastSeq)
				}
				caughtUp = append(caughtUp, lastSeq)
				return e, true
			}
			if f.Event != "flow" || f.ID == "" {
				t.Errorf("frame %+v", f)
			}
			lastSeq = e.Seq
			return e, false
		case <-ctx.Done():
			t.Fatal("stream stalled")
		}
		return event.Event{}, false
	}
	// next returns the next durable event.
	next := func() event.Event {
		for {
			if e, caught := read(); !caught {
				return e
			}
		}
	}
	// The headers come before the first dial: a message posted before it would be in its replay, and the break could
	// cut that dial before its stream.caught_up. What the session's start logged (worktree.added) may come first.
	var seqs []int64
	for {
		e, caught := read()
		if caught {
			break
		}
		seqs = append(seqs, e.Seq)
	}
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"m1","text":"go"}`); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	var req0 string
	for req0 == "" {
		e := next()
		seqs = append(seqs, e.Seq)
		if e.Kind == event.KindPermissionRequested {
			var p event.PermissionRequested
			_ = json.Unmarshal(e.Data, &p)
			req0 = p.RequestID
		}
	}
	if c := r.post(t, "/s/"+r.id+"/permissions/"+req0, `{"decision":"allow_once"}`); c != http.StatusNoContent {
		t.Fatalf("reply: %d", c)
	}
	for {
		e := next()
		seqs = append(seqs, e.Seq)
		if e.Kind == event.KindTurnEnded {
			break
		}
	}
	for i, s := range seqs {
		if s != int64(i+2) {
			t.Fatalf("seqs %v: gap or repeat at %d", seqs, i)
		}
	}
	r.fake.mu.Lock()
	dials := r.fake.dials
	r.fake.mu.Unlock()
	if len(dials) < 2 || dials[0] != 1 || dials[1] != 4 {
		t.Errorf("dials from %v, want 1 then the last seq sent (4)", dials)
	}
	if len(caughtUp) < 2 {
		t.Errorf("caught up after %v, want one per dial", caughtUp)
	}
}

func TestCommandsAndRefusals(t *testing.T) {
	r := newRig(t)
	for path, c := range map[string]struct {
		body string
		want int
	}{
		"/s/nope/messages":         {`{"clientId":"a","text":"x"}`, http.StatusNotFound},
		"/s/" + r.id + "/messages": {`{"clientId":"a","text":" "}`, http.StatusBadRequest},
	} {
		if got := r.post(t, path, c.body); got != c.want {
			t.Errorf("%s: %d, want %d", path, got, c.want)
		}
	}
}

// A plan approval above a spec session's cap of plan is mode_above_cap, as for any session: its approval never
// lifts the cap.
func TestReplyPlan_specStaysCapped(t *testing.T) {
	r := newRig(t)
	spec, err := r.api.Sessions.Create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", RepoIds: []string{"r1"},
		Provider: "claude", Model: "opus", Mode: "plan", Kind: apitypes.SessionKindSpec, Title: "s"})
	if err != nil {
		t.Fatal(err)
	}
	if spec.Summary.ModeCap != apitypes.PermissionModePlan {
		t.Fatalf("spec session cap %q", spec.Summary.ModeCap)
	}
	if c := r.post(t, "/s/"+spec.Summary.ID+"/plans/pl", `{"decision":"approved","mode":"auto"}`); c !=
		http.StatusBadRequest {
		t.Errorf("spec session, a build mode: %d, want mode_above_cap", c)
	}
	// No plan is open: the host refuses the reply, which is how the test knows it got there.
	if c := r.post(t, "/s/"+spec.Summary.ID+"/plans/pl", `{"decision":"approved"}`); c != http.StatusConflict ||
		r.fake.last().Kind != event.CmdPlanReply {
		t.Errorf("spec session, no mode: %d, last command %s, want the reply sent to the host", c, r.fake.last().Kind)
	}
}

// A build from a spec never goes on in plan: an approval to plan is conflict (field mode); auto and none reach the
// host.
func TestReplyPlan_fromSpecNeverPlan(t *testing.T) {
	r := newRig(t)
	at := time.Now().UTC()
	spec := store.NewID()
	if err := r.api.Sessions.Store.Create(t.Context(), sessions.Session{ID: spec, ProjectID: "p1", Name: "spec-" + spec,
		Title: "s", TitleSource: "owner", Provider: "claude", Model: "opus", Kind: "spec",
		SpecApprovedAt: &at, Mode: "plan", ModeCap: "plan"}, nil); err != nil {
		t.Fatal(err)
	}
	build, err := r.api.Sessions.Create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", RepoIds: []string{"r1"},
		Provider: "claude", Model: "m", Mode: "auto", SpecID: spec, Title: "b"})
	if err != nil {
		t.Fatal(err)
	}
	path := "/s/" + build.Summary.ID + "/plans/pl"
	if c := r.post(t, path, `{"decision":"approved","mode":"plan"}`); c != http.StatusConflict ||
		r.fake.last().Kind == event.CmdPlanReply {
		t.Errorf("approval to plan: %d, last command %s, want conflict before the host", c, r.fake.last().Kind)
	}
	// No plan is open: the host refuses the reply, which is how the test knows it got there.
	if c := r.post(t, path, `{"decision":"approved","mode":"auto"}`); c != http.StatusConflict ||
		r.fake.last().Kind != event.CmdPlanReply {
		t.Errorf("approval to auto: %d, last command %s, want the reply sent to the host", c, r.fake.last().Kind)
	}
}

// An interrupt's body picks what is stopped: the turn, the background tasks, the shells (of one run) or one task.
func TestInterruptTurn(t *testing.T) {
	r := newRig(t)
	for _, tc := range []struct {
		body string
		want event.TurnInterrupt
	}{
		{``, event.TurnInterrupt{}},
		{`{"background":true}`, event.TurnInterrupt{Background: true}},
		{`{"shells":true,"runId":"run-1"}`, event.TurnInterrupt{Shells: true, RunID: "run-1"}},
		{`{"taskId":"task-7"}`, event.TurnInterrupt{TaskID: "task-7"}},
	} {
		if c := r.post(t, "/s/"+r.id+"/interrupt", tc.body); c != http.StatusNoContent {
			t.Fatalf("interrupt %s: %d", tc.body, c)
		}
		var p event.TurnInterrupt
		if c := r.fake.last(); c.Kind != event.CmdTurnInterrupt || json.Unmarshal(c.Data, &p) != nil || p != tc.want {
			t.Errorf("interrupt %s sent %s %s", tc.body, c.Kind, c.Data)
		}
	}
	if c := r.post(t, "/s/"+r.id+"/interrupt", `{"taskId":"task-7","background":true}`); c != http.StatusBadRequest {
		t.Errorf("task id with background: %d", c)
	}
}

// whenBusy goes to the host as asked, interrupt being the older way to ask for one of its values; steered in the
// answer is the host's word.
func TestSendMessage_whenBusy(t *testing.T) {
	r := newRig(t)
	// The fake's turn stays open at a request; one without an id is none the owner could answer, so the turn runs on.
	r.fake.Script = func(string) []event.EventDraft {
		return []event.EventDraft{{Kind: event.KindPermissionRequested, Data: json.RawMessage(`{}`)}}
	}
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"m1","text":"go"}`); c != http.StatusAccepted {
		t.Fatalf("first message: %d", c)
	}
	for i, tc := range []struct {
		fields  string
		want    event.WhenBusy
		steered bool
	}{
		{``, event.WhenBusyQueue, false},
		{`,"whenBusy":"steer"`, event.WhenBusySteer, true},
		{`,"interrupt":true`, event.WhenBusyInterrupt, false},
	} {
		code, b := r.do(t, "POST", "/s/"+r.id+"/messages", `{"clientId":"w`+strconv.Itoa(i)+`","text":"x"`+tc.fields+`}`)
		var a apitypes.MessageAccepted
		var m event.MessageSend
		if cmd := r.fake.last(); json.Unmarshal(b, &a) != nil || cmd.Kind != event.CmdMessageSend ||
			json.Unmarshal(cmd.Data, &m) != nil || m.WhenBusy != tc.want || a.Steered != tc.steered {
			t.Errorf("%s: %d %s, sent %s %s", tc.fields, code, b, cmd.Kind, cmd.Data)
		}
	}
}

func TestAppEvents(t *testing.T) {
	r := newRig(t)
	ctx, cancel := context.WithTimeout(t.Context(), waittest.HangGuard)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", r.srv.URL+"/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	waittest.For(t, "the stream subscribed", func() bool { return r.hub.Len() > 0 })
	r.hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSessionUpdated, SessionID: r.id})
	var got ssewire.Frame
	_ = ssewire.Parse(resp.Body, func(f ssewire.Frame) bool { got = f; return false })
	if got.Event != "app" || !strings.Contains(got.Data, r.id) {
		t.Errorf("frame %+v", got)
	}
}

// stalledWriter is a browser that reads nothing: the first write reports itself on writing and, like every later one,
// waits for release to close.
type stalledWriter struct {
	*httptest.ResponseRecorder
	once             sync.Once
	writing, release chan struct{}
}

func (w *stalledWriter) Write(b []byte) (int, error) {
	w.once.Do(func() { close(w.writing) })
	<-w.release
	return w.ResponseRecorder.Write(b)
}

func (w *stalledWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

// A browser that missed an app event has its stream ended: it reloads its lists only when a stream opens.
func TestAppEvents_overflowEndsTheStream(t *testing.T) {
	hub := apphub.New[apitypes.AppEvent](apphub.Options{Buffer: 1})
	defer hub.Close()
	w := &stalledWriter{ResponseRecorder: httptest.NewRecorder(), writing: make(chan struct{}),
		release: make(chan struct{})}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/events", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		(&API{Hub: hub}).StreamAppEvents(w, req)
	}()
	waittest.Done(t, "the stream's first write", w.writing)
	for range 3 {
		hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSessionUpdated, SessionID: "s1"})
	}
	close(w.release)
	waittest.Done(t, "the end of the stream that missed events", done)
}

// restarting is a flowd that refuses every call until back, counted from its first one.
type restarting struct {
	flowdproto.API
	back  time.Duration
	first time.Time
	calls int
}

func (f *restarting) away() bool {
	if f.calls++; f.calls == 1 {
		f.first = time.Now()
	}
	return time.Since(f.first) < f.back
}

func (f *restarting) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	if f.calls > 0 && f.away() { // the page's first call still got through
		return flowdproto.SessionState{}, flowdproto.ErrUnavailable
	}
	return f.API.Session(ctx, id)
}

func (f *restarting) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	if f.away() {
		return func(yield func(event.Event, error) bool) { yield(event.Event{}, flowdproto.ErrUnavailable) }
	}
	return f.API.Events(ctx, id, after)
}

// A page read while flowd restarts waits for it instead of using its tries up at once, whichever call meets the
// restart; a sandbox that stopped meanwhile is answered at the next try.
func TestReadSessionLog_waitsForFlowd(t *testing.T) {
	r := newRig(t)
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"m1","text":"go"}`); c != http.StatusAccepted {
		t.Fatal(c)
	}
	waittest.For(t, "six events in the log", func() bool {
		st, err := r.fake.Session(t.Context(), r.id)
		return err == nil && st.LastSeq >= 6
	})
	for _, c := range []struct {
		name   string
		calls  int // before the page: 1 has its first call, Session, meet the restart
		gone   bool
		code   int
		within time.Duration
	}{
		{"the stream breaks", 0, false, http.StatusOK, logReadWait},
		{"the first call", 1, false, http.StatusOK, logReadWait},
		{"the sandbox stopped", 0, true, http.StatusServiceUnavailable, 2 * logRetry},
	} {
		synctest.Test(t, func(t *testing.T) {
			r.sb.api = &restarting{API: r.fake, back: 5 * time.Second, calls: c.calls, first: time.Now()}
			if c.gone {
				go func() {
					time.Sleep(logRetry / 2)
					r.sb.set(true)
				}()
			}
			w := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), "GET", "/s/"+r.id+"/log?limit=6", nil)
			req.SetPathValue("sessionId", r.id)
			began := time.Now()
			r.api.ReadSessionLog(w, req)
			if took := time.Since(began); w.Code != c.code || took >= c.within {
				t.Errorf("%s: %d after %v: %s", c.name, w.Code, took, w.Body)
			}
		})
	}
}

// A token reader gets the session log redacted, still valid JSON; the owner's cookie request gets it as recorded.
func TestReadSessionLog_redactedViaToken(t *testing.T) {
	r := newRig(t)
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"m1","text":"use ghp_AbC123xyz please"}`); c != http.StatusAccepted {
		t.Fatal(c)
	}
	read := func(ctx context.Context) string {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, "GET", "/s/"+r.id+"/log", nil)
		req.SetPathValue("sessionId", r.id)
		r.api.ReadSessionLog(w, req)
		if w.Code != http.StatusOK || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		return w.Body.String()
	}
	var cookie string
	waittest.For(t, "the token in the log", func() bool {
		cookie = read(t.Context())
		return strings.Contains(cookie, "ghp_AbC123xyz")
	})
	if !strings.Contains(cookie, "use ghp_AbC123xyz please") {
		t.Fatalf("via cookie: %s", cookie)
	}
	if body := read(httpapi.WithToken(t.Context())); strings.Contains(body, "ghp_") ||
		!strings.Contains(body, "use [redacted] please") {
		t.Errorf("via token: %s", body)
	}
}

// A shell message goes to the host as shell.run, never as a message: it neither queues behind a running turn nor
// carries the interrupt flag.
func TestSendMessage_shell(t *testing.T) {
	r := newRig(t)
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"q1","text":"first"}`); c != http.StatusAccepted {
		t.Fatalf("first message: %d", c)
	}
	code, b := r.do(t, "POST", "/s/"+r.id+"/messages", `{"clientId":"sh1","text":"ls -la","shell":true,"interrupt":true}`)
	var a apitypes.MessageAccepted
	if code != http.StatusAccepted || json.Unmarshal(b, &a) != nil || a.MessageID != "sh1" || a.Queued {
		t.Errorf("shell run answered %d %s", code, b)
	}
	c := r.fake.last()
	var p event.ShellRun
	if c.Kind != event.CmdShellRun || c.ID != "sh1" || json.Unmarshal(c.Data, &p) != nil ||
		p != (event.ShellRun{RunID: "sh1", Command: "ls -la"}) {
		t.Errorf("shell run sent %s %s %s", c.ID, c.Kind, c.Data)
	}
}

// leaving is a sandbox whose bring-up the sender does not wait for: the request has ended when it is up.
type leaving struct {
	*sandboxes
	leave context.CancelFunc
}

func (s leaving) Ensure(ctx context.Context) (flowdproto.API, error) {
	s.leave()
	return s.sandboxes.Ensure(ctx)
}

// A browser that leaves while the sandbox starts: what it sent still reaches the host.
func TestSendMessage_senderLeaves(t *testing.T) {
	for id, body := range map[string]string{
		"m1":  `{"clientId":"m1","text":"hello"}`,
		"sh1": `{"clientId":"sh1","text":"ls","shell":true}`,
	} {
		r := newRig(t)
		ctx, leave := context.WithCancel(t.Context())
		r.api.Sessions.Sandboxes = leaving{r.sb, leave}
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.SetPathValue("sessionId", r.id)
		w := httptest.NewRecorder()
		r.api.SendMessage(w, req)
		if ctx.Err() == nil {
			t.Fatalf("%s: the sender never left, answer %d %s", id, w.Code, w.Body)
		}
		if got := r.fake.last().ID; got != id || w.Code != http.StatusAccepted {
			t.Errorf("%s: the host got %q, answer %d %s", id, got, w.Code, w.Body)
		}
	}
}

// A session another one started takes no message from the owner; the interrupt reaches its host as any other's.
func TestChild_refusesOwnerText(t *testing.T) {
	r := newRig(t)
	if err := r.api.Sessions.Store.Create(t.Context(), sessions.Session{ID: "w", ProjectID: "p1", ParentID: &r.id,
		WorksIn: &r.id, Name: "w", Provider: "claude", Model: "m", Mode: "auto"}, nil); err != nil {
		t.Fatal(err)
	}
	code, body := r.do(t, "POST", "/s/w/messages", `{"clientId":"m1","text":"go"}`)
	var e apitypes.Error
	// No field: the rule's refusal, not the validation's.
	if code != http.StatusBadRequest || json.Unmarshal(body, &e) != nil ||
		e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != "" {
		t.Errorf("message: %d %s", code, body)
	}
	if c := r.fake.last(); c.Session == "w" {
		t.Errorf("refused message sent %s", c.Kind)
	}
	if c := r.post(t, "/s/w/interrupt", `{}`); c != http.StatusNoContent {
		t.Errorf("interrupt: %d", c)
	}
	if c := r.fake.last(); c.Session != "w" || c.Kind != event.CmdTurnInterrupt {
		t.Errorf("interrupt sent %s %s", c.Session, c.Kind)
	}
}

var testPNG = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 24)...)
var testPDF = append([]byte("%PDF-1.4\n"), make([]byte, 24)...)

// pdfOf is a PDF fixture of n bytes: the header, padded.
func pdfOf(n int) []byte {
	return append([]byte("%PDF-1.4\n"), make([]byte, n-len("%PDF-1.4\n"))...)
}

// put uploads body as attachment id; it returns the status and the answer's body.
func (r *rig) put(t *testing.T, id, query string, body []byte) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), "PUT", r.srv.URL+"/s/"+r.id+"/attachments/"+id+query,
		bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// get reads attachment id back.
func (r *rig) get(t *testing.T, id string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Get(r.srv.URL + "/s/" + r.id + "/attachments/" + id)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, b
}

// attachedBody is a message with the attachments ids, as the browser sends it.
func attachedBody(t *testing.T, clientID string, ids ...string) string {
	t.Helper()
	in := apitypes.MessageCreate{ClientID: clientID, Text: "look"}
	for _, id := range ids {
		in.Attachments = append(in.Attachments, apitypes.Attachment{ID: id, Name: "shot.png", MediaType: "image/png",
			Size: int64(len(testPNG))})
	}
	b, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An upload is stored pending in the sandbox and answered with the type and size detected from its bytes and the
// name as given; bytes that are no image and no PDF, or too large for the type they are, never reach the sandbox.
func TestUploadAttachment(t *testing.T) {
	r := newRig(t)
	code, b := r.put(t, "a0", "", []byte("<!DOCTYPE html><script>alert(1)</script>"))
	if code != http.StatusBadRequest || !strings.Contains(string(b), `"body"`) || r.fake.AttachmentPuts() != 0 {
		t.Errorf("html upload: %d %s, %d puts", code, b, r.fake.AttachmentPuts())
	}
	code, b = r.put(t, "a1", "?name=shot.png", testPNG)
	var got apitypes.Attachment
	if code != http.StatusOK || json.Unmarshal(b, &got) != nil {
		t.Fatalf("upload: %d %s", code, b)
	}
	want := apitypes.Attachment{ID: "a1", Name: "shot.png", MediaType: "image/png", Size: int64(len(testPNG))}
	if got != want {
		t.Errorf("answer %+v, want %+v", got, want)
	}
	if data, ok := r.fake.PendingAttachment(r.id, "a1"); !ok || !bytes.Equal(data, testPNG) {
		t.Errorf("not stored pending: %v", ok)
	}
	code, b = r.put(t, "p1", "?name=spec.pdf", testPDF)
	if code != http.StatusOK || json.Unmarshal(b, &got) != nil {
		t.Fatalf("upload of a PDF: %d %s", code, b)
	}
	want = apitypes.Attachment{ID: "p1", Name: "spec.pdf", MediaType: "application/pdf", Size: int64(len(testPDF))}
	if got != want {
		t.Errorf("answer %+v, want %+v", got, want)
	}
	for _, c := range []struct {
		name, id, query string
		body            []byte
	}{
		{"pdf past its limit", "p2", "?name=x.pdf", pdfOf(flowdproto.MaxAttachmentPDF + 1)},
		{"png past its limit", "a2", "?name=x.png", append(bytes.Clone(testPNG), make([]byte, flowdproto.MaxAttachment)...)},
		{"text claiming to be a pdf", "p3", "?name=x.pdf", []byte("not a pdf")},
	} {
		if code, b := r.put(t, c.id, c.query, c.body); code != http.StatusBadRequest ||
			!strings.Contains(string(b), `"body"`) {
			t.Errorf("%s: %d %s", c.name, code, b)
		}
	}
	if r.fake.AttachmentPuts() != 2 {
		t.Errorf("%d puts, want the two uploads only", r.fake.AttachmentPuts())
	}
}

// A message names its uploads and flowd commits them: a committed attachment comes back with its detected type and
// headers that keep a browser from reading it as anything else; a pending one, or bytes from the sandbox that are
// no image and no PDF, are not served.
func TestSendMessage_attachments(t *testing.T) {
	r := newRig(t)
	if code, b := r.put(t, "a1", "", testPNG); code != http.StatusOK {
		t.Fatalf("upload: %d %s", code, b)
	}
	if resp, b := r.get(t, "a1"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("pending attachment: %d %s", resp.StatusCode, b)
	}
	if c := r.post(t, "/s/"+r.id+"/messages", attachedBody(t, "m1", "a1")); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	resp, b := r.get(t, "a1")
	if resp.StatusCode != http.StatusOK || !bytes.Equal(b, testPNG) {
		t.Fatalf("read: %d %q", resp.StatusCode, b)
	}
	for h, want := range map[string]string{
		"Content-Type":            "image/png",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
		"Content-Disposition":     "inline",
		"Cache-Control":           "private, max-age=31536000, immutable",
	} {
		if got := resp.Header.Get(h); got != want {
			t.Errorf("%s: %q, want %q", h, got, want)
		}
	}
	r.fake.mu.Lock()
	r.fake.attData = []byte("<!DOCTYPE html><script>alert(1)</script>")
	r.fake.mu.Unlock()
	if resp, b := r.get(t, "a1"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("non-image bytes: %d %s", resp.StatusCode, b)
	}
}

// A committed PDF is served as a download of the detected type: application/pdf, nosniff, the sandbox CSP and
// Content-Disposition attachment, so it is never rendered in Flow's origin.
func TestSendMessage_attachmentPDF(t *testing.T) {
	r := newRig(t)
	if code, b := r.put(t, "p1", "?name=spec.pdf", testPDF); code != http.StatusOK {
		t.Fatalf("upload: %d %s", code, b)
	}
	body := `{"clientId":"m1","text":"look","attachments":[{"id":"p1","name":"spec.pdf","mediaType":"application/pdf",` +
		`"size":` + strconv.Itoa(len(testPDF)) + `}]}`
	if c := r.post(t, "/s/"+r.id+"/messages", body); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	resp, b := r.get(t, "p1")
	if resp.StatusCode != http.StatusOK || !bytes.Equal(b, testPDF) {
		t.Fatalf("read: %d %q", resp.StatusCode, b)
	}
	for h, want := range map[string]string{
		"Content-Type":            "application/pdf",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
		"Content-Disposition":     "attachment",
		"Cache-Control":           "private, max-age=31536000, immutable",
	} {
		if got := resp.Header.Get(h); got != want {
			t.Errorf("%s: %q, want %q", h, got, want)
		}
	}
}

// orchestratorStore reads every session as an orchestrator's.
type orchestratorStore struct{ sessions.SQL }

func (s orchestratorStore) Get(ctx context.Context, id string) (sessions.Session, error) {
	se, err := s.SQL.Get(ctx, id)
	se.Role = string(apitypes.SessionRoleOrchestrator)
	return se, err
}

func TestOverrideCourse(t *testing.T) {
	r := newRig(t)
	r.api.Sessions.Store = orchestratorStore{r.api.Sessions.Store.(sessions.SQL)}
	// The rig's host started without the role, and so without a course to override: the next one has it.
	if err := r.fake.StopSession(t.Context(), r.id, false); err != nil {
		t.Fatal(err)
	}
	const head = "5c1e0b2a9f3d4e8b7c6a5d4e3f2a1b0c9d8e7f6a"
	// A short id would be taken and never match HEAD: refused.
	if c := r.post(t, "/s/"+r.id+"/course/override", `{"head":"5c1e0b2"}`); c != http.StatusBadRequest {
		t.Errorf("short head: %d", c)
	}
	if c := r.post(t, "/s/"+r.id+"/course/override", `{"head":"`+head+`"}`); c != http.StatusNoContent {
		t.Fatalf("override: %d", c)
	}
	var p event.CourseOverride
	if c := r.fake.last(); c.Kind != event.CmdCourseOverride || json.Unmarshal(c.Data, &p) != nil || p.Head != head {
		t.Errorf("override sent %s %s", c.Kind, c.Data)
	}
	std := newRig(t)
	if c := std.post(t, "/s/"+std.id+"/course/override", `{"head":"`+head+`"}`); c != http.StatusConflict {
		t.Errorf("standard session: %d, want conflict", c)
	}
}

// specStore reads every session as a spec session.
type specStore struct{ sessions.SQL }

func (s specStore) Get(ctx context.Context, id string) (sessions.Session, error) {
	se, err := s.SQL.Get(ctx, id)
	se.Kind = string(apitypes.SessionKindSpec)
	return se, err
}

// The owner's go goes to the host with the message, without the time the course stamps; a malformed one, one with a
// shell command and one for a spec session (no merge in its course) are refused and sent nowhere.
func TestSendMessage_go(t *testing.T) {
	const head = "5c1e0b2a9f3d4e8b7c6a5d4e3f2a1b0c9d8e7f6a"
	r := newRig(t)
	body := `{"clientId":"g1","text":"ship it","go":{"through":"release","repo":"o/r","head":"` + head +
		`","at":"2026-12-16T10:00:00Z"}}`
	if c := r.post(t, "/s/"+r.id+"/messages", body); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	var m event.MessageSend
	if c := r.fake.last(); c.Kind != event.CmdMessageSend || json.Unmarshal(c.Data, &m) != nil || m.Go == nil ||
		*m.Go != (event.CourseGo{Through: event.CourseGoThroughRelease, Repo: "o/r", Head: head}) {
		t.Errorf("sent %s %s", c.Kind, c.Data)
	}
	for name, b := range map[string]string{
		"unknown through": `{"clientId":"b1","text":"x","go":{"through":"tag"}}`,
		"short head":      `{"clientId":"b2","text":"x","go":{"through":"merge","head":"5c1e0b2"}}`,
		"with shell":      `{"clientId":"b3","text":"ls","shell":true,"go":{"through":"merge"}}`,
	} {
		code, out := r.do(t, "POST", "/s/"+r.id+"/messages", b)
		var e apitypes.Error
		if code != http.StatusBadRequest || json.Unmarshal(out, &e) != nil || e.Field != "go" {
			t.Errorf("%s: %d %s", name, code, out)
		}
		if c := r.fake.last(); c.ID != "g1" {
			t.Errorf("%s: sent %s %s", name, c.ID, c.Kind)
		}
	}
	// No deploy server registered: the host refuses through deploy, answered as invalid_request.
	code, out := r.do(t, "POST", "/s/"+r.id+"/messages", `{"clientId":"d1","text":"x","go":{"through":"deploy"}}`)
	var e apitypes.Error
	if code != http.StatusBadRequest || json.Unmarshal(out, &e) != nil || e.Code != apitypes.ErrorCodeInvalidRequest {
		t.Errorf("through deploy undeployable: %d %s", code, out)
	}
	sp := newRig(t)
	sp.api.Sessions.Store = specStore{sp.api.Sessions.Store.(sessions.SQL)}
	if c := sp.post(t, "/s/"+sp.id+"/messages", `{"clientId":"s1","text":"x","go":{"through":"merge"}}`); c != http.StatusConflict {
		t.Errorf("spec session: %d, want conflict", c)
	}
}

// A log flowd does not know ends the stream of an archived session (its log was dropped); a live session's stream
// keeps dialling.
func TestStream_droppedLogEnds(t *testing.T) {
	for _, archived := range []bool{true, false} {
		r := newRig(t)
		ctx := t.Context()
		if err := r.fake.StopSession(ctx, r.id, true); err != nil {
			t.Fatal(err)
		}
		if err := r.fake.DropSessionLog(ctx, r.id, flowdproto.SessionHistory{}); err != nil {
			t.Fatal(err)
		}
		if archived {
			if err := r.api.Sessions.Store.Archive(ctx, r.id, false); err != nil {
				t.Fatal(err)
			}
		}
		dialled := func() int {
			r.fake.mu.Lock()
			defer r.fake.mu.Unlock()
			return len(r.fake.dials)
		}
		rctx, cancel := context.WithCancel(waittest.Context(t))
		req, _ := http.NewRequestWithContext(rctx, "GET", r.srv.URL+"/s/"+r.id+"/events", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		copied := make(chan error, 1)
		go func() {
			_, err := io.Copy(io.Discard, resp.Body)
			copied <- err
		}()
		if !archived {
			// A live session's stream dials again: the client leaves once it did.
			waittest.For(t, "the stream dialling again", func() bool { return dialled() >= 2 })
			cancel()
		}
		err = waittest.Recv(t, "the stream's end", copied)
		_ = resp.Body.Close()
		cancel()
		dials := dialled()
		if archived && (err != nil || dials != 1) {
			t.Errorf("archived: stream ended with %v after %d dials, want EOF after one", err, dials)
		}
		if !archived && (err == nil || dials < 2) {
			t.Errorf("live: stream ended with %v after %d dials, want it dialling until the client left", err, dials)
		}
	}
}
