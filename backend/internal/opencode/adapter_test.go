package opencode_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	// toolTurnMessages is the same two turns as the message list serves them, newest first.
	toolTurnMessages = "../../../contract/fixtures/opencode/tool-turn.messages.json"
	// toolShell and toolRead are the two calls of the recorded turn, in the order they ran.
	toolShell = "call_00_ET_o5KsyTeHza1JsIOTNRGf6482"
	toolRead  = "call_00_ET_4gnMigbEe3XsEmroZ7Co9190"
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

// instructionPost is one instruction entry the fake took: its key and the value it carries.
type instructionPost struct {
	key, value string
}

// createBody is a session create as the fake read it; a nil Permissions means the body carried no list.
type createBody struct {
	ID          string           `json:"id"`
	Agent       string           `json:"agent"`
	Model       *opencode.Model  `json:"model"`
	Permissions *[]opencode.Rule `json:"permissions"`
}

// fakeServe stands in for opencode serve: it answers the session create, records the prompts and keeps event
// streams open until the test pushes frames or closes them.
type fakeServe struct {
	t   *testing.T
	srv *httptest.Server
	sid string

	mu      sync.Mutex
	creates int
	bodies  []createBody
	prompts []promptPost
	seen    map[string]bool
	// order is the requests as they arrived ("interrupt", "prompt", "cancel", "permissions", "agent", "model"),
	// for the tests that assert their order.
	order []string
	// cancels are the inbox ids cancelled with DELETE.
	cancels []string
	// ruleSets are the rule lists the PATCHes carried, agents and models the values the two POSTs set, all in the
	// order they arrived.
	ruleSets [][]opencode.Rule
	agents   []string
	models   []opencode.Model
	// instructions are the instruction entries the PUTs attached or replaced, instructionRemovals the keys the DELETEs
	// removed, both in the order they arrived.
	instructions        []instructionPost
	instructionRemovals []string
	// decisions, messages, answers and withdraws are the request calls, in order; replyPaths are the paths the
	// permission replies were posted to; hold is what a replayed turn waits on at a request until the reply that
	// answers it arrives.
	decisions  []string
	messages   []string
	answers    []map[string]any
	withdraws  []string
	replyPaths []string
	hold       chan struct{}
	// connected counts the server.connected frames written; a prompt before the first is a bug.
	connected             int
	promptBeforeConnected bool
	interruptCalls        int
	// interruptPaths are the session ids the interrupts named, in order.
	interruptPaths []string
	eventCalls     int
	streams        map[*fakeStream]struct{}
	frames         []fixtureFrame
	// messageList is what GET /api/session/{sid}/message answers: one page, newest first, as the server serves it.
	// messageListFor, when set, answers the n-th call with its own entries; messageStatus and messageStatusFor refuse
	// that call, messageCalls counts the calls.
	messageList      []map[string]any
	messageListFor   func(n int) []map[string]any
	messageStatus    int
	messageStatusFor func(n int) int
	messageCalls     int
	// active is what GET /api/session/active answers for this session, and running are the other sessions it names as
	// executing; activeStatus and activeStatusFor refuse that call, activeCalls counts the calls.
	active          bool
	running         map[string]bool
	activeStatus    int
	activeStatusFor func(n int) int
	activeCalls     int
	// pendingPermissions and pendingForms are the two pending request lists, each element in the shape of the frame's
	// data; pendingBySession overrides them for one session, and pendingAsked are the sessions whose lists were read.
	// pendingStatus refuses both.
	pendingPermissions []map[string]any
	pendingForms       []map[string]any
	pendingBySession   map[string][]map[string]any
	pendingAsked       []string
	pendingStatus      int

	// Knobs, all set before the rig starts (the server has no request yet). The *For knobs are per call, from zero.
	createStatus       int
	createStatusFor    func(n int) int
	eventStatus        int
	promptStatusFor    func(n int) int
	holdPromptFor      func(n int) bool
	cancelStatus       int
	interruptStatusFor func(n int) int
	interruptReplyFor  func(n int) bool
	// permissionsStatus, agentStatus and modelStatus refuse the rules PATCH and the two setting POSTs; the counts
	// are the requests seen, refused ones included.
	permissionsStatusFor func(n int) int
	agentStatusFor       func(n int) int
	modelStatusFor       func(n int) int
	permissionRequests   int
	agentRequests        int
	modelRequests        int
	// instructionStatusFor refuses an instruction call, the count across both kinds from zero.
	instructionStatusFor func(n int) int
	instructionRequests  int
	onInterrupt          func(n int)
	onPrompt             func(n int, prompt string)
	assistantID          func(n int) string
	gate                 chan struct{}
}

func newFake(t *testing.T) *fakeServe {
	t.Helper()
	gate := make(chan struct{})
	close(gate)
	f := &fakeServe{t: t, sid: "ses_" + sid, streams: map[*fakeStream]struct{}{}, gate: gate, active: true,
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

// readMessageList reads the recorded tool turn's message list, newest first; each call reads the file, so a test may
// rewrite ids in place.
func readMessageList(t *testing.T) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(toolTurnMessages))
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatal(err)
	}
	return page.Data
}

// withPrompt puts the turn's prompt id on the recorded first turn's user entry: that is the id the adapter looks its
// turn up by. The second turn's prompt keeps its recorded id, so the list still ends where the first turn's does.
func withPrompt(list []map[string]any, prompt string) []map[string]any {
	for _, m := range list {
		if m["id"] == toolTurnInbox {
			m["id"] = prompt
		}
	}
	return list
}

// turnRecord trims the recorded list down to the entries of the turn whose prompt has that id, newest first: that is
// what the server holds while the turn runs, the turns recorded after it not being part of it.
func turnRecord(list []map[string]any, prompt string) []map[string]any {
	at := -1
	for i, m := range list {
		if m["id"] == prompt {
			at = i
		}
	}
	if at < 0 {
		return list
	}
	// The list is newest first, so the turn's own entries sit above its prompt and below the next prompt; the prompt
	// is the oldest entry of its turn, which is where the walk stops.
	out := list[:at]
	for i := len(out) - 1; i >= 0; i-- {
		if out[i]["type"] == "user" {
			return append(append([]map[string]any{}, out[i+1:]...), list[at])
		}
	}
	return append(append([]map[string]any{}, out...), list[at])
}

// withoutIdle drops the idle entries: the record of a turn whose execution has not ended.
func withoutIdle(list []map[string]any) []map[string]any {
	var out []map[string]any
	for _, m := range list {
		if m["type"] != "idle" {
			out = append(out, m)
		}
	}
	return out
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
	case r.Method == http.MethodGet && r.URL.Path == "/api/session/active":
		f.activeList(w)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/permission"):
		f.pendingList(w, r, "permission")
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/form"):
		f.pendingList(w, r, "form")
	case r.URL.Path == "/api/session":
		f.create(w, r)
	case strings.HasSuffix(r.URL.Path, "/prompt"):
		f.prompt(w, r)
	case strings.HasSuffix(r.URL.Path, "/interrupt"):
		f.interrupt(w, r)
	case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/permission/") &&
		strings.HasSuffix(r.URL.Path, "/reply"):
		f.permissionReply(w, r)
	case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "/form/") && strings.HasSuffix(r.URL.Path, "/reply"):
		f.formReply(w, r)
	case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/form/"):
		f.formWithdraw(w, r)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/agent"):
		f.agent(w, r)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/model"):
		f.model(w, r)
	case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/instructions/entries/"):
		f.instruction(w, r)
	case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/instructions/entries/"):
		f.instructionDelete(w, r)
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/session/"):
		f.permissions(w, r)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/message"):
		f.message(w, r)
	case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/inbox/"):
		f.cancel(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeServe) create(w http.ResponseWriter, r *http.Request) {
	var body createBody
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.creates++
	status := f.createStatus
	if f.createStatusFor != nil {
		status = f.createStatusFor(f.creates - 1)
	}
	if status == 0 {
		f.bodies = append(f.bodies, body)
	}
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InternalError","message":"no"}`)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"id": body.ID}})
}

// permissions answers the rules PATCH, agent and model the two POSTs that switch the session's agent and its model;
// the knobs refuse each of them.
func (f *fakeServe) permissions(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Permissions []opencode.Rule `json:"permissions"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.order = append(f.order, "permissions")
	n := f.permissionRequests
	f.permissionRequests++
	status := 0
	if f.permissionsStatusFor != nil {
		status = f.permissionsStatusFor(n)
	}
	if status == 0 {
		f.ruleSets = append(f.ruleSets, body.Permissions)
	}
	f.mu.Unlock()
	answer(w, status)
}

func (f *fakeServe) agent(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Agent string `json:"agent"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.order = append(f.order, "agent")
	n := f.agentRequests
	f.agentRequests++
	status := 0
	if f.agentStatusFor != nil {
		status = f.agentStatusFor(n)
	}
	if status == 0 {
		f.agents = append(f.agents, body.Agent)
	}
	f.mu.Unlock()
	answer(w, status)
}

func (f *fakeServe) model(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model opencode.Model `json:"model"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.order = append(f.order, "model")
	n := f.modelRequests
	f.modelRequests++
	status := 0
	if f.modelStatusFor != nil {
		status = f.modelStatusFor(n)
	}
	if status == 0 {
		f.models = append(f.models, body.Model)
	}
	f.mu.Unlock()
	answer(w, status)
}

// instruction records an instruction entry the PUT attaches or replaces, instructionDelete the key a DELETE removed;
// the knob refuses both.
func (f *fakeServe) instruction(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Value string `json:"value"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.order = append(f.order, "instruction")
	status := f.instructionAnswer()
	if status == 0 {
		f.instructions = append(f.instructions, instructionPost{key: pathKey(r.URL.Path), value: body.Value})
	}
	f.mu.Unlock()
	answer(w, status)
}

func (f *fakeServe) instructionDelete(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.order = append(f.order, "instruction delete")
	status := f.instructionAnswer()
	if status == 0 {
		f.instructionRemovals = append(f.instructionRemovals, pathKey(r.URL.Path))
	}
	f.mu.Unlock()
	answer(w, status)
}

// instructionAnswer is the status an instruction call gets, counted across both kinds from zero; called with the
// lock held.
func (f *fakeServe) instructionAnswer() int {
	n := f.instructionRequests
	f.instructionRequests++
	if f.instructionStatusFor != nil {
		return f.instructionStatusFor(n)
	}
	return 0
}

// pathKey is the last segment of a path: an instruction entry's key.
func pathKey(path string) string { return path[strings.LastIndex(path, "/")+1:] }

// permissionReply answers the owner's decision, formReply the answer to a question form and formWithdraw the DELETE
// that takes a form away; each records what it was told and releases whatever the replayed turn holds.
func (f *fakeServe) permissionReply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Decision string `json:"decision"`
		Message  string `json:"message"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.order = append(f.order, "permission reply")
	f.decisions = append(f.decisions, body.Decision)
	f.messages = append(f.messages, body.Message)
	f.replyPaths = append(f.replyPaths, r.URL.Path)
	hold := f.hold
	f.mu.Unlock()
	answer(w, 0)
	release(hold)
}

func (f *fakeServe) formReply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Answer map[string]any `json:"answer"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.order = append(f.order, "form reply")
	f.answers = append(f.answers, body.Answer)
	hold := f.hold
	f.mu.Unlock()
	answer(w, 0)
	release(hold)
}

func (f *fakeServe) formWithdraw(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.order = append(f.order, "form withdraw")
	f.withdraws = append(f.withdraws, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
	f.mu.Unlock()
	answer(w, 0)
}

// release lets the replayed turn go on after a request it waited at; nothing to release is no error, and the buffer
// holds a release that comes before the replay reaches its wait.
func release(hold chan struct{}) {
	if hold == nil {
		return
	}
	select {
	case hold <- struct{}{}:
	default:
	}
}

// answer writes a setting call's 204, or the server's error shape for a refused one.
func answer(w http.ResponseWriter, status int) {
	if status == 0 {
		status = http.StatusNoContent
	}
	if status/100 != 2 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InternalError","message":"no"}`)
		return
	}
	w.WriteHeader(status)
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

// message answers the message list: one page of the entries the test set, newest first, and an empty cursor — one
// page is all these tests need.
func (f *fakeServe) message(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	n := f.messageCalls
	f.messageCalls++
	status := f.messageStatus
	if f.messageStatusFor != nil {
		status = f.messageStatusFor(n)
	}
	list := f.messageList
	if f.messageListFor != nil {
		list = f.messageListFor(n)
	}
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InternalError","message":"no"}`)
		return
	}
	if list == nil {
		list = []map[string]any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": list, "cursor": map[string]any{}})
}

func (f *fakeServe) messageCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.messageCalls
}

// setMessageList is what the message list answers from here on.
func (f *fakeServe) setMessageList(list []map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.messageList = list
}

// setRunning names the sessions the active list calls executing from here on, besides the session itself.
func (f *fakeServe) setRunning(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = map[string]bool{}
	for _, id := range ids {
		f.running[id] = true
	}
}

// setActive says whether the active list calls the session itself executing.
func (f *fakeServe) setActive(active bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active = active
}

// activeList answers the sessions that execute now: this one while the test says it runs, and the ones it names in
// running.
func (f *fakeServe) activeList(w http.ResponseWriter) {
	f.mu.Lock()
	n := f.activeCalls
	f.activeCalls++
	status, active := f.activeStatus, f.active
	if f.activeStatusFor != nil {
		status = f.activeStatusFor(n)
	}
	running := slices.Collect(maps.Keys(f.running))
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InternalError","message":"no"}`)
		return
	}
	data := map[string]any{}
	if active {
		data[f.sid] = map[string]any{"type": "running"}
	}
	for _, id := range running {
		data[id] = map[string]any{"type": "running"}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

// pendingList answers one of the two pending request lists: the elements the test set for that session, each in the
// shape of the frame's own data, and fall back to the lists every session shares.
func (f *fakeServe) pendingList(w http.ResponseWriter, r *http.Request, kind string) {
	id := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/")[0]
	f.mu.Lock()
	status, list := f.pendingStatus, f.pendingPermissions
	if kind == "form" {
		list = f.pendingForms
	}
	if bySession, ok := f.pendingBySession[id]; ok {
		list = bySession
	}
	f.pendingAsked = append(f.pendingAsked, id)
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InternalError","message":"no"}`)
		return
	}
	if list == nil {
		list = []map[string]any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": list})
}

func (f *fakeServe) activeCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.activeCalls
}

// pendingAskedSessions are the sessions whose pending request lists were read, in order.
func (f *fakeServe) pendingAskedSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.pendingAsked)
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

func (f *fakeServe) interrupt(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	n := f.interruptCalls
	f.interruptCalls++
	f.order = append(f.order, "interrupt")
	f.interruptPaths = append(f.interruptPaths, strings.Split(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/")[0])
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

// playRange pushes a recorded stream's frames from a cursor up to the next one, every session's, rewritten to this
// rig's session id and the prompt's inbox id: a subagent turn is recorded whole, its child sessions' frames included.
func (f *fakeServe) playRange(frames []fixtureFrame, from, to int, parent, oldInbox, inboxID string) {
	for _, fr := range frames[from:to] {
		raw := strings.ReplaceAll(fr.raw, parent, f.sid)
		if oldInbox != "" {
			raw = strings.ReplaceAll(raw, oldInbox, inboxID)
		}
		f.push(raw)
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

// orderSince is the request order after the first n entries.
func (f *fakeServe) orderSince(n int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if n > len(f.order) {
		n = len(f.order)
	}
	return slices.Clone(f.order[n:])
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

// createdBodies are the session creates' bodies, in order.
func (f *fakeServe) createdBodies() []createBody {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.bodies)
}

// ruleLists are the rule lists the PATCHes carried.
func (f *fakeServe) ruleLists() [][]opencode.Rule {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ruleSets)
}

// agentCalls are the agents the POSTs set.
func (f *fakeServe) agentCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.agents)
}

// modelCalls are the models the POSTs set.
func (f *fakeServe) modelCalls() []opencode.Model {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.models)
}

// instructionSets are the instruction entries the PUTs attached or replaced, in order.
func (f *fakeServe) instructionSets() []instructionPost {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.instructions)
}

// instructionDeleteKeys are the keys the DELETEs removed, in order.
func (f *fakeServe) instructionDeleteKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.instructionRemovals)
}

// permissionReplies are the decisions the owner's answers sent, the messages beside them.
func (f *fakeServe) permissionReplies() (decisions, messages []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.decisions), slices.Clone(f.messages)
}

// formAnswers are the answer maps the form replies carried.
func (f *fakeServe) formAnswers() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.answers)
}

// withdrawals are the form ids withdrawn with DELETE.
func (f *fakeServe) withdrawals() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.withdraws)
}

// permissionPaths are the request paths the permission replies were posted to, in order.
func (f *fakeServe) permissionPaths() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.replyPaths)
}

func (f *fakeServe) interruptCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.interruptCalls
}

// interruptedSessions are the sessions the interrupts named, in the order they arrived.
func (f *fakeServe) interruptedSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.interruptPaths)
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
	// mode and effort are the settings the host starts with; an empty mode is ask.
	mode   event.PermissionMode
	effort event.Effort
	// defaultModel leaves the model out of the create: the session runs on the server's own.
	defaultModel bool
	// staticModel, when set, is the model the adapter is built with, for a test whose state brings another.
	staticModel string
	// state, when set, is what the adapter reads the settings in force from; the static settings stay what the
	// spec holds.
	state func() opencode.State
	// ownerPrompt is the owner's preferences as text the adapter gets; "" for none.
	ownerPrompt string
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
	mode := o.mode
	if mode == "" {
		mode = event.PermissionModeAsk
	}
	m := model
	if o.defaultModel {
		m = ""
	}
	if o.staticModel != "" {
		m = o.staticModel
	}
	a := opencode.New(opencode.Config{
		Client:  opencode.NewClient(o.serve.URL(), password),
		Session: sid, Dir: dir, Model: m, Title: "flow probe", Reconnect: o.reconnect, Log: log,
		Mode: mode, ModeCap: event.PermissionModeAuto, Effort: o.effort, State: o.state,
		OwnerPrompt: o.ownerPrompt,
	})
	spec := host.Spec{Session: flowdproto.SessionSpec{ID: sid, Name: "probe", Provider: event.ProviderOpencode,
		Model: m, Mode: mode, ModeCap: event.PermissionModeAuto, Effort: o.effort}, Dir: dir}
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

func (r *rig) settings(id string, s event.SettingsSet) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdSettingsSet, s)); err != nil {
		r.t.Fatal(err)
	}
}

// askRules is what the ask mode asks for: shell and edit, the whole resource.
var askRules = []opencode.Rule{
	{Action: "shell", Resource: "*", Effect: "ask"},
	{Action: "edit", Resource: "*", Effect: "ask"},
}

// findNotice is the first notice with the code, nil without one.
func findNotice(t *testing.T, evs []event.Event, code string) *event.Notice {
	t.Helper()
	for _, n := range notices(t, evs) {
		if n.Code == code {
			n := n
			return &n
		}
	}
	return nil
}

// settingsBy are the session.settings frames the command with that id logged, in order: the host's own, then what
// the adapter corrected.
func settingsBy(t *testing.T, evs []event.Event, cmd string) []event.SessionSettings {
	t.Helper()
	var out []event.SessionSettings
	for _, e := range evs {
		if e.Kind != event.KindSessionSettings || e.Cmd != cmd {
			continue
		}
		var s event.SessionSettings
		if err := json.Unmarshal(e.Data, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// waitSettings waits until the command has n session.settings frames in the log and returns the events then: the
// notice of a refused change comes before the frame that puts the owner's view back.
func (r *rig) waitSettings(cmd string, n int) []event.Event {
	r.t.Helper()
	var evs []event.Event
	waitFor(r.t, "the session.settings frames", func() bool {
		evs = r.events()
		return len(settingsBy(r.t, evs, cmd)) >= n
	})
	return evs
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

// A settings.set before the first turn has no session to apply to: the create carries it.
func TestSettingsBeforeTheFirstTurn(t *testing.T) {
	f := newFake(t)
	r := newRig(t, opts{serve: f})
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModePlan, Effort: event.EffortMax})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	bodies := f.createdBodies()
	if len(bodies) != 1 {
		t.Fatalf("%d creates, want one", len(bodies))
	}
	b := bodies[0]
	if b.Agent != "plan" {
		t.Errorf("agent %q, want plan", b.Agent)
	}
	if b.Permissions == nil || len(*b.Permissions) != 0 {
		t.Errorf("rules %+v, want none for the plan agent", b.Permissions)
	}
	if b.Model == nil || b.Model.Variant != "high" {
		t.Errorf("model %+v, want deepseek-flash at high, whatever the effort", b.Model)
	}
}

// The create carries the mode's agent and rules and the model with the variant its provider runs at.
func TestCreateCarriesSettings(t *testing.T) {
	wantModel := opencode.Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: "high"}
	for _, tc := range []struct {
		name   string
		mode   event.PermissionMode
		effort event.Effort
		agent  string
		rules  []opencode.Rule
	}{
		{"plan runs the plan agent without rules", event.PermissionModePlan, event.EffortDefault, "plan",
			[]opencode.Rule{}},
		{"ask runs build and asks for shell and edit", event.PermissionModeAsk, event.EffortDefault, "build",
			askRules},
		{"max effort changes no variant", event.PermissionModeAsk, event.EffortMax, "build", askRules},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, opts{mode: tc.mode, effort: tc.effort})
			r.send("m1", "hello")
			r.waitKind(event.KindTurnEnded, 1)
			bodies := r.f.createdBodies()
			if len(bodies) != 1 {
				t.Fatalf("%d creates, want one", len(bodies))
			}
			b := bodies[0]
			if b.Agent != tc.agent {
				t.Errorf("agent %q, want %q", b.Agent, tc.agent)
			}
			if b.Permissions == nil || !slices.Equal(*b.Permissions, tc.rules) {
				t.Errorf("rules %+v, want %v", b.Permissions, tc.rules)
			}
			if b.Model == nil || *b.Model != wantModel {
				t.Errorf("model %+v, want %+v", b.Model, wantModel)
			}
		})
	}
}

// DeepSeek runs at high whatever effort Flow holds, and another provider at its own default: both the create and the
// model setter carry that.
func TestModelVariant(t *testing.T) {
	wantDeepSeek := opencode.Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: "high"}
	for _, effort := range []event.Effort{event.EffortDefault, event.EffortLow, event.EffortXhigh, event.EffortMax} {
		t.Run("deepseek at "+string(effort), func(t *testing.T) {
			f := newFake(t)
			r := newRig(t, opts{serve: f, effort: effort})
			r.send("m1", "hello")
			r.waitKind(event.KindTurnEnded, 1)
			if b := f.createdBodies(); len(b) != 1 || b[0].Model == nil || *b[0].Model != wantDeepSeek {
				t.Fatalf("create model %+v, want %+v", b, wantDeepSeek)
			}
			if got := f.modelCalls(); len(got) != 1 || got[0] != wantDeepSeek {
				t.Errorf("model calls %+v, want %+v", got, wantDeepSeek)
			}
		})
	}
	t.Run("another provider at its own default", func(t *testing.T) {
		f := newFake(t)
		r := newRig(t, opts{serve: f, staticModel: "anthropic/claude-sonnet-4-5", effort: event.EffortMax})
		r.send("m1", "hello")
		r.waitKind(event.KindTurnEnded, 1)
		want := opencode.Model{ID: "claude-sonnet-4-5", ProviderID: "anthropic"}
		if b := f.createdBodies(); len(b) != 1 || b[0].Model == nil || *b[0].Model != want {
			t.Fatalf("create model %+v, want %+v", b, want)
		}
		if got := f.modelCalls(); len(got) != 1 || got[0] != want {
			t.Errorf("model calls %+v, want %+v", got, want)
		}
	})
}

// The settings in force come from the host when the run starts, not from what the adapter was built with: the create
// carries the state's model, effort and mode. The state is read once per run, and New does not read it at all, since
// the host does not exist yet when the adapter is built.
func TestStateWinsOverConfig(t *testing.T) {
	f := newFake(t)
	var calls atomic.Int32
	state := func() opencode.State {
		calls.Add(1)
		return opencode.State{Model: model, Effort: event.EffortHigh, Mode: event.PermissionModeAcceptEdits,
			ModeCap: event.PermissionModeAuto}
	}
	var built atomic.Int32
	_ = opencode.New(opencode.Config{Client: opencode.NewClient(f.URL(), password), Session: sid,
		State: func() opencode.State { built.Add(1); return opencode.State{} }})
	if n := built.Load(); n != 0 {
		t.Errorf("New read the state %d times, want none", n)
	}
	r := newRig(t, opts{serve: f, staticModel: "anthropic/claude-sonnet-4", mode: event.PermissionModePlan,
		effort: event.EffortMax, state: state})
	r.send("m1", "hello")
	r.waitKind(event.KindTurnEnded, 1)
	bodies := f.createdBodies()
	if len(bodies) != 1 {
		t.Fatalf("%d creates, want one", len(bodies))
	}
	b := bodies[0]
	if b.Agent != "build" {
		t.Errorf("agent %q, want build", b.Agent)
	}
	if b.Permissions == nil || !slices.Equal(*b.Permissions, []opencode.Rule{
		{Action: "shell", Resource: "*", Effect: "ask"}}) {
		t.Errorf("rules %+v, want accept_edits'", b.Permissions)
	}
	want := opencode.Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: "high"}
	if b.Model == nil || *b.Model != want {
		t.Errorf("model %+v, want %+v", b.Model, want)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the state was read %d times in one run, want one", n)
	}
}

// A session found again holds the settings of its last life, so the first create also sets agent, rules and model;
// the second turn sets nothing.
func TestFirstEnsureAppliesSettingsOnce(t *testing.T) {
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
	if got := f.agentCalls(); !slices.Equal(got, []string{"build"}) {
		t.Errorf("agent calls %v, want one build", got)
	}
	if got := f.ruleLists(); len(got) != 1 || !slices.Equal(got[0], askRules) {
		t.Errorf("rule sets %+v, want the ask rules once", got)
	}
	if got := f.modelCalls(); len(got) != 1 || got[0].ID != "deepseek-flash" {
		t.Errorf("model calls %+v, want the session's model once", got)
	}
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	if n := len(f.agentCalls()); n != 1 {
		t.Errorf("%d agent calls after the second turn, want one", n)
	}
	if n := len(f.ruleLists()); n != 1 {
		t.Errorf("%d rule sets after the second turn, want one", n)
	}
	if n := len(f.modelCalls()); n != 1 {
		t.Errorf("%d model calls after the second turn, want one", n)
	}
}

// ownerPromptText is the owner's preferences as text, in the shape host.OwnerPrompt hands them over.
const ownerPromptText = "# The owner's preferences\n\nTalk to the owner in German, with correct spelling, grammar " +
	"and punctuation."

// ownerInstructionText is what the entry carries: the sentence naming the owner, then the text as it came.
func ownerInstructionText(prompt string) string {
	return "The owner is the person whose messages you answer in this session.\n\n" + prompt
}

// The owner's preferences reach the session as one instruction entry at the first ensure, with the sentence in front
// that says who the owner is; a second turn sets nothing.
func TestOwnerInstruction(t *testing.T) {
	f := newFake(t)
	f.assistantID = func(n int) string {
		if n == 0 {
			return fixtureMessage
		}
		return "msg_second"
	}
	r := newRig(t, opts{serve: f, ownerPrompt: ownerPromptText})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	got := f.instructionSets()
	if len(got) != 1 || got[0].key != "flow-owner" {
		t.Fatalf("instruction sets %+v, want flow-owner once", got)
	}
	if want := ownerInstructionText(ownerPromptText); got[0].value != want {
		t.Errorf("instruction %q, want %q", got[0].value, want)
	}
	if n := len(f.instructionDeleteKeys()); n != 0 {
		t.Errorf("%d removals, want none with a prompt", n)
	}
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	if n := len(f.instructionSets()); n != 1 {
		t.Errorf("%d instruction sets after the second turn, want one", n)
	}
	if n := len(f.instructionDeleteKeys()); n != 0 {
		t.Errorf("%d removals after the second turn, want none", n)
	}
}

// Without preferences the entry goes at the first ensure: a session found again must not keep an earlier life's text.
func TestOwnerInstructionRemoved(t *testing.T) {
	f := newFake(t)
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	if got := f.instructionDeleteKeys(); !slices.Equal(got, []string{"flow-owner"}) {
		t.Errorf("removals %v, want flow-owner once", got)
	}
	if n := len(f.instructionSets()); n != 0 {
		t.Errorf("%d instruction sets, want none without a prompt", n)
	}
}

// An instruction entry the server refuses fails the turn before the prompt, like the other setters that make a
// session's settings its own.
func TestOwnerInstructionFailure(t *testing.T) {
	f := newFake(t)
	f.instructionStatusFor = func(int) int { return http.StatusInternalServerError }
	r := newRig(t, opts{serve: f, ownerPrompt: ownerPromptText})
	r.send("m1", "hello")
	te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1))
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("turn.ended %+v", te)
	}
	if n := f.promptCount(); n != 0 {
		t.Errorf("%d prompts, want none without the owner's text", n)
	}
}

// Removing the entry is best effort: nothing asked for it to be there, so a failed removal leaves the turn going.
func TestOwnerInstructionRemovalFailure(t *testing.T) {
	f := newFake(t)
	f.instructionStatusFor = func(int) int { return http.StatusInternalServerError }
	r := newRig(t, opts{serve: f})
	r.send("m1", "hello")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := f.promptCount(); n != 1 {
		t.Errorf("%d prompts, want the turn's one", n)
	}
}

// A mode change reaches the session: the rules follow the mode, and only entering plan switches the agent.
func TestSettingsSetMode(t *testing.T) {
	for _, tc := range []struct {
		mode  event.PermissionMode
		rules []opencode.Rule
		// agent is set when the change also switches the agent: plan runs its own, and every other mode the session's.
		agent string
	}{
		{event.PermissionModeAcceptEdits, []opencode.Rule{{Action: "shell", Resource: "*", Effect: "ask"}}, ""},
		{event.PermissionModePlan, []opencode.Rule{}, "plan"},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			f := newFake(t)
			r := newRig(t, opts{serve: f})
			r.send("m1", "one")
			r.waitKind(event.KindTurnEnded, 1)
			r.settings("s1", event.SettingsSet{Mode: tc.mode})
			waitFor(t, "the mode's rules", func() bool { return len(f.ruleLists()) == 2 })
			if got := f.ruleLists()[1]; !slices.Equal(got, tc.rules) {
				t.Errorf("rules %+v, want %v", got, tc.rules)
			}
			// Only the create's agent call without a switch, since both modes outside plan run the same agent.
			agents := f.agentCalls()
			if tc.agent == "" {
				if len(agents) != 1 {
					t.Errorf("agent calls %v, want only the first create's", agents)
				}
			} else if len(agents) != 2 || agents[1] != tc.agent {
				t.Errorf("agent calls %v, want a second one with %q", agents, tc.agent)
			}
			if n := len(f.modelCalls()); n != 1 {
				t.Errorf("%d model calls, want only the first create's", n)
			}
		})
	}
}

// A rules PATCH the server refuses leaves the mode in force: the log says so and the next change still starts from
// the old mode.
func TestSettingsSetModeRefused(t *testing.T) {
	f := newFake(t)
	// Call 0 is the first create's, call 1 the change's.
	f.permissionsStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModeAcceptEdits})
	evs := r.waitNotice("mode_change_failed")
	if n := findNotice(t, evs, "mode_change_failed"); n == nil || n.Params["mode"] != "accept_edits" {
		t.Errorf("notice %+v, want accept_edits refused", n)
	}
	if got := settingsBy(t, evs, "s1"); len(got) == 0 || got[len(got)-1].Mode != event.PermissionModeAsk {
		t.Errorf("session.settings %+v, want the ask mode still in force", got)
	}
	r.settings("s2", event.SettingsSet{Mode: event.PermissionModeAcceptEdits})
	waitFor(t, "the second rules patch", func() bool { return len(f.ruleLists()) == 2 })
	if got := f.ruleLists()[1]; !slices.Equal(got, []opencode.Rule{
		{Action: "shell", Resource: "*", Effect: "ask"}}) {
		t.Errorf("rules %+v, want accept_edits'", got)
	}
}

// A mode change holds the stricter state between its two calls: entering plan the agent comes first, since the plan
// agent decides what it may touch; leaving plan the rules come first, since they already narrow what the agent then
// allows; outside plan the agent does not change at all.
func TestSettingsModeCallOrder(t *testing.T) {
	for _, tc := range []struct {
		name     string
		from, to event.PermissionMode
		want     []string
	}{
		{"entering plan", event.PermissionModeAsk, event.PermissionModePlan, []string{"agent", "permissions"}},
		{"leaving plan", event.PermissionModePlan, event.PermissionModeAsk, []string{"permissions", "agent"}},
		{"outside plan", event.PermissionModeAsk, event.PermissionModeAcceptEdits, []string{"permissions"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			r := newRig(t, opts{serve: f, mode: tc.from})
			r.send("m1", "one")
			r.waitKind(event.KindTurnEnded, 1)
			before := len(f.requests())
			r.settings("s1", event.SettingsSet{Mode: tc.to})
			waitFor(t, "the mode change", func() bool { return len(f.orderSince(before)) >= len(tc.want) })
			if got := f.orderSince(before); !slices.Equal(got, tc.want) {
				t.Errorf("requests %v, want %v", got, tc.want)
			}
		})
	}
}

// A mode change whose second call fails puts the first back, so the session does not stay between two modes: the plan
// mode's rules are sent again and the owner hears the change was refused.
func TestSettingsModeUndone(t *testing.T) {
	f := newFake(t)
	// Call 0 is the first create's; call 1 the change's, which must fail.
	f.agentStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModeAsk})
	evs := r.waitNotice("mode_change_failed")
	if n := findNotice(t, evs, "mode_change_failed"); n == nil || n.Params["mode"] != "ask" {
		t.Errorf("notice %+v, want the ask mode refused", n)
	}
	// The create's rules, then the refused change's, then plan's again.
	got := f.ruleLists()
	if len(got) != 3 || !slices.Equal(got[0], []opencode.Rule{}) || !slices.Equal(got[1], askRules) ||
		!slices.Equal(got[2], []opencode.Rule{}) {
		t.Errorf("rule sets %+v, want plan's, the change's and plan's again", got)
	}
	if settings := settingsBy(t, evs, "s1"); len(settings) == 0 || settings[len(settings)-1].Mode != event.PermissionModePlan {
		t.Errorf("session.settings %+v, want the plan mode still in force", settings)
	}
}

// A model change is one call, with the variant its provider runs at; a change to the effort alone reaches no call, so
// it makes none.
func TestSettingsSetModel(t *testing.T) {
	t.Run("another provider's model", func(t *testing.T) {
		f := newFake(t)
		r := newRig(t, opts{serve: f})
		r.send("m1", "one")
		r.waitKind(event.KindTurnEnded, 1)
		r.settings("s1", event.SettingsSet{Model: "anthropic/claude-sonnet-4-5", Effort: event.EffortMax})
		waitFor(t, "the model call", func() bool { return len(f.modelCalls()) == 2 })
		want := opencode.Model{ID: "claude-sonnet-4-5", ProviderID: "anthropic"}
		if got := f.modelCalls()[1]; got != want {
			t.Errorf("model call %+v, want %+v", got, want)
		}
	})
	t.Run("effort alone makes no call", func(t *testing.T) {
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
		r.settings("s1", event.SettingsSet{Effort: event.EffortMax})
		// The second turn's prompt goes through the queue behind the settings command, so its end says the change was
		// handled.
		r.send("m2", "two")
		evs := r.waitKind(event.KindTurnEnded, 2)
		if n := len(f.modelCalls()); n != 1 {
			t.Errorf("%d model calls, want only the first create's", n)
		}
		if n := findNotice(t, evs, "effort_change_failed"); n != nil {
			t.Errorf("notice %+v, want none for an effort", n)
		}
	})
	// A refused model change is reported once, and the model in force stays the old one.
	t.Run("a refusal keeps the old model", func(t *testing.T) {
		f := newFake(t)
		f.modelStatusFor = func(n int) int {
			if n == 1 {
				return http.StatusBadGateway
			}
			return 0
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "one")
		r.waitKind(event.KindTurnEnded, 1)
		r.settings("s1", event.SettingsSet{Model: "anthropic/claude-x", Effort: event.EffortMax})
		evs := r.waitSettings("s1", 2)
		if n := findNotice(t, evs, "model_change_failed"); n == nil || n.Params["model"] != "anthropic/claude-x" {
			t.Errorf("notice %+v, want the model refused", n)
		}
		if n := findNotice(t, evs, "effort_change_failed"); n != nil {
			t.Errorf("notice %+v, want none: the effort is no call", n)
		}
		got := settingsBy(t, evs, "s1")
		if len(got) != 2 || got[1].Model != model {
			t.Errorf("session.settings %+v, want the old model in force", got)
		}
	})
}

// A model the server cannot be told is a refused change, not a silent success: no call can name a model without a
// provider, so the owner hears it and the settings in force come back.
func TestSettingsSetModelWithoutProvider(t *testing.T) {
	t.Run("a model without a provider", func(t *testing.T) {
		f := newFake(t)
		r := newRig(t, opts{serve: f})
		r.send("m1", "one")
		r.waitKind(event.KindTurnEnded, 1)
		r.settings("s1", event.SettingsSet{Model: "deepseek-flash"})
		evs := r.waitSettings("s1", 2)
		if n := findNotice(t, evs, "model_change_failed"); n == nil || n.Params["model"] != "deepseek-flash" {
			t.Errorf("notice %+v, want the model refused", n)
		}
		if got := settingsBy(t, evs, "s1"); len(got) == 0 || got[len(got)-1].Model != model {
			t.Errorf("session.settings %+v, want the model still in force", got)
		}
		if n := len(f.modelCalls()); n != 1 {
			t.Errorf("%d model calls, want only the first create's", n)
		}
	})
	// The effort reaches no call here either: the log's own frame says what Flow holds, and the adapter adds nothing.
	t.Run("an effort without a provider", func(t *testing.T) {
		f := newFake(t)
		f.assistantID = func(n int) string {
			if n == 0 {
				return fixtureMessage
			}
			return "msg_second"
		}
		r := newRig(t, opts{serve: f, defaultModel: true})
		r.send("m1", "one")
		r.waitKind(event.KindTurnEnded, 1)
		r.settings("s1", event.SettingsSet{Effort: event.EffortMax})
		// The second turn's prompt goes through the queue behind the settings command, so its end says the change was
		// handled.
		r.send("m2", "two")
		evs := r.waitKind(event.KindTurnEnded, 2)
		if n := findNotice(t, evs, "effort_change_failed"); n != nil {
			t.Errorf("notice %+v, want none for an effort", n)
		}
		if got := settingsBy(t, evs, "s1"); len(got) != 1 || got[0].Effort != event.EffortMax {
			t.Errorf("session.settings %+v, want the host's own frame only", got)
		}
		if n := len(f.modelCalls()); n != 0 {
			t.Errorf("%d model calls, want none without a provider", n)
		}
	})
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

// A prompt the server answers as not found (its session is gone) creates the session again, so the next turn works,
// with this life's settings set on the new session: agent, rules, model and the owner's instruction entry.
func TestPromptNotFoundRecreates(t *testing.T) {
	f := newFake(t)
	f.promptStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusNotFound
		}
		return 0
	}
	r := newRig(t, opts{serve: f, ownerPrompt: ownerPromptText})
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
	got := f.instructionSets()
	if len(got) != 2 || got[0].key != "flow-owner" || got[0] != got[1] {
		t.Errorf("instruction sets %+v, want flow-owner once per create", got)
	}
}

// A re-create that fails leaves the session's agent, rules and model unknown: the next turn's ensure applies them
// again instead of trusting a create that may have half finished.
func TestPromptNotFoundThenFailedRecreate(t *testing.T) {
	f := newFake(t)
	// Call 0 is the first create, call 1 the re-create after the 404, which fails.
	f.createStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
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
	// The next turn creates again, and the settings go with that life: agent, rules and model a second time.
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("second turn.ended %+v", te)
	}
	if got := f.agentCalls(); !slices.Equal(got, []string{"build", "build"}) {
		t.Errorf("agent calls %v, want one per create", got)
	}
	if got := f.ruleLists(); len(got) != 2 || !slices.Equal(got[0], askRules) || !slices.Equal(got[1], askRules) {
		t.Errorf("rule sets %+v, want the ask rules once per create", got)
	}
	if got := f.modelCalls(); len(got) != 2 || got[1].ID != "deepseek-flash" {
		t.Errorf("model calls %+v, want the session's model once per create", got)
	}
	if n := f.createCount(); n != 3 {
		t.Errorf("%d creates, want the first, the failed re-create and the next turn's", n)
	}
}

// A stream the server closes mid-turn no longer ends the turn: once the stream is back, the message list holds what
// the stream lost, and the turn completes from that record — with its sums, and with nothing in the log twice.
func TestStreamBreakCatchesUp(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1")
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	// The break: the shell command's result is the last frame of the turn the stream carries.
	s.upTo("session.tool.success")
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage ||
		te.CostUSD == nil {
		t.Errorf("turn.ended %+v, want the record's sums %+v", te, wantUsage)
	}
	// The calls the stream brought are not opened or closed a second time, and the answer is one block.
	started, finished := map[string]int{}, map[string]int{}
	for _, e := range evs {
		switch e.Kind {
		case event.KindToolStarted:
			var ts event.ToolStarted
			_ = json.Unmarshal(e.Data, &ts)
			started[ts.ToolID]++
		case event.KindToolFinished:
			var tf event.ToolFinished
			_ = json.Unmarshal(e.Data, &tf)
			finished[tf.ToolID]++
		}
	}
	if len(started) != 2 || started[toolShell] != 1 || started[toolRead] != 1 {
		t.Errorf("starts %v, want one of each call", started)
	}
	if len(finished) != 2 || finished[toolShell] != 1 || finished[toolRead] != 1 {
		t.Errorf("finishes %v, want one of each call", finished)
	}
	if texts := assistantTexts(t, evs); len(texts) != 1 || texts[0].BlockID != "msg_2278083d6001UwsQ8FqE1MzyrY:0" {
		t.Errorf("texts %+v, want the answer as one block", texts)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice, want none once the record was read", adapterkit.NoticeNotRun)
	}
}

// An end frame that arrives while the catch-up still owes the rows the break hid does not end the turn from the frame
// alone: the record is read and the turn ends from it, with the rows and sums the stream never showed.
func TestStreamBreakEndFrameWhileCatchingUp(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1")
	// The read the reconnect starts with fails, so the turn is still catching up when the end frame arrives; the read
	// that follows succeeds.
	f.messageStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
	}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f, reconnect: 150 * time.Millisecond})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	s.upTo("session.tool.success")
	f.closeStreams()
	waitFor(t, "the failed read of the catch-up", func() bool { return f.messageCallCount() >= 1 })
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's sums %+v", te, wantUsage)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	// The read call is the record's: the stream broke before it was even made.
	found := false
	for _, e := range evs {
		if e.Kind != event.KindToolFinished {
			continue
		}
		var tf event.ToolFinished
		_ = json.Unmarshal(e.Data, &tf)
		if tf.ToolID == toolRead {
			found = true
		}
	}
	if !found {
		t.Errorf("no %s row in %v, want the record's call the stream never showed", toolRead, kinds(evs))
	}
}

// A record without an idle entry is a turn that has not ended: the catch-up brings its rows and the turn stays open,
// and the frames of its end on the new stream complete it once.
func TestStreamBreakCatchesUpBeforeTheEnd(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1"))
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	s.upTo("session.tool.success")
	f.closeStreams()

	// The record brings the read and the answer; with no end in it, the turn goes on from the stream.
	waitFor(t, "the catch-up", func() bool {
		return f.messageCallCount() >= 1 && count(r.events(), event.KindAssistantText) == 1
	})
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended before the record ends the turn", n)
	}
	s.upTo("session.execution.succeeded")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A message list the server keeps refusing leaves the catch-up without a record: when its bound runs out the turn
// ends as a broken stream used to end it, and the owner hears the message may not have run.
func TestStreamBreakGivesUp(t *testing.T) {
	old := opencode.ResyncTimeout
	opencode.ResyncTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ResyncTimeout = old })
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
		t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	// The read is tried again while the bound runs.
	if n := f.messageCallCount(); n < 2 {
		t.Errorf("%d message list calls, want the retries", n)
	}
	// The prompt never ran: the queued one is cancelled, so it cannot run later with nobody recording it.
	if got := f.cancelledIDs(); !slices.Equal(got, []string{"msg_m1"}) {
		t.Errorf("cancelled %v, want the queued prompt", got)
	}
}

// A prompt the list does not hold yet is one the server still has queued: the turn keeps waiting, and the frames of
// its own delivery and its end complete it on the new stream.
func TestStreamBreakWaitsForThePrompt(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()
	waitFor(t, "the list read", func() bool { return f.messageCallCount() >= 1 })
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended while the prompt is only queued", n)
	}
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_m1"}))
	f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
		"assistantMessageID": "msg_a1", "ordinal": 0, "text": "hi"}))
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if texts := assistantTexts(t, evs); len(texts) != 1 || texts[0].Text != "hi" {
		t.Errorf("texts %+v", texts)
	}
}

// A prompt id the server already knew is answered without a run, so no delivered frame was ever going to come: the
// delivery timeout reads the message list, finds the turn there and completes it from the record, with no cancel.
func TestDeliveryTimeoutFromTheList(t *testing.T) {
	old := opencode.DeliverTimeout
	opencode.DeliverTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.DeliverTimeout = old })
	f := newFake(t)
	f.messageList = turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1")
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's sums %+v", te, wantUsage)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if n := count(evs, event.KindToolStarted); n != 2 {
		t.Errorf("%d tool.started, want the record's two calls", n)
	}
	if got := f.cancelledIDs(); len(got) != 0 {
		t.Errorf("cancelled %v, want none: the prompt ran", got)
	}
}

// A record without an end is a turn the server still executes: the catch-up takes its rows, the active list confirms
// the execution, and the turn stays open until the frames of its end arrive on the new stream.
func TestStreamBreakRecordWithoutEndKeepsRunning(t *testing.T) {
	old := opencode.ResyncTimeout
	opencode.ResyncTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ResyncTimeout = old })
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1"))
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	s.upTo("session.tool.success")
	f.closeStreams()

	waitFor(t, "the catch-up and the active list", func() bool {
		return f.activeCallCount() >= 1 && count(r.events(), event.KindAssistantText) == 1
	})
	// The frames of the turn's end arrive after the catch-up's bound has passed: a timer still armed at the break
	// would have ended the turn as one that ran unseen, and the frames would find no turn to complete.
	time.Sleep(2 * opencode.ResyncTimeout)
	s.upTo("session.execution.succeeded")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice on a turn that runs", adapterkit.NoticeNotRun)
	}
}

// A record without an end whose session executes nothing is a turn the server restarted over: its end entry never
// comes, so the catch-up closes it as one that ran unseen, with the sums the record holds.
func TestStreamBreakRecordWithoutEndServerRestarted(t *testing.T) {
	f := newFake(t)
	f.active = false
	frames := readFrames(t, toolTurn)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1"))
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	s.upTo("session.tool.success")
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited ||
		te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's sums %+v", te, wantUsage)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
		t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// The execution may end between the record read and the check that says nothing runs: the list is read once more, and
// an end that arrived meanwhile ends the turn from the record — never as one the catch-up could not recover.
func TestStreamBreakRecordEndsBetweenChecks(t *testing.T) {
	f := newFake(t)
	ended := turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1")
	running := withoutIdle(ended)
	f.messageListFor = func(n int) []map[string]any {
		if n == 0 {
			return running
		}
		return ended
	}
	f.active = false
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's end and sums %+v", te, wantUsage)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice, want none: the record holds the end", adapterkit.NoticeNotRun)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if n := f.activeCallCount(); n < 1 {
		t.Error("the active list was not asked")
	}
}

// An active list that fails once is no answer: the turn stays open in its catch-up, the check is repeated, and the
// frames of its end still complete it.
func TestStreamBreakActiveListRetried(t *testing.T) {
	f := newFake(t)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1"))
	f.activeStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()

	// The first check failed: the record is read again and the check repeated, and the turn stays open until then.
	waitFor(t, "the repeated check", func() bool { return f.activeCallCount() >= 2 })
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended, want the turn open while its execution may run", n)
	}
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice on a turn that runs", adapterkit.NoticeNotRun)
	}
}

// An active list that keeps failing leaves the turn to the catch-up's bound: it ends as one that could not be caught
// up, and the owner hears the message may not have run.
func TestStreamBreakActiveListUnanswered(t *testing.T) {
	old := opencode.ResyncTimeout
	opencode.ResyncTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ResyncTimeout = old })
	f := newFake(t)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1"))
	f.activeStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the turn live", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
		t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	// The turn ran: nothing of it waits in the server's queue.
	if got := f.cancelledIDs(); len(got) != 0 {
		t.Errorf("cancelled %v, want none", got)
	}
}

// A live turn whose prompt the list does not hold is either a walk that hit its page bound or a server that came back
// without it: the active list tells the two apart, and only a session that runs goes on waiting for its frames.
func TestStreamBreakLiveTurnPromptGone(t *testing.T) {
	start := func(t *testing.T, active bool) (*fakeServe, *rig) {
		t.Helper()
		f := newFake(t)
		f.active = active
		f.onPrompt = func(_ int, prompt string) {
			f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
			f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
				"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "probe")
		waitFor(t, "the turn live", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
		f.closeStreams()
		return f, r
	}

	t.Run("nothing runs", func(t *testing.T) {
		_, r := start(t, false)
		evs := r.waitKind(event.KindTurnEnded, 1)
		te := lastTurnEnded(t, evs)
		if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
			t.Errorf("turn.ended %+v", te)
		}
		if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
			t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
		}
		if n := count(evs, event.KindTurnEnded); n != 1 {
			t.Errorf("%d turn.ended, want one", n)
		}
	})

	t.Run("runs", func(t *testing.T) {
		f, r := start(t, true)
		waitFor(t, "the active check", func() bool { return f.activeCallCount() >= 1 })
		if n := count(r.events(), event.KindTurnEnded); n != 0 {
			t.Fatalf("%d turn.ended while the session runs", n)
		}
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
		evs := r.waitKind(event.KindTurnEnded, 1)
		if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
			t.Errorf("turn.ended %+v", te)
		}
		if n := count(evs, event.KindTurnEnded); n != 1 {
			t.Errorf("%d turn.ended, want one", n)
		}
	})
}

// A pending request of a subagent session is the owner's too after a break: a child's prompt nobody answers holds the
// parent's task tool open, so the catch-up asks the children's pending lists as well.
func TestStreamBreakShowsPendingSubagentPermission(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1"))
	f.pendingBySession = map[string][]map[string]any{child: {
		{"id": "per_child", "sessionID": child, "action": "shell", "resources": []string{"ls -la"},
			"save": []string{}, "source": map[string]any{"type": "tool", "messageID": "msg_c", "id": "call_child"}},
	}}
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		// A frame of this session after the create: processed in order, it says the child is known.
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the child known", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindPermissionRequested, 1)
	var asked event.PermissionRequested
	turnEvent(t, evs, event.KindPermissionRequested, &asked)
	if asked.RequestID != "per_child" || asked.Command != "ls -la" {
		t.Errorf("request %+v, want the child's prompt shown", asked)
	}
	if listed := f.pendingAskedSessions(); !slices.Contains(listed, child) {
		t.Errorf("pending lists asked for %v, want the child's too", listed)
	}
	if n := count(evs, event.KindPermissionRequested); n != 1 {
		t.Errorf("%d permission.requested, want the child's once", n)
	}
}

// A permission the agent asked for while the stream was down is shown once the catch-up is done, and the same request
// arriving again as its own frame is not shown a second time.
func TestStreamBreakShowsPendingPermission(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1"))
	asked := map[string]any{"id": "per_gap", "sessionID": "ses_" + sid, "action": "shell",
		"resources": []string{"make test"}, "save": []string{},
		"source": map[string]any{"type": "tool", "messageID": "msg_m1", "id": "call_gap"}}
	f.pendingPermissions = []map[string]any{asked}
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	s.upTo("session.tool.success")
	f.closeStreams()

	evs := r.waitKind(event.KindPermissionRequested, 1)
	var p event.PermissionRequested
	turnEvent(t, evs, event.KindPermissionRequested, &p)
	if p.RequestID != "per_gap" || p.Kind != event.PermissionKindCommand || p.Command != "make test" {
		t.Errorf("request %+v", p)
	}
	// The frame after the repeat is the mark that the repeat was handled: the request stays one.
	f.push(jsonFrame("permission.asked", asked))
	f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
		"assistantMessageID": "msg_after", "ordinal": 0, "text": "later"}))
	waitFor(t, "the frame after the repeat", func() bool {
		return count(r.events(), event.KindAssistantText) == 2
	})
	if n := count(r.events(), event.KindPermissionRequested); n != 1 {
		t.Errorf("%d permission.requested, want the pending one once", n)
	}
}

// A message list that fails once at the delivery timeout is read again: an unanswered call is no sign the prompt never
// ran, and the second read completes the turn from the record without cancelling anything.
func TestDeliveryTimeoutListRetried(t *testing.T) {
	old := opencode.DeliverTimeout
	opencode.DeliverTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.DeliverTimeout = old })
	f := newFake(t)
	f.messageList = turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1")
	f.messageStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's sums %+v", te, wantUsage)
	}
	if got := f.cancelledIDs(); len(got) != 0 {
		t.Errorf("cancelled %v, want none: the prompt ran", got)
	}
	if n := f.messageCallCount(); n < 2 {
		t.Errorf("%d message list calls, want the retry", n)
	}
}

// A list that stays unreadable is no answer either: after the third failure the prompt counts as one that never ran,
// so the turn does not sit on a wait that nothing ends.
func TestDeliveryTimeoutListUnreadable(t *testing.T) {
	old := opencode.DeliverTimeout
	opencode.DeliverTimeout = 60 * time.Millisecond
	t.Cleanup(func() { opencode.DeliverTimeout = old })
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")

	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeError ||
		te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("turn.ended %+v", te)
	}
	if got := f.cancelledIDs(); len(got) != 1 || got[0] != "msg_m1" {
		t.Errorf("cancelled %v, want the undelivered prompt", got)
	}
	// The three reads the bound allows, then the cancel.
	if n := f.messageCallCount(); n != 3 {
		t.Errorf("%d message list calls, want three", n)
	}
}

// A stop asked before the break is not lost to the catch-up: when the catch-up gives out, the turn ends interrupted.
func TestStreamBreakAfterInterruptGivesUp(t *testing.T) {
	old := opencode.ResyncTimeout
	opencode.ResyncTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ResyncTimeout = old })
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.interruptReplyFor = func(int) bool { return true }
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "hold")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop", func() bool { return f.interruptCount() >= 2 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeInterrupted || te.ErrorCode != "" {
		t.Errorf("turn.ended %+v", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice on a turn the owner stopped", adapterkit.NoticeNotRun)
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

// A stream that breaks after an interrupt was asked for ends the turn interrupted once the catch-up gives out, not as
// an error: the agent is stopping on its own, and the owner already decided how the turn ends.
func TestStreamBreakAfterInterrupt(t *testing.T) {
	old := opencode.ResyncTimeout
	opencode.ResyncTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ResyncTimeout = old })
	f := newFake(t)
	f.interruptReplyFor = func(n int) bool { return n >= 1 }
	// No list to catch up from: the give-up is what ends this turn.
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onInterrupt = func(n int) {
		if n == 1 {
			f.closeStreams()
		}
	}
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

// A stop asked for before the turn's prompt was delivered says nothing about an execution frame that arrives in the
// gap: that execution is an earlier one's, and this turn's stop is the cancel the grace sends.
func TestInterruptBeforeDeliveryIgnoresAnEarlierExecution(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(int, string) {}
	f.interruptReplyFor = func(n int) bool { return n >= 2 }
	r := newRig(t, opts{serve: f})
	r.send("m1", "hold")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first stop", func() bool { return f.interruptCount() >= 2 })
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	time.Sleep(150 * time.Millisecond)
	if n := f.interruptCount(); n != 2 {
		t.Fatalf("%d interrupts, want the pre-post one and the owner's alone", n)
	}
	// The turn's own prompt runs from here, and the stop asked for is asked again on it.
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_m1"}))
	waitFor(t, "the stop after delivery", func() bool { return f.interruptCount() >= 3 })
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid}))
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v", te)
	}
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

// ctx ending after a break gave up on a turn, with no turn open, still asks the server to stop: the lost turn's
// execution may run on.
func TestRunEndsInterruptsAfterBreak(t *testing.T) {
	old := opencode.ResyncTimeout
	opencode.ResyncTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ResyncTimeout = old })
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()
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

// A stream that breaks before the prompt was delivered, with no list to catch up from, still tells the owner the
// message may not have run.
func TestStreamBreakBeforeDelivery(t *testing.T) {
	old := opencode.ResyncTimeout
	opencode.ResyncTimeout = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ResyncTimeout = old })
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(int, string) { f.closeStreams() }
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
		t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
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
		old := opencode.ResyncTimeout
		opencode.ResyncTimeout = 100 * time.Millisecond
		t.Cleanup(func() { opencode.ResyncTimeout = old })
		f := newFake(t)
		// No list to catch up from: the catch-up gives out with the shell call still open.
		f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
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

const (
	requestTurn    = "../../../contract/fixtures/opencode/request-turn.sse"
	requestTurnSID = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5e"
	// requestInbox is the recorded prompt's inbox id, rewritten to the turn's per prompt.
	requestInbox = "msg_0193a1b2-0000-7000-8000-000000000001"
	// firstWrite is the tool call the recording's first permission prompt names.
	firstWrite = "call_00_xdkvEW0c3vMtEaEuqaY32971"
)

// script pushes the recorded frames from a cursor, up to and including the next frame of the type, rewritten to this
// rig's session id and the prompt the turn posted.
type script struct {
	t      *testing.T
	f      *fakeServe
	frames []fixtureFrame
	at     int
	inbox  string
	// session is the id the recording's frames carry; without one it is the request turn's.
	session string
}

func (s *script) upTo(typ string) {
	s.t.Helper()
	session := s.session
	if session == "" {
		session = requestTurnSID
	}
	for s.at < len(s.frames) {
		fr := s.frames[s.at]
		s.at++
		// By the recorded id, not the frame's own: a form frame keeps its session inside itself, so the envelope's
		// is empty.
		raw := strings.ReplaceAll(fr.raw, session, s.f.sid)
		if s.inbox != "" {
			raw = strings.ReplaceAll(raw, requestInbox, s.inbox)
		}
		s.f.push(raw)
		if fr.typ == typ {
			return
		}
	}
	s.t.Fatalf("the recording has no %s left", typ)
}

// turnEvent is the first event of the kind in the log, decoded into v.
func turnEvent(t *testing.T, evs []event.Event, kind event.EventKind, v any) {
	t.Helper()
	for _, e := range evs {
		if e.Kind != kind {
			continue
		}
		if err := json.Unmarshal(e.Data, v); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Fatalf("no %s in %v", kind, kinds(evs))
}

// The recorded turn end to end: the two writes ask at once, the owner allows the shown one "always", the server
// settles the waiting one with the same answer, and the question tool's form is answered with an option.
func TestRequestsRecordedTurn(t *testing.T) {
	f := newFake(t)
	hold := make(chan struct{}, 2)
	f.hold = hold
	// The script waits for each reply: closing done ends the wait when the test failed before sending one, or the
	// httptest server would wait for the handler forever.
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	frames := readFrames(t, requestTurn)
	f.onPrompt = func(_ int, prompt string) {
		s := &script{t: t, f: f, frames: frames, inbox: prompt}
		s.upTo("session.inbox.delivered")
		// Both writes ask at once: the recording's order, so the second waits behind the first.
		s.upTo("permission.asked")
		s.upTo("permission.asked")
		select {
		case <-hold:
		case <-done:
			return
		}
		// The server's answers: one for our own reply, one for the prompt that rule settled.
		s.upTo("permission.replied")
		s.upTo("permission.replied")
		s.upTo("form.created")
		select {
		case <-hold:
		case <-done:
			return
		}
		s.upTo("session.execution.succeeded")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindPermissionRequested, 1)
	var asked event.PermissionRequested
	turnEvent(t, evs, event.KindPermissionRequested, &asked)
	if asked.Tool != "write" || asked.Path != "todo.md" || asked.Kind != event.PermissionKindWrite {
		t.Errorf("request %+v, want the write of todo.md", asked)
	}
	if _, err := r.h.Command(command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: asked.RequestID, Decision: event.ReplyDecisionAllowAlways})); err != nil {
		t.Fatal(err)
	}
	evs = r.waitKind(event.KindQuestionAsked, 1)
	var question event.QuestionAsked
	turnEvent(t, evs, event.KindQuestionAsked, &question)
	if _, err := r.h.Command(command(t, "q1", event.CmdQuestionReply, event.QuestionReply{
		RequestID: question.RequestID,
		Answers:   []event.Answer{{QuestionID: "q0", OptionIds: []string{"PASSIVE"}}}})); err != nil {
		t.Fatal(err)
	}
	evs = r.waitKind(event.KindTurnEnded, 1)
	// The second write's prompt was waiting when the owner's "always" arrived, and the server's own answered frame
	// for it comes before any other frame of the turn: it is dropped there, so the owner never sees it and nothing
	// of it reaches the log.
	if n := count(evs, event.KindPermissionRequested); n != 1 {
		t.Errorf("%d permission.requested, want only the shown one", n)
	}
	for _, e := range evs {
		if e.Kind != event.KindPermissionResolved {
			continue
		}
		var pr event.PermissionResolved
		_ = json.Unmarshal(e.Data, &pr)
		if pr.Decision == event.PermissionDecisionExpired {
			t.Errorf("permission.resolved %+v, want no expiration", pr)
		}
	}
	var resolved event.PermissionResolved
	turnEvent(t, evs, event.KindPermissionResolved, &resolved)
	if resolved.RequestID != asked.RequestID || resolved.Decision != event.PermissionDecisionAllowAlways {
		t.Errorf("permission.resolved %+v, want allow_always for the shown request", resolved)
	}
	var answer event.QuestionResolved
	turnEvent(t, evs, event.KindQuestionResolved, &answer)
	if answer.RequestID != question.RequestID || answer.Outcome != event.QuestionOutcomeAnswered {
		t.Errorf("question.resolved %+v, want the form answered", answer)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if decided, _ := f.permissionReplies(); !slices.Equal(decided, []string{"always"}) {
		t.Errorf("decisions %v, want one always", decided)
	}
	if got := f.formAnswers(); len(got) != 1 || !reflect.DeepEqual(got[0], map[string]any{"q0": "PASSIVE"}) {
		t.Errorf("answers %+v, want q0=PASSIVE", got)
	}
}

// A deny reaches the server with the owner's note, and the tool the prompt held finishes denied.
func TestRequestsDeny(t *testing.T) {
	f := newFake(t)
	hold := make(chan struct{}, 1)
	f.hold = hold
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	frames := readFrames(t, requestTurn)
	f.onPrompt = func(_ int, prompt string) {
		s := &script{t: t, f: f, frames: frames, inbox: prompt}
		s.upTo("session.inbox.delivered")
		s.upTo("permission.asked")
		select {
		case <-hold:
		case <-done:
			return
		}
		f.push(jsonFrame("session.tool.failed", map[string]any{"sessionID": f.sid, "id": firstWrite,
			"error": map[string]any{"type": "permission.rejected", "message": "the user rejected this call"}}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindPermissionRequested, 1)
	var asked event.PermissionRequested
	turnEvent(t, evs, event.KindPermissionRequested, &asked)
	if _, err := r.h.Command(command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: asked.RequestID, Decision: event.ReplyDecisionDeny, Message: "not this file"})); err != nil {
		t.Fatal(err)
	}
	evs = r.waitKind(event.KindTurnEnded, 1)
	var finished []event.ToolFinished
	for _, e := range evs {
		if e.Kind != event.KindToolFinished {
			continue
		}
		var tf event.ToolFinished
		_ = json.Unmarshal(e.Data, &tf)
		finished = append(finished, tf)
	}
	denied := false
	for _, tf := range finished {
		if tf.ToolID == firstWrite && tf.Status == event.ToolStatusDenied {
			denied = true
		}
	}
	if !denied {
		t.Errorf("tool.finished %+v, want %s denied", finished, firstWrite)
	}
	if decided, messages := f.permissionReplies(); !slices.Equal(decided, []string{"reject"}) ||
		!slices.Equal(messages, []string{"not this file"}) {
		t.Errorf("decisions %v messages %v, want the note with the rejection", decided, messages)
	}
}

// A prompt that arrives with no turn running is refused on the server instead of shown: nothing could show it, and
// the agent would wait for an answer nobody can give.
func TestRequestsOutsideTurnRefused(t *testing.T) {
	f := newFake(t)
	r := newRig(t, opts{serve: f})
	waitFor(t, "the open stream", func() bool { return f.streamCount() >= 1 })
	f.push(jsonFrame("permission.asked", map[string]any{"id": "per_1", "sessionID": f.sid, "action": "shell",
		"resources": []string{"uname"}, "save": []string{"*"},
		"source": map[string]any{"type": "tool", "messageID": "msg_1", "id": "call_9"}}))
	f.push(jsonFrame("form.created", map[string]any{"form": map[string]any{"id": "frm_1", "sessionID": f.sid,
		"title": "Questions", "metadata": map[string]any{"kind": "question"},
		"fields": []map[string]any{{"key": "q0", "title": "Mode", "type": "string"}}}}))
	waitFor(t, "the refusals", func() bool {
		d, _ := f.permissionReplies()
		return len(d) == 1 && len(f.withdrawals()) == 1
	})
	if decided, _ := f.permissionReplies(); decided[0] != "reject" {
		t.Errorf("decision %q, want a rejection", decided[0])
	}
	if got := f.withdrawals(); !slices.Equal(got, []string{"frm_1"}) {
		t.Errorf("withdrawals %v, want the form taken away", got)
	}
	evs := r.events()
	if n := count(evs, event.KindPermissionRequested); n != 0 {
		t.Errorf("%d permission.requested, want none outside a turn", n)
	}
	if n := count(evs, event.KindQuestionAsked); n != 0 {
		t.Errorf("%d question.asked, want none outside a turn", n)
	}
}

// An interrupt with a request shown ends the turn; the host expires the request itself, so a reply that arrives
// afterwards names a prompt this code no longer holds and never reaches the server.
func TestInterruptWithRequestShown(t *testing.T) {
	f := newFake(t)
	hold := make(chan struct{}, 1)
	f.hold = hold
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	frames := readFrames(t, requestTurn)
	f.onPrompt = func(_ int, prompt string) {
		s := &script{t: t, f: f, frames: frames, inbox: prompt}
		s.upTo("session.inbox.delivered")
		s.upTo("permission.asked")
		select {
		case <-hold:
		case <-done:
		}
	}
	f.onInterrupt = func(int) {
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindPermissionRequested, 1)
	var asked event.PermissionRequested
	turnEvent(t, evs, event.KindPermissionRequested, &asked)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	evs = r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want interrupted", te)
	}
	// The host refuses a reply for a request it no longer holds; either way the server hears nothing.
	_, _ = r.h.Command(command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: asked.RequestID, Decision: event.ReplyDecisionAllowOnce}))
	if decided, _ := f.permissionReplies(); len(decided) != 0 {
		t.Errorf("decisions %v, want none after the turn ended", decided)
	}
}

// A session created with this one as its parentID is a subagent's: its prompt reaches this session's owner, and the
// answer goes to the session the prompt came from.
func TestSubagentRequestAnswered(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(jsonFrame("permission.asked", map[string]any{"id": "per_child", "sessionID": child,
			"action": "shell", "resources": []string{"ls -la"}, "save": []string{"*"},
			"source": map[string]any{"type": "tool", "messageID": "msg_c", "id": "call_child"}}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindPermissionRequested, 1)
	var asked event.PermissionRequested
	turnEvent(t, evs, event.KindPermissionRequested, &asked)
	// The turn holds no call of the child's, so the request names the action.
	if asked.RequestID != "per_child" || asked.Tool != "shell" || asked.Command != "ls -la" {
		t.Errorf("request %+v, want the child's prompt shown", asked)
	}
	if _, err := r.h.Command(command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: asked.RequestID, Decision: event.ReplyDecisionAllowOnce})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the child's reply", func() bool { return len(f.permissionPaths()) == 1 })
	if got, want := f.permissionPaths()[0], "/api/session/"+child+"/permission/per_child/reply"; got != want {
		t.Errorf("path %q, want %q", got, want)
	}
}

// A subagent's prompts wait one behind the other like this session's: the frames that follow its reply carry the
// subagent's id, so they are what ends the wait and shows the prompt it asked next.
func TestSubagentSecondRequestShown(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		// Both prompts ask at once: one is shown, the other waits behind it.
		for _, id := range []string{"per_child1", "per_child2"} {
			f.push(jsonFrame("permission.asked", map[string]any{"id": id, "sessionID": child,
				"action": "shell", "resources": []string{"ls -la"}, "save": []string{"*"},
				"source": map[string]any{"type": "tool", "messageID": "msg_c", "id": "call_" + id}}))
		}
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindPermissionRequested, 1)
	var first event.PermissionRequested
	turnEvent(t, evs, event.KindPermissionRequested, &first)
	if first.RequestID != "per_child1" {
		t.Fatalf("first request %+v, want the child's first prompt", first)
	}
	if _, err := r.h.Command(command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: first.RequestID, Decision: event.ReplyDecisionAllowOnce})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the child's reply", func() bool { return len(f.permissionPaths()) == 1 })
	// A frame of the child's own follows the reply: the server answered before it, so the prompt the reply left
	// waiting is shown there.
	f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": child, "id": "call_child",
		"input": map[string]any{"command": "ls -la"}}))
	evs = r.waitKind(event.KindPermissionRequested, 2)
	var ids []string
	for _, e := range evs {
		if e.Kind != event.KindPermissionRequested {
			continue
		}
		var p event.PermissionRequested
		_ = json.Unmarshal(e.Data, &p)
		ids = append(ids, p.RequestID)
	}
	if !slices.Equal(ids, []string{"per_child1", "per_child2"}) {
		t.Errorf("requests %v, want the child's two prompts one after the other", ids)
	}
}

const (
	subagentTurnFixture    = "../../../contract/fixtures/opencode/subagent-turn.sse"
	subagentStoppedFixture = "../../../contract/fixtures/opencode/subagent-stopped.sse"
	// subagentTurnMessages is the same turn as the message list serves it: the parent's two executions and the report
	// the server queued in between, newest first.
	subagentTurnMessages = "../../../contract/fixtures/opencode/subagent-turn.messages.json"
	// The recorded streams' two sessions and the owner's prompt, as the recordings carry them: the first pair is the
	// turn that runs to its answer, the second the one the owner stopped while the child worked.
	subagentTurnParent    = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a67"
	subagentTurnChild     = "ses_dd723b71cffeDHJgULobDSOa0p"
	subagentTurnInbox     = "msg_0193a1b2-0000-7000-8000-000000000024"
	subagentStoppedParent = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a68"
	subagentStoppedChild  = "ses_dd721d97effeZhn4tvLI8TYXJl"
	subagentStoppedInbox  = "msg_0193a1b2-0000-7000-8000-000000000025"
	// subagentFollowUp is the answer only the parent's second execution gives: the text the owner reads last.
	subagentFollowUp = "The subagent found that `words.txt` contains 3 words"
)

// readSubagentList reads the recorded subagent turn's message list, newest first, with the owner's prompt under the id
// the rig posted it under: that is the entry the record starts at.
func readSubagentList(t *testing.T, prompt string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(subagentTurnMessages))
	if err != nil {
		t.Fatal(err)
	}
	var page struct {
		Data []map[string]any `json:"data"`
	}
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatal(err)
	}
	for _, m := range page.Data {
		if m["type"] == "user" {
			m["id"] = prompt
		}
	}
	return page.Data
}

// firstExecution cuts the recorded list at the parent's first execution's end: the record as it stands while the child
// works, with no report in it yet.
func firstExecution(list []map[string]any) []map[string]any {
	at := len(list)
	for i := len(list) - 1; i >= 0; i-- {
		if list[i]["type"] == "idle" {
			at = i
			break
		}
	}
	return list[at:]
}

// laterTurn puts a turn after the recorded one in a list the fake serves, newest first: its end, a step with sums of
// its own and its prompt. A record read past the recorded turn's end finds them.
func laterTurn(list []map[string]any) []map[string]any {
	return append([]map[string]any{
		{"id": "msg_later_end", "type": "idle", "outcome": "failed"},
		{"id": "msg_later_step", "type": "assistant", "time": map[string]any{"created": 30, "completed": 40},
			"model": map[string]any{"id": "deepseek-flash", "providerID": "deepseek"},
			"tokens": map[string]any{"input": 999, "output": 99, "reasoning": 0,
				"cache": map[string]any{"read": 0, "write": 0}},
			"cost": 1.5,
			"content": []any{map[string]any{"type": "text", "text": "the later turn's answer",
				"time": map[string]any{"created": 30, "completed": 40}}}},
		{"id": "msg_later_prompt", "type": "user", "text": "later"},
	}, list...)
}

// subagentReport is the synthetic inbox item the server queues when a child's execution ended.
func subagentReport(sid, inbox, child string) string {
	return jsonFrame("session.inbox.enqueued", map[string]any{
		"inboxID": inbox, "sessionID": sid, "delivery": "steer",
		"item": map[string]any{"type": "synthetic", "delivery": "steer", "payload": map[string]any{
			"text": "<background-result kind=\"subagent\" sessionID=\"" + child + "\">done</background-result>",
			"metadata": map[string]any{"source": "subagent", "childID": child, "agent": "General",
				"state": "completed"},
		}},
	})
}

// subagentLaunch is the parent's tool result for a call that returned while the child works on in the background: it
// names the child as still running, and that is what makes the child's end owe a report. A call that waits for its
// subagent names it not running (status "completed"), and its child owes nothing once its execution is over.
func subagentLaunch(sid, child, status string) string {
	return jsonFrame("session.tool.success", map[string]any{"sessionID": sid, "assistantMessageID": "msg_a",
		"id": "call_sub", "content": []any{map[string]any{"type": "text", "text": "the subagent " + child}},
		"metadata": map[string]any{"sessionID": child, "status": status}})
}

// openSubagentTurn pushes what a turn that starts a subagent begins with: the delivery of the prompt, the child the
// tool created under it and the tool's own result naming the child as still running — the launch was in the background.
// parentEnd, when set, is the frame type the parent's own execution ends as, sent while the child still works.
func openSubagentTurn(f *fakeServe, prompt, child, parentEnd string) {
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
	f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
	f.push(subagentLaunch(f.sid, child, "running"))
	if parentEnd != "" {
		f.push(jsonFrame(parentEnd, map[string]any{"sessionID": f.sid}))
	}
}

// fixtureStepCost is the sum of every cost the recorded stream's steps reported, the parent's and the child's alike.
func fixtureStepCost(t *testing.T, frames []fixtureFrame) float64 {
	t.Helper()
	var sum float64
	for _, fr := range frames {
		var probe struct {
			Type string `json:"type"`
			Data struct {
				Cost *float64 `json:"cost"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(fr.raw), &probe) != nil || probe.Type != "session.step.ended" ||
			probe.Data.Cost == nil {
			continue
		}
		sum += *probe.Data.Cost
	}
	return sum
}

// lastIndex is the position of the last event of the kind in the log, -1 without one.
func lastIndex(evs []event.Event, kind event.EventKind) int {
	at := -1
	for i, e := range evs {
		if e.Kind == kind {
			at = i
		}
	}
	return at
}

// The recorded subagent turn through a real host: the parent's first execution ends while the child works, the server
// queues the child's report and starts the parent again, and only that follow-up's answer ends the turn.
func TestSubagentTurn(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, subagentTurnFixture)
	f.onPrompt = func(_ int, prompt string) {
		f.playRange(frames, 0, len(frames), subagentTurnParent, subagentTurnInbox, prompt)
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the follow-up's completed", te)
	}
	texts := assistantTexts(t, evs)
	if len(texts) == 0 || !strings.HasPrefix(texts[len(texts)-1].Text, subagentFollowUp) {
		t.Fatalf("texts %+v, want the follow-up's answer last", texts)
	}
	endAt, textAt := lastIndex(evs, event.KindTurnEnded), lastIndex(evs, event.KindAssistantText)
	if endAt < textAt {
		t.Errorf("turn.ended at %d, before the follow-up's text at %d", endAt, textAt)
	}
	// The child's steps are the turn's, so its cost adds to the parent's.
	want := fixtureStepCost(t, frames)
	if te.CostUSD == nil || math.Abs(*te.CostUSD-want) > 1e-12 {
		t.Errorf("cost %v, want the fixture's steps summing to %v", te.CostUSD, want)
	}
	var row *event.ToolStarted
	for _, e := range evs {
		if e.Kind != event.KindToolStarted {
			continue
		}
		var ts event.ToolStarted
		_ = json.Unmarshal(e.Data, &ts)
		if ts.Name == "subagent" {
			row = &ts
		}
	}
	if row == nil || row.Kind != event.ToolKindSubagent {
		t.Errorf("tool row %+v, want the subagent call as kind %s", row, event.ToolKindSubagent)
	}
	// Neither the synthetic item nor its text reaches the log: it repeats the child's whole answer.
	if n := count(evs, event.KindProviderPassthrough); n != 0 {
		t.Errorf("%d passthrough frames in the log", n)
	}
	logged, err := os.ReadFile(filepath.Clean(r.logPath))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(logged), "Word count: 3") {
		t.Error("the synthetic report's text travelled as a frame")
	}
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one for the whole turn", n)
	}
}

// The recorded stop: the owner stops the turn while the child works, so the child is interrupted with the session, and
// the follow-up the server starts for the cancelled child's report is interrupted at once. The turn ends once, as
// interrupted.
func TestSubagentTurnStopped(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, subagentStoppedFixture)
	// The recording carries the server's answer to a stop as its own frames: the test cuts it where the child's shell
	// started, which is where the owner stopped it, and plays the rest once it asked.
	cut := 0
	for i, fr := range frames {
		if fr.typ == "shell.created" {
			cut = i + 1
			break
		}
	}
	if cut == 0 {
		t.Fatal("the recording has no shell.created")
	}
	f.onPrompt = func(_ int, prompt string) {
		f.playRange(frames, 0, cut, subagentStoppedParent, subagentStoppedInbox, prompt)
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) >= 1 })
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop of the session and of the child", func() bool {
		got := f.interruptedSessions()
		return slices.Contains(got, f.sid) && slices.Contains(got, subagentStoppedChild)
	})
	f.playRange(frames, cut, len(frames), subagentStoppedParent, subagentStoppedInbox, "msg_m1")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want interrupted", te)
	}
	// The session's own stop before the post, the owner's, and the one on the follow-up; the child's once.
	var sessionStops, childStops int
	for _, id := range f.interruptedSessions() {
		switch id {
		case f.sid:
			sessionStops++
		case subagentStoppedChild:
			childStops++
		}
	}
	if sessionStops != 3 || childStops != 1 {
		t.Errorf("interrupts %v, want three for the session and one for the child", f.interruptedSessions())
	}
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one for the whole turn", n)
	}
}

// Two children that end at different times: the first report is answered while the second still works, and the turn
// ends only with the second's.
func TestSubagentTwoChildren(t *testing.T) {
	const (
		first, second = "ses_child_a", "ses_child_b"
		firstInbox    = "msg_report_a"
		secondInbox   = "msg_report_b"
	)
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, first, "")
		f.push(jsonFrame("session.created", map[string]any{"sessionID": second, "parentID": f.sid}))
		f.push(subagentLaunch(f.sid, second, "running"))
		// The parent's own execution ends with both children working.
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": first}))
		f.push(subagentReport(f.sid, firstInbox, first))
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": firstInbox}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": second}))
		f.push(subagentReport(f.sid, secondInbox, second))
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": secondInbox}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want completed", te)
	}
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one after the last report", n)
	}
}

// A parent execution that fails while a child works leaves the turn open: the failure's notice is shown, and the
// follow-up's completed end is the turn's.
func TestSubagentParentFails(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(jsonFrame("session.execution.failed", map[string]any{"sessionID": f.sid,
			"error": map[string]any{"type": "provider", "message": "upstream is down"}}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
		f.push(subagentReport(f.sid, "msg_report", child))
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_report"}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the follow-up's completed", te)
	}
	if n := count(evs, event.KindNotice); n != 2 {
		t.Errorf("%d notices, want the session's own and the failure's: %+v", n, notices(t, evs))
	}
	if n := findNotice(t, evs, "provider_error"); n == nil || n.Params["message"] != "upstream is down" {
		t.Errorf("notices %+v, want the failed execution's", notices(t, evs))
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want the one the follow-up gave", n)
	}
}

// A child that ended and whose report never comes does not hold the turn for good: once the grace ran out the turn
// ends with the outcome its own execution ended as.
func TestSubagentReportNeverComes(t *testing.T) {
	old := opencode.ReportGrace
	opencode.ReportGrace = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ReportGrace = old })
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, child, "session.execution.interrupted")
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want the execution's own outcome", te)
	}
	if journal := r.journal.String(); !strings.Contains(journal, child) {
		t.Errorf("the journal does not name the child whose report was given up:\n%s", journal)
	}
}

// A child's permission prompt that arrives after the parent's own execution ended is still the owner's to answer: the
// turn is open for it.
func TestSubagentRequestAfterTheEnd(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, child, "session.execution.succeeded")
		f.push(jsonFrame("permission.asked", map[string]any{"id": "per_child", "sessionID": child,
			"action": "shell", "resources": []string{"ls -la"}, "save": []string{"*"},
			"source": map[string]any{"type": "tool", "messageID": "msg_c", "id": "call_child"}}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindPermissionRequested, 1)
	var asked event.PermissionRequested
	turnEvent(t, evs, event.KindPermissionRequested, &asked)
	if asked.RequestID != "per_child" || asked.Command != "ls -la" {
		t.Errorf("request %+v, want the child's prompt shown", asked)
	}
	if n := count(evs, event.KindTurnEnded); n != 0 {
		t.Fatalf("the turn ended with the child's prompt still to answer: %v", kinds(evs))
	}
	if _, err := r.h.Command(command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: asked.RequestID, Decision: event.ReplyDecisionAllowOnce})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the child's reply", func() bool { return len(f.permissionPaths()) == 1 })
	if got, want := f.permissionPaths()[0], "/api/session/"+child+"/permission/per_child/reply"; got != want {
		t.Errorf("path %q, want %q", got, want)
	}
}

// A host that goes away stops the child of the open turn too: it runs under a session of its own.
func TestSubagentStopInterruptsTheChild(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, child, "")
		// A frame of this session after the create: processed in order, it says the child is known.
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the child known", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	r.stop()
	if got := f.interruptedSessions(); !slices.Contains(got, child) {
		t.Errorf("interrupts %v, want the working child too", got)
	}
}

// A break after the parent's first execution ended, while its child still works: the record's end is no end of the
// turn, since the child runs on and the parent runs again for its report. The turn stays open after the catch-up, and
// the follow-up's frames on the next stream end it once.
func TestStreamBreakSubagentKeepsWorking(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, subagentTurnFixture)
	f.messageList = firstExecution(readSubagentList(t, "msg_m1"))
	f.active = false
	f.running = map[string]bool{subagentTurnChild: true}
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: subagentTurnParent}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	// The break: the parent's own execution has ended, and the child's work is all that is left of the turn.
	s.upTo("session.execution.succeeded")
	f.closeStreams()

	// The catch-up reads the record and asks the active list about the session and about the child.
	waitFor(t, "the catch-up's two checks", func() bool {
		return f.messageCallCount() >= 1 && f.activeCallCount() >= 2
	})
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended while the child works, want the turn open", n)
	}
	// The child's end, its report and the parent's follow-up all happen on the new stream.
	f.playRange(frames, s.at, len(frames), subagentTurnParent, subagentTurnInbox, "msg_m1")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the follow-up's completed", te)
	}
	texts := assistantTexts(t, evs)
	if len(texts) == 0 || !strings.HasPrefix(texts[len(texts)-1].Text, subagentFollowUp) {
		t.Fatalf("texts %+v, want the follow-up's answer last", texts)
	}
	// The child's steps are the turn's, counted once: the stream counted them, and the record did not add them again.
	want := fixtureStepCost(t, frames)
	if te := lastTurnEnded(t, evs); te.CostUSD == nil || math.Abs(*te.CostUSD-want) > 1e-12 {
		t.Errorf("cost %v, want the recording's steps summing to %v", te.CostUSD, want)
	}
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one for the whole turn", n)
	}
}

// A break before the parent's first step, with the whole rest of the turn in the gap: the record holds both executions,
// so the turn ends from it once, with the follow-up's answer and the sums over everything the parent ran.
func TestStreamBreakSubagentTurnFromTheRecord(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, subagentTurnFixture)
	f.messageList = readSubagentList(t, "msg_m1")
	f.active = false
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: subagentTurnParent}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	// The break before the prompt's delivery frame: nothing of the turn's rows ever reached the log.
	s.upTo("session.execution.started")
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5412, OutputTokens: 561, CacheReadTokens: 52480}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's sums over both executions %+v", te, wantUsage)
	}
	if te.CostUSD == nil || math.Abs(*te.CostUSD-0.00130584) > 1e-12 {
		t.Errorf("cost %v, want both executions' 0.00130584", te.CostUSD)
	}
	texts := assistantTexts(t, evs)
	if len(texts) != 2 || !strings.HasPrefix(texts[1].Text, subagentFollowUp) {
		t.Fatalf("texts %+v, want one block per execution, the follow-up's last", texts)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice, want none: the record held the whole turn", adapterkit.NoticeNotRun)
	}
	// The launch is a row of its own: the record's subagent call, with the type it asked for.
	var launch *event.ToolStarted
	for _, e := range evs {
		if e.Kind != event.KindToolStarted {
			continue
		}
		var ts event.ToolStarted
		_ = json.Unmarshal(e.Data, &ts)
		if ts.Kind == event.ToolKindSubagent {
			launch = &ts
		}
	}
	if launch == nil || !launch.Background || launch.AgentType != "general" {
		t.Errorf("the launch's row %+v, want the background subagent call", launch)
	}
}

// A subagent turn's record may hold a later turn's entries behind its own: they are not the turn's, so neither their
// rows nor their sums reach it, and it ends with its own outcome.
func TestStreamBreakSubagentTurnRecordCutAtTheNextTurn(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, subagentTurnFixture)
	f.messageList = laterTurn(readSubagentList(t, "msg_m1"))
	f.active = false
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: subagentTurnParent}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	s.upTo("session.execution.started")
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5412, OutputTokens: 561, CacheReadTokens: 52480}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's own sums %+v", te, wantUsage)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	// The later turn's answer and its failed end are not this turn's.
	for _, text := range assistantTexts(t, evs) {
		if strings.Contains(text.Text, "the later turn's answer") {
			t.Errorf("text %q, want nothing of the turn that follows", text.Text)
		}
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice, want none: the record held the whole turn", adapterkit.NoticeNotRun)
	}
}

// A child that neither runs nor reported when the stream comes back never will: the report wait gives it up after its
// grace, and the turn ends with the end the record holds.
func TestStreamBreakSubagentReportGivenUp(t *testing.T) {
	old := opencode.ReportGrace
	opencode.ReportGrace = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ReportGrace = old })
	f := newFake(t)
	f.messageList = firstExecution(readSubagentList(t, "msg_m1"))
	f.active = false
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the record's end", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if journal := r.journal.String(); !strings.Contains(journal, subagentTurnChild) {
		t.Errorf("the journal does not name the child whose report was given up:\n%s", journal)
	}
}

// A child that ends gets a grace of its own: the report wait belongs to the reports the turn is still owed, not to the
// turn, so a second child that ends just before the first one's deadline is not given up with it.
func TestSubagentReportGracePerChild(t *testing.T) {
	const grace = 150 * time.Millisecond
	old := opencode.ReportGrace
	opencode.ReportGrace = grace
	t.Cleanup(func() { opencode.ReportGrace = old })
	const (
		first, second = "ses_child_a", "ses_child_b"
		firstInbox    = "msg_report_a"
	)
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": first, "parentID": f.sid}))
		f.push(subagentLaunch(f.sid, first, "running"))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": second, "parentID": f.sid}))
		f.push(subagentLaunch(f.sid, second, "running"))
		// The parent's own execution ends with both children working, so the turn outlives it.
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid}))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	// The first child ends and reports at once: its report is answered by the parent's next execution, which ends
	// while the second child still works.
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": first}))
	f.push(subagentReport(f.sid, firstInbox, first))
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": firstInbox}))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))

	// The second one ends just before the first one's deadline would have run out.
	time.Sleep(grace * 3 / 4)
	ended := time.Now()
	f.push(jsonFrame("session.execution.failed", map[string]any{"sessionID": second}))

	evs := r.waitKind(event.KindTurnEnded, 1)
	// The wait that ran out is the second child's own grace: the first one's deadline gave nothing up.
	if got := time.Since(ended); got < grace/2 {
		t.Errorf("the turn ended %v after the second child's end, want its own grace of %v", got, grace)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the follow-up's completed", te)
	}
	time.Sleep(grace)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A turn the owner stopped ends as interrupted when the report wait gives up on a child, not with the outcome the
// execution the report was owed for ended as: the stop is what the turn ends as.
func TestSubagentReportGivenUpAfterStop(t *testing.T) {
	old := opencode.ReportGrace
	opencode.ReportGrace = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ReportGrace = old })
	const child = "ses_child"
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, child, "session.execution.succeeded")
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	// The child ends without queueing the report the stop promised: the wait runs out with the turn stopped.
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want the stop's interrupted", te)
	}
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// The report wait gives nothing up while the stream is down: the record the reconnect reads may already hold the
// report and the follow-up that answered it, so the catch-up ends the turn from it.
func TestSubagentReportWaitWhileTheStreamIsDown(t *testing.T) {
	old := opencode.ReportGrace
	opencode.ReportGrace = 150 * time.Millisecond
	t.Cleanup(func() { opencode.ReportGrace = old })
	f := newFake(t)
	// The record holds the whole turn — the child's report and the follow-up's answer — and nothing executes any more.
	f.messageList = readSubagentList(t, "msg_m1")
	f.active = false
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, subagentTurnChild, "session.execution.succeeded")
		// The child's end, whose report never reaches this stream, and then the break.
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": subagentTurnChild}))
		f.closeStreams()
	}
	r := newRig(t, opts{serve: f, reconnect: 200 * time.Millisecond})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })

	// The wait ran out on a stream that is still down: the turn stays open, and the record decides once it is read.
	time.Sleep(150 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended while the stream was down, want the turn open", n)
	}
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the record's completed", te)
	}
	texts := assistantTexts(t, evs)
	if len(texts) == 0 || !strings.HasPrefix(texts[len(texts)-1].Text, subagentFollowUp) {
		t.Fatalf("texts %+v, want the follow-up's answer last", texts)
	}
	time.Sleep(100 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one: the record ends the turn once", n)
	}
}

// A stop reaches every session the turn owns that works, the grandchildren too: they run under sessions of their own.
func TestSubagentStopInterruptsTheGrandchild(t *testing.T) {
	const (
		child      = "ses_child"
		grandchild = "ses_grandchild"
	)
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": grandchild, "parentID": child}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": grandchild}))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the child and the grandchild working", func() bool {
		return count(r.events(), event.KindAssistantText) == 1
	})

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop of the session, the child and the grandchild", func() bool {
		got := f.interruptedSessions()
		return slices.Contains(got, f.sid) && slices.Contains(got, child) && slices.Contains(got, grandchild)
	})
}

// The grace that ends an unconfirmed stop stops what still works of the turn too: a child the first stop did not reach
// would work on with nobody recording it.
func TestSubagentGraceInterruptsTheChild(t *testing.T) {
	old := opencode.InterruptGrace
	opencode.InterruptGrace = 150 * time.Millisecond
	t.Cleanup(func() { opencode.InterruptGrace = old })
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop of the session", func() bool { return f.interruptCount() >= 2 })
	// The stopped execution leaves a child behind, which the stop that ran before it never named.
	f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))

	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want the stop's interrupted", te)
	}
	if got := f.interruptedSessions(); !slices.Contains(got, child) {
		t.Errorf("interrupts %v, want the child the grace reached too", got)
	}
}

// A stop ends the waiting for the reports too: a child the stop cancelled queues its report all the same, and the
// follow-up the server starts for it is interrupted before that item is ever delivered. The report is the one that
// execution was started for, so its end drops it and ends the turn — not the interrupt grace, and not a wait for a
// report nobody will answer.
func TestSubagentStopDropsTheQueuedReport(t *testing.T) {
	old := opencode.InterruptGrace
	opencode.InterruptGrace = 100 * time.Millisecond
	t.Cleanup(func() { opencode.InterruptGrace = old })
	const (
		child = "ses_child"
		inbox = "msg_report"
	)
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(subagentLaunch(f.sid, child, "running"))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the child working", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop of the session and of the child", func() bool {
		got := f.interruptedSessions()
		return slices.Contains(got, f.sid) && slices.Contains(got, child)
	})
	// The stopped child's cancelled run still queues its report, and the server starts the parent again for it.
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": child}))
	f.push(subagentReport(f.sid, inbox, child))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	waitFor(t, "the stop of the follow-up", func() bool { return f.interruptCount() >= 4 })
	// The follow-up's answer arrives with no delivery of the item it was started for in between.
	ended := time.Now()
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid}))

	evs := r.waitKind(event.KindTurnEnded, 1)
	if got := time.Since(ended); got > opencode.InterruptGrace/2 {
		t.Errorf("the turn ended %v after the follow-up's end, want its end there rather than the grace of %v",
			got, opencode.InterruptGrace)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want the stop's interrupted", te)
	}
	time.Sleep(100 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A turn that started no subagent takes the decisions it always took after a break: the record's end is the turn's,
// also when the active list still names the session as one that executes.
func TestStreamBreakWithoutSubagentsEndsWithTheRecord(t *testing.T) {

	f := newFake(t)
	f.messageList = turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1")
	f.active = true
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's sums %+v", te, wantUsage)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice, want none: the record held the turn's end", adapterkit.NoticeNotRun)
	}
}

// A plain turn takes the record's end before the active list is asked: a list that fails must not keep a finished turn
// without subagents in its catch-up until that ends as one whose message may not have run.
func TestStreamBreakWithoutSubagentsListFails(t *testing.T) {
	f := newFake(t)
	f.messageList = turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1")
	f.activeStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's sums %+v", te, wantUsage)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice, want none: the record held the turn's end", adapterkit.NoticeNotRun)
	}
	if n := f.activeCallCount(); n != 0 {
		t.Errorf("the active list was asked %d times, want the record's end decided before it", n)
	}
}

// A plain turn's record may hold a later turn's entries behind its own end: only this turn's rows come, its usage
// only, and it ends with its own outcome — the turn that follows is read once its own prompt is where the catch-up
// starts.
func TestStreamBreakPlainTurnRecordCutAtTheNextTurn(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	list := withPrompt(readMessageList(t), "msg_m1")
	// The later turn's step reports sums of its own: a record read past this turn's end would add them.
	for _, m := range list {
		if m["id"] != "msg_227808c66001SLX3Rx2j57Y3yf" {
			continue
		}
		m["tokens"] = map[string]any{"input": 999, "output": 99, "reasoning": 0,
			"cache": map[string]any{"read": 0, "write": 0}}
		m["cost"] = 1.5
	}
	f.messageList = list
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	s.upTo("session.tool.success")
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want this turn's sums %+v", te, wantUsage)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	// The later turn's blocks are not this turn's rows: its thinking and its half-written answer stay out.
	if texts := assistantTexts(t, evs); len(texts) != 1 ||
		texts[0].BlockID != "msg_2278083d6001UwsQ8FqE1MzyrY:0" {
		t.Errorf("texts %+v, want this turn's answer as one block", texts)
	}
	if n := count(evs, event.KindAssistantThinking); n != 0 {
		t.Errorf("%d thinking blocks, want none: they are the later turn's", n)
	}
	for _, e := range evs {
		var id string
		switch e.Kind {
		case event.KindToolStarted:
			var ts event.ToolStarted
			_ = json.Unmarshal(e.Data, &ts)
			id = ts.ToolID
		case event.KindToolFinished:
			var tf event.ToolFinished
			_ = json.Unmarshal(e.Data, &tf)
			id = tf.ToolID
		default:
			continue
		}
		if id != toolShell && id != toolRead {
			t.Errorf("%s of %s, want this turn's two calls only", e.Kind, id)
		}
	}
}

// An end frame that arrives during the catch-up of a plain turn's record that has no end yet ends the turn from the
// frame, once, whatever the active list still says about the session — the record brought its rows and nothing that
// would hold the turn.
func TestStreamBreakPlainTurnEndFrameWhileCatchingUp(t *testing.T) {
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1"))
	// The session itself still executes: nothing but the frame says how the turn ended.
	f.active = true
	// The read the reconnect starts with fails, so the turn is still catching up when the end frame arrives; the reads
	// that follow succeed.
	f.messageStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
	}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f, reconnect: 150 * time.Millisecond})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	s.upTo("session.tool.success")
	f.closeStreams()
	waitFor(t, "the failed read of the catch-up", func() bool { return f.messageCallCount() >= 1 })
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))

	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the frame's completed", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	// The record's rows came with the frame's end: the call the stream never showed is in the log once.
	reads := 0
	for _, e := range evs {
		if e.Kind != event.KindToolFinished {
			continue
		}
		var tf event.ToolFinished
		_ = json.Unmarshal(e.Data, &tf)
		if tf.ToolID == toolRead {
			reads++
		}
	}
	if reads != 1 {
		t.Errorf("%d rows of %s, want the record's one", reads, toolRead)
	}
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended after the wait, want one: the frame ended the turn once", n)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice, want none: the frame ended the turn", adapterkit.NoticeNotRun)
	}
}

// A live turn whose prompt the list does not hold is asked of the active list with its children: one the break left
// marked running but the server no longer runs holds nothing, so the turn ends as one whose execution ran unseen.
func TestStreamBreakLiveTurnChildGone(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.active = false
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the child working", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v, want the turn ended as one that ran unseen", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
		t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	// The session first and then the child the break left behind: both were asked of the server.
	if n := f.activeCallCount(); n < 2 {
		t.Errorf("the active list was asked %d times, want the session and the child", n)
	}
}

// A child whose stop failed is not forgotten when the grace ends the turn: the next message stops the child's session
// besides this one, before it posts.
func TestSubagentStopFailureReachesTheNextPost(t *testing.T) {
	old := opencode.InterruptGrace
	opencode.InterruptGrace = 150 * time.Millisecond
	t.Cleanup(func() { opencode.InterruptGrace = old })
	const child = "ses_child"
	f := newFake(t)
	// The stop of the working child is the one that fails: the session's own stops are answered.
	f.interruptStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(n int, prompt string) {
		if n > 0 {
			return
		}
		openSubagentTurn(f, prompt, child, "")
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the child working", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	// The stop of the child was attempted and failed; it ends before the grace does, so only the next post can reach
	// it again.
	waitFor(t, "the failed stop of the child", func() bool {
		return slices.Contains(f.interruptedSessions(), child)
	})
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want the stop's interrupted", te)
	}

	mark := len(f.requests())
	r.send("m2", "again")
	waitFor(t, "the second prompt", func() bool { return f.promptCount() == 2 })
	// The child's stop and then the session's come before the prompt goes out: a cancelled child queues its report
	// and makes the server run the session again, so the session is stopped last.
	if got, want := f.orderSince(mark), []string{"interrupt", "interrupt", "prompt"}; !slices.Equal(got, want) {
		t.Errorf("requests after the stop %v, want %v", got, want)
	}
	got := f.interruptedSessions()
	if len(got) < 2 || got[len(got)-2] != child || got[len(got)-1] != f.sid {
		t.Errorf("interrupts %v, want the child and then the session, before the second post", got)
	}
}

// subagentCallRecord is a turn's record with one step that launched a child and no end after it: the turn ran up to its
// subagent call, and nothing of the record says how its execution went on. status is what the call's result names the
// child as: "running" for a launch in the background, "completed" for a call that waited for its subagent.
func subagentCallRecord(prompt, child, status string) []map[string]any {
	return []map[string]any{
		{"id": "msg_call", "type": "assistant", "time": map[string]any{"created": 10, "completed": 20},
			"model": map[string]any{"id": "deepseek-flash", "providerID": "deepseek"},
			"content": []any{map[string]any{
				"type": "tool", "id": "call_sub", "name": "subagent",
				"time": map[string]any{"created": 10, "ran": 10, "completed": 20},
				"state": map[string]any{
					"status":   "completed",
					"input":    map[string]any{"agent": "general", "description": "probe", "prompt": "probe"},
					"content":  []any{map[string]any{"type": "text", "text": "The subagent works in the background."}},
					"metadata": map[string]any{"sessionID": child, "status": status},
				},
			}}},
		{"id": prompt, "type": "user", "text": "probe"},
	}
}

// A turn held on a child that neither works nor reported is checked against the server: once the report wait gave up on
// the child, the record holds no end and nothing of the turn runs, so the check ends it as one that never ran instead
// of leaving it open for good.
func TestHoldCheckEndsAnUncaughtTurn(t *testing.T) {
	oldHold, oldGrace := opencode.HoldCheck, opencode.ReportGrace
	opencode.HoldCheck, opencode.ReportGrace = 250*time.Millisecond, 75*time.Millisecond
	t.Cleanup(func() { opencode.HoldCheck, opencode.ReportGrace = oldHold, oldGrace })
	const child = "ses_child"
	f := newFake(t)
	f.messageList = subagentCallRecord("msg_m1", child, "running")
	f.active = false
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, child, "")
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the child working", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	// The break: the record holds the launch and no end, so the catch-up hands the turn to the stream on the child's
	// promise, which the report wait then gives up on with nothing of the turn left running.
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v, want the check's not-run end", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
		t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A held turn whose child really works stays open: every check finds the child in the active list and re-arms, and the
// frames that follow end the turn as they would without one.
func TestHoldCheckKeepsAWorkingChild(t *testing.T) {
	old := opencode.HoldCheck
	opencode.HoldCheck = 60 * time.Millisecond
	t.Cleanup(func() { opencode.HoldCheck = old })
	const (
		child  = "ses_child"
		report = "msg_report"
	)
	f := newFake(t)
	f.messageList = subagentCallRecord("msg_m1", child, "running")
	f.active = false
	f.running = map[string]bool{child: true}
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, child, "session.execution.succeeded")
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	// Several checks went by, each reading the record and asking the child of the active list: the turn stays open.
	waitFor(t, "the repeated hold checks", func() bool { return f.messageCallCount() >= 3 })
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended while the child works, want the turn open", n)
	}

	// The child ends, reports, and the parent's follow-up ends the turn.
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	f.push(subagentReport(f.sid, report, child))
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": report}))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the follow-up's completed", te)
	}
	time.Sleep(2 * opencode.HoldCheck)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one: the check stops with the turn", n)
	}
}

// An end frame that arrives during a subagent turn's catch-up is kept even though the record does not hold its end yet
// and the active list still names the session as executing: the frame is newer than both, so the turn ends once with
// its outcome instead of waiting for a record that never shows it.
func TestStreamBreakSubagentEndFrameWhileCatchingUp(t *testing.T) {
	const (
		// The record the fake serves names the recorded turn's child, so the frames create the same one.
		child  = subagentTurnChild
		report = "msg_report"
	)
	f := newFake(t)
	// The record holds the launch and the child's report, and not the follow-up's end.
	f.messageList = withoutIdle(readSubagentList(t, "msg_m1"))
	// The active list still lists the session, and the catch-up's first read fails: the end frame arrives while the
	// turn is still catching up.
	f.active = true
	f.messageStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, child, "session.execution.succeeded")
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
		f.push(subagentReport(f.sid, report, child))
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": report}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
		// The parent's note: its row in the log is what says every frame before it was processed, so the break below
		// cannot take any of them with it.
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f, reconnect: 120 * time.Millisecond})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	f.closeStreams()
	waitFor(t, "the failed read of the catch-up", func() bool { return f.messageCallCount() >= 1 })
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))

	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the frame's completed", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("a %s notice, want none: the frame ended the turn", adapterkit.NoticeNotRun)
	}
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended after the wait, want one", n)
	}
}

// The hold check that fires between a child's end and the server's restart of the parent finds the parent's end in the
// record, nothing of the turn running and the child's report still owed: the turn stays open and ends completed once
// the report is settled, instead of ending as one whose message may not have run.
func TestHoldCheckKeepsATurnBetweenTheChildAndItsReport(t *testing.T) {
	oldHold, oldGrace := opencode.HoldCheck, opencode.ReportGrace
	opencode.HoldCheck, opencode.ReportGrace = 60*time.Millisecond, 400*time.Millisecond
	t.Cleanup(func() { opencode.HoldCheck, opencode.ReportGrace = oldHold, oldGrace })
	const (
		// The record the fake serves names the recorded turn's child, so the frames create the same one.
		child  = subagentTurnChild
		report = "msg_report"
	)
	f := newFake(t)
	// The record holds the parent's first execution's end and no report: the child has ended, the server has not
	// queued its report yet.
	f.messageList = firstExecution(readSubagentList(t, "msg_m1"))
	f.active = false
	f.running = map[string]bool{child: true}
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, child, "session.execution.succeeded")
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	// The checks go by while the child works, and they keep the turn open.
	waitFor(t, "the first hold checks", func() bool { return f.messageCallCount() >= 2 })

	// The child ends and its report is not queued yet: the next checks find nothing running and the report owed.
	f.setRunning()
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	checks := f.messageCallCount()
	waitFor(t, "the checks between the child's end and the report", func() bool {
		return f.messageCallCount() >= checks+2
	})
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended before the report, want the turn held", n)
	}

	// The server queues the report and starts the parent again: the follow-up's end is the turn's.
	f.setActive(true)
	f.push(subagentReport(f.sid, report, child))
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": report}))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.setActive(false)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the follow-up's completed", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("notices %+v, want none: the follow-up answered the turn", notices(t, evs))
	}
	time.Sleep(3 * opencode.HoldCheck)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A held turn whose prompt the message list no longer holds is decided from the active list: nothing of it runs, so the
// check ends it as one whose execution ran unseen, once, instead of re-arming for good.
func TestHoldCheckEndsATurnTheRecordNoLongerHolds(t *testing.T) {
	old := opencode.HoldCheck
	opencode.HoldCheck = 60 * time.Millisecond
	t.Cleanup(func() { opencode.HoldCheck = old })
	const child = "ses_child"
	f := newFake(t)
	// The record holds the launch and no end, and the child works: the catch-up leaves the turn to the checks.
	f.messageList = subagentCallRecord("msg_m1", child, "running")
	f.active = false
	f.running = map[string]bool{child: true}
	f.onPrompt = func(_ int, prompt string) {
		openSubagentTurn(f, prompt, child, "")
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the child working", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	f.closeStreams()
	waitFor(t, "the catch-up's read", func() bool { return f.messageCallCount() >= 1 })
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended while the child works, want the turn open", n)
	}

	// The server comes back without the turn's prompt and nothing of the turn runs: the next check ends it once.
	f.setMessageList(nil)
	f.setRunning()
	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v, want the check's not-run end", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
		t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
	}
	reads := f.messageCallCount()
	time.Sleep(2 * opencode.HoldCheck)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one: the check stops with the turn", n)
	}
	if n := f.messageCallCount(); n != reads {
		t.Errorf("the message list was read %d more times after the turn ended, want none", n-reads)
	}
}

// A call that waits for its subagent returns only once the child is done, and its result names the child not running:
// the child holds the turn while it works and nothing after its own end, so the turn ends with the parent's end instead
// of waiting 15 s for a report that was never promised — and the next message is posted with no stop first.
func TestSubagentBlockingLaunch(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		if n > 0 {
			return
		}
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
		// The call's own result, the child's answer in it: it names the child as completed, not as still running.
		f.push(subagentLaunch(f.sid, child, "completed"))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	started := time.Now()
	r.send("m1", "probe")
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the parent's completed", te)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("the turn took %v, want its end with the parent's own", took)
	}
	// Nothing of the turn was left running: the turn ended here without marking the session dirty, so the next post
	// needs no stop before it.
	mark := len(f.requests())
	r.send("m2", "again")
	waitFor(t, "the second prompt", func() bool { return f.promptCount() == 2 })
	if got, want := f.orderSince(mark), []string{"prompt"}; !slices.Equal(got, want) {
		t.Errorf("requests before the second post %v, want %v: the turn left nothing behind", got, want)
	}
}

// Two report graces go by while a grandchild works under a child whose own execution already ended: the turn is held by
// that work, not by a clock, so the child's report is neither given up on nor waited for until the grandchild is done.
// Then the report the child owes is the only thing left, and the follow-up that answers it ends the turn.
func TestSubagentNestedHoldsTheTurn(t *testing.T) {
	grace := 100 * time.Millisecond
	old := opencode.ReportGrace
	opencode.ReportGrace = grace
	t.Cleanup(func() { opencode.ReportGrace = old })
	const (
		child      = "ses_child"
		grandchild = "ses_grandchild"
		inbox      = "msg_report"
	)
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		if n > 0 {
			return
		}
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(subagentLaunch(f.sid, child, "running"))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": grandchild, "parentID": child}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": grandchild}))
		// The child's own execution ends because it started the grandchild in the background, and the parent's ends
		// with the child's report still owed.
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
		// The parent's note is its row in the log: every frame before it was processed by then.
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	time.Sleep(2 * grace)
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended while the grandchild works, want the turn open", n)
	}
	if journal := r.journal.String(); strings.Contains(journal, "report given up") {
		t.Errorf("a report was given up while a subagent under the waiting child still worked:\n%s", journal)
	}

	// The grandchild's work is over: the child's report is all the turn waits for, and the server queues it.
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": grandchild}))
	f.push(subagentReport(f.sid, inbox, child))
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": inbox}))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the follow-up's completed", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A report that is queued while an execution of the parent still runs is not one that execution was started for: the
// owner's stop lets that execution end without dropping it, so the turn is held. The server starts the parent for the
// report, that follow-up is interrupted as it starts, and its end is the end of that report — one turn.ended,
// interrupted.
func TestSubagentStopKeepsTheQueuedReport(t *testing.T) {
	old := opencode.InterruptGrace
	opencode.InterruptGrace = 300 * time.Millisecond
	t.Cleanup(func() { opencode.InterruptGrace = old })
	const (
		child = "ses_child"
		inbox = "msg_report"
	)
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		if n > 0 {
			return
		}
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		// The parent's own execution runs from here: a report queued while it works is not one it was started for.
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(subagentLaunch(f.sid, child, "running"))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop of the session and of the child", func() bool {
		got := f.interruptedSessions()
		return slices.Contains(got, f.sid) && slices.Contains(got, child)
	})
	// The cancelled child's report is queued while the parent's stopped execution still runs, and it ends without it.
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": child}))
	f.push(subagentReport(f.sid, inbox, child))
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid}))
	// The report the turn still waits on holds it: nothing of the turn ended it.
	time.Sleep(opencode.InterruptGrace / 3)
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended with the report still queued, want the turn held", n)
	}

	// The server starts the parent for that report: the follow-up is interrupted as it starts, and its end is the end
	// of the report the turn waited on.
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	waitFor(t, "the stop of the follow-up", func() bool { return f.interruptCount() >= 4 })
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid}))

	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want the stop's interrupted", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A stop that fails at a child the turn leaves behind is remembered: the next post tries it again, a failed attempt
// keeps it for the one after that, and only an answered stop forgets it.
func TestSubagentStrandedRetriedAcrossPosts(t *testing.T) {
	old := opencode.InterruptGrace
	opencode.InterruptGrace = 100 * time.Millisecond
	t.Cleanup(func() { opencode.InterruptGrace = old })
	const child = "ses_child"
	f := newFake(t)
	// The child's stops are the ones that fail: the first two of the turn, and the first one of the next post.
	f.interruptStatusFor = func(n int) int {
		if n == 1 || n == 3 || n == 5 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(n int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		if n > 0 {
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
			return
		}
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(subagentLaunch(f.sid, child, "running"))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want the stop's interrupted", te)
	}
	if got := f.interruptedSessions(); !slices.Contains(got, child) {
		t.Fatalf("interrupts %v, want the child the stop named", got)
	}

	// The first post after the stop tries the child once more, and that stop fails again.
	mark := len(f.requests())
	r.send("m2", "again")
	waitFor(t, "the second prompt", func() bool { return f.promptCount() == 2 })
	if got, want := f.orderSince(mark), []string{"interrupt", "interrupt", "prompt"}; !slices.Equal(got, want) {
		t.Errorf("requests before the second post %v, want %v", got, want)
	}
	if got := f.interruptedSessions(); len(got) < 2 || got[len(got)-2] != child || got[len(got)-1] != f.sid {
		t.Errorf("interrupts %v, want the child's session and then this one", got)
	}

	// The next one tries it again, since the failed attempt kept it.
	mark = len(f.requests())
	r.send("m3", "third")
	waitFor(t, "the third prompt", func() bool { return f.promptCount() == 3 })
	if got, want := f.orderSince(mark), []string{"interrupt", "interrupt", "prompt"}; !slices.Equal(got, want) {
		t.Errorf("requests before the third post %v, want %v", got, want)
	}
	if got := f.interruptedSessions(); len(got) < 2 || got[len(got)-2] != child || got[len(got)-1] != f.sid {
		t.Errorf("interrupts %v, want the child's session and then this one", got)
	}

	// That attempt was answered, so nothing is left to stop: the post after it goes out with no stop of its own.
	mark = len(f.requests())
	r.send("m4", "fourth")
	waitFor(t, "the fourth prompt", func() bool { return f.promptCount() == 4 })
	if got, want := f.orderSince(mark), []string{"prompt"}; !slices.Equal(got, want) {
		t.Errorf("requests before the fourth post %v, want %v: the answered stop forgot the child", got, want)
	}
}

// A synthetic report that arrives between two turns belongs to the turn it was queued for, which is over: the state the
// frames between two turns show must not hold the next turn, which ends with its own execution's end.
func TestSubagentLateReportDoesNotHoldTheNextTurn(t *testing.T) {
	const (
		child  = "ses_child"
		inbox  = "msg_report"
		lateID = "msg_late"
	)
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		if n > 0 {
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
			return
		}
		// The whole first turn: the launch, the child's end, its report and the follow-up that answers it.
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(subagentLaunch(f.sid, child, "running"))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
		f.push(subagentReport(f.sid, inbox, child))
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": inbox}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	r.waitKind(event.KindTurnEnded, 1)

	// A report of the first turn's child arrives late, with no turn open: nothing of it is the next turn's business.
	// No row of an open turn shows such a frame, so the wait is what says the idle loop took it.
	f.push(subagentReport(f.sid, lateID, child))
	time.Sleep(100 * time.Millisecond)
	started := time.Now()
	r.send("m2", "again")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("the second turn took %v, want its end with its own execution's end", took)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want its own end", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 2 {
		t.Errorf("%d turn.ended, want one per turn", n)
	}
}

// blockingCallRecord is a turn's record whose subagent call waited for its child: the part carries the child's session
// id with the status it ended in, not the running one a launch in the background names, and the execution's own end
// follows it.
func blockingCallRecord(prompt, child string) []map[string]any {
	return []map[string]any{
		{"id": "msg_end", "type": "idle", "outcome": "succeeded"},
		{"id": "msg_call", "type": "assistant", "time": map[string]any{"created": 10, "completed": 20},
			"model": map[string]any{"id": "deepseek-flash", "providerID": "deepseek"},
			"content": []any{map[string]any{
				"type": "tool", "id": "call_sub", "name": "subagent",
				"time": map[string]any{"created": 10, "ran": 10, "completed": 20},
				"state": map[string]any{
					"status":   "completed",
					"input":    map[string]any{"agent": "general", "description": "probe", "prompt": "probe"},
					"content":  []any{map[string]any{"type": "text", "text": "the child's answer"}},
					"metadata": map[string]any{"sessionID": child, "status": "completed"},
				},
			}}},
		{"id": prompt, "type": "user", "text": "probe"},
	}
}

// A subagent call that waited for its child names it not running in the record: after a break the child owes no report,
// so the turn ends with the record's own end instead of holding it for one nobody was promised.
func TestStreamBreakBlockingLaunchIsNotAwaited(t *testing.T) {
	old := opencode.ReportGrace
	opencode.ReportGrace = 100 * time.Millisecond
	t.Cleanup(func() { opencode.ReportGrace = old })
	const child = "ses_child"
	f := newFake(t)
	f.messageList = blockingCallRecord("msg_m1", child)
	f.active = false
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the record's completed end", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	// The record names no child as running, so the active list was asked about the session alone.
	if n := f.activeCallCount(); n != 1 {
		t.Errorf("the active list was asked %d times, want the session alone", n)
	}
	if journal := r.journal.String(); strings.Contains(journal, "report given up") {
		t.Errorf("a report was awaited for the child of a call that waited for it:\n%s", journal)
	}
}

// A stop of a plain turn whose only call failed decides nothing: the execution's own end is the turn's, completed when it
// succeeded and with the failure's notice and error when it did not — as before the subagent work, however the owner
// asked for the stop.
func TestPlainTurnEndFrameAfterFailedStop(t *testing.T) {
	cases := []struct {
		name    string
		typ     string
		errObj  map[string]any
		outcome event.TurnOutcome
		code    string
	}{
		{"succeeded", "session.execution.succeeded", nil, event.TurnOutcomeCompleted, ""},
		{"failed", "session.execution.failed", map[string]any{"type": "provider", "message": "upstream is down"},
			event.TurnOutcomeError, "provider_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			// The stop before the post is answered; the owner's is refused, and it is the turn's only stop.
			f.interruptStatusFor = func(n int) int {
				if n >= 1 {
					return http.StatusInternalServerError
				}
				return 0
			}
			f.onPrompt = func(_ int, prompt string) {
				f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
				f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
					"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
			}
			r := newRig(t, opts{serve: f})
			r.send("m1", "probe")
			waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

			if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
				t.Fatal(err)
			}
			r.waitNotice("interrupt_failed")
			data := map[string]any{"sessionID": f.sid}
			if tc.errObj != nil {
				data["error"] = tc.errObj
			}
			f.push(jsonFrame(tc.typ, data))

			evs := r.waitKind(event.KindTurnEnded, 1)
			te := lastTurnEnded(t, evs)
			if te.Outcome != tc.outcome || te.ErrorCode != tc.code {
				t.Errorf("turn.ended %+v, want %s %q", te, tc.outcome, tc.code)
			}
			if tc.errObj != nil {
				if n := findNotice(t, evs, "provider_error"); n == nil || n.Params["message"] != "upstream is down" {
					t.Errorf("notices %+v, want the failed execution's", notices(t, evs))
				}
			}
			if n := count(evs, event.KindTurnEnded); n != 1 {
				t.Errorf("%d turn.ended, want one", n)
			}
		})
	}
}

// A stop the server confirmed is answered by its execution's own end frame, however late that comes: a plain turn's
// grace runs only when the server said nothing runs, so the turn is not ended on the clock, and it ends interrupted from
// its frame rather than as a turn this adapter had to end by itself.
func TestPlainTurnConfirmedStopWaitsForItsFrame(t *testing.T) {
	old := opencode.InterruptGrace
	opencode.InterruptGrace = 100 * time.Millisecond
	t.Cleanup(func() { opencode.InterruptGrace = old })
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop of the session", func() bool { return f.interruptCount() >= 2 })
	// The grace passes with the end frame still to come: the turn must stay open.
	time.Sleep(2 * opencode.InterruptGrace)
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended before the end frame, want the turn open", n)
	}
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted || te.ErrorCode != "" {
		t.Errorf("turn.ended %+v, want the frame's interrupted", te)
	}
	// It ended from its own frame, so nothing of it may still run: the next post goes out with no stop before it.
	mark := len(f.requests())
	r.send("m2", "again")
	waitFor(t, "the second prompt", func() bool { return f.promptCount() == 2 })
	if got, want := f.orderSince(mark), []string{"prompt"}; !slices.Equal(got, want) {
		t.Errorf("requests before the second post %v, want %v: the turn ended clean", got, want)
	}
}

// A plain turn whose stop the server took and whose stream then broke ends from the record the catch-up reads, with its
// rows and sums, not on the grace: a plain turn the server answered waits on no clock.
func TestPlainTurnStopWithStreamDownEndsFromTheRecord(t *testing.T) {
	old := opencode.InterruptGrace
	opencode.InterruptGrace = 500 * time.Millisecond
	t.Cleanup(func() { opencode.InterruptGrace = old })
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.messageList = turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1")
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
	}
	r := newRig(t, opts{serve: f, reconnect: 20 * time.Millisecond})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop of the session", func() bool { return f.interruptCount() >= 2 })
	closed := time.Now()
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want the record's completed with %+v", te, wantUsage)
	}
	if took := time.Since(closed); took > opencode.InterruptGrace/2 {
		t.Errorf("the turn ended %v after the break, want the catch-up's end rather than the grace of %v", took,
			opencode.InterruptGrace)
	}
	if n := count(evs, event.KindToolFinished); n != 2 {
		t.Errorf("%d tool.finished, want the record's two calls", n)
	}
}

// A subagent turn's grace ends nothing while its stream is down: it is armed again, and the record the reconnect reads
// is what ends the turn.
func TestSubagentStopWithStreamDownLetsTheCatchUpEnd(t *testing.T) {
	old := opencode.InterruptGrace
	opencode.InterruptGrace = 100 * time.Millisecond
	t.Cleanup(func() { opencode.InterruptGrace = old })
	const child = "ses_child"
	f := newFake(t)
	f.messageList = readSubagentList(t, "msg_m1")
	f.active = false
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		// The call waited for its child: its end owes no report, so no report wait outlasts the catch-up.
		f.push(subagentLaunch(f.sid, child, "completed"))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f, reconnect: 400 * time.Millisecond})
	r.send("m1", "probe")
	waitFor(t, "the child known", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop of the session and of the child", func() bool {
		got := f.interruptedSessions()
		return slices.Contains(got, f.sid) && slices.Contains(got, child)
	})
	// The stream breaks and the grace runs out twice over while it is down: the turn must not end on the clock.
	f.closeStreams()
	time.Sleep(250 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended with the catch-up still owed, want the turn open", n)
	}

	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want the stop's interrupted", te)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A stop whose every call failed decides nothing: the turn ends with the outcome of the last execution that ended, and
// the refused stop is the notice the owner sees.
func TestSubagentFailedStopLeavesTheOutcomeToTheExecutions(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	// The stop before the post is answered; the owner's two — the child's and the session's — fail.
	f.interruptStatusFor = func(n int) int {
		if n >= 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(subagentLaunch(f.sid, child, "completed"))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the child known", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	r.waitNotice("interrupt_failed")
	// The executions end by themselves: the child's, then the session's, which is the last one and the turn's.
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	f.push(jsonFrame("session.execution.failed", map[string]any{"sessionID": f.sid,
		"error": map[string]any{"type": "provider", "message": "upstream is down"}}))

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != "provider_error" {
		t.Errorf("turn.ended %+v, want the last execution's failure rather than the refused stop", te)
	}
	time.Sleep(200 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A record the second read takes past this turn's end is not this turn's: a turn without an end of its own and nothing
// running ends as one that never ran, without a row or a sum of the later turn behind it.
func TestStreamBreakPlainTurnSecondReadCutAtTheNextTurn(t *testing.T) {
	f := newFake(t)
	f.messageList = laterTurn(withoutIdle(turnRecord(withPrompt(readMessageList(t), "msg_m1"), "msg_m1")))
	f.active = false
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited ||
		te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want this turn's not-run end and sums %+v", te, wantUsage)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil {
		t.Errorf("notices %+v, want the not-run one", notices(t, evs))
	}
	for _, tx := range assistantTexts(t, evs) {
		if strings.Contains(tx.Text, "the later turn's answer") {
			t.Errorf("text %+v, want none of the later turn's rows", tx)
		}
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// An execution end frame whose data does not decode names no session and can end nothing: it is dropped, and the
// journal says what was dropped, with its type and id, before the turn goes on to its own end.
func TestUndecodableEndFrameLogged(t *testing.T) {
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })

	f.push(`{"id":"evt_bad_end","type":"session.execution.succeeded","data":"not an object"}`)
	waitFor(t, "the dropped frame's line", func() bool {
		return strings.Contains(r.journal.String(), "opencode frame without a draft")
	})
	journal := r.journal.String()
	if !strings.Contains(journal, "evt_bad_end") || !strings.Contains(journal, "session.execution.succeeded") {
		t.Errorf("the journal does not name the dropped frame's type and id:\n%s", journal)
	}
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended on a frame that decodes nothing", n)
	}
	// The turn goes on: its own, decodable end ends it.
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the turn's own end", te)
	}
}

// deliveredFrame is the session taking an item out of its inbox: the turn's own prompt, or a report a child queued.
func deliveredFrame(sid, inbox string) string {
	return jsonFrame("session.inbox.delivered", map[string]any{"sessionID": sid, "inboxID": inbox})
}

// createdFrame is a session created under another one.
func createdFrame(sid, parent string) string {
	return jsonFrame("session.created", map[string]any{"sessionID": sid, "parentID": parent})
}

// noteFrame is a text block of the session: its row in the log is what says every frame before it was processed.
func noteFrame(sid string) string {
	return jsonFrame("session.text.ended", map[string]any{"sessionID": sid, "assistantMessageID": "msg_a",
		"ordinal": 0, "text": "hi"})
}

// startedFrame and endedFrame are one execution's start and end of a session.
func startedFrame(sid string) string {
	return jsonFrame("session.execution.started", map[string]any{"sessionID": sid})
}

func endedFrame(typ, sid string) string {
	return jsonFrame(typ, map[string]any{"sessionID": sid})
}

// answeredReportRecord is a turn's record whose tail is a report nothing answered: the parent's execution ended, the
// server queued a child's report, and the step of the follow-up that answers it was written and never finished. That is
// the record a server that restarts while the parent answers a report leaves behind.
func answeredReportRecord(prompt, child string) []map[string]any {
	return []map[string]any{
		{"id": "msg_half_step", "type": "assistant", "time": map[string]any{"created": 40},
			"model": map[string]any{"id": "deepseek-flash", "providerID": "deepseek"},
			"content": []any{map[string]any{"type": "text", "text": "half",
				"time": map[string]any{"created": 40}}}},
		{"id": "msg_report", "type": "synthetic", "text": "done",
			"metadata": map[string]any{"source": "subagent", "childID": child}},
		{"id": "msg_idle", "type": "idle", "outcome": "succeeded"},
		{"id": "msg_launch", "type": "assistant", "time": map[string]any{"created": 10, "completed": 20},
			"model": map[string]any{"id": "deepseek-flash", "providerID": "deepseek"},
			"content": []any{map[string]any{
				"type": "tool", "id": "call_sub", "name": "subagent",
				"time": map[string]any{"created": 10, "ran": 10, "completed": 20},
				"state": map[string]any{
					"status":   "completed",
					"input":    map[string]any{"agent": "general", "description": "probe", "prompt": "probe"},
					"content":  []any{map[string]any{"type": "text", "text": "The subagent works in the background."}},
					"metadata": map[string]any{"sessionID": child, "status": "running"},
				},
			}}},
		{"id": prompt, "type": "user", "text": "probe"},
	}
}

// A report the record shows unanswered does not hold a turn nothing will answer: a server restarted while the parent
// answered one leaves exactly this record, and no frame will ever come. The first check that finds nothing running takes
// the report as queued once; the next one finds the same tail and drops it, and the turn ends as one whose execution ran
// unseen instead of being re-armed for good.
func TestHoldCheckDropsAnUnansweredReport(t *testing.T) {
	old := opencode.HoldCheck
	opencode.HoldCheck = 250 * time.Millisecond
	t.Cleanup(func() { opencode.HoldCheck = old })
	const child = "ses_child"
	f := newFake(t)
	f.messageList = answeredReportRecord("msg_m1", child)
	f.active = false
	// The catch-up finds the child the record names working: the report is the server's to answer then.
	f.running = map[string]bool{child: true}
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	f.closeStreams()
	waitFor(t, "the catch-up and its two checks of the active list", func() bool {
		return f.messageCallCount() >= 1 && f.activeCallCount() >= 2
	})

	// The child no longer runs: the first check takes the report as queued once, and the turn stays open on it.
	f.setRunning()
	waitFor(t, "the first hold check", func() bool { return f.messageCallCount() >= 2 })
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended after the first check, want the turn held once on the report", n)
	}

	// The next check finds the same record tail and still nothing running: the report is dropped and the turn ends as
	// one whose execution ran unseen.
	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v, want the not-run end", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
		t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
	}
	reads := f.messageCallCount()
	time.Sleep(2 * opencode.HoldCheck)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	if n := f.messageCallCount(); n != reads {
		t.Errorf("the message list was read %d more times after the turn ended, want none", n-reads)
	}
}

// A grandchild whose end frame the break swallowed does not work for good: the catch-up asks the active list about every
// session the turn owns, the grandchild included, and one that no longer runs holds nothing.
func TestStreamBreakGrandchildNotRunning(t *testing.T) {
	const (
		child      = "ses_child"
		grandchild = "ses_grandchild"
	)
	f := newFake(t)
	// The call waited for its child, so that child owes no report: the grandchild's work is all that is left of the turn.
	f.messageList = subagentCallRecord("msg_m1", child, "completed")
	f.active = false
	f.onPrompt = func(_ int, prompt string) {
		f.push(deliveredFrame(f.sid, prompt))
		f.push(createdFrame(child, f.sid))
		f.push(createdFrame(grandchild, child))
		f.push(startedFrame(grandchild))
		f.push(subagentLaunch(f.sid, child, "completed"))
		f.push(endedFrame("session.execution.succeeded", f.sid))
		f.push(noteFrame(f.sid))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	// The break hides the grandchild's end: only the active list says it no longer works.
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the record's completed end", te)
	}
	if n := f.activeCallCount(); n < 3 {
		t.Errorf("the active list was asked %d times, want the session, the child and the grandchild", n)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A new execution of the session clears the end the one before it left: a turn whose follow-up execution is gone ends as
// one whose execution ran unseen, not as completed with the first execution's outcome.
func TestStreamBreakFollowUpLostEndsNotRun(t *testing.T) {
	const (
		child = "ses_child"
		inbox = "msg_report"
	)
	f := newFake(t)
	// The server comes back without the turn's prompt and runs nothing.
	f.messageList = nil
	f.active = false
	f.onPrompt = func(_ int, prompt string) {
		f.push(deliveredFrame(f.sid, prompt))
		f.push(createdFrame(child, f.sid))
		f.push(subagentLaunch(f.sid, child, "running"))
		// The first execution ends completed, the child ends and reports, and the follow-up that answers it starts.
		f.push(endedFrame("session.execution.succeeded", f.sid))
		f.push(endedFrame("session.execution.succeeded", child))
		f.push(subagentReport(f.sid, inbox, child))
		f.push(deliveredFrame(f.sid, inbox))
		f.push(startedFrame(f.sid))
		f.push(noteFrame(f.sid))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	f.closeStreams()

	evs := r.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v, want the not-run end rather than the first execution's completed", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m1" {
		t.Errorf("notices %+v, want the not-run one for m1", notices(t, evs))
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A held turn whose session does not execute is decided by the frame that takes its last hold, here the end of a child
// a call waited for: the turn ends with that frame rather than at the hold check.
func TestSubagentLastChildEndEndsAtTheFrame(t *testing.T) {
	old := opencode.HoldCheck
	opencode.HoldCheck = time.Minute
	t.Cleanup(func() { opencode.HoldCheck = old })
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(deliveredFrame(f.sid, prompt))
		f.push(createdFrame(child, f.sid))
		// The call waited for its child: the child holds the turn while it works and owes nothing when it ends.
		f.push(subagentLaunch(f.sid, child, "completed"))
		f.push(endedFrame("session.execution.succeeded", f.sid))
		f.push(noteFrame(f.sid))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended while the child works, want the turn held", n)
	}

	ended := time.Now()
	f.push(endedFrame("session.execution.succeeded", child))
	te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1))
	if took := time.Since(ended); took > 5*time.Second {
		t.Errorf("the turn ended %v after the child's end, want that frame to decide it rather than the hold check", took)
	}
	if te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the parent's completed end", te)
	}
}

// An end frame that arrives during a subagent turn's catch-up is decided with the child state the record and the active
// list give, not with what the frames left before the break: a child the state still held as working holds nothing once
// the server names it no longer running.
func TestStreamBreakSubagentEndFrameRefreshesChildren(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.messageList = subagentCallRecord("msg_m1", child, "completed")
	f.active = false
	// The catch-up's first read fails, so the end frame arrives while the turn is still catching up.
	f.messageStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(_ int, prompt string) {
		f.push(deliveredFrame(f.sid, prompt))
		f.push(createdFrame(child, f.sid))
		f.push(subagentLaunch(f.sid, child, "completed"))
		f.push(noteFrame(f.sid))
	}
	r := newRig(t, opts{serve: f, reconnect: 120 * time.Millisecond})
	r.send("m1", "probe")
	waitFor(t, "the parent's note", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	f.closeStreams()
	waitFor(t, "the failed read of the catch-up", func() bool { return f.messageCallCount() >= 1 })
	f.push(endedFrame("session.execution.succeeded", f.sid))

	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the frame's completed end", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("notices %+v, want none: the frame ended the turn", notices(t, evs))
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
}

// A stop of a turn's sessions names the ones it started first and the session last: a cancelled child queues its report
// and makes the server run the session again, and the session's own stop is what takes that follow-up.
func TestSubagentStopOrder(t *testing.T) {
	const child = "ses_child"
	// childThenSession fails when the last two stops are not the child's and then the session's.
	childThenSession := func(t *testing.T, f *fakeServe, what string) {
		t.Helper()
		got := f.interruptedSessions()
		if len(got) < 2 || got[len(got)-2] != child || got[len(got)-1] != f.sid {
			t.Errorf("%s: interrupts %v, want the child's session and then this one", what, got)
		}
	}

	t.Run("interrupt", func(t *testing.T) {
		f := newFake(t)
		f.onPrompt = func(_ int, prompt string) {
			f.push(deliveredFrame(f.sid, prompt))
			f.push(createdFrame(child, f.sid))
			f.push(subagentLaunch(f.sid, child, "running"))
			f.push(noteFrame(f.sid))
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "probe")
		waitFor(t, "the child working", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "the stop of the child and of the session", func() bool {
			got := f.interruptedSessions()
			return slices.Contains(got, child) && slices.Contains(got, f.sid)
		})
		childThenSession(t, f, "the owner's stop")
	})

	t.Run("host going away", func(t *testing.T) {
		const inbox = "msg_report"
		f := newFake(t)
		f.onPrompt = func(_ int, prompt string) {
			f.push(deliveredFrame(f.sid, prompt))
			f.push(createdFrame(child, f.sid))
			f.push(subagentLaunch(f.sid, child, "running"))
			// The child's report is queued and not delivered: nothing answers it once the host is gone.
			f.push(subagentReport(f.sid, inbox, child))
			f.push(noteFrame(f.sid))
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "probe")
		waitFor(t, "the report queued", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
		r.stop()
		childThenSession(t, f, "the stop on the way out")
		if got := f.cancelledIDs(); !slices.Contains(got, inbox) {
			t.Errorf("cancelled %v, want the report the host's stop left queued", got)
		}
	})

	t.Run("before a post", func(t *testing.T) {
		old := opencode.InterruptGrace
		opencode.InterruptGrace = 100 * time.Millisecond
		t.Cleanup(func() { opencode.InterruptGrace = old })
		f := newFake(t)
		f.onPrompt = func(_ int, prompt string) {
			f.push(deliveredFrame(f.sid, prompt))
			f.push(createdFrame(child, f.sid))
			f.push(subagentLaunch(f.sid, child, "running"))
			f.push(noteFrame(f.sid))
		}
		r := newRig(t, opts{serve: f})
		r.send("m1", "probe")
		waitFor(t, "the child working", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		// The turn ends at the grace with the child it never stopped still running, which is the next post's stop.
		r.waitKind(event.KindTurnEnded, 1)
		mark := len(f.requests())
		r.send("m2", "again")
		waitFor(t, "the second prompt", func() bool { return f.promptCount() == 2 })
		if got, want := f.orderSince(mark), []string{"interrupt", "interrupt", "prompt"}; !slices.Equal(got, want) {
			t.Errorf("requests before the second post %v, want %v", got, want)
		}
		childThenSession(t, f, "the stop before the second post")
	})
}
