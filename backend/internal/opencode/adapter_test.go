package opencode_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/opencode"
)

const (
	sid       = "0193b0a1-7000-7000-8000-0000000000c2"
	password  = "s3cret-opencode"
	model     = "deepseek/deepseek-flash"
	fixture   = "../../../contract/fixtures/opencode/text-turn.sse"
	fixtureID = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	// fixtureMessage is the assistant message id of the recorded turn; a test rewrites it per prompt.
	fixtureMessage = "msg_227554660001lkQEye2qDNgCqE"
	// fixtureInbox is the inbox id of the recorded prompt; the fake rewrites it to the turn's prompt id.
	fixtureInbox = "msg_227554392001JrJcYujm8YXc9b"
	// toolTurn is the recorded turn with a shell call behind a permission prompt and a file read.
	toolTurn      = "../../../contract/fixtures/opencode/tool-turn.sse"
	toolTurnSID   = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c"
	toolTurnInbox = "msg_22780775d001cCLpxxKFp1WGFO"
)

// syncBuffer is the journal: what the adapter logs.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type fixtureFrame struct {
	typ, session, raw string
}

// fakeStream is one open /api/event response: frames queued on ch are written in order, and an empty frame ends it
// (so a close follows the frames already sent).
type fakeStream struct {
	ch chan string
}

func (s *fakeStream) close() {
	select {
	case s.ch <- "":
	default:
	}
}

// promptPost is one prompt request the fake accepted: the id it was posted under and its text.
type promptPost struct {
	id, text string
}

// fakeServe stands in for opencode serve: it answers the session create, records the prompts and keeps event
// streams open until the test pushes frames or closes them.
type fakeServe struct {
	t   *testing.T
	srv *httptest.Server
	sid string

	mu      sync.Mutex
	creates int
	created []string
	prompts []promptPost
	seen    map[string]bool
	// order is the requests as they arrived ("interrupt", "prompt", "cancel"), for the tests that assert their order.
	order []string
	// cancels are the inbox ids cancelled with DELETE.
	cancels []string
	// connected counts the server.connected frames written; a prompt before the first is a bug.
	connected             int
	promptBeforeConnected bool
	interruptCalls        int
	eventCalls            int
	streams               map[*fakeStream]struct{}
	frames                []fixtureFrame

	// Knobs, all set before the rig starts (the server has no request yet). The *For knobs are per call, from zero.
	createStatus       int
	eventStatus        int
	promptStatusFor    func(n int) int
	holdPromptFor      func(n int) bool
	cancelStatus       int
	interruptStatusFor func(n int) int
	interruptReplyFor  func(n int) bool
	onInterrupt        func(n int)
	onPrompt           func(n int, prompt string)
	assistantID        func(n int) string
	gate               chan struct{}
}

func newFake(t *testing.T) *fakeServe {
	t.Helper()
	gate := make(chan struct{})
	close(gate)
	f := &fakeServe{t: t, sid: "ses_" + sid, streams: map[*fakeStream]struct{}{}, gate: gate,
		seen: map[string]bool{}, frames: readFixture(t)}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeServe) URL() string { return f.srv.URL }

// readFixture reads the recorded turn's frames once: a frame's type, its session id and its raw JSON.
func readFixture(t *testing.T) []fixtureFrame {
	t.Helper()
	return readFrames(t, fixture)
}

func readFrames(t *testing.T, path string) []fixtureFrame {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	var out []fixtureFrame
	for _, line := range strings.Split(string(b), "\n") {
		raw, ok := strings.CutPrefix(strings.TrimSpace(line), "data: ")
		if !ok {
			continue
		}
		var probe struct {
			Type string `json:"type"`
			Data struct {
				SessionID string `json:"sessionID"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(raw), &probe) != nil {
			continue
		}
		out = append(out, fixtureFrame{typ: probe.Type, session: probe.Data.SessionID, raw: raw})
	}
	return out
}

func sse(raw string) string { return "data: " + raw + "\n\n" }

func jsonFrame(typ string, data any) string {
	b, _ := json.Marshal(map[string]any{"type": typ, "data": data})
	return string(b)
}

func (f *fakeServe) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/api/event":
		f.events(w, r)
	case r.URL.Path == "/api/session":
		f.create(w, r)
	case strings.HasSuffix(r.URL.Path, "/prompt"):
		f.prompt(w, r)
	case strings.HasSuffix(r.URL.Path, "/interrupt"):
		f.interrupt(w, r)
	case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/inbox/"):
		f.cancel(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeServe) create(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.creates++
	status := f.createStatus
	if status == 0 {
		f.created = append(f.created, body.ID)
	}
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InternalError","message":"no"}`)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": body.ID}})
}

func (f *fakeServe) events(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.eventCalls++
	status, gate := f.eventStatus, f.gate
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "no flush", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	fl.Flush()
	s := &fakeStream{ch: make(chan string, 512)}
	f.mu.Lock()
	f.streams[s] = struct{}{}
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		delete(f.streams, s)
		f.mu.Unlock()
	}()
	select {
	case <-gate:
	case <-r.Context().Done():
		return
	}
	if _, err := io.WriteString(w, sse(jsonFrame("server.connected", map[string]any{}))); err != nil {
		return
	}
	f.mu.Lock()
	f.connected++
	f.mu.Unlock()
	fl.Flush()
	for {
		select {
		case msg := <-s.ch:
			if msg == "" {
				return
			}
			if _, err := io.WriteString(w, msg); err != nil {
				return
			}
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func (f *fakeServe) prompt(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   string `json:"id"`
		Text string `json:"text"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.order = append(f.order, "prompt")
	if body.ID == "" || !strings.HasPrefix(body.ID, "msg_") {
		f.mu.Unlock()
		// The real server refuses an id without the prefix; a prompt posted bare would never run.
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"_tag":"InvalidRequestError","message":"bad id"}`)
		return
	}
	if f.seen[body.ID] {
		// The same message again is the same message: answered, not run a second time.
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"data":{"id":"`+body.ID+`"}}`)
		return
	}
	n := len(f.prompts)
	f.prompts = append(f.prompts, promptPost{id: body.ID, text: body.Text})
	if f.connected == 0 {
		f.promptBeforeConnected = true
	}
	status := 0
	if f.promptStatusFor != nil {
		status = f.promptStatusFor(n)
	}
	hold := f.holdPromptFor != nil && f.holdPromptFor(n)
	onPrompt := f.onPrompt
	if status == 0 {
		f.seen[body.ID] = true
	}
	f.mu.Unlock()
	fl, _ := w.(http.Flusher)
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"PromptError","message":"no"}`)
		if fl != nil {
			fl.Flush()
		}
		return
	}
	if hold {
		// A server that takes the request and never answers: the client's CallTimeout is what ends the wait.
		<-r.Context().Done()
		return
	}
	_, _ = io.WriteString(w, `{"data":{"id":"`+body.ID+`"}}`)
	if fl != nil {
		fl.Flush()
	}
	if onPrompt != nil {
		onPrompt(n, body.ID)
		return
	}
	id := fixtureMessage
	if f.assistantID != nil {
		id = f.assistantID(n)
	}
	f.sendFixture(id, body.ID, "", "")
}

// cancel answers the inbox DELETE: the queued prompt is dropped, or already gone.
func (f *fakeServe) cancel(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	f.mu.Lock()
	f.order = append(f.order, "cancel")
	status := f.cancelStatus
	if status == 0 {
		status = http.StatusNoContent
	}
	if status/100 == 2 {
		f.cancels = append(f.cancels, id)
	}
	f.mu.Unlock()
	w.WriteHeader(status)
}

func (f *fakeServe) interrupt(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	n := f.interruptCalls
	f.interruptCalls++
	f.order = append(f.order, "interrupt")
	status := 0
	if f.interruptStatusFor != nil {
		status = f.interruptStatusFor(n)
	}
	reply := false
	if f.interruptReplyFor != nil {
		reply = f.interruptReplyFor(n)
	}
	onInterrupt := f.onInterrupt
	f.mu.Unlock()
	fl, _ := w.(http.Flusher)
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InterruptError","message":"no"}`)
		if fl != nil {
			fl.Flush()
		}
		return
	}
	_, _ = fmt.Fprintf(w, `{"interrupted":%t}`, reply)
	if fl != nil {
		fl.Flush()
	}
	if onInterrupt != nil {
		onInterrupt(n)
	}
}

// sendFixture replays the recorded turn's session frames, rewritten to this session's id, assistant message id and
// prompt id. from, when set, starts at that frame type; stop leaves that type and everything after it out.
func (f *fakeServe) sendFixture(assistantID, inboxID, from, stop string) {
	started := from == ""
	for _, fr := range f.frames {
		if fr.session != fixtureID {
			continue
		}
		if !started {
			if fr.typ != from {
				continue
			}
			started = true
		}
		if stop != "" && fr.typ == stop {
			return
		}
		raw := fr.raw
		if assistantID != "" {
			raw = strings.ReplaceAll(raw, fixtureMessage, assistantID)
		}
		if inboxID != "" {
			raw = strings.ReplaceAll(raw, fixtureInbox, inboxID)
		}
		raw = strings.ReplaceAll(raw, fixtureID, f.sid)
		f.push(raw)
	}
}

// push sends one frame to every open stream.
func (f *fakeServe) push(raw string) {
	f.mu.Lock()
	streams := make([]*fakeStream, 0, len(f.streams))
	for s := range f.streams {
		streams = append(streams, s)
	}
	f.mu.Unlock()
	for _, s := range streams {
		select {
		case s.ch <- sse(raw):
		default: // a test's few frames; a full buffer would be a broken fake
		}
	}
}

func (f *fakeServe) closeStreams() {
	f.mu.Lock()
	streams := make([]*fakeStream, 0, len(f.streams))
	for s := range f.streams {
		streams = append(streams, s)
	}
	f.mu.Unlock()
	for _, s := range streams {
		s.close()
	}
}

// replay pushes the frames of one recorded session, rewritten to this rig's session id and the prompt's inbox id, up
// to and including the through frame type.
func (f *fakeServe) replay(frames []fixtureFrame, sessionID, oldInbox, inboxID, through string) {
	for _, fr := range frames {
		if fr.session != sessionID {
			continue
		}
		raw := strings.ReplaceAll(fr.raw, sessionID, f.sid)
		if oldInbox != "" {
			raw = strings.ReplaceAll(raw, oldInbox, inboxID)
		}
		f.push(raw)
		if through != "" && fr.typ == through {
			return
		}
	}
}

func (f *fakeServe) promptCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.prompts)
}

// promptIDs are the ids the accepted prompts were posted under.
func (f *fakeServe) promptIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.prompts))
	for i, p := range f.prompts {
		out[i] = p.id
	}
	return out
}

// requests is the order the interrupt and prompt requests arrived in.
func (f *fakeServe) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.order)
}

// cancelledIDs are the inbox ids cancelled with DELETE.
func (f *fakeServe) cancelledIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.cancels)
}

func (f *fakeServe) createCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.creates
}

func (f *fakeServe) interruptCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.interruptCalls
}

func (f *fakeServe) streamCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.streams)
}

func (f *fakeServe) eventCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.eventCalls
}

func (f *fakeServe) postedBeforeConnected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.promptBeforeConnected
}

type opts struct {
	serve     *fakeServe
	reconnect time.Duration
}

type rig struct {
	t       *testing.T
	h       *host.Host
	f       *fakeServe
	logPath string
	journal *syncBuffer
	cancel  context.CancelFunc
	done    chan error
}

func newRig(t *testing.T, o opts) *rig {
	t.Helper()
	dir := t.TempDir()
	if o.serve == nil {
		o.serve = newFake(t)
	}
	if o.reconnect == 0 {
		o.reconnect = 10 * time.Millisecond
	}
	journal := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(journal, &slog.HandlerOptions{Level: slog.LevelDebug}))
	a := opencode.New(opencode.Config{
		Client:  opencode.NewClient(o.serve.URL(), password),
		Session: sid, Dir: dir, Model: model, Title: "flow probe", Reconnect: o.reconnect, Log: log,
	})
	spec := host.Spec{Session: flowdproto.SessionSpec{ID: sid, Name: "probe", Provider: event.ProviderOpencode,
		Model: model, Mode: event.PermissionModeAsk, ModeCap: event.PermissionModeAuto}, Dir: dir}
	logPath := filepath.Join(dir, "events.jsonl")
	h, err := host.New(host.Config{Spec: spec, LogPath: logPath, Adapter: a, Version: "test", Log: log})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &rig{t: t, h: h, f: o.serve, logPath: logPath, journal: journal, cancel: cancel, done: make(chan error, 1)}
	go func() { r.done <- h.Pump(ctx) }()
	t.Cleanup(func() { r.stop() })
	return r
}

// stop ends the host as Run does on ctx; it returns how long the adapter took.
func (r *rig) stop() time.Duration {
	if r.cancel == nil {
		return 0
	}
	t0 := time.Now()
	r.cancel()
	select {
	case err := <-r.done:
		if err != nil {
			r.t.Errorf("pump: %v", err)
		}
	case <-time.After(20 * time.Second):
		r.t.Fatal("the adapter did not stop")
	}
	_ = r.h.Close()
	r.cancel = nil
	return time.Since(t0)
}

func (r *rig) events() []event.Event {
	evs, err := eventlog.NewReader(r.logPath).Read(0, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

func (r *rig) waitKind(kind event.EventKind, n int) []event.Event {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		evs := r.events()
		if count(evs, kind) >= n {
			return evs
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("no %d× %s in %v", n, kind, kinds(r.events()))
	return nil
}

func count(evs []event.Event, k event.EventKind) int {
	n := 0
	for _, e := range evs {
		if e.Kind == k {
			n++
		}
	}
	return n
}

// waitNotice waits until a notice with the code is logged and returns the events then.
func (r *rig) waitNotice(code string) []event.Event {
	r.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		evs := r.events()
		for _, n := range notices(r.t, evs) {
			if n.Code == code {
				return evs
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatalf("no notice %q in %v", code, kinds(r.events()))
	return nil
}

func kinds(evs []event.Event) []event.EventKind {
	var out []event.EventKind
	for _, e := range evs {
		out = append(out, e.Kind)
	}
	return out
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func command(t *testing.T, id string, kind event.CommandKind, payload any) event.Command {
	t.Helper()
	c, err := event.NewCommand(id, sid, kind, payload)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r *rig) send(id, text string) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
		Origin: event.MessageOriginUser})); err != nil {
		r.t.Fatal(err)
	}
}

func lastTurnEnded(t *testing.T, evs []event.Event) event.TurnEnded {
	t.Helper()
	for i := len(evs) - 1; i >= 0; i-- {
		if evs[i].Kind == event.KindTurnEnded {
			var te event.TurnEnded
			_ = json.Unmarshal(evs[i].Data, &te)
			return te
		}
	}
	t.Fatal("no turn.ended")
	return event.TurnEnded{}
}

func assistantTexts(t *testing.T, evs []event.Event) []event.AssistantText {
	t.Helper()
	var out []event.AssistantText
	for _, e := range evs {
		if e.Kind == event.KindAssistantText {
			var p event.AssistantText
			if err := json.Unmarshal(e.Data, &p); err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		}
	}
	return out
}

func notices(t *testing.T, evs []event.Event) []event.Notice {
	t.Helper()
	var out []event.Notice
	for _, e := range evs {
		if e.Kind == event.KindNotice {
			var n event.Notice
			if err := json.Unmarshal(e.Data, &n); err != nil {
				t.Fatal(err)
			}
			out = append(out, n)
		}
	}
	return out
}

// A plain text turn: the session is created, the prompt posted, the text logged and the turn ends with the step's
// usage and cost.
func TestTextTurn(t *testing.T) {
	r := newRig(t, opts{})
	r.send("m1", "hello")
	evs := r.waitKind(event.KindTurnEnded, 1)
	var got []event.EventKind
	for _, e := range evs {
		if e.Turn == "t-1" && e.Kind != event.KindSessionStatus {
			got = append(got, e.Kind)
		}
	}
	want := []event.EventKind{event.KindMessageUser, event.KindTurnStarted, event.KindNotice,
		event.KindAssistantText, event.KindTurnEnded}
	if !slices.Equal(got, want) {
		t.Errorf("turn events %v\nwant %v", got, want)
	}
	var notes []event.Notice
	for _, e := range evs {
		if e.Kind == event.KindNotice {
			var n event.Notice
			_ = json.Unmarshal(e.Data, &n)
			notes = append(notes, n)
		}
	}
	if len(notes) != 1 || notes[0].Code != host.NoticeProviderSession ||
		notes[0].Params["providerSessionId"] != "ses_"+sid {
		t.Errorf("notices %+v", notes)
	}
	texts := assistantTexts(t, evs)
	if len(texts) != 1 || texts[0].Text != "pong" || texts[0].BlockID != fixtureMessage+":0" {
		t.Errorf("texts %+v", texts)
	}
	if n := count(evs, event.KindAssistantTextDelta); n != 0 {
		t.Errorf("%d deltas in the log", n)
	}
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 8849, OutputTokens: 3, CacheReadTokens: 5120, CacheWriteTokens: 0}
	if te.Outcome != event.TurnOutcomeCompleted || te.Provider != event.ProviderOpencode || te.Model != model ||
		te.Usage == nil || *te.Usage != wantUsage || te.CostUSD == nil || *te.CostUSD != 0.0013445099999999997 {
		t.Errorf("turn.ended %+v", te)
	}
	waitFor(t, "status done", func() bool { return r.h.Hello(0).Status == event.SessionStatusDone })
	if r.f.createCount() != 1 || r.f.promptCount() != 1 {
		t.Errorf("%d creates, %d prompts", r.f.createCount(), r.f.promptCount())
	}
	if ids := r.f.promptIDs(); len(ids) != 1 || ids[0] != "msg_m1" {
		t.Errorf("prompt ids %v, want msg_m1", ids)
	}
}

// A second turn in the same session creates nothing and opens its text blocks as its own frames say.
func TestSecondTurn(t *testing.T) {
	f := newFake(t)
	f.assistantID = func(n int) string {
		if n == 0 {
			return fixtureMessage
		}
		return "msg_second"
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.send("m2", "two")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if n := r.f.createCount(); n != 1 {
		t.Errorf("%d creates, want one for both turns", n)
	}
	if n := count(evs, event.KindTurnEnded); n != 2 {
		t.Errorf("%d turn.ended, want 2", n)
	}
	texts := assistantTexts(t, evs)
	if len(texts) != 2 || texts[0].BlockID == texts[1].BlockID ||
		texts[0].BlockID != fixtureMessage+":0" || texts[1].BlockID != "msg_second:0" {
		t.Errorf("blocks %+v", texts)
	}
}

// The prompt waits for server.connected: a stream that has its headers but not its first frame never sees it
// early, since the stream has no replay and the first frames would be lost.
func TestPromptOnlyAfterConnected(t *testing.T) {
	f := newFake(t)
	gate := make(chan struct{})
	f.gate = gate
	r := newRig(t, opts{serve: f})
	r.send("m1", "hello")
	waitFor(t, "an open stream", func() bool { return f.streamCount() >= 1 })
	if n := f.promptCount(); n != 0 {
		t.Fatalf("%d prompts before server.connected", n)
	}
	close(gate)
	r.waitKind(event.KindTurnEnded, 1)
	if n := f.promptCount(); n != 1 {
		t.Errorf("%d prompts after the stream connected", n)
	}
	if f.postedBeforeConnected() {
		t.Error("the prompt was posted before server.connected")
	}
}

// A create the server refuses fails the turn as the adapter's own error; so does a refused prompt.
func TestStartFailures(t *testing.T) {
	t.Run("create", func(t *testing.T) {
		f := newFake(t)
		f.createStatus = http.StatusInternalServerError
		r := newRig(t, opts{serve: f})
		r.send("m1", "hello")
		te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1))
		if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeStart {
			t.Errorf("turn.ended %+v", te)
		}
		if n := f.promptCount(); n != 0 {
			t.Errorf("%d prompts without a session", n)
		}
	})
	t.Run("prompt", func(t *testing.T) {
		f := newFake(t)
		f.promptStatusFor = func(int) int { return http.StatusInternalServerError }
		r := newRig(t, opts{serve: f})
		r.send("m1", "hello")
		te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1))
		if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeStart {
			t.Errorf("turn.ended %+v", te)
		}
	})
}

// A prompt the server answers as not found (its session is gone) creates the session again, so the next turn
// works.
func TestPromptNotFoundRecreates(t *testing.T) {
	f := newFake(t)
	f.promptStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusNotFound
		}
		return 0
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeError ||
		te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("first turn.ended %+v", te)
	}
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("second turn.ended %+v", te)
	}
	if n := f.createCount(); n != 2 {
		t.Errorf("%d creates, want the first and the one after the 404", n)
	}
}

// A stream the server closes mid-turn ends the turn with the usage the steps reported and tells the owner the
// message may not have run; the adapter reconnects, interrupts what may still run and a later turn completes.
func TestStreamBreakMidTurn(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
			f.closeStreams()
			return
		}
		f.sendFixture(fixtureMessage, prompt, "", "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 8849, OutputTokens: 3, CacheReadTokens: 5120, CacheWriteTokens: 0}
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited || te.Usage == nil ||
		*te.Usage != wantUsage || te.CostUSD == nil || *te.CostUSD != 0.0013445099999999997 {
		t.Errorf("turn.ended %+v", te)
	}
	var notRun *event.Notice
	for _, n := range notices(t, evs) {
		if n.Code == adapterkit.NoticeNotRun && n.Params["messageId"] == "m1" {
			n := n
			notRun = &n
		}
	}
	if notRun == nil {
		t.Errorf("no %s notice for m1 in %v", adapterkit.NoticeNotRun, notices(t, evs))
	}
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn after the reconnect %+v", te)
	}
	// The next post stops whatever of the broken turn's execution may still run before it goes in.
	reqs := f.requests()
	if len(reqs) < 4 || reqs[len(reqs)-2] != "interrupt" || reqs[len(reqs)-1] != "prompt" {
		t.Errorf("requests %v, want the second prompt after an interrupt", reqs)
	}
}

// Frames of an earlier execution that arrive after the post but before this turn's delivery are its tail, not this
// turn's answer: they are dropped, and the turn's own frames still complete it.
func TestFramesBeforeDeliveryDropped(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_tail", "ordinal": 0, "text": "the earlier answer"}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
		f.sendFixture(fixtureMessage, prompt, "", "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "hello")
	evs := r.waitKind(event.KindTurnEnded, 1)
	texts := assistantTexts(t, evs)
	if len(texts) != 1 || texts[0].Text != "pong" || texts[0].BlockID != fixtureMessage+":0" {
		t.Errorf("texts %+v", texts)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
}

// A prompt the server never delivers fails the turn instead of leaving it open for good.
func TestDeliveryTimeout(t *testing.T) {
	old := opencode.DeliverTimeout
	opencode.DeliverTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.DeliverTimeout = old })
	f := newFake(t)
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "hello")
	te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1))
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("turn.ended %+v", te)
	}
	if got := f.cancelledIDs(); len(got) != 1 || got[0] != "msg_m1" {
		t.Errorf("cancelled %v, want the undelivered prompt", got)
	}
}

// An interrupt ends the running turn exactly once: a confirmed one through the frames, an unconfirmed one through
// its grace, and a refused call leaves the turn open.
func TestInterrupt(t *testing.T) {
	t.Run("confirmed", func(t *testing.T) {
		f := newFake(t)
		f.interruptReplyFor = func(n int) bool { return n >= 1 }
		f.onInterrupt = func(n int) {
			if n != 1 {
				return
			}
			f.push(jsonFrame("session.step.failed", map[string]any{"sessionID": f.sid,
				"error": map[string]any{"type": "aborted", "message": "Step interrupted"}}))
			f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid,
				"reason": "user"}))
		}
		f.onPrompt = func(n int, prompt string) {
			if n == 0 {
				f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
				return
			}
			f.sendFixture(fixtureMessage, prompt, "", "")
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "hold")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1))
		wantUsage := event.Usage{InputTokens: 8849, OutputTokens: 3, CacheReadTokens: 5120}
		if te.Outcome != event.TurnOutcomeInterrupted || te.Usage == nil || *te.Usage != wantUsage {
			t.Errorf("turn.ended %+v", te)
		}
		r.send("m2", "next")
		evs := r.waitKind(event.KindTurnEnded, 2)
		if n := count(evs, event.KindTurnEnded); n != 2 {
			t.Errorf("%d turn.ended, want one per turn", n)
		}
	})
	t.Run("end frames already on their way", func(t *testing.T) {
		f := newFake(t)
		f.onPrompt = func(_ int, prompt string) {
			f.sendFixture(fixtureMessage, prompt, "", "")
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "hello")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		evs := r.waitKind(event.KindTurnEnded, 1)
		te := lastTurnEnded(t, evs)
		texts := assistantTexts(t, evs)
		if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || len(texts) != 1 ||
			texts[0].Text != "pong" {
			t.Errorf("turn.ended %+v, texts %+v", te, texts)
		}
	})
	t.Run("unconfirmed, grace", func(t *testing.T) {
		old := opencode.InterruptGrace
		opencode.InterruptGrace = 100 * time.Millisecond
		t.Cleanup(func() { opencode.InterruptGrace = old })
		f := newFake(t)
		f.onPrompt = func(_ int, prompt string) {
			f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "hold")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1))
		wantUsage := event.Usage{InputTokens: 8849, OutputTokens: 3, CacheReadTokens: 5120}
		if te.Outcome != event.TurnOutcomeInterrupted || te.Usage == nil || *te.Usage != wantUsage {
			t.Errorf("turn.ended %+v", te)
		}
	})
	t.Run("refused call keeps the turn open", func(t *testing.T) {
		f := newFake(t)
		f.interruptStatusFor = func(n int) int {
			if n == 1 {
				return http.StatusInternalServerError
			}
			return 0
		}
		f.interruptReplyFor = func(n int) bool { return n >= 2 }
		f.onInterrupt = func(n int) {
			if n != 2 {
				return
			}
			f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid,
				"reason": "user"}))
		}
		f.onPrompt = func(_ int, prompt string) {
			f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "hold")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		evs := r.waitNotice("interrupt_failed")
		if n := count(evs, event.KindTurnEnded); n != 0 {
			t.Fatalf("%d turn.ended after a failed interrupt", n)
		}
		if _, err := r.h.Command(command(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
			t.Errorf("turn.ended %+v", te)
		}
		if n := f.interruptCount(); n != 3 {
			t.Errorf("%d interrupts, want the pre-post one and the two stops", n)
		}
	})
}

// A stream that breaks after an interrupt was asked for ends the turn interrupted, not as an error: the agent is
// stopping on its own, and the owner already decided how the turn ends.
func TestStreamBreakAfterInterrupt(t *testing.T) {
	f := newFake(t)
	f.interruptReplyFor = func(n int) bool { return n >= 1 }
	f.onInterrupt = func(n int) {
		if n == 1 {
			f.closeStreams()
		}
	}
	f.onPrompt = func(_ int, prompt string) {
		f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "hold")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v", te)
	}
}

// Frames of another session and frames without a session change nothing.
// A stop asked for before the prompt was delivered is asked again when the delivery arrives, and the interrupted
// frame before delivery still ends the turn; the grace cancels a prompt that never ran.
func TestInterruptBeforeDelivery(t *testing.T) {
	t.Run("asked again on delivery", func(t *testing.T) {
		f := newFake(t)
		f.onPrompt = func(int, string) {}
		f.interruptReplyFor = func(n int) bool { return n == 2 }
		f.onInterrupt = func(n int) {
			if n != 2 {
				return
			}
			f.push(jsonFrame("session.step.failed", map[string]any{"sessionID": f.sid,
				"error": map[string]any{"type": "aborted", "message": "Step interrupted"}}))
			f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid,
				"reason": "user"}))
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "hold")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the first stop", func() bool { return f.interruptCount() >= 2 })
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_m1"}))
		if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
			t.Errorf("turn.ended %+v", te)
		}
		if n := f.interruptCount(); n != 3 {
			t.Errorf("%d interrupts, want the pre-post one, the stop and the stop after delivery", n)
		}
	})
	t.Run("interrupted frame before delivery", func(t *testing.T) {
		f := newFake(t)
		f.onPrompt = func(int, string) {}
		f.interruptReplyFor = func(n int) bool { return n == 1 }
		f.onInterrupt = func(n int) {
			if n == 1 {
				f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid,
					"reason": "user"}))
			}
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "hold")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
			t.Errorf("turn.ended %+v", te)
		}
	})
	t.Run("grace cancels the prompt", func(t *testing.T) {
		old := opencode.InterruptGrace
		opencode.InterruptGrace = 100 * time.Millisecond
		t.Cleanup(func() { opencode.InterruptGrace = old })
		f := newFake(t)
		f.onPrompt = func(int, string) {}
		r := newRig(t, opts{serve: f})
		r.send("m1", "hold")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
			t.Errorf("turn.ended %+v", te)
		}
		if got := f.cancelledIDs(); len(got) != 1 || got[0] != "msg_m1" {
			t.Errorf("cancelled %v, want the queued prompt", got)
		}
	})
}

// A prompt that never answers leaves a doubt whether it ran: the turn fails, and the next send stops it first.
func TestPromptTimeoutMarksDirty(t *testing.T) {
	old := opencode.CallTimeout
	opencode.CallTimeout = 200 * time.Millisecond
	t.Cleanup(func() { opencode.CallTimeout = old })
	f := newFake(t)
	f.holdPromptFor = func(n int) bool { return n == 0 }
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeError ||
		te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("first turn.ended %+v", te)
	}
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("second turn.ended %+v", te)
	}
	reqs := f.requests()
	if len(reqs) < 4 || reqs[len(reqs)-2] != "interrupt" || reqs[len(reqs)-1] != "prompt" {
		t.Errorf("requests %v, want the second prompt after an interrupt", reqs)
	}
}

// An interrupt before the post that fails does not post: the earlier execution may still run, so the new message
// waits and the following send tries the interrupt again.
func TestInterruptBeforePostFailure(t *testing.T) {
	f := newFake(t)
	f.promptStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.interruptStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeError ||
		te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("first turn.ended %+v", te)
	}
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeError ||
		te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("second turn.ended %+v", te)
	}
	if n := f.promptCount(); n != 1 {
		t.Fatalf("%d prompts, want none for the failed stop", n)
	}
	r.send("m3", "three")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 3)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("third turn.ended %+v", te)
	}
	if n := f.promptCount(); n != 2 {
		t.Errorf("%d prompts, want the first and the third", n)
	}
}

// ctx ending after a break ended a turn, with no turn open, still asks the server to stop: the broken turn's
// execution may run on.
func TestRunEndsInterruptsAfterBreak(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
		f.closeStreams()
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeError {
		t.Errorf("turn.ended %+v", te)
	}
	r.stop()
	reqs := f.requests()
	if len(reqs) == 0 || reqs[len(reqs)-1] != "interrupt" {
		t.Errorf("requests %v, want a stop after the break", reqs)
	}
	if n := f.interruptCount(); n != 2 {
		t.Errorf("%d interrupts, want the pre-post one and the stop", n)
	}
}

// A stream that breaks before the prompt was delivered still tells the owner the message may not have run.
func TestStreamBreakBeforeDelivery(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(int, string) { f.closeStreams() }
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v", te)
	}
	found := false
	for _, n := range notices(t, evs) {
		if n.Code == adapterkit.NoticeNotRun && n.Params["messageId"] == "m1" {
			found = true
		}
	}
	if !found {
		t.Errorf("no %s notice for m1 in %v", adapterkit.NoticeNotRun, notices(t, evs))
	}
}

// A message.send that arrives while a turn runs ends that turn and gets its own turn.ended.
func TestTwoSendsBackToBack(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(int, string) {}
	a := opencode.New(opencode.Config{
		Client: opencode.NewClient(f.URL(), password), Session: sid, Dir: t.TempDir(), Model: model,
		Title: "probe", Reconnect: 10 * time.Millisecond,
	})
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan event.EventDraft, 16)
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx, out) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	if err := a.Send(command(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "one",
		Origin: event.MessageOriginUser})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first prompt", func() bool { return f.promptCount() == 1 })
	if err := a.Send(command(t, "m2", event.CmdMessageSend, event.MessageSend{MessageID: "m2", Text: "two",
		Origin: event.MessageOriginUser})); err != nil {
		t.Fatal(err)
	}
	var ended []event.TurnEnded
	deadline := time.After(15 * time.Second)
	for len(ended) < 2 {
		select {
		case d := <-out:
			if d.Kind == event.KindTurnEnded {
				var te event.TurnEnded
				_ = json.Unmarshal(d.Data, &te)
				ended = append(ended, te)
			}
		case <-deadline:
			t.Fatalf("%d turn.ended drafts, want two", len(ended))
		}
	}
}

func TestOtherSessionsDropped(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": "ses_other",
			"assistantMessageID": "msg_other", "ordinal": 0, "text": "other"}))
		f.push(jsonFrame("session.text.ended", map[string]any{"assistantMessageID": "msg_bare", "ordinal": 0,
			"text": "no session"}))
		f.sendFixture(fixtureMessage, prompt, "", "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "hello")
	evs := r.waitKind(event.KindTurnEnded, 1)
	texts := assistantTexts(t, evs)
	if len(texts) != 1 || texts[0].Text != "pong" {
		t.Errorf("texts %+v", texts)
	}
}

// A frame the envelope cannot hold is skipped, and nothing of its bytes reaches the journal or the log.
func TestBadFrameSkipped(t *testing.T) {
	const marker = "MARKER-bad-frame-bytes"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.sendFixture(fixtureMessage, prompt, "", "session.step.ended")
		f.push(`{"id":"evt_bad","type":"session.text.ended","created":"x","data":{"sessionID":"` + f.sid +
			`","assistantMessageID":"msg_marker","ordinal":0,"text":"` + marker + `"}}`)
		f.sendFixture(fixtureMessage, prompt, "session.step.ended", "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "hello")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	journal := r.journal.String()
	if !strings.Contains(journal, "opencode event frame skipped") {
		t.Errorf("the bad frame was not logged as skipped:\n%s", journal)
	}
	if strings.Contains(journal, marker) {
		t.Error("the journal carries the bad frame's bytes")
	}
	b, err := os.ReadFile(filepath.Clean(r.logPath))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), marker) {
		t.Error("the event log carries the bad frame's bytes")
	}
}

// ctx ending with a turn open asks the server to stop it: the agent must not keep editing with nobody recording it.
func TestRunEndsInterruptsTheTurn(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "hold")
	r.waitKind(event.KindAssistantText, 1)
	r.stop()
	reqs := f.requests()
	if len(reqs) == 0 || reqs[len(reqs)-1] != "interrupt" {
		t.Errorf("requests %v, want an interrupt after the prompt", reqs)
	}
	if n := f.interruptCount(); n != 2 {
		t.Errorf("%d interrupts, want the pre-post one and the stop", n)
	}
}

// The server's password never reaches the journal or the log.
func TestPasswordNeverLogged(t *testing.T) {
	r := newRig(t, opts{})
	r.send("m1", "hello")
	r.waitKind(event.KindTurnEnded, 1)
	b, err := os.ReadFile(filepath.Clean(r.logPath))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), password) {
		t.Error("the event log carries the server's password")
	}
	if strings.Contains(r.journal.String(), password) {
		t.Error("the journal carries the server's password")
	}
}

// Run returns when ctx ends, also with a stream open and while it waits to reconnect.
func TestRunEnds(t *testing.T) {
	t.Run("stream open", func(t *testing.T) {
		r := newRig(t, opts{})
		waitFor(t, "an open stream", func() bool { return r.f.streamCount() >= 1 })
		if took := r.stop(); took > 5*time.Second {
			t.Errorf("stop took %s", took)
		}
	})
	t.Run("waiting to reconnect", func(t *testing.T) {
		f := newFake(t)
		f.eventStatus = http.StatusInternalServerError
		r := newRig(t, opts{serve: f})
		waitFor(t, "a failed open", func() bool { return f.eventCount() >= 1 })
		if took := r.stop(); took > 5*time.Second {
			t.Errorf("stop took %s", took)
		}
	})
}

// The recorded tool turn through a real host: the tool rows reach the log under the ids they started with, progress
// stays ephemeral, and a stream that breaks with a tool open finishes that tool as interrupted before the turn's end.
func TestToolTurn(t *testing.T) {
	t.Run("first turn", func(t *testing.T) {
		f := newFake(t)
		frames := readFrames(t, toolTurn)
		f.onPrompt = func(_ int, prompt string) {
			f.replay(frames, toolTurnSID, toolTurnInbox, prompt, "session.execution.succeeded")
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "probe")
		evs := r.waitKind(event.KindTurnEnded, 1)
		if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
			t.Errorf("turn.ended %+v", te)
		}
		var started, finished []string
		for _, e := range evs {
			switch e.Kind {
			case event.KindToolStarted:
				var ts event.ToolStarted
				if err := json.Unmarshal(e.Data, &ts); err != nil {
					t.Fatal(err)
				}
				started = append(started, ts.ToolID)
			case event.KindToolFinished:
				var tf event.ToolFinished
				if err := json.Unmarshal(e.Data, &tf); err != nil {
					t.Fatal(err)
				}
				finished = append(finished, tf.ToolID)
			}
		}
		if len(started) != 2 || !slices.Equal(started, finished) {
			t.Errorf("started %v, finished %v, want two of each with the same ids", started, finished)
		}
		if n := count(evs, event.KindToolProgress); n != 0 {
			t.Errorf("%d tool.progress in the log", n)
		}
	})
	t.Run("break with a tool open", func(t *testing.T) {
		f := newFake(t)
		frames := readFrames(t, toolTurn)
		f.onPrompt = func(_ int, prompt string) {
			f.replay(frames, toolTurnSID, toolTurnInbox, prompt, "session.tool.progress")
			f.closeStreams()
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "probe")
		evs := r.waitKind(event.KindTurnEnded, 1)
		var open string
		for _, e := range evs {
			if e.Kind != event.KindToolStarted {
				continue
			}
			var ts event.ToolStarted
			_ = json.Unmarshal(e.Data, &ts)
			open = ts.ToolID
		}
		if open == "" {
			t.Fatal("no tool.started in the log")
		}
		closed := false
		for _, e := range evs {
			if e.Kind == event.KindTurnEnded {
				break
			}
			if e.Kind != event.KindToolFinished {
				continue
			}
			var tf event.ToolFinished
			_ = json.Unmarshal(e.Data, &tf)
			if tf.ToolID == open && tf.Status == event.ToolStatusInterrupted {
				closed = true
			}
		}
		if !closed {
			t.Errorf("the open tool was not finished as interrupted before the turn's end: %v", kinds(evs))
		}
	})
}
