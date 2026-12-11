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
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/sse"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/projects"
	sbx "github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/ssewire"
	"github.com/trick77/flow/internal/store"
)

// flaky wraps the fake flowd: its first event stream breaks after a few events (a flowd restart), and a reply to
// request "gone" is refused as not pending.
type flaky struct {
	*flowdfake.Fake
	mu      sync.Mutex
	broken  bool
	dials   []int64
	sent    []event.Command
	putErr  error  // PutSecret's answer when set
	cmdErr  error  // Command's answer when set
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

func (f *flaky) PutSecret(ctx context.Context, sessionID, key string, value []byte) error {
	f.mu.Lock()
	err := f.putErr
	f.mu.Unlock()
	if err != nil {
		return err
	}
	return f.Fake.PutSecret(ctx, sessionID, key, value)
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
	cmdErr := f.cmdErr
	f.mu.Unlock()
	if cmdErr != nil {
		return flowdproto.CommandResult{}, cmdErr
	}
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

var errNotWarm = sbx.ErrNotWarm

// sandboxes hands out the fake flowd; with stopped set Warm answers not warm (a stopped sandbox), and Ensure counts
// the bring-ups asked for.
type sandboxes struct {
	api     flowdproto.API
	mu      sync.Mutex
	stopped bool
	warmErr error // Warm's answer when set
	ensures int
	warms   int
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
	s.warms++
	if s.warmErr != nil {
		return nil, s.warmErr
	}
	if s.stopped {
		return nil, errNotWarm
	}
	return s.api, nil
}

func (s *sandboxes) Forget() {}

func (s *sandboxes) set(stopped bool) (ensures, warms int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = stopped
	return s.ensures, s.warms
}

func (s *sandboxes) counts() (ensures, warms int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ensures, s.warms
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
	hub  *sse.Hub[apitypes.AppEvent]
}

func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ps := projects.SQL{DB: db}
	_ = ps.Create(t.Context(), projects.Project{ID: "p1", Name: "demo"}, []projects.Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}})
	fake := &flaky{Fake: flowdfake.New()}
	fake.Script = flowdfake.Replay(demo(t))
	hub := sse.NewHub[apitypes.AppEvent](sse.HubOptions{})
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
	for path, want := range map[string]int{
		"/s/" + r.id + "/interrupt": http.StatusNoContent,
		"/s/nope/interrupt":         http.StatusNotFound,
		"/s/nope/messages":          http.StatusNotFound,
		"/s/nope/permissions/x":     http.StatusNotFound,
	} {
		if c := r.post(t, path, `{}`); c != want {
			t.Errorf("%s: %d, want %d", path, c, want)
		}
	}
	for body, want := range map[string]int{`{"clientId":"","text":"x"}`: 400, `{"clientId":"a","text":" "}`: 400,
		`nope`: 400, `{"clientId":"a","text":"x","interrupt":true}`: 202} {
		if c := r.post(t, "/s/"+r.id+"/messages", body); c != want {
			t.Errorf("message %s: %d", body, c)
		}
	}
	for body, want := range map[string]int{`{"decision":"maybe"}`: 400, `nope`: 400} {
		if c := r.post(t, "/s/"+r.id+"/permissions/x", body); c != want {
			t.Errorf("reply %s: %d", body, c)
		}
	}
	if c := r.post(t, "/s/"+r.id+"/permissions/gone", `{"decision":"deny"}`); c != http.StatusConflict {
		t.Errorf("reply to a request not pending: %d", c)
	}
	resp, _ := http.Get(r.srv.URL + "/s/" + r.id + "/events?after=-1")
	_ = resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("bad position: %d", resp.StatusCode)
	}
	resp, _ = http.Get(r.srv.URL + "/s/nope/events")
	_ = resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("unknown session stream: %d", resp.StatusCode)
	}
}

// An interrupt without a body stays a plain stop of the turn; a body may ask for the background tasks instead, and a
// body that does not read is refused rather than taken as either.
func TestInterruptTurn_backgroundIntent(t *testing.T) {
	r := newRig(t)
	path := r.srv.URL + "/s/" + r.id + "/interrupt"
	resp, err := http.Post(path, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("interrupt without a body: %d", resp.StatusCode)
	}
	var p event.TurnInterrupt
	if c := r.fake.last(); c.Kind != event.CmdTurnInterrupt || json.Unmarshal(c.Data, &p) != nil || p.Background {
		t.Errorf("plain interrupt sent %s %s", c.Kind, c.Data)
	}
	if c := r.post(t, "/s/"+r.id+"/interrupt", `{"background":true}`); c != http.StatusNoContent {
		t.Fatalf("background stop: %d", c)
	}
	p = event.TurnInterrupt{}
	if c := r.fake.last(); c.Kind != event.CmdTurnInterrupt || json.Unmarshal(c.Data, &p) != nil || !p.Background {
		t.Errorf("background stop sent %s %s", c.Kind, c.Data)
	}
	if c := r.post(t, "/s/"+r.id+"/interrupt", `{"shells":true}`); c != http.StatusNoContent {
		t.Fatalf("shells stop: %d", c)
	}
	p = event.TurnInterrupt{}
	if c := r.fake.last(); c.Kind != event.CmdTurnInterrupt || json.Unmarshal(c.Data, &p) != nil || !p.Shells ||
		p.Background {
		t.Errorf("shells stop sent %s %s", c.Kind, c.Data)
	}
	if c := r.post(t, "/s/"+r.id+"/interrupt", `{"shells":true,"runId":"run-1"}`); c != http.StatusNoContent {
		t.Fatalf("shells stop of one run: %d", c)
	}
	p = event.TurnInterrupt{}
	if c := r.fake.last(); c.Kind != event.CmdTurnInterrupt || json.Unmarshal(c.Data, &p) != nil || !p.Shells ||
		p.RunID != "run-1" {
		t.Errorf("shells stop of one run sent %s %s", c.Kind, c.Data)
	}
	for _, body := range []string{`nope`, `{"background":"yes"}`, `{"turn":true}`, `{"runId":"run-1"}`} {
		if c := r.post(t, "/s/"+r.id+"/interrupt", body); c != http.StatusBadRequest {
			t.Errorf("interrupt %s: %d, want 400", body, c)
		}
	}
	// A body without a declared length that carries nothing (chunked, empty or blank) is no body either, whatever its
	// Content-Type.
	for _, c := range []struct{ body, contentType string }{{"", ""}, {" \n\t", "text/plain"}, {"", "application/json"}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(c.body))
		if err != nil {
			t.Fatal(err)
		}
		req.ContentLength = -1
		req.TransferEncoding = []string{"chunked"}
		if c.contentType != "" {
			req.Header.Set("Content-Type", c.contentType)
		}
		// The background stop before: the plain stop must come from this request.
		_ = r.post(t, "/s/"+r.id+"/interrupt", `{"background":true}`)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("chunked interrupt %q (%s): %d", c.body, c.contentType, resp.StatusCode)
		}
		p = event.TurnInterrupt{}
		if cmd := r.fake.last(); cmd.Kind != event.CmdTurnInterrupt || json.Unmarshal(cmd.Data, &p) != nil ||
			p.Background {
			t.Errorf("chunked interrupt %q sent %s %s, want a plain stop", c.body, cmd.Kind, cmd.Data)
		}
	}
}

// A task id goes through to the host as the stop of that one task; together with background or shells it is
// refused with the field named.
func TestInterruptTurn_taskID(t *testing.T) {
	r := newRig(t)
	if c := r.post(t, "/s/"+r.id+"/interrupt", `{"taskId":"task-7"}`); c != http.StatusNoContent {
		t.Fatalf("task stop: %d", c)
	}
	var p event.TurnInterrupt
	if c := r.fake.last(); c.Kind != event.CmdTurnInterrupt || json.Unmarshal(c.Data, &p) != nil ||
		p.TaskID != "task-7" || p.Background || p.Shells {
		t.Errorf("task stop sent %s %s", c.Kind, c.Data)
	}
	for _, body := range []string{`{"taskId":"task-7","background":true}`, `{"taskId":"task-7","shells":true}`} {
		resp, err := http.Post(r.srv.URL+"/s/"+r.id+"/interrupt", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var e apitypes.Error
		_ = json.NewDecoder(resp.Body).Decode(&e)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != "taskId" {
			t.Errorf("interrupt %s: %d %+v, want invalid_request on taskId", body, resp.StatusCode, e)
		}
	}
}

// The owner's pass for one commit reaches the orchestrator's host as course.override; a session without a course and
// a head that is no commit id are refused before anything is sent.
func TestOverrideCourse(t *testing.T) {
	r := newRig(t)
	r.api.Sessions.Store = orchestratorStore{r.api.Sessions.Store.(sessions.SQL)}
	const head = "5c1e0b2a9f3d4e8b7c6a5d4e3f2a1b0c9d8e7f6a"
	// A short id would be taken and never match HEAD: refused.
	for body, code := range map[string]int{`{"head":"5c1e0b2"}`: http.StatusBadRequest,
		`{"head":"5C1E0B2A9F3D4E8B7C6A5D4E3F2A1B0C9D8E7F6A"}`: http.StatusBadRequest,
		`{"head":"` + head + `; rm"}`:                         http.StatusBadRequest} {
		if c := r.post(t, "/s/"+r.id+"/course/override", body); c != code {
			t.Errorf("%s: %d, want %d", body, c, code)
		}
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

// orchestratorStore reads every session as an orchestrator's.
type orchestratorStore struct{ sessions.SQL }

func (s orchestratorStore) Get(ctx context.Context, id string) (sessions.Session, error) {
	se, err := s.SQL.Get(ctx, id)
	se.Role = string(apitypes.SessionRoleOrchestrator)
	return se, err
}

// A stream of a session whose sandbox is stopped asks for the sandbox ever more rarely (each look takes the
// project's lock and asks Incus), and at once when the sandbox changes (the owner started it).
func TestStream_stoppedSandboxBacksOffAndWakesOnAChange(t *testing.T) {
	r := newRig(t)
	r.api.MaxRetry = time.Minute
	_, warms0 := r.sb.set(true)
	ctx, cancel := context.WithTimeout(t.Context(), waittest.HangGuard)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", r.srv.URL+"/s/"+r.id+"/events", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	frames := make(chan ssewire.Frame, 100)
	go func() {
		_ = ssewire.Parse(resp.Body, func(f ssewire.Frame) bool {
			if f.Event != "" {
				frames <- f
			}
			return true
		})
	}()
	time.Sleep(600 * time.Millisecond)
	// Retry 10 ms doubling: 10+20+40+80+160+320 ms, six or seven looks; a fixed retry would have made sixty.
	if _, warms := r.sb.counts(); warms-warms0 > 10 {
		t.Errorf("%d looks at a stopped sandbox in 600 ms", warms-warms0)
	}
	select {
	case f := <-frames:
		t.Fatalf("frame from a stopped sandbox %+v", f)
	default:
	}
	r.sb.set(false)
	r.hub.Publish(apitypes.AppEvent{Kind: apitypes.AppEventKindSandboxUpdated, Sandbox: &apitypes.Sandbox{}})
	select {
	case f := <-frames:
		if f.Event != "flow" {
			t.Errorf("frame %+v", f)
		}
	case <-time.After(waittest.HangGuard):
		t.Fatal("the start of the sandbox did not wake the stream")
	}
}

// Interrupting or answering a request in a stopped sandbox starts it not: the interrupt is a no-op, the reply finds
// no request pending.
func TestCommands_stoppedSandboxStartsNothing(t *testing.T) {
	r := newRig(t)
	if err := r.fake.StopSession(t.Context(), r.id, false); err != nil { // the stop ended the host too
		t.Fatal(err)
	}
	ensures, _ := r.sb.set(true)
	if c := r.post(t, "/s/"+r.id+"/interrupt", `{}`); c != http.StatusNoContent {
		t.Errorf("interrupt in a stopped sandbox: %d", c)
	}
	if c := r.post(t, "/s/"+r.id+"/permissions/x", `{"decision":"allow_once"}`); c != http.StatusConflict {
		t.Errorf("reply in a stopped sandbox: %d", c)
	}
	if n, _ := r.sb.counts(); n != ensures {
		t.Errorf("%d bring-ups for commands with nothing to act on", n-ensures)
	}
	if st, _ := r.fake.Session(t.Context(), r.id); st.Unit != flowdproto.UnitInactive {
		t.Errorf("host started for a no-op: %s", st.Unit)
	}
}

// The text limit is measured as encoded JSON: 60'000 "<" are 360'000 bytes once escaped, over the limit, while
// 200'000 plain letters pass.
func TestSendMessage_textLimitAfterEncoding(t *testing.T) {
	r := newRig(t)
	body := func(text string) string {
		b, _ := json.Marshal(apitypes.MessageCreate{ClientID: "c-" + text[:1], Text: text})
		return string(b)
	}
	if c := r.post(t, "/s/"+r.id+"/messages", body(strings.Repeat("<", 60_000))); c != http.StatusBadRequest {
		t.Errorf("escaped text over the limit: %d", c)
	}
	if c := r.post(t, "/s/"+r.id+"/messages", body(strings.Repeat("a", 200_000))); c != http.StatusAccepted {
		t.Errorf("text under the limit: %d", c)
	}
}

// The queued flag says what the host did with the message, not what the mirrored status said before it was sent.
func TestSendMessage_queuedComesFromTheHost(t *testing.T) {
	r := newRig(t)
	accepted := func(body string) apitypes.MessageAccepted {
		t.Helper()
		resp, err := http.Post(r.srv.URL+"/s/"+r.id+"/messages", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var a apitypes.MessageAccepted
		_ = json.NewDecoder(resp.Body).Decode(&a)
		return a
	}
	if a := accepted(`{"clientId":"q1","text":"first"}`); a.Queued {
		t.Error("a message to an idle session reported queued")
	}
	// The first turn now waits for its permission reply: the next message queues behind it.
	if a := accepted(`{"clientId":"q2","text":"second"}`); !a.Queued {
		t.Error("a message behind a running turn was not reported queued")
	}
	if a := accepted(`{"clientId":"q2","text":"second"}`); !a.Queued {
		t.Error("a retry of a queued message was not reported queued")
	}
}

// whenBusy goes to the host as asked, interrupt being the older way to ask for one of its values; steer only where the
// agent takes it. steered in the answer is the host's word.
func TestSendMessage_whenBusy(t *testing.T) {
	r := newRig(t)
	// The fake's turn stays open at a request; one without an id is none the owner could answer, so the turn runs on.
	r.fake.Script = func(string) []event.EventDraft {
		return []event.EventDraft{{Kind: event.KindPermissionRequested, Data: json.RawMessage(`{}`)}}
	}
	post := func(id, body string) (int, apitypes.MessageAccepted) {
		t.Helper()
		resp, err := http.Post(r.srv.URL+"/s/"+id+"/messages", "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var a apitypes.MessageAccepted
		_ = json.NewDecoder(resp.Body).Decode(&a)
		return resp.StatusCode, a
	}
	sent := func() event.WhenBusy {
		t.Helper()
		var m event.MessageSend
		if c := r.fake.last(); c.Kind != event.CmdMessageSend || json.Unmarshal(c.Data, &m) != nil {
			t.Fatalf("command %s %s", c.Kind, c.Data)
		}
		return m.WhenBusy
	}
	if c, a := post(r.id, `{"clientId":"m1","text":"go"}`); c != http.StatusAccepted || a.Steered {
		t.Fatalf("first message: %d %+v", c, a)
	}
	for range 2 { // the second is a retry
		if c, a := post(r.id, `{"clientId":"m2","text":"x","whenBusy":"steer"}`); c != http.StatusAccepted || !a.Queued || !a.Steered {
			t.Errorf("steered: %d %+v", c, a)
		}
	}
	if b := sent(); b != event.WhenBusySteer {
		t.Errorf("steer sent as %q", b)
	}
	for i, tc := range []struct {
		fields string
		want   event.WhenBusy // "": refused
	}{
		{``, event.WhenBusyQueue},
		{`,"whenBusy":"queue"`, event.WhenBusyQueue},
		{`,"interrupt":true`, event.WhenBusyInterrupt},
		{`,"whenBusy":"interrupt"`, event.WhenBusyInterrupt},
		{`,"interrupt":true,"whenBusy":"interrupt"`, event.WhenBusyInterrupt},
		{`,"interrupt":true,"whenBusy":"steer"`, ""},
		{`,"interrupt":true,"whenBusy":"queue"`, ""},
		{`,"whenBusy":"later"`, ""},
		{`,"whenBusy":"steer","attachments":[{"id":"a1","name":"a.png","mediaType":"image/png","size":1}]`, event.WhenBusyQueue},
	} {
		c, a := post(r.id, `{"clientId":"w`+strconv.Itoa(i)+`","text":"x"`+tc.fields+`}`)
		switch {
		case tc.want == "":
			if c != http.StatusBadRequest {
				t.Errorf("%s: %d", tc.fields, c)
			}
		case sent() != tc.want || a.Steered:
			t.Errorf("%s: %d, sent %q, answer %+v", tc.fields, c, sent(), a)
		}
	}
	s, err := r.api.Sessions.Create(t.Context(), apitypes.SessionCreate{ProjectID: "p1", RepoIds: []string{"r1"},
		Provider: "opencode", Model: "deepseek/deepseek-flash", Mode: "auto", Title: "oc"})
	if err != nil {
		t.Fatal(err)
	}
	post(s.Summary.ID, `{"clientId":"o1","text":"go"}`)
	// OpenCode takes it too (delivery steer).
	if _, a := post(s.Summary.ID, `{"clientId":"o2","text":"x","whenBusy":"steer"}`); !a.Queued || !a.Steered || sent() != event.WhenBusySteer {
		t.Errorf("opencode: %+v, sent %q", a, sent())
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
	r.hub.Close()
	w := httptest.NewRecorder()
	r.api.StreamAppEvents(w, httptest.NewRequest("GET", "/events", nil))
	if w.Code != 500 {
		t.Errorf("closed hub: %d", w.Code)
	}
}

// An EventSource that reconnects by itself keeps its URL (?after of when it opened) and sends Last-Event-ID: the
// larger of the two is where the tab really is.
func TestPosition(t *testing.T) {
	for _, c := range []struct {
		q, last string
		want    int64
		ok      bool
	}{{"", "", 0, true}, {"?after=7", "", 7, true}, {"", "9", 9, true}, {"?after=3", "12", 12, true},
		{"?after=12", "3", 12, true}, {"?after=x", "", 0, false}, {"", "-1", 0, false}} {
		r := httptest.NewRequest("GET", "/"+c.q, nil)
		if c.last != "" {
			r.Header.Set("Last-Event-ID", c.last)
		}
		n, ok := position(r)
		if ok != c.ok || (ok && n != c.want) {
			t.Errorf("%q / %q = %d %v, want %d", c.q, c.last, n, ok, c.want)
		}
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

// Strings are redacted one by one: a pattern that would match across a string's end (URL userinfo up to the next @)
// leaves both strings and their keys; large numbers stay exact.
func TestRedactedJSON_matchAcrossStrings(t *testing.T) {
	v := map[string]any{"a": "see https://u:", "b": "x@host ghp_AbC123xyz", "n": int64(1) << 60}
	if b, _ := redactedJSON(v); !strings.Contains(string(b), `"n":1152921504606846976`) {
		t.Errorf("number changed: %s", b)
	}
	delete(v, "n")
	b, err := redactedJSON(v)
	if err != nil || !json.Valid(b) || strings.Contains(string(b), "ghp_") {
		t.Fatalf("%s %v", b, err)
	}
	var got map[string]string
	if err := json.Unmarshal(b, &got); err != nil || got["a"] != "see https://u:" || got["b"] != "x@host [redacted]" {
		t.Errorf("%v %v", got, err)
	}
}

// A shell message goes to the host as shell.run, never as a message: it neither queues behind a running turn nor
// carries the interrupt flag.
func TestSendMessage_shell(t *testing.T) {
	r := newRig(t)
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"q1","text":"first"}`); c != http.StatusAccepted {
		t.Fatalf("first message: %d", c)
	}
	resp, err := http.Post(r.srv.URL+"/s/"+r.id+"/messages", "application/json",
		strings.NewReader(`{"clientId":"sh1","text":"ls -la","shell":true,"interrupt":true}`))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var a apitypes.MessageAccepted
	_ = json.NewDecoder(resp.Body).Decode(&a)
	if resp.StatusCode != http.StatusAccepted || a.MessageID != "sh1" || a.Queued {
		t.Errorf("shell run answered %d %+v", resp.StatusCode, a)
	}
	c := r.fake.last()
	var p event.ShellRun
	if c.Kind != event.CmdShellRun || c.ID != "sh1" || json.Unmarshal(c.Data, &p) != nil ||
		p != (event.ShellRun{RunID: "sh1", Command: "ls -la"}) {
		t.Errorf("shell run sent %s %s %s", c.ID, c.Kind, c.Data)
	}
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"sh2","text":" ","shell":true}`); c != http.StatusBadRequest {
		t.Errorf("blank shell command: %d", c)
	}
}

// worker adds a session that works in the rig session's worktrees and returns its id.
func (r *rig) worker(t *testing.T, id, reviewRole string) string {
	t.Helper()
	if err := r.api.Sessions.Store.Create(t.Context(), sessions.Session{ID: id, ProjectID: "p1", ParentID: &r.id,
		WorksIn: &r.id, ReviewRole: reviewRole, Name: id, Provider: "claude", Model: "m", Mode: "auto"}, nil); err != nil {
		t.Fatal(err)
	}
	return id
}

// child adds a session the rig session started, with its own directory, and returns its id.
func (r *rig) child(t *testing.T, id string) string {
	t.Helper()
	if err := r.api.Sessions.Store.Create(t.Context(), sessions.Session{ID: id, ProjectID: "p1", ParentID: &r.id,
		Name: id, Provider: "claude", Model: "m", Mode: "auto"}, nil); err != nil {
		t.Fatal(err)
	}
	return id
}

// A session another one started, in that one's worktrees (implementer or reviewer) or its own, takes no message, shell
// command, queue operation or upload from the owner; replies and the interrupt reach its host as any other's.
func TestChild_refusesOwnerText(t *testing.T) {
	for name, add := range map[string]func(*rig, *testing.T) string{
		"implementer": func(r *rig, t *testing.T) string { return r.worker(t, "w", "") },
		"reviewer":    func(r *rig, t *testing.T) string { return r.worker(t, "w", "reviewer") },
		"own":         func(r *rig, t *testing.T) string { return r.child(t, "w") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			base := "/s/" + add(r, t)
			// The host runs and takes commands: a refusal below is the rule's, not a missing host's.
			if c := r.post(t, base+"/questions/q1", `{"text":"yes"}`); c != http.StatusNoContent {
				t.Fatalf("question reply: %d", c)
			}
			if c := r.fake.last(); c.Session != "w" || c.Kind != event.CmdQuestionReply || c.ID != "reply-q1" {
				t.Errorf("question reply sent %s %s %s", c.Session, c.Kind, c.ID)
			}
			sent := func() int {
				r.fake.mu.Lock()
				defer r.fake.mu.Unlock()
				return len(r.fake.sent)
			}
			before := sent()
			ensures, _ := r.sb.counts()
			for _, q := range []struct{ method, path, body string }{
				{"POST", "/messages", `{"clientId":"m1","text":"go"}`},
				{"POST", "/messages", `{"clientId":"m2","text":"go","interrupt":true}`},
				{"POST", "/messages", `{"clientId":"sh1","text":"ls","shell":true}`},
				{"POST", "/queue/m3/send-now", ""},
				{"DELETE", "/queue/m3", ""},
				{"PUT", "/attachments/a1", string(testPNG)},
			} {
				code, body := r.do(t, q.method, base+q.path, q.body)
				var e apitypes.Error
				// No field: the rule's refusal, not the validation's.
				if code != http.StatusBadRequest || json.Unmarshal(body, &e) != nil ||
					e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != "" {
					t.Errorf("%s %s %s: %d %s", q.method, q.path, q.body, code, body)
				}
				if n := sent(); n != before {
					t.Errorf("%s %s %s sent %s", q.method, q.path, q.body, r.fake.last().Kind)
					before = n
				}
			}
			if n, _ := r.sb.counts(); n != ensures || r.fake.AttachmentPuts() != 0 {
				t.Errorf("refusals asked for the sandbox %d times and uploaded %d", n-ensures, r.fake.AttachmentPuts())
			}
			// Invalid input answers as anywhere: the field.
			if _, body := r.do(t, "POST", base+"/messages", `{"clientId":"m4","text":" "}`); !strings.Contains(string(body), `"text"`) {
				t.Errorf("blank message: %s", body)
			}
			if c := r.post(t, base+"/interrupt", `{}`); c != http.StatusNoContent {
				t.Errorf("interrupt: %d", c)
			}
			if c := r.fake.last(); c.Session != "w" || c.Kind != event.CmdTurnInterrupt {
				t.Errorf("interrupt sent %s %s", c.Session, c.Kind)
			}
			if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"m1","text":"go"}`); c != http.StatusAccepted {
				t.Errorf("message to the session that started it: %d", c)
			}
		})
	}
}

// Archived comes before the refusal of the owner's text.
func TestWorksIn_archived(t *testing.T) {
	r := newRig(t)
	base := "/s/" + r.worker(t, "w", "")
	if err := r.api.Sessions.Store.Archive(t.Context(), "w", false); err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct{ method, path, body string }{
		{"POST", "/messages", `{"clientId":"m1","text":"go"}`},
		{"POST", "/queue/m1/send-now", ""},
		{"DELETE", "/queue/m1", ""},
	} {
		code, body := r.do(t, q.method, base+q.path, q.body)
		var e apitypes.Error
		if code != http.StatusConflict || json.Unmarshal(body, &e) != nil || e.Code != apitypes.ErrorCodeSessionArchived {
			t.Errorf("%s %s: %d %s", q.method, q.path, code, body)
		}
	}
}

var testPNG = append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 24)...)

// put uploads body as attachment id with the query name; it returns the status and the answer's body.
func (r *rig) put(t *testing.T, id, name string, body []byte) (int, []byte) {
	t.Helper()
	u := r.srv.URL + "/s/" + r.id + "/attachments/" + id
	if name != "" {
		u += "?name=" + url.QueryEscape(name)
	}
	req, _ := http.NewRequestWithContext(t.Context(), "PUT", u, bytes.NewReader(body))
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
func attachedBody(t *testing.T, clientID string, shell bool, ids ...string) string {
	t.Helper()
	in := apitypes.MessageCreate{ClientID: clientID, Text: "look", Shell: shell}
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
// name as given.
func TestUploadAttachment(t *testing.T) {
	r := newRig(t)
	code, b := r.put(t, "a1", "shot ü.png", testPNG)
	var got apitypes.Attachment
	if code != http.StatusOK || json.Unmarshal(b, &got) != nil {
		t.Fatalf("upload: %d %s", code, b)
	}
	want := apitypes.Attachment{ID: "a1", Name: "shot ü.png", MediaType: "image/png", Size: int64(len(testPNG))}
	if got != want {
		t.Errorf("answer %+v, want %+v", got, want)
	}
	if data, ok := r.fake.PendingAttachment(r.id, "a1"); !ok || !bytes.Equal(data, testPNG) {
		t.Errorf("not stored pending: %v", ok)
	}
	if code, _ := r.put(t, "a2", "", testPNG); code != http.StatusOK {
		t.Errorf("upload without a name: %d", code)
	}
}

func TestUploadAttachment_refused(t *testing.T) {
	r := newRig(t)
	big := append(append([]byte{}, testPNG...), make([]byte, flowdproto.MaxAttachment)...)
	for name, c := range map[string]struct {
		id, name string
		body     []byte
		field    string
	}{
		"too large":    {"a1", "", big, "body"},
		"empty":        {"a1", "", nil, "body"},
		"html":         {"a1", "", []byte("<!DOCTYPE html><script>alert(1)</script>"), "body"},
		"svg":          {"a1", "", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), "body"},
		"bad id":       {"Shot", "", testPNG, "attachmentId"},
		"dot id":       {".pending", "", testPNG, "attachmentId"},
		"control name": {"a1", "a\nb.png", testPNG, "name"},
		"long name":    {"a1", strings.Repeat("a", 256), testPNG, "name"},
	} {
		code, b := r.put(t, c.id, c.name, c.body)
		var e apitypes.Error
		_ = json.Unmarshal(b, &e)
		if code != http.StatusBadRequest || e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != c.field {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	if n := r.fake.AttachmentPuts(); n != 0 {
		t.Errorf("%d puts reached the sandbox", n)
	}
}

func TestUploadAttachment_archived(t *testing.T) {
	r := newRig(t)
	if err := r.api.Sessions.Archive(t.Context(), r.id); err != nil {
		t.Fatal(err)
	}
	code, b := r.put(t, "a1", "", testPNG)
	if code != http.StatusConflict || !strings.Contains(string(b), string(apitypes.ErrorCodeSessionArchived)) {
		t.Errorf("upload to an archived session: %d %s", code, b)
	}
	if n := r.fake.AttachmentPuts(); n != 0 {
		t.Errorf("%d puts reached the sandbox", n)
	}
}

// Like a message, an upload starts a stopped sandbox.
func TestUploadAttachment_startsStoppedSandbox(t *testing.T) {
	r := newRig(t)
	if err := r.fake.StopSession(t.Context(), r.id, false); err != nil {
		t.Fatal(err)
	}
	ensures, _ := r.sb.set(true)
	if code, b := r.put(t, "a1", "", testPNG); code != http.StatusOK {
		t.Fatalf("upload: %d %s", code, b)
	}
	if n, _ := r.sb.counts(); n <= ensures {
		t.Error("the sandbox was not started")
	}
	if _, ok := r.fake.PendingAttachment(r.id, "a1"); !ok {
		t.Error("not stored")
	}
}

// A message names its uploads: flowd commits them and the logged message carries the references, queued or not.
func TestSendMessage_attachments(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"a1", "a2", "a3"} {
		if code, b := r.put(t, id, "", testPNG); code != http.StatusOK {
			t.Fatalf("upload %s: %d %s", id, code, b)
		}
	}
	if c := r.post(t, "/s/"+r.id+"/messages", attachedBody(t, "m1", false, "a1", "a2")); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	// The first turn now waits for its permission reply: this one queues.
	if c := r.post(t, "/s/"+r.id+"/messages", attachedBody(t, "m2", false, "a3")); c != http.StatusAccepted {
		t.Fatalf("queued message: %d", c)
	}
	for _, id := range []string{"a1", "a2", "a3"} {
		if _, ok := r.fake.CommittedAttachment(r.id, id); !ok {
			t.Errorf("%s not committed", id)
		}
	}
	want := map[string][]string{"m1": {"a1", "a2"}, "m2": {"a3"}}
	got := map[string][]string{}
	st, err := r.fake.Session(t.Context(), r.id)
	if err != nil {
		t.Fatal(err)
	}
	for e, err := range r.fake.Fake.Events(t.Context(), r.id, 0) {
		if err != nil {
			t.Fatal(err)
		}
		var atts []event.Attachment
		var msg string
		switch e.Kind {
		case event.KindMessageUser:
			var p event.UserMessage
			_ = json.Unmarshal(e.Data, &p)
			msg, atts = p.MessageID, p.Attachments
		case event.KindMessageQueued:
			var p event.MessageQueued
			_ = json.Unmarshal(e.Data, &p)
			msg, atts = p.MessageID, p.Attachments
		}
		if _, ok := got[msg]; msg != "" && !ok {
			for _, a := range atts {
				got[msg] = append(got[msg], a.ID)
				if a.Name != "shot.png" || a.MediaType != "image/png" || a.Size != int64(len(testPNG)) {
					t.Errorf("%s: attachment %+v", msg, a)
				}
			}
		}
		if e.Seq >= st.LastSeq {
			break
		}
	}
	for msg, ids := range want {
		if strings.Join(got[msg], ",") != strings.Join(ids, ",") {
			t.Errorf("%s carries %v, want %v", msg, got[msg], ids)
		}
	}
	// No attachments: the command has no attachments key, as before.
	if c := r.post(t, "/s/"+r.id+"/messages", `{"clientId":"m3","text":"plain"}`); c != http.StatusAccepted {
		t.Fatalf("plain message: %d", c)
	}
	if c := r.fake.last(); strings.Contains(string(c.Data), "attachments") {
		t.Errorf("plain message sent %s", c.Data)
	}
}

func TestSendMessage_attachmentsRefused(t *testing.T) {
	r := newRig(t)
	if code, b := r.put(t, "a1", "", testPNG); code != http.StatusOK {
		t.Fatalf("upload: %d %s", code, b)
	}
	eleven := make([]string, flowdproto.MaxAttachments+1)
	for i := range eleven {
		eleven[i] = "a" + strconv.Itoa(i)
	}
	badType := apitypes.MessageCreate{ClientID: "m5", Text: "look", Attachments: []apitypes.Attachment{
		{ID: "a1", Name: "x.svg", MediaType: "image/svg+xml", Size: 10}}}
	bt, _ := json.Marshal(badType)
	// Six at the per-image limit exceed MaxAttachmentsTotal.
	heavy := apitypes.MessageCreate{ClientID: "m7", Text: "look"}
	for i := range 6 {
		heavy.Attachments = append(heavy.Attachments, apitypes.Attachment{ID: "h" + strconv.Itoa(i), Name: "x.png",
			MediaType: "image/png", Size: flowdproto.MaxAttachment})
	}
	hv, _ := json.Marshal(heavy)
	sent := len(r.fake.sent)
	for name, body := range map[string]string{
		"shell":     attachedBody(t, "m1", true, "a1"),
		"eleven":    attachedBody(t, "m2", false, eleven...),
		"duplicate": attachedBody(t, "m3", false, "a1", "a1"),
		"bad id":    attachedBody(t, "m4", false, "../a1"),
		"bad type":  string(bt),
		"too heavy": string(hv),
	} {
		code, b := r.do(t, "POST", "/s/"+r.id+"/messages", body)
		var e apitypes.Error
		_ = json.Unmarshal(b, &e)
		if code != http.StatusBadRequest || e.Code != apitypes.ErrorCodeInvalidRequest || e.Field != "attachments" {
			t.Errorf("%s: %d %s", name, code, b)
		}
	}
	if n := len(r.fake.sent) - sent; n != 0 {
		t.Errorf("%d refused messages reached the host", n)
	}
	// An id never uploaded: flowd refuses the command.
	code, b := r.do(t, "POST", "/s/"+r.id+"/messages", attachedBody(t, "m6", false, "nope"))
	if code != http.StatusBadRequest || !strings.Contains(string(b), string(apitypes.ErrorCodeInvalidRequest)) {
		t.Errorf("unknown id: %d %s", code, b)
	}
}

// A committed attachment comes back with its detected type and headers that keep a browser from reading it as
// anything else; a pending one is not readable.
func TestReadAttachment(t *testing.T) {
	r := newRig(t)
	if code, b := r.put(t, "a1", "", testPNG); code != http.StatusOK {
		t.Fatalf("upload: %d %s", code, b)
	}
	if resp, b := r.get(t, "a1"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("pending attachment: %d %s", resp.StatusCode, b)
	}
	if c := r.post(t, "/s/"+r.id+"/messages", attachedBody(t, "m1", false, "a1")); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	resp, b := r.get(t, "a1")
	if resp.StatusCode != http.StatusOK || !bytes.Equal(b, testPNG) {
		t.Fatalf("read: %d %q", resp.StatusCode, b)
	}
	for h, want := range map[string]string{
		"Content-Type":            "image/png",
		"Content-Length":          strconv.Itoa(len(testPNG)),
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
		"Content-Disposition":     "inline",
		"Cache-Control":           "private, max-age=31536000, immutable",
	} {
		if got := resp.Header.Get(h); got != want {
			t.Errorf("%s: %q, want %q", h, got, want)
		}
	}
	if resp, b := r.get(t, "nope"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown attachment: %d %s", resp.StatusCode, b)
	}
	if resp, b := r.get(t, ".pending"); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("bad id: %d %s", resp.StatusCode, b)
	}
	// The sandbox is not trusted: bytes that are no image are not served.
	r.fake.mu.Lock()
	r.fake.attData = []byte("<!DOCTYPE html><script>alert(1)</script>")
	r.fake.mu.Unlock()
	if resp, b := r.get(t, "a1"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("non-image bytes: %d %s", resp.StatusCode, b)
	}
}

// Read like the log: a sandbox that is not running is never started for it.
func TestReadAttachment_stoppedSandbox(t *testing.T) {
	r := newRig(t)
	if code, b := r.put(t, "a1", "", testPNG); code != http.StatusOK {
		t.Fatalf("upload: %d %s", code, b)
	}
	if c := r.post(t, "/s/"+r.id+"/messages", attachedBody(t, "m1", false, "a1")); c != http.StatusAccepted {
		t.Fatalf("message: %d", c)
	}
	ensures, _ := r.sb.set(true)
	resp, b := r.get(t, "a1")
	if resp.StatusCode != http.StatusServiceUnavailable ||
		!strings.Contains(string(b), string(apitypes.ErrorCodeSandboxUnavailable)) {
		t.Errorf("stopped sandbox: %d %s", resp.StatusCode, b)
	}
	if n, _ := r.sb.counts(); n != ensures {
		t.Error("the sandbox was started for a read")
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
