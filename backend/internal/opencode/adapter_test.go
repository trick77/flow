package opencode_test

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/opencode"
	"github.com/trick77/ship/kit/waittest"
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
	// backgroundShell is the recorded turn whose shell command moves to the background, then the run the server
	// starts by itself once the command's result comes back.
	backgroundShell      = "../../../contract/fixtures/opencode/background-shell.sse"
	backgroundShellSID   = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a60"
	backgroundShellInbox = "msg_236f51e0f001lE0E2Js672KacQ"
	// backgroundShellMessages is the same session's message list read after both runs ended, newest first: the run
	// the server started sits above its synthetic trigger, whose id is the inbox id it was delivered under.
	backgroundShellMessages = "../../../contract/fixtures/opencode/background-shell.messages.json"
	backgroundShellTrigger  = "msg_236f59690001BBIMdE9fP6WHC7"
	// subagentTurn is the recorded turn whose subagent call starts a child session: the turn ends while the child
	// runs, and the server runs the session by itself once the child's result is back.
	subagentTurn  = "../../../contract/fixtures/opencode/subagent.sse"
	subagentSID   = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a61"
	subagentChild = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a62"
	subagentInbox = "msg_237fd28fc001uvcruoSxox7wKl"
	// subagentCall is the parent's subagent call; subagentShell and subagentRead are the child's two calls.
	subagentCall  = "call_00_ET_UAIeisjMnm8TIGdf8z3i1726"
	subagentShell = "call_00_ET_6Wr9WcoODrWaDWDD9cws1687"
	subagentRead  = "call_01_ET_kLQTQrAWyktezfL3PgaS9778"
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

// promptPost is one prompt request the fake accepted: the id it was posted under, its text and its files, the
// delivery it named and whether it was marked steered.
type promptPost struct {
	id, text string
	files    []opencode.PromptFile
	delivery string
	steered  bool
}

// instructionPost is one instruction entry the fake took: its key and the value it carries.
type instructionPost struct {
	key, value string
}

// mcpPut is one tool server registration the fake took: the name in its path, the directory in its query and the
// command its config carries.
type mcpPut struct {
	name, dir string
	command   []string
	env       map[string]string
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
	// pending are the inbox items the server holds undelivered, in the order they came: every accepted prompt, and
	// what a test puts there itself. A delivered frame the fake pushes takes an item out and into delivered; a DELETE
	// of a pending one pushes its cancelled frame, of a delivered one nothing. inboxStatusFor refuses the n-th inbox
	// list, from zero.
	pending        []map[string]any
	delivered      map[string]bool
	inboxStatusFor func(n int) int
	inboxCalls     int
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
	// removed, instructionDeleteTries the keys of every DELETE, refused ones included, all in the order they arrived.
	instructions           []instructionPost
	instructionRemovals    []string
	instructionDeleteTries []string
	// mcps are the tool server registrations the PUTs carried, in order, refused ones included; mcpStatus refuses them,
	// mcpStatusFor (when set) the n-th from zero. mcpC gets one value per registration taken; mcpDeletes are the
	// removals, as name and directory.
	mcps         []mcpPut
	mcpStatus    int
	mcpStatusFor func(n int) int
	mcpC         chan struct{}
	mcpDeletes   []mcpPut
	// mcpHold, when set (with mcpHeld), holds the answer of registration mcpHoldAt (from zero) until it is closed;
	// mcpHeld is closed once that registration arrived.
	mcpHold, mcpHeld chan struct{}
	mcpHoldAt        int
	// replyStatusFor refuses the n-th permission reply, from zero; a refused one is recorded too.
	replyStatusFor func(n int) int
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
	eventCalls            int
	streams               map[*fakeStream]struct{}
	frames                []fixtureFrame
	// messageList is what GET /api/session/{sid}/message answers: one page, newest first, as the server serves it.
	// messageListFor, when set, answers the n-th call with its own entries; messageStatus and messageStatusFor refuse
	// that call, messageCalls counts the calls.
	messageList      []map[string]any
	messageListFor   func(n int) []map[string]any
	messageStatus    int
	messageStatusFor func(n int) int
	messageCalls     int
	// active is what GET /api/session/active answers for this session; activeStatus and activeStatusFor refuse that
	// call, activeCalls counts the calls.
	active          bool
	activeStatus    int
	activeStatusFor func(n int) int
	activeCalls     int
	// pendingPermissions and pendingForms are the two pending request lists, each element in the shape of the frame's
	// data; pendingBySession overrides them for one session, pendingFormsBySession the form list alone, and
	// pendingAsked are the sessions whose lists were read. pendingStatus refuses both.
	pendingPermissions    []map[string]any
	pendingForms          []map[string]any
	pendingBySession      map[string][]map[string]any
	pendingFormsBySession map[string][]map[string]any
	pendingAsked          []string
	pendingStatus         int
	// jobs is what the job list answers, each element in the server's shape; jobsStatus refuses that read and
	// jobCancelStatusFor a job's cancel. jobCancels are the job ids the cancels named, refused ones included.
	jobs               []map[string]any
	jobsStatus         int
	jobCancelStatusFor func(id string) int
	jobCancels         []string
	// jobsDelay holds the job list's answer back that long, or until the caller gives up.
	jobsDelay time.Duration

	// Knobs, all set before the rig starts (the server has no request yet). The *For knobs are per call, from zero.
	createStatus       int
	createStatusFor    func(n int) int
	eventStatus        int
	promptStatusFor    func(n int) int
	dropPromptFor      func(n int) bool // takes the n-th prompt, then drops the connection unanswered
	cancelStatus       int
	cancelStatusFor    func(n int) int
	cancelCalls        int
	beforeCancel       func() // at each inbox DELETE before anything is recorded, outside the lock: may block
	interruptStatusFor func(n int) int
	interruptReplyFor  func(n int) bool
	// beforeInterrupt runs at the n-th interrupt of this session (from zero) before it is answered, outside the lock:
	// may block, which holds the adapter's loop in the call.
	beforeInterrupt func(n int)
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
	// legacyDeleteStatus, when set, answers every removal of the legacy entry, outside that count.
	legacyDeleteStatus  int
	instructionRequests int
	onInterrupt         func(n int)
	// childInterruptStatus refuses another session's interrupt with that status; onChildInterrupt runs after one was
	// answered.
	childInterruptStatus map[string]int
	onChildInterrupt     func(session string)
	// messageBySession answers another session's message list (a subagent's), newest first.
	messageBySession map[string][]map[string]any
	// childMessageCalls counts another session's message list reads, by session.
	childMessageCalls map[string]int
	// childRules are the rule lists another session's PATCHes carried, by session; childRulesStatus refuses them.
	childRules       map[string][][]opencode.Rule
	childRulesStatus map[string]int
	onPrompt         func(n int, prompt string)
	assistantID      func(n int) string
	gate             chan struct{}
	// shellPosts are the shell calls the fake took, shellKills the shell ids the kills named, both in order. onShell
	// runs when a shell call arrives (it pushes the command's frames); the call is answered once shellHold, when set,
	// is closed, else at once, with shellStatus when set. onShellKill runs after a kill was answered.
	shellPosts  []promptPost
	shellKills  []string
	onShell     func(id, command string)
	shellHold   chan struct{}
	shellStatus int
	onShellKill func(id string)
	// eventHold, when set, holds every /api/event request before its headers until the caller gives up: a connect
	// that hangs.
	eventHold chan struct{}
	// modelList is what GET /api/model answers under data, by default one model none of the recorded turns runs on, so
	// the list reads fine and the steps' model stays without a limit; modelListStatus refuses that call, and
	// modelListCalls counts the calls. modelListFor and modelListStatusFor, when set, answer and refuse the n-th call
	// from zero; modelListURIs are the request URIs, in order.
	modelList          []map[string]any
	modelListStatus    int
	modelListCalls     int
	modelListFor       func(n int) []map[string]any
	modelListStatusFor func(n int) int
	modelListURIs      []string
	// modelListHold, when set, holds the answer of every call after the run's first until it is closed.
	modelListHold chan struct{}
	// modelListFirstHold, when set, holds the answer of the run's first call until it is closed.
	modelListFirstHold chan struct{}
}

// defaultModelList is the model list a fake answers unless the test sets its own.
var defaultModelList = []map[string]any{{"id": "fake/fake-model", "modelID": "fake-model", "providerID": "fake",
	"name": "Fake", "limit": map[string]any{"context": 1000, "output": 100}}}

// modelListAnswer answers GET /api/model in the shape 2.4.4 serves it.
func (f *fakeServe) modelListAnswer(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	n := f.modelListCalls
	f.modelListCalls++
	f.modelListURIs = append(f.modelListURIs, r.URL.RequestURI())
	status, list := f.modelListStatus, f.modelList
	if f.modelListStatusFor != nil {
		status = f.modelListStatusFor(n)
	}
	if f.modelListFor != nil {
		list = f.modelListFor(n)
	}
	hold := f.modelListHold
	if n == 0 {
		hold = f.modelListFirstHold
	}
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"ModelError","message":"no list"}`)
		return
	}
	if list == nil {
		list = defaultModelList
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": list, "location": map[string]any{"directory": "/home/flow"}})
}

func (f *fakeServe) modelListCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.modelListCalls
}

func (f *fakeServe) modelListRequests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.modelListURIs)
}

// deepseekModels is a model list that holds the recorded turns' model.
var deepseekModels = []map[string]any{{"id": "deepseek/deepseek-flash", "modelID": "deepseek-flash",
	"providerID": "deepseek", "limit": map[string]any{"context": 1048576, "output": 8000}}}

// shell answers POST /api/session/{id}/shell: it lasts as long as the command, which the test's hold stands for.
func (f *fakeServe) shell(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID      string `json:"id"`
		Command string `json:"command"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.shellPosts = append(f.shellPosts, promptPost{id: body.ID, text: body.Command})
	f.order = append(f.order, "shell")
	onShell, hold, status := f.onShell, f.shellHold, f.shellStatus
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"ShellError","message":"no shell"}`)
		return
	}
	if onShell != nil {
		onShell(body.ID, body.Command)
	}
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// shellKill answers DELETE /api/shell/{id}.
func (f *fakeServe) shellKill(w http.ResponseWriter, r *http.Request) {
	id := pathKey(r.URL.Path)
	f.mu.Lock()
	f.shellKills = append(f.shellKills, id)
	f.order = append(f.order, "shell kill")
	onKill := f.onShellKill
	f.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
	if onKill != nil {
		onKill(id)
	}
}

func (f *fakeServe) shellCalls() ([]promptPost, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.shellPosts), slices.Clone(f.shellKills)
}

func newFake(t *testing.T) *fakeServe {
	t.Helper()
	gate := make(chan struct{})
	close(gate)
	f := &fakeServe{t: t, sid: "ses_" + sid, streams: map[*fakeStream]struct{}{}, gate: gate, active: true,
		seen: map[string]bool{}, delivered: map[string]bool{}, frames: readFixture(t), mcpC: make(chan struct{}, 64)}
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
	return readMessages(t, toolTurnMessages)
}

// readMessages reads a recorded message list, newest first.
func readMessages(t *testing.T, path string) []map[string]any {
	t.Helper()
	b, err := os.ReadFile(filepath.Clean(path))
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

// firstPrompt is the prompt id of the rig's first message, m1.
const firstPrompt = "msg_m1"

// withPrompt puts the first message's prompt id on the recorded first turn's user entry: that is the id the adapter
// looks its turn up by. The second turn's prompt keeps its recorded id, so the list still ends where the first turn's
// does.
func withPrompt(list []map[string]any) []map[string]any {
	for _, m := range list {
		if m["id"] == toolTurnInbox {
			m["id"] = firstPrompt
		}
	}
	return list
}

// turnRecord trims the recorded list down to the entries of the first message's turn, newest first: that is what the
// server holds while the turn runs, the turns recorded after it not being part of it.
func turnRecord(list []map[string]any) []map[string]any {
	at := -1
	for i, m := range list {
		if m["id"] == firstPrompt {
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
	case r.Method == http.MethodGet && r.URL.Path == "/api/experimental/job":
		f.jobList(w, r)
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/experimental/job/") &&
		strings.HasSuffix(r.URL.Path, "/cancel"):
		f.jobCancel(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/model":
		f.modelListAnswer(w, r)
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
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/session/") &&
		strings.HasSuffix(r.URL.Path, "/shell"):
		f.shell(w, r)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/shell/"):
		f.shellKill(w, r)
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
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/experimental/mcp/"):
		f.mcp(w, r)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/experimental/mcp/"):
		f.mu.Lock()
		f.mcpDeletes = append(f.mcpDeletes, mcpPut{name: pathKey(r.URL.Path), dir: r.URL.Query().Get("location[directory]")})
		f.mu.Unlock()
		answer(w, 0)
	case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/session/"):
		f.permissions(w, r)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/message"):
		f.message(w, r)
	case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/inbox/"):
		f.cancel(w, r)
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/inbox"):
		f.inboxList(w)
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
	if session := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/")[0]; session != f.sid {
		// Another session's rules (a subagent's): "permissions <id>" in the request order, kept apart, refused by
		// their own knob.
		f.order = append(f.order, "permissions "+session)
		status := f.childRulesStatus[session]
		if status == 0 {
			if f.childRules == nil {
				f.childRules = map[string][][]opencode.Rule{}
			}
			f.childRules[session] = append(f.childRules[session], body.Permissions)
		}
		f.mu.Unlock()
		answer(w, status)
		return
	}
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

// childRuleLists are the rule lists another session's PATCHes carried.
func (f *fakeServe) childRuleLists(session string) [][]opencode.Rule {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.childRules[session])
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
	f.instructionDeleteTries = append(f.instructionDeleteTries, pathKey(r.URL.Path))
	var status int
	if pathKey(r.URL.Path) == "flow-owner" && f.legacyDeleteStatus != 0 {
		status = f.legacyDeleteStatus
	} else {
		status = f.instructionAnswer()
	}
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

// mcp records a tool server registration; mcpStatus refuses it.
func (f *fakeServe) mcp(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Config struct {
			Type        string            `json:"type"`
			Command     []string          `json:"command"`
			Environment map[string]string `json:"environment"`
		} `json:"config"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	if body.Config.Type != "local" {
		f.t.Errorf("mcp config type %q, want local", body.Config.Type)
	}
	f.mu.Lock()
	f.order = append(f.order, "mcp")
	status := f.mcpStatus
	if f.mcpStatusFor != nil {
		status = f.mcpStatusFor(len(f.mcps))
	}
	hold := len(f.mcps) == f.mcpHoldAt && f.mcpHold != nil
	f.mcps = append(f.mcps, mcpPut{name: pathKey(r.URL.Path), dir: r.URL.Query().Get("location[directory]"),
		command: body.Config.Command, env: body.Config.Environment})
	f.mu.Unlock()
	if hold {
		close(f.mcpHeld)
		select {
		case <-f.mcpHold:
		case <-r.Context().Done():
		}
	}
	answer(w, status)
	select {
	case f.mcpC <- struct{}{}:
	default: // more than a test waits for
	}
}

// mcpTaken waits for n more registrations than it waited for before.
func (f *fakeServe) mcpTaken(n int) {
	f.t.Helper()
	for i := range n {
		waittest.Recv(f.t, fmt.Sprintf("registration %d of %d", i+1, n), f.mcpC)
	}
}

// mcpDeleted are the tool server removals, in order.
func (f *fakeServe) mcpDeleted() []mcpPut {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.mcpDeletes)
}

// mcpPuts are the tool server registrations, in order.
func (f *fakeServe) mcpPuts() []mcpPut {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.mcps)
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
	status := 0
	if f.replyStatusFor != nil {
		status = f.replyStatusFor(len(f.decisions))
	}
	f.decisions = append(f.decisions, body.Decision)
	f.messages = append(f.messages, body.Message)
	f.replyPaths = append(f.replyPaths, r.URL.Path)
	hold := f.hold
	f.mu.Unlock()
	answer(w, status)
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
	status, gate, hold := f.eventStatus, f.gate, f.eventHold
	f.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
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
		ID       string                `json:"id"`
		Text     string                `json:"text"`
		Files    []opencode.PromptFile `json:"files"`
		Delivery string                `json:"delivery"`
		Metadata map[string]any        `json:"metadata"`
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
		// The same message again is the same message: answered, not run a second time. Measured (2.5.1): one the
		// server delivered already still resumes the session, an execution without a model call.
		again := f.delivered[body.ID]
		f.mu.Unlock()
		_, _ = io.WriteString(w, `{"data":{"id":"`+body.ID+`"}}`)
		if again {
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
		}
		return
	}
	n := len(f.prompts)
	delivery := cmp.Or(body.Delivery, "steer")
	f.prompts = append(f.prompts, promptPost{id: body.ID, text: body.Text, files: body.Files, delivery: body.Delivery,
		steered: body.Metadata["flow"] == "steer"})
	if f.connected == 0 {
		f.promptBeforeConnected = true
	}
	status := 0
	if f.promptStatusFor != nil {
		status = f.promptStatusFor(n)
	}
	drop := f.dropPromptFor != nil && f.dropPromptFor(n)
	onPrompt := f.onPrompt
	if status == 0 {
		f.seen[body.ID] = true
		payload := map[string]any{"text": body.Text}
		if body.Metadata != nil {
			payload["metadata"] = body.Metadata
		}
		f.pending = append(f.pending, map[string]any{"id": body.ID, "sessionID": f.sid, "type": "user",
			"delivery": delivery, "payload": payload, "time": map[string]any{"created": 1796218990989}})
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
	if drop {
		// A server that takes the request and never answers: the connection drops without a response. To the adapter
		// that is a call with no answer either way (not refused: it may have run), as a timed-out one, without a short
		// call timeout that would bound the calls meant to succeed too.
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			f.t.Errorf("prompt drop: %v", err)
			return
		}
		_ = conn.Close()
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
func (f *fakeServe) message(w http.ResponseWriter, r *http.Request) {
	if id := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/")[0]; id != f.sid {
		f.mu.Lock()
		list := f.messageBySession[id]
		if f.childMessageCalls == nil {
			f.childMessageCalls = map[string]int{}
		}
		f.childMessageCalls[id]++
		f.mu.Unlock()
		if list == nil {
			list = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": list, "cursor": map[string]any{}})
		return
	}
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

// childMessageCallCount is how often another session's message list was read.
func (f *fakeServe) childMessageCallCount(session string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.childMessageCalls[session]
}

func (f *fakeServe) messageCallCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.messageCalls
}

// activeList answers the sessions that execute now: this one while the test says it runs.
func (f *fakeServe) activeList(w http.ResponseWriter) {
	f.mu.Lock()
	n := f.activeCalls
	f.activeCalls++
	status, active := f.activeStatus, f.active
	if f.activeStatusFor != nil {
		status = f.activeStatusFor(n)
	}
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
	if forms, ok := f.pendingFormsBySession[id]; ok && kind == "form" {
		list = forms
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

// jobList answers the job list ("jobs" in the request order): the jobs the test set, for this session only.
func (f *fakeServe) jobList(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.order = append(f.order, "jobs")
	status, jobs, delay := f.jobsStatus, f.jobs, f.jobsDelay
	f.mu.Unlock()
	if q := r.URL.Query(); q.Get("sessionID") != f.sid || q.Get("descendants") != "true" {
		f.t.Errorf("job list %s, want this session's with its descendants", r.URL.RawQuery)
	}
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InternalError","message":"no"}`)
		return
	}
	if jobs == nil {
		jobs = []map[string]any{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": jobs})
}

// jobCancel answers a job's cancel ("jobcancel" in the request order) with 204, or the status the test set for it.
func (f *fakeServe) jobCancel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/experimental/job/"), "/cancel")
	f.mu.Lock()
	f.order = append(f.order, "jobcancel")
	f.jobCancels = append(f.jobCancels, id)
	status := 0
	if f.jobCancelStatusFor != nil {
		status = f.jobCancelStatusFor(id)
	}
	f.mu.Unlock()
	answer(w, status)
}

// jobCancelIDs are the job ids the cancels named, in order.
func (f *fakeServe) jobCancelIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.jobCancels)
}

// cancel answers the inbox DELETE: the queued prompt is dropped, or already gone.
func (f *fakeServe) cancel(w http.ResponseWriter, r *http.Request) {
	id := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
	if f.beforeCancel != nil {
		f.beforeCancel()
	}
	f.mu.Lock()
	f.order = append(f.order, "cancel")
	status := f.cancelStatus
	if f.cancelStatusFor != nil {
		status = f.cancelStatusFor(f.cancelCalls)
	}
	f.cancelCalls++
	if status == 0 {
		status = http.StatusNoContent
	}
	held := false
	if status/100 == 2 {
		f.cancels = append(f.cancels, id)
		// Measured (2.5.1): a pending item goes with session.inbox.cancelled, a delivered one without a frame.
		if i := slices.IndexFunc(f.pending, func(m map[string]any) bool { return m["id"] == id }); i >= 0 {
			f.pending = slices.Delete(f.pending, i, i+1)
			held = true
		}
	}
	f.mu.Unlock()
	if held {
		f.push(jsonFrame("session.inbox.cancelled", map[string]any{"sessionID": f.sid, "inboxID": id}))
	}
	w.WriteHeader(status)
}

// inboxList answers the inbox list: the pending items, in order.
func (f *fakeServe) inboxList(w http.ResponseWriter) {
	f.mu.Lock()
	f.order = append(f.order, "inbox")
	status := 0
	if f.inboxStatusFor != nil {
		status = f.inboxStatusFor(f.inboxCalls)
	}
	f.inboxCalls++
	list := slices.Clone(f.pending)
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

// pendingIDs are the ids of the inbox items the fake holds undelivered.
func (f *fakeServe) pendingIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, m := range f.pending {
		out = append(out, m["id"].(string))
	}
	return out
}

// deliver marks a pending item delivered as its frame goes out; called by push.
func (f *fakeServe) deliver(raw string) {
	var fr struct {
		Type string `json:"type"`
		Data struct {
			SessionID string `json:"sessionID"`
			InboxID   string `json:"inboxID"`
		} `json:"data"`
	}
	if json.Unmarshal([]byte(raw), &fr) != nil || fr.Type != "session.inbox.delivered" || fr.Data.SessionID != f.sid {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending = slices.DeleteFunc(f.pending, func(m map[string]any) bool { return m["id"] == fr.Data.InboxID })
	f.delivered[fr.Data.InboxID] = true
}

func (f *fakeServe) interrupt(w http.ResponseWriter, r *http.Request) {
	if id := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/session/"), "/")[0]; id != f.sid {
		f.childInterrupt(w, id)
		return
	}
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
	onInterrupt, before := f.onInterrupt, f.beforeInterrupt
	f.mu.Unlock()
	if before != nil {
		before(n)
	}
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

// childInterrupt answers the interrupt of another session than this one (a subagent's): "interrupt <id>" in the request
// order, its own status and answer, and the hook that pushes what the server sends for it. The parent's count and
// knobs are not touched.
func (f *fakeServe) childInterrupt(w http.ResponseWriter, id string) {
	f.mu.Lock()
	f.order = append(f.order, "interrupt "+id)
	status := f.childInterruptStatus[id]
	onChild := f.onChildInterrupt
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InterruptError","message":"no"}`)
		return
	}
	_, _ = io.WriteString(w, `{"interrupted":true}`)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	if onChild != nil {
		onChild(id)
	}
}

// dropJobOnStop takes a child's job off the job list once the child's interrupt was answered, as the server's list
// drops a stopped child.
func (f *fakeServe) dropJobOnStop() {
	f.onChildInterrupt = func(session string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.jobs = slices.DeleteFunc(slices.Clone(f.jobs), func(j map[string]any) bool { return j["id"] == session })
	}
}

// childInterrupts are the sessions other than this one whose interrupt was asked, in order.
func (f *fakeServe) childInterrupts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, o := range f.order {
		if id, ok := strings.CutPrefix(o, "interrupt "); ok {
			out = append(out, id)
		}
	}
	return out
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
	f.deliver(raw)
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

// replayAll pushes every frame of a recording that holds more than one session, after its server.connected: frames of
// the parent session rewritten to this rig's session id and the prompt's inbox id, a child's and frames without a
// session kept as recorded.
func (f *fakeServe) replayAll(frames []fixtureFrame, parentID, oldInbox, inboxID string) {
	for _, fr := range frames {
		if fr.typ == "server.connected" {
			continue
		}
		raw := strings.ReplaceAll(fr.raw, parentID, f.sid)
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

// promptFiles are the files of the accepted prompts, one list per prompt.
func (f *fakeServe) promptFiles() [][]opencode.PromptFile {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([][]opencode.PromptFile, len(f.prompts))
	for i, p := range f.prompts {
		out[i] = p.files
	}
	return out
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

// legacyDeletes is how many DELETEs went for the legacy key, refused ones included.
func (f *fakeServe) legacyDeletes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, k := range f.instructionDeleteTries {
		if k == "flow-owner" {
			n++
		}
	}
	return n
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
	// mode and effort are the settings the host starts with; an empty mode is auto.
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
	// mcpCommand is the flow tool server's command the adapter gets; nil for none.
	mcpCommand []string
	// mcpEnv is the flow tool server's environment the adapter gets; nil for none.
	mcpEnv map[string]string
	// implementer makes the session another's implementer.
	implementer bool
	// reviewer is the review role of a session that reviews another's work; "" for none.
	reviewer string
	// reportTimeout is the adapter's wait for a subagent's report run; zero is its default.
	reportTimeout time.Duration
	// attachmentsDir is the attachments directory the adapter gets; "" for none.
	attachmentsDir string
	// callTimeout bounds each of the client's calls; zero is opencode.CallTimeout.
	callTimeout time.Duration
	// admitSocket is flowd's socket the adapter sends admit.cancel to; "" for none.
	admitSocket string
	// The adapter's bounds (the opencode.Config fields of the same name); zero is the package's default.
	deliverTimeout  time.Duration
	interruptGrace  time.Duration
	resyncTimeout   time.Duration
	jobListTimeout  time.Duration
	reportStopBound time.Duration
	shellStopWait   time.Duration
	shellKillGrace  time.Duration
	shellTimeout    time.Duration
	shellProbe      time.Duration
	orphanPoll      time.Duration
}

type rig struct {
	t       *testing.T
	h       *host.Host
	f       *fakeServe
	logPath string
	journal *syncBuffer
	cancel  context.CancelFunc
	done    chan error
	// logMu guards the decoded log: events.jsonl is append-only, so each read decodes only the bytes after logOff.
	logMu  sync.Mutex
	logEvs []event.Event
	logOff int64
}

func newRig(t *testing.T, o opts) *rig {
	t.Helper()
	r, _ := buildRig(t, o)
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { r.done <- r.h.Pump(ctx) }()
	t.Cleanup(func() { r.stop() })
	return r
}

// buildRig builds the adapter and its host; nothing runs yet.
func buildRig(t *testing.T, o opts) (*rig, *opencode.Adapter) {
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
		mode = event.PermissionModeAuto
	}
	m := model
	if o.defaultModel {
		m = ""
	}
	if o.staticModel != "" {
		m = o.staticModel
	}
	client := opencode.NewClient(o.serve.URL(), password)
	if o.callTimeout != 0 {
		client = client.WithCallTimeout(o.callTimeout)
	}
	a := opencode.New(opencode.Config{
		Client:  client,
		Session: sid, Dir: dir, Model: m, Title: "flow probe", Reconnect: o.reconnect, Log: log,
		Mode: mode, ModeCap: event.PermissionModeAuto, Effort: o.effort, State: o.state,
		OwnerPrompt: o.ownerPrompt, MCPCommand: o.mcpCommand, MCPEnv: o.mcpEnv, ReportTimeout: o.reportTimeout,
		AttachmentsDir: o.attachmentsDir, Implementer: o.implementer, Reviewer: o.reviewer,
		DeliverTimeout: o.deliverTimeout, InterruptGrace: o.interruptGrace, ResyncTimeout: o.resyncTimeout,
		JobListTimeout: o.jobListTimeout, ReportStopBound: o.reportStopBound, ShellStopWait: o.shellStopWait,
		ShellKillGrace: o.shellKillGrace, ShellProbe: o.shellProbe, OrphanPoll: o.orphanPoll,
		ShellTimeout: o.shellTimeout, AdmitSocket: o.admitSocket,
	})
	spec := host.Spec{Session: flowdproto.SessionSpec{ID: sid, Name: "probe", Provider: event.ProviderOpencode,
		Model: m, Mode: mode, ModeCap: event.PermissionModeAuto, Effort: o.effort}, Dir: dir}
	logPath := filepath.Join(dir, "events.jsonl")
	h, err := host.New(host.Config{Spec: spec, LogPath: logPath, Adapter: a, Version: "test", Log: log, Root: dir})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{t: t, h: h, f: o.serve, logPath: logPath, journal: journal, done: make(chan error, 1)}, a
}

// stop ends the host as Run does on ctx; it returns how long the adapter took.
func (r *rig) stop() time.Duration {
	if r.cancel == nil {
		return 0
	}
	t0 := time.Now()
	r.cancel()
	if err := waittest.Recv(r.t, "the adapter to stop", r.done); err != nil {
		r.t.Errorf("pump: %v", err)
	}
	_ = r.h.Close()
	r.cancel = nil
	return time.Since(t0)
}

// events returns the log's complete events. It decodes only what was appended since the last call (the log is
// append-only); a log that shrank is read again from the start. The caller gets its own copy.
func (r *rig) events() []event.Event {
	r.t.Helper()
	r.logMu.Lock()
	defer r.logMu.Unlock()
	f, err := os.Open(r.logPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		r.t.Fatal(err)
	}
	if st.Size() < r.logOff {
		r.logEvs, r.logOff = nil, 0
	}
	if st.Size() > r.logOff {
		if _, err := f.Seek(r.logOff, io.SeekStart); err != nil {
			r.t.Fatal(err)
		}
		br := bufio.NewReaderSize(f, 64<<10)
		for {
			// A line without its '\n' is still being written: it is read on a later call.
			line, err := br.ReadBytes('\n')
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				r.t.Fatal(err)
			}
			e, err := event.ParseLine(bytes.Clone(line))
			if err != nil {
				r.t.Fatal(err)
			}
			r.logEvs = append(r.logEvs, e)
			r.logOff += int64(len(line))
		}
	}
	return slices.Clone(r.logEvs)
}

// waitLog polls the log until done reports true for its events and returns them; a hang fails the test with what and
// the event kinds logged by then.
func (r *rig) waitLog(what string, done func([]event.Event) bool) []event.Event {
	r.t.Helper()
	var evs []event.Event
	reached := false
	defer func() {
		if !reached {
			r.t.Logf("events: %v", kinds(evs))
		}
	}()
	waittest.For(r.t, what, func() bool {
		evs = r.events()
		return done(evs)
	})
	reached = true
	return evs
}

func (r *rig) waitKind(kind event.EventKind, n int) []event.Event {
	r.t.Helper()
	return r.waitLog(fmt.Sprintf("%d× %s", n, kind), func(evs []event.Event) bool { return count(evs, kind) >= n })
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
	return r.waitLog(fmt.Sprintf("notice %q", code), func(evs []event.Event) bool {
		return slices.ContainsFunc(notices(r.t, evs), func(n event.Notice) bool { return n.Code == code })
	})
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
	waittest.For(t, what, cond)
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

// secretRule, then planDeny (a session in plan mode: planAsk), are the rules every mode's list ends with: a
// request_secret call always asks the owner, a propose_plan call only in plan mode.
var (
	secretRule = opencode.Rule{Action: "flow_request_secret", Resource: "*", Effect: "ask"}
	planAsk    = opencode.Rule{Action: "flow_propose_plan", Resource: "*", Effect: "ask"}
	planDeny   = opencode.Rule{Action: "flow_propose_plan", Resource: "*", Effect: "deny"}
)

// planRules is what plan sends: file changes denied, nothing else but the flow tools' rules, since the plan agent
// decides what it touches and its children inherit the deny. childPlanRules is what a child gets.
var (
	planRules      = []opencode.Rule{{Action: "edit", Resource: "*", Effect: "deny"}, secretRule, planAsk}
	childPlanRules = []opencode.Rule{{Action: "edit", Resource: "*", Effect: "deny"}, secretRule, planDeny}
)

// autoRules is auto's: the flow tools' rules alone.
var autoRules = []opencode.Rule{secretRule, planDeny}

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
	t.Parallel()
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
		event.KindAssistantText, event.KindContextUpdated, event.KindTurnEnded}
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
	// Steer, named: a queued prompt would go behind the steer items already pending (the owner's shell results).
	r.f.mu.Lock()
	p := r.f.prompts[0]
	r.f.mu.Unlock()
	if p.delivery != "steer" || p.steered {
		t.Errorf("delivery %q, steered %v: want steer, unmarked", p.delivery, p.steered)
	}
}

// A second turn in the same session creates nothing and opens its text blocks as its own frames say.
func TestSecondTurn(t *testing.T) {
	t.Parallel()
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

// contextEvents are the context.updated payloads in the log, in order.
func contextEvents(t *testing.T, evs []event.Event) []event.ContextUsage {
	t.Helper()
	var out []event.ContextUsage
	for _, e := range evs {
		if e.Kind != event.KindContextUpdated {
			continue
		}
		var c event.ContextUsage
		if err := json.Unmarshal(e.Data, &c); err != nil {
			t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

// The recorded turn reports its context window with the limit the server's model list gives its model: the input
// limit over the context window. The list is read once, in the background.
func TestContextWindowWithLimit(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.modelList = []map[string]any{
		{"id": "deepseek/deepseek-flash", "modelID": "deepseek-flash", "providerID": "deepseek",
			"limit": map[string]any{"context": 128000, "input": 100000, "output": 8000}},
		{"id": "deepseek/deepseek-other", "modelID": "deepseek-other", "providerID": "deepseek",
			"limit": map[string]any{"context": 64000}},
	}
	r := newRig(t, opts{serve: f})
	waitFor(t, "the model list read", func() bool { return f.modelListCount() >= 1 })
	r.send("m1", "hello")
	evs := r.waitKind(event.KindTurnEnded, 1)
	want := event.ContextUsage{Tokens: 8849 + 5120, Limit: 100000}
	if got := contextEvents(t, evs); len(got) != 1 || got[0] != want {
		t.Errorf("context.updated %+v, want %+v", got, want)
	}
	te := lastTurnEnded(t, evs)
	if te.Context == nil || *te.Context != want {
		t.Errorf("turn.ended context %+v, want %+v", te.Context, want)
	}
	if n := f.modelListCount(); n != 1 {
		t.Errorf("%d model list reads, want one: the step's model is in it", n)
	}
	// The list is the session directory's: a project's own provider config adds models.
	wantURI := "/api/model?" + url.Values{"location[directory]": {filepath.Dir(r.logPath)}}.Encode()
	if got := f.modelListRequests(); len(got) != 1 || got[0] != wantURI {
		t.Errorf("model list requests %v, want %s", got, wantURI)
	}
	if strings.Contains(r.journal.String(), "opencode model limits not read") {
		t.Errorf("a warning for a list that was read: %s", r.journal.String())
	}
}

// A model list the server refuses leaves the limit unknown: the turn runs as before, its context window carries no
// limit, and the failure is logged once. A failed ask leaves the model to its next step: at most one ask per step, never
// a loop.
func TestContextWindowLimitsRefused(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.modelListStatus = http.StatusInternalServerError
	f.assistantID = func(n int) string { return fmt.Sprintf("msg_turn%d", n) }
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.send("m2", "two")
	evs := r.waitKind(event.KindTurnEnded, 2)
	te := lastTurnEnded(t, evs)
	want := event.ContextUsage{Tokens: 8849 + 5120}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || te.Context == nil || *te.Context != want {
		t.Errorf("turn.ended %+v context %+v, want %+v", te, te.Context, want)
	}
	// The second turn's step brings the same value: nothing changed, so only the first turn reports it.
	if got := contextEvents(t, evs); len(got) != 1 || got[0] != want {
		t.Errorf("context.updated %+v, want one without a limit", got)
	}
	// The first read, then one per step that found no call in flight: two steps, so two or three reads.
	if n := f.modelListCount(); n < 2 || n > 3 {
		t.Errorf("%d model list reads, want the first and at most one per step", n)
	}
	if n := strings.Count(r.journal.String(), "opencode model limits not read"); n != 1 {
		t.Errorf("%d warnings for the refused list, want one: %s", n, r.journal.String())
	}
	if findNotice(t, evs, "provider_error") != nil {
		t.Error("a refused model list became a notice")
	}
}

// A failed ask does not use up the model's one retry: the next step on the model asks again and gets the limit, and
// the failure is logged once.
func TestContextWindowLimitAskedAgainAfterFailure(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	// The run's first read lacks the model, the first step's ask fails, the next step's holds it.
	f.modelListStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.modelListFor = func(n int) []map[string]any {
		if n >= 2 {
			return deepseekModels
		}
		return nil
	}
	f.assistantID = func(n int) string { return fmt.Sprintf("msg_turn%d", n) }
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	waitFor(t, "the failed ask logged", func() bool {
		return strings.Contains(r.journal.String(), "opencode model limits not read")
	})
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	waitFor(t, "the step's ask again", func() bool { return f.modelListCount() == 3 })
	// A third turn on the same model finds the limit and asks for nothing more.
	r.send("m3", "three")
	evs := r.waitKind(event.KindTurnEnded, 3)
	want := event.ContextUsage{Tokens: 8849 + 5120, Limit: 1048576}
	if te := lastTurnEnded(t, evs); te.Context == nil || *te.Context != want {
		t.Errorf("turn.ended context %+v, want %+v", te.Context, want)
	}
	if got := contextEvents(t, evs); len(got) == 0 || got[len(got)-1] != want {
		t.Errorf("context.updated %+v, want the last with the limit", got)
	}
	if n := f.modelListCount(); n != 3 {
		t.Errorf("%d model list reads, want three", n)
	}
	if n := strings.Count(r.journal.String(), "opencode model limits not read"); n != 1 {
		t.Errorf("%d warnings, want one", n)
	}
}

// A model the turn learns only from the record (the break took the step's start frame) is asked for too.
func TestContextWindowModelFromRecord(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = turnRecord(withPrompt(readMessageList(t)))
	f.onPrompt = func(int, string) {}
	f.modelListFor = func(n int) []map[string]any {
		if n >= 1 {
			return deepseekModels
		}
		return nil
	}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	waitFor(t, "the run's first read", func() bool { return f.modelListCount() == 1 })
	// The break comes before the first step's start: only the record names the model.
	s.upTo("session.inbox.delivered")
	f.closeStreams()
	r.waitKind(event.KindTurnEnded, 1)
	waitFor(t, "the record's model asked for", func() bool { return f.modelListCount() == 2 })
	// The limit follows the record's value as its own context.updated once it lands.
	var got []event.ContextUsage
	waitFor(t, "the limit announced", func() bool {
		got = contextEvents(t, r.events())
		return len(got) > 0 && got[len(got)-1].Limit == 1048576
	})
	if len(got) != 2 || got[0].Limit != 0 || got[0].Tokens != got[1].Tokens {
		t.Errorf("context.updated %+v, want the record's value, then the same with the limit", got)
	}
}

// contextKinds are the turns' events of the context window and the turn ends, in order: what a late limit test reads.
func contextKinds(evs []event.Event) []event.EventKind {
	var out []event.EventKind
	for _, e := range evs {
		if e.Kind == event.KindContextUpdated || e.Kind == event.KindTurnEnded {
			out = append(out, e.Kind)
		}
	}
	return out
}

// A limit that lands after the step's value went out without it is announced at once inside the turn, and the turn's
// end carries it.
func TestContextWindowLateLimitInTurn(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.modelListFor = func(n int) []map[string]any {
		if n >= 1 {
			return deepseekModels
		}
		return nil
	}
	f.modelListHold = make(chan struct{})
	f.onPrompt = func(_ int, prompt string) { f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded") }
	r := newRig(t, opts{serve: f})
	r.send("m1", "hello")
	r.waitKind(event.KindContextUpdated, 1)
	waitFor(t, "the step's model asked for", func() bool { return f.modelListCount() == 2 })
	close(f.modelListHold)
	r.waitKind(event.KindContextUpdated, 2)
	f.sendFixture(fixtureMessage, "msg_m1", "session.execution.succeeded", "")
	evs := r.waitKind(event.KindTurnEnded, 1)
	want := event.ContextUsage{Tokens: 8849 + 5120, Limit: 1048576}
	got := contextEvents(t, evs)
	if len(got) != 2 || got[0] != (event.ContextUsage{Tokens: want.Tokens}) || got[1] != want {
		t.Errorf("context.updated %+v, want the value, then the same with the limit", got)
	}
	for _, e := range evs {
		if e.Kind == event.KindContextUpdated && e.Turn != "t-1" {
			t.Errorf("context.updated in turn %q, want t-1", e.Turn)
		}
	}
	if te := lastTurnEnded(t, evs); te.Context == nil || *te.Context != want {
		t.Errorf("turn.ended context %+v, want %+v", te.Context, want)
	}
}

// A step that starts while the run's first limits call is still in flight gets its model asked for once that answer
// is in and lacks it; the late limit is announced inside the turn, and the turn's end carries it.
func TestContextWindowLateLimitStepDuringFirstAsk(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.modelListFor = func(n int) []map[string]any {
		if n >= 1 {
			return deepseekModels
		}
		return nil
	}
	f.modelListFirstHold = make(chan struct{})
	f.onPrompt = func(_ int, prompt string) { f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded") }
	r := newRig(t, opts{serve: f})
	waitFor(t, "the run's first ask", func() bool { return f.modelListCount() == 1 })
	r.send("m1", "hello")
	r.waitKind(event.KindContextUpdated, 1)
	if n := f.modelListCount(); n != 1 {
		t.Fatalf("model list calls %d before the first answer, want 1", n)
	}
	close(f.modelListFirstHold)
	waitFor(t, "the step's model asked for", func() bool { return f.modelListCount() == 2 })
	r.waitKind(event.KindContextUpdated, 2)
	f.sendFixture(fixtureMessage, "msg_m1", "session.execution.succeeded", "")
	evs := r.waitKind(event.KindTurnEnded, 1)
	want := event.ContextUsage{Tokens: 8849 + 5120, Limit: 1048576}
	got := contextEvents(t, evs)
	if len(got) != 2 || got[0] != (event.ContextUsage{Tokens: want.Tokens}) || got[1] != want {
		t.Errorf("context.updated %+v, want the value, then the same with the limit", got)
	}
	for _, e := range evs {
		if e.Kind == event.KindContextUpdated && e.Turn != "t-1" {
			t.Errorf("context.updated in turn %q, want t-1", e.Turn)
		}
	}
	if te := lastTurnEnded(t, evs); te.Context == nil || *te.Context != want {
		t.Errorf("turn.ended context %+v, want %+v", te.Context, want)
	}
}

// Later steps on other models during the run's first call do not cost the earlier step's model its ask: the answer
// holds one of them, and the two it lacks are asked for with a single call.
func TestContextWindowLateLimitTwoStepsDuringFirstAsk(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.modelListFor = func(n int) []map[string]any {
		if n >= 1 {
			return deepseekModels
		}
		return nil // the default list: it holds fake/fake-model, not the recorded turns' model
	}
	f.modelListFirstHold = make(chan struct{})
	var started string
	for _, fr := range f.frames {
		if fr.session == fixtureID && fr.typ == "session.step.started" {
			started = fr.raw
		}
	}
	if started == "" {
		t.Fatal("the recording has no step start")
	}
	other := strings.ReplaceAll(started, `"id":"deepseek-flash","providerID":"deepseek"`,
		`"id":"fake-model","providerID":"fake"`)
	other = strings.ReplaceAll(other, fixtureMessage, "msg_other")
	other = strings.ReplaceAll(other, fixtureID, f.sid)
	if !strings.Contains(other, `"providerID":"fake"`) {
		t.Fatal("the step start names no model to rewrite")
	}
	// A model no list holds: the follow-up answer lacks it as well.
	unlisted := strings.ReplaceAll(other, `"id":"fake-model","providerID":"fake"`,
		`"id":"unlisted-model","providerID":"unlisted"`)
	unlisted = strings.ReplaceAll(unlisted, "msg_other", "msg_unlisted")
	f.onPrompt = func(_ int, prompt string) {
		f.sendFixture(fixtureMessage, prompt, "", "session.text.started")
		f.push(other)
		f.push(unlisted)
		f.sendFixture(fixtureMessage, prompt, "session.text.started", "session.execution.succeeded")
	}
	r := newRig(t, opts{serve: f})
	waitFor(t, "the run's first ask", func() bool { return f.modelListCount() == 1 })
	r.send("m1", "hello")
	r.waitKind(event.KindContextUpdated, 1)
	if n := f.modelListCount(); n != 1 {
		t.Fatalf("model list calls %d before the first answer, want 1", n)
	}
	close(f.modelListFirstHold)
	waitFor(t, "the missing models asked for", func() bool { return f.modelListCount() == 2 })
	r.waitKind(event.KindContextUpdated, 2)
	f.sendFixture(fixtureMessage, "msg_m1", "session.execution.succeeded", "")
	evs := r.waitKind(event.KindTurnEnded, 1)
	want := event.ContextUsage{Tokens: 8849 + 5120, Limit: 1048576}
	if got := contextEvents(t, evs); len(got) != 2 || got[1] != want {
		t.Errorf("context.updated %+v, want the late one %+v", got, want)
	}
	if n := f.modelListCount(); n != 2 {
		t.Errorf("%d model list reads, want two: the first and one follow-up for both missing models", n)
	}
}

// A failed first call drops the model a step named while it was in flight: nothing asks the failing server again at
// once, and the next step on that model asks.
func TestContextWindowFailedFirstAskWaitsForStep(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.modelListStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.modelListFirstHold = make(chan struct{})
	f.assistantID = func(n int) string { return fmt.Sprintf("msg_turn%d", n) }
	r := newRig(t, opts{serve: f})
	waitFor(t, "the run's first ask", func() bool { return f.modelListCount() == 1 })
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	close(f.modelListFirstHold)
	waitFor(t, "the failed ask logged", func() bool {
		return strings.Contains(r.journal.String(), "opencode model limits not read")
	})
	if n := f.modelListCount(); n != 1 {
		t.Fatalf("%d model list reads after the failure, want one", n)
	}
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	waitFor(t, "the next step's ask", func() bool { return f.modelListCount() == 2 })
	r.send("m3", "three")
	r.waitKind(event.KindTurnEnded, 3)
	waitFor(t, "the third turn's step asks", func() bool { return f.modelListCount() == 3 })
}

// A limit that lands after the turn ended is announced between turns; the ended turn keeps what it was written with,
// and the next turn carries the limit without asking again.
func TestContextWindowLateLimitBetweenTurns(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.modelListFor = func(n int) []map[string]any {
		if n >= 1 {
			return deepseekModels
		}
		return nil
	}
	f.modelListHold = make(chan struct{})
	f.assistantID = func(n int) string { return fmt.Sprintf("msg_turn%d", n) }
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	waitFor(t, "the step's model asked for", func() bool { return f.modelListCount() == 2 })
	close(f.modelListHold)
	r.waitKind(event.KindContextUpdated, 2)
	r.send("m2", "two")
	evs := r.waitKind(event.KindTurnEnded, 2)
	wantKinds := []event.EventKind{event.KindContextUpdated, event.KindTurnEnded, event.KindContextUpdated,
		event.KindTurnEnded}
	if got := contextKinds(evs); !slices.Equal(got, wantKinds) {
		t.Errorf("events %v, want %v: the second turn's step changes nothing", got, wantKinds)
	}
	want := event.ContextUsage{Tokens: 8849 + 5120, Limit: 1048576}
	if got := contextEvents(t, evs); len(got) != 2 || got[1] != want {
		t.Errorf("context.updated %+v, want the late one %+v", got, want)
	}
	var ends []event.TurnEnded
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			var te event.TurnEnded
			_ = json.Unmarshal(e.Data, &te)
			ends = append(ends, te)
		}
	}
	if ends[0].Context == nil || ends[0].Context.Limit != 0 {
		t.Errorf("first turn.ended context %+v, want it as written, without the limit", ends[0].Context)
	}
	if ends[1].Context == nil || *ends[1].Context != want {
		t.Errorf("second turn.ended context %+v, want %+v", ends[1].Context, want)
	}
	if n := f.modelListCount(); n != 2 {
		t.Errorf("%d model list reads, want two: the second turn's model is known", n)
	}
}

// A list that keeps failing is asked once per turn for the model, not once per step: the recorded tool turn has three
// steps and makes one request, the next turn one more.
func TestContextWindowAskOncePerTurn(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.modelListStatus = http.StatusInternalServerError
	frames := readFrames(t, toolTurn)
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.replay(frames, toolTurnSID, toolTurnInbox, prompt, "session.execution.succeeded")
			return
		}
		f.sendFixture("msg_second", prompt, "", "")
	}
	r := newRig(t, opts{serve: f})
	waitFor(t, "the run's first read failed", func() bool {
		return strings.Contains(r.journal.String(), "opencode model limits not read")
	})
	r.send("m1", "probe")
	r.waitKind(event.KindTurnEnded, 1)
	waitFor(t, "the turn's ask reached the server", func() bool { return f.modelListCount() >= 2 })
	if n := f.modelListCount(); n != 2 {
		t.Errorf("%d model list reads after a three-step turn, want the first and one for the turn", n)
	}
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	waitFor(t, "the next turn's ask", func() bool { return f.modelListCount() == 3 })
	if n := strings.Count(r.journal.String(), "opencode model limits not read"); n != 1 {
		t.Errorf("%d warnings, want one", n)
	}
}

// The default model list reads fine but lacks the recorded turn's model, and an empty list reads fine too: the context
// window carries no limit, the step's model is asked for once more, and nothing is logged.
func TestContextWindowModelNotListed(t *testing.T) {
	t.Parallel()
	t.Run("empty list", func(t *testing.T) {
		f := newFake(t)
		f.modelList = []map[string]any{}
		r := newRig(t, opts{serve: f})
		r.send("m1", "hello")
		r.waitKind(event.KindTurnEnded, 1)
		waitFor(t, "the step's model asked for", func() bool { return f.modelListCount() == 2 })
		if strings.Contains(r.journal.String(), "opencode model limits not read") {
			t.Errorf("a warning for an empty list: %s", r.journal.String())
		}
	})
	f := newFake(t)
	r := newRig(t, opts{serve: f})
	r.send("m1", "hello")
	evs := r.waitKind(event.KindTurnEnded, 1)
	want := event.ContextUsage{Tokens: 8849 + 5120}
	if te := lastTurnEnded(t, evs); te.Context == nil || *te.Context != want {
		t.Errorf("turn.ended context %+v, want %+v", te.Context, want)
	}
	waitFor(t, "the step's model asked for", func() bool { return f.modelListCount() == 2 })
	if strings.Contains(r.journal.String(), "opencode model limits not read") {
		t.Errorf("a warning for a list that was read: %s", r.journal.String())
	}
}

// A settings.set before the first turn has no session to apply to: the create carries it.
func TestSettingsBeforeTheFirstTurn(t *testing.T) {
	t.Parallel()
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
	if b.Permissions == nil || !slices.Equal(*b.Permissions, planRules) {
		t.Errorf("rules %+v, want the plan list", b.Permissions)
	}
	if b.Model == nil || b.Model.Variant != "max" {
		t.Errorf("model %+v, want deepseek-flash at max", b.Model)
	}
}

// The create carries the mode's agent and rules and the model with the variant the effort names.
func TestCreateCarriesSettings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mode    event.PermissionMode
		effort  event.Effort
		agent   string
		rules   []opencode.Rule
		variant string
	}{
		{"plan runs the plan agent with edits denied", event.PermissionModePlan, event.EffortDefault, "plan", planRules,
			"high"},
		{"auto runs build with the flow tools' rules alone", event.PermissionModeAuto, event.EffortDefault, "build",
			autoRules, "high"},
		{"low effort runs at low", event.PermissionModeAuto, event.EffortLow, "build", autoRules, "low"},
		{"max effort runs at max", event.PermissionModeAuto, event.EffortMax, "build", autoRules, "max"},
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
			wantModel := opencode.Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: tc.variant}
			if b.Model == nil || *b.Model != wantModel {
				t.Errorf("model %+v, want %+v", b.Model, wantModel)
			}
		})
	}
}

// DeepSeek runs at the variant its effort names, and another provider at its own default: both the create and the
// model setter carry that.
func TestModelVariant(t *testing.T) {
	t.Parallel()
	for effort, variant := range map[event.Effort]string{event.EffortDefault: "high", event.EffortLow: "low",
		event.EffortXhigh: "high", event.EffortMax: "max"} {
		wantDeepSeek := opencode.Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: variant}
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
// the host does not exist yet when the adapter is built. A restarted run takes its settings this way, so the model call
// that applies them to the session found again names the stored effort's variant.
func TestStateWinsOverConfig(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	var calls atomic.Int32
	state := func() opencode.State {
		calls.Add(1)
		return opencode.State{Model: model, Effort: event.EffortLow, Mode: event.PermissionModeAuto,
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
	if b.Permissions == nil || !slices.Equal(*b.Permissions, autoRules) {
		t.Errorf("rules %+v, want auto's", b.Permissions)
	}
	want := opencode.Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: "low"}
	if b.Model == nil || *b.Model != want {
		t.Errorf("model %+v, want %+v", b.Model, want)
	}
	if got := f.modelCalls(); len(got) != 1 || got[0] != want {
		t.Errorf("model calls %+v, want %+v", got, want)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("the state was read %d times in one run, want one", n)
	}
}

// A session found again holds the settings of its last life, so the first create also sets agent, rules and model;
// the second turn sets nothing.
func TestFirstEnsureAppliesSettingsOnce(t *testing.T) {
	t.Parallel()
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
	if got := f.ruleLists(); len(got) != 1 || !slices.Equal(got[0], autoRules) {
		t.Errorf("rule sets %+v, want the auto rules once", got)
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

// ownerPromptText is the preferences as text, in the shape host.OwnerPrompt hands them over.
const ownerPromptText = "# Preferences\n\nAnswer in German. Keep umlauts. Use du, never Sie."

// The preferences reach the session as one instruction entry at the first ensure, the text as it came; a second turn
// sets nothing. The entry under the legacy key goes at the ensure, the current one never with a prompt.
func TestOwnerInstruction(t *testing.T) {
	t.Parallel()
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
	if len(got) != 1 || got[0].key != "flow-preferences" {
		t.Fatalf("instruction sets %+v, want flow-preferences once", got)
	}
	if got[0].value != ownerPromptText {
		t.Errorf("instruction %q, want %q", got[0].value, ownerPromptText)
	}
	if got := f.instructionDeleteKeys(); !slices.Equal(got, []string{"flow-owner", "flow-tools", "flow-plan"}) {
		t.Errorf("removals %v, want flow-owner, flow-tools and flow-plan, no flow-preferences with a prompt", got)
	}
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	if n := len(f.instructionSets()); n != 1 {
		t.Errorf("%d instruction sets after the second turn, want one", n)
	}
	if got := f.instructionDeleteKeys(); slices.Contains(got, "flow-preferences") {
		t.Errorf("removals %v after the second turn, want no flow-preferences", got)
	}
	if n := f.legacyDeletes(); n != 1 {
		t.Errorf("%d removals of the legacy entry over two turns, want one", n)
	}
}

// Without preferences the entry goes at the first ensure: a session found again must not keep an earlier life's text.
func TestOwnerInstructionRemoved(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	if got := f.instructionDeleteKeys(); !slices.Equal(got, []string{"flow-owner", "flow-preferences", "flow-tools", "flow-plan"}) {
		t.Errorf("removals %v, want flow-owner, flow-preferences, flow-tools and flow-plan once", got)
	}
	if n := len(f.instructionSets()); n != 0 {
		t.Errorf("%d instruction sets, want none without a prompt", n)
	}
}

// A refused removal of the legacy entry is logged and leaves the turn going: the preferences are still set. The next
// turn tries it again, and once it went, no later turn does.
func TestLegacyOwnerInstructionRemovalFailure(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.assistantID = func(n int) string {
		if n == 0 {
			return fixtureMessage
		}
		return fmt.Sprintf("msg_turn%d", n)
	}
	f.instructionStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f, ownerPrompt: ownerPromptText})
	r.send("m1", "hello")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := f.promptCount(); n != 1 {
		t.Errorf("%d prompts, want the turn's one", n)
	}
	if got := f.instructionSets(); len(got) != 1 || got[0].key != "flow-preferences" {
		t.Errorf("instruction sets %+v, want flow-preferences once", got)
	}
	if !strings.Contains(r.journal.String(), "opencode legacy owner instruction not removed") {
		t.Errorf("no warning for the refused removal: %s", r.journal.String())
	}
	if n := f.legacyDeletes(); n != 1 {
		t.Errorf("%d removals of the legacy entry after the first turn, want one", n)
	}
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	if n := f.legacyDeletes(); n != 2 {
		t.Errorf("%d removals of the legacy entry after the second turn, want the retry", n)
	}
	if got := f.instructionDeleteKeys(); !slices.Contains(got, "flow-owner") {
		t.Errorf("removals %v, want flow-owner after the retry", got)
	}
	r.send("m3", "three")
	r.waitKind(event.KindTurnEnded, 3)
	if n := f.legacyDeletes(); n != 2 {
		t.Errorf("%d removals of the legacy entry after the third turn, want none after the success", n)
	}
}

// The legacy entry's removal ends for good after a refusal other than 404 (one DELETE over three turns), or after three
// failures (three DELETEs over five turns); the turns go on either way, and the give-up is logged once.
func TestLegacyOwnerInstructionRemovalGivesUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status, turns, want int
	}{
		{http.StatusMethodNotAllowed, 3, 1},
		{http.StatusInternalServerError, 5, 3},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.assistantID = func(n int) string {
				if n == 0 {
					return fixtureMessage
				}
				return fmt.Sprintf("msg_turn%d", n)
			}
			f.legacyDeleteStatus = tc.status
			r := newRig(t, opts{serve: f, ownerPrompt: ownerPromptText})
			for i := 1; i <= tc.turns; i++ {
				r.send(fmt.Sprintf("m%d", i), "go")
				if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, i)); te.Outcome != event.TurnOutcomeCompleted {
					t.Errorf("turn %d ended %+v", i, te)
				}
			}
			if n := f.legacyDeletes(); n != tc.want {
				t.Errorf("%d removals of the legacy entry over %d turns, want %d", n, tc.turns, tc.want)
			}
			if n := strings.Count(r.journal.String(), "not removed, giving up"); n != 1 {
				t.Errorf("give-up logged %d times, want once: %s", n, r.journal.String())
			}
		})
	}
}

// An instruction entry the server refuses fails the turn before the prompt, like the other setters that make a
// session's settings its own.
func TestOwnerInstructionFailure(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// flowdMCP is the tool server command the MCP tests hand the adapter.
var flowdMCP = []string{"/opt/flow/bin/flowd", "mcp"}

// Every connect registers the flow tool server for the session's directory, with its environment: a reconnect does
// it again, since a restarted serve has forgotten it.
func TestMCPRegisteredOnConnect(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	env := map[string]string{"BACKEND_SESSION_ID": sid, "BACKEND_PROJECT_ID": "p1"}
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP, mcpEnv: env})
	dir := filepath.Dir(r.logPath)
	f.mcpTaken(1)
	got := f.mcpPuts()[0]
	if got.name != "flow" || got.dir != dir || !slices.Equal(got.command, flowdMCP) || !maps.Equal(got.env, env) {
		t.Errorf("registration %+v, want flow for %s with %v and %v", got, dir, flowdMCP, env)
	}
	f.closeStreams()
	f.mcpTaken(1)
	if got := f.mcpPuts()[1]; got.name != "flow" || got.dir != dir || !slices.Equal(got.command, flowdMCP) ||
		!maps.Equal(got.env, env) {
		t.Errorf("second registration %+v", got)
	}
}

// A refused registration (an older opencode answers 404) leaves the session without the tools and without the hint,
// not the turn without its prompt.
func TestMCPRegistrationFailure(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpStatus = http.StatusNotFound
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	r.send("m1", "hello")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := f.promptCount(); n != 1 {
		t.Errorf("%d prompts, want the turn's one", n)
	}
	if n := len(f.mcpPuts()); n < 1 {
		t.Errorf("%d registrations, want the refused one", n)
	}
	if !strings.Contains(r.journal.String(), "opencode flow tool server not registered") {
		t.Errorf("no warning for the refused registration: %s", r.journal.String())
	}
	if got := f.instructionSets(); len(got) != 0 {
		t.Errorf("instruction sets %+v, want none without the server", got)
	}
	if keys := f.instructionDeleteKeys(); !slices.Contains(keys, "flow-tools") {
		t.Errorf("removals %v, want flow-tools", keys)
	}
}

// A registration refused at connect is tried again before the turn; once it is in place the model is told of it.
func TestMCPRegisteredBeforeTurn(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	f.mcpTaken(1) // the connect's, refused
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	if n := len(f.mcpPuts()); n != 2 {
		t.Errorf("%d registrations, want the refused one and the retry", n)
	}
	if got := f.instructionSets(); len(got) != 1 || got[0].key != "flow-tools" {
		t.Errorf("instruction sets %+v, want flow-tools once", got)
	}
	if keys := f.instructionDeleteKeys(); slices.Contains(keys, "flow-tools") {
		t.Errorf("removals %v, want no flow-tools once registered", keys)
	}
}

// A registration that lands after the entry was removed (a reconnect's, here) gets the model told before the next
// turn: the hint follows the registration, however it came about.
func TestMCPHintFollowsLateRegistration(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpStatusFor = func(n int) int {
		if n < 2 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	f.mcpTaken(1) // the connect's, refused
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	if got := f.instructionSets(); len(got) != 0 {
		t.Fatalf("instruction sets %+v, want none while refused", got)
	}
	f.mcpTaken(1) // the retry before the turn, refused
	f.closeStreams()
	f.mcpTaken(1) // the reconnect's, taken
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	if got := f.instructionSets(); len(got) != 1 || got[0].key != "flow-tools" {
		t.Errorf("instruction sets %+v, want flow-tools once", got)
	}
	if n := len(f.mcpPuts()); n != 3 {
		t.Errorf("%d registrations, want 3: none of the turn's own once one is in place", n)
	}
	keys := f.instructionDeleteKeys()
	if n := len(keys) - len(slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return k == "flow-tools" })); n != 1 {
		t.Errorf("removals %v, want flow-tools once", keys)
	}
	// A matching state costs no call.
	r.send("m3", "three")
	r.waitKind(event.KindTurnEnded, 3)
	if n, sets := len(f.mcpPuts()), len(f.instructionSets()); n != 3 || sets != 1 {
		t.Errorf("%d registrations, %d sets after a matching turn, want 3 and 1", n, sets)
	}
}

// The turn waits for the connect's registration in flight instead of sending a second one beside it.
func TestMCPNoSecondRegistration(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpHold, f.mcpHeld = make(chan struct{}), make(chan struct{})
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	<-f.mcpHeld
	r.send("m1", "one")
	close(f.mcpHold)
	r.waitKind(event.KindTurnEnded, 1)
	if n := len(f.mcpPuts()); n != 1 {
		t.Errorf("%d registrations, want the connect's only", n)
	}
	if got := f.instructionSets(); len(got) != 1 || got[0].key != "flow-tools" {
		t.Errorf("instruction sets %+v, want flow-tools once", got)
	}
}

// A host that stops with a turn of the session open keeps the registration: the run goes on until the interrupt lands,
// and the next host registers again.
func TestMCPKeptWithTurnOpen(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	prompted := make(chan struct{})
	f.onPrompt = func(int, string) { close(prompted) }
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	r.send("m1", "one")
	<-prompted
	r.stop()
	if got := f.mcpDeleted(); len(got) != 0 {
		t.Errorf("removals %+v with a turn open, want none", got)
	}
}

// The registration goes when an idle session's host stops, for the session's directory; without a command nothing
// is removed.
func TestMCPUnregisteredOnStop(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	f.mcpTaken(1)
	r.stop()
	want := []mcpPut{{name: "flow", dir: filepath.Dir(r.logPath)}}
	if got := f.mcpDeleted(); !slices.EqualFunc(got, want, func(a, b mcpPut) bool {
		return a.name == b.name && a.dir == b.dir
	}) {
		t.Errorf("removals %+v, want %+v", got, want)
	}

	f2 := newFake(t)
	r2 := newRig(t, opts{serve: f2})
	r2.send("m1", "one")
	r2.waitKind(event.KindTurnEnded, 1)
	r2.stop()
	if got := f2.mcpDeleted(); len(got) != 0 {
		t.Errorf("removals %+v without a command", got)
	}
}

// With the tool server the session's ensure tells the model of it in its own instruction entry.
func TestMCPInstruction(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	got := f.instructionSets()
	if len(got) != 1 || got[0].key != "flow-tools" {
		t.Fatalf("instruction sets %+v, want flow-tools once", got)
	}
	if got[0].value != adapterkit.FlowNote {
		t.Errorf("instruction %q", got[0].value)
	}
	if keys := f.instructionDeleteKeys(); slices.Contains(keys, "flow-tools") {
		t.Errorf("removals %v, want no flow-tools with the server", keys)
	}
}

// The tools entry is only a hint: a refused one leaves the session without it, not the turn without its prompt.
func TestMCPInstructionFailure(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.instructionStatusFor = func(int) int { return http.StatusInternalServerError }
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	r.send("m1", "hello")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := f.promptCount(); n != 1 {
		t.Errorf("%d prompts, want the turn's one", n)
	}
	if !strings.Contains(r.journal.String(), "opencode flow tools instruction not set") {
		t.Errorf("no warning for the refused instruction: %s", r.journal.String())
	}
}

// Without a command nothing is registered, and the entry goes like the owner's without preferences.
func TestMCPNone(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	if n := len(f.mcpPuts()); n != 0 {
		t.Errorf("%d registrations, want none without a command", n)
	}
	if keys := f.instructionDeleteKeys(); !slices.Contains(keys, "flow-tools") {
		t.Errorf("removals %v, want flow-tools", keys)
	}
}

// The plan entry stands while the session is in plan mode with the tool server: set with the first turn, removed by a
// change out of plan and set again by one into it. A turn in between costs no call.
func TestPlanInstruction(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.assistantID = func(n int) string { return []string{fixtureMessage, "msg_second"}[n] }
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan, mcpCommand: flowdMCP})
	f.mcpTaken(1)
	planSets := func() (n int) {
		for _, s := range f.instructionSets() {
			if s.key == "flow-plan" {
				n++
				if !strings.Contains(s.value, "`propose_plan`") {
					t.Errorf("instruction %q", s.value)
				}
			}
		}
		return n
	}
	removed := func() bool { return slices.Contains(f.instructionDeleteKeys(), "flow-plan") }
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	if n := planSets(); n != 1 || removed() {
		t.Errorf("%d sets, removed %t after two turns in plan, want one set", n, removed())
	}
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModeAuto})
	waitFor(t, "the entry removed", removed)
	r.settings("s2", event.SettingsSet{Mode: event.PermissionModePlan})
	waitFor(t, "the entry set again", func() bool { return planSets() >= 2 })
	if n := planSets(); n != 2 {
		t.Errorf("%d sets, want two", n)
	}
}

// Outside plan mode, without the tool server, with one that refuses its registration and for an implementer, the plan
// entry is never set.
func TestPlanInstructionNotSet(t *testing.T) {
	t.Parallel()
	for name, o := range map[string]opts{
		"auto":        {mode: event.PermissionModeAuto, mcpCommand: flowdMCP},
		"no server":   {mode: event.PermissionModePlan},
		"refused":     {mode: event.PermissionModePlan, mcpCommand: flowdMCP},
		"implementer": {mode: event.PermissionModePlan, mcpCommand: flowdMCP, implementer: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			if name == "refused" {
				f.mcpStatus = http.StatusNotFound
			}
			o.serve = f
			r := newRig(t, o)
			r.send("m1", "one")
			r.waitKind(event.KindTurnEnded, 1)
			for _, s := range f.instructionSets() {
				if s.key == "flow-plan" {
					t.Errorf("flow-plan set to %q", s.value)
				}
			}
			if keys := f.instructionDeleteKeys(); !slices.Contains(keys, "flow-plan") {
				t.Errorf("removals %v, want flow-plan", keys)
			}
		})
	}
}

// planPrompt is the prompt of a propose_plan call in the session, as the frame's data.
func planPrompt(session string) map[string]any {
	return map[string]any{"id": "per_plan", "sessionID": session, "action": "flow_propose_plan",
		"resources": []string{"*"}, "save": []string{"*"},
		"metadata": map[string]any{"input": map[string]any{"plan": "# Plan\n1. do it"}},
		"source":   map[string]any{"type": "tool", "messageID": "msg_1", "id": "call_execute"}}
}

// planRig is a session in plan mode whose running turn proposed a plan, the card shown.
func planRig(t *testing.T, f *fakeServe) *rig {
	t.Helper()
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("permission.asked", planPrompt(f.sid)))
	}
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan, mcpCommand: flowdMCP})
	r.send("m1", "plan it")
	var got event.PlanProposed
	turnEvent(t, r.waitKind(event.KindPlanProposed, 1), event.KindPlanProposed, &got)
	if want := (event.PlanProposed{RequestID: "per_plan", Plan: "# Plan\n1. do it"}); got != want {
		t.Fatalf("plan.proposed %+v, want %+v", got, want)
	}
	return r
}

// planDone lets the turn go on after the owner's reply: the server's frame for the reply, then the turn's end. The log
// then holds the host's one resolution of the plan and no permission.
func planDone(t *testing.T, r *rig, decision string) []event.Event {
	t.Helper()
	f := r.f
	f.push(jsonFrame("permission.replied", map[string]any{"sessionID": f.sid, "requestID": "per_plan",
		"reply": decision}))
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the same turn completed", te)
	}
	if n, p := count(evs, event.KindPlanResolved), count(evs, event.KindPermissionRequested)+
		count(evs, event.KindPermissionResolved); n != 1 || p != 0 {
		t.Errorf("%d plan.resolved and %d permission events, want one and none", n, p)
	}
	return evs
}

func (r *rig) planReply(p event.PlanReply) {
	r.t.Helper()
	p.RequestID = "per_plan"
	if _, err := r.h.Command(command(r.t, "p1", event.CmdPlanReply, p)); err != nil {
		r.t.Fatal(err)
	}
}

// An approved plan changes the mode before the call is allowed, and the same turn goes on (one naming no mode gets one
// from the host); an approval that leaves plan in force, naming plan itself, changes nothing and rejects the call: its
// result says to implement.
func TestPlanApproved(t *testing.T) {
	t.Parallel()
	const stays = "The owner approved the plan. This session stays in plan mode: do not implement it, end your turn."
	for _, tc := range []struct {
		mode              event.PermissionMode
		want              []string
		decision, message string
	}{
		{event.PermissionModeAuto, []string{"permissions", "agent", "instruction delete", "permission reply"}, "once", ""},
		// Without a mode the host names one: auto, for a session started in plan.
		{"", []string{"permissions", "agent", "instruction delete", "permission reply"}, "once", ""},
		{event.PermissionModePlan, []string{"permission reply"}, "reject", stays},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			f := newFake(t)
			r := planRig(t, f)
			before := len(f.requests())
			r.planReply(event.PlanReply{Decision: event.PlanReplyDecisionApproved, Mode: tc.mode})
			waitFor(t, "the reply", func() bool { d, _ := f.permissionReplies(); return len(d) > 0 })
			if got := f.orderSince(before); !slices.Equal(got, tc.want) {
				t.Errorf("requests %v, want %v", got, tc.want)
			}
			if d, m := f.permissionReplies(); !slices.Equal(d, []string{tc.decision}) || m[0] != tc.message {
				t.Errorf("reply %v %q, want %s %q", d, m, tc.decision, tc.message)
			}
			if tc.decision == "once" {
				lists, agents := f.ruleLists(), f.agentCalls()
				if !slices.Equal(lists[len(lists)-1], []opencode.Rule{secretRule, planDeny}) ||
					agents[len(agents)-1] != "build" {
					t.Errorf("rules %+v, agents %v, want auto's", lists, agents)
				}
			}
			planDone(t, r, tc.decision)
		})
	}
}

// A plan sent back rejects the call with the owner's feedback, and the turn goes on in plan mode.
func TestPlanSentBack(t *testing.T) {
	t.Parallel()
	for feedback, want := range map[string]string{
		"smaller": "The owner sent the plan back: smaller",
		"":        "The owner wants you to keep planning.",
	} {
		t.Run(feedback, func(t *testing.T) {
			f := newFake(t)
			r := planRig(t, f)
			before := len(f.requests())
			r.planReply(event.PlanReply{Decision: event.PlanReplyDecisionRejected, Feedback: feedback,
				Mode: event.PermissionModeAuto})
			waitFor(t, "the reply", func() bool { d, _ := f.permissionReplies(); return len(d) > 0 })
			if got := f.orderSince(before); !slices.Equal(got, []string{"permission reply"}) {
				t.Errorf("requests %v, want the reply alone", got)
			}
			if d, m := f.permissionReplies(); !slices.Equal(d, []string{"reject"}) || m[0] != want {
				t.Errorf("reply %v %q, want reject %q", d, m, want)
			}
			planDone(t, r, "reject")
		})
	}
}

// An approval whose mode change the server refuses sends the plan back, and the log says plan is still in force.
func TestPlanApprovedModeRefused(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.permissionsStatusFor = func(n int) int {
		if n == 1 { // call 0 is the create's
			return http.StatusInternalServerError
		}
		return 0
	}
	r := planRig(t, f)
	r.planReply(event.PlanReply{Decision: event.PlanReplyDecisionApproved, Mode: event.PermissionModeAuto})
	waitFor(t, "the reply", func() bool { d, _ := f.permissionReplies(); return len(d) > 0 })
	if d, m := f.permissionReplies(); !slices.Equal(d, []string{"reject"}) ||
		m[0] != "The mode change failed: propose the plan again." {
		t.Errorf("reply %v %q", d, m)
	}
	evs := planDone(t, r, "reject")
	if n := findNotice(t, evs, "mode_change_failed"); n == nil || n.Params["mode"] != "auto" {
		t.Errorf("notice %+v, want auto refused", n)
	}
	if got := settingsBy(t, evs, "p1"); len(got) != 1 || got[0].Mode != event.PermissionModePlan {
		t.Errorf("session.settings %+v, want plan still in force", got)
	}
}

// A plan the server settles by itself frees the host's slot: the card expires.
func TestPlanWithdrawn(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := planRig(t, f)
	evs := planDone(t, r, "reject")
	var got event.PlanResolved
	turnEvent(t, evs, event.KindPlanResolved, &got)
	if got.RequestID != "per_plan" || got.Decision != event.PlanDecisionExpired {
		t.Errorf("plan.resolved %+v, want expired", got)
	}
}

// A subagent's propose_plan call is rejected on the child's session: only the session itself is in plan mode.
func TestSubagentPlanRejected(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(jsonFrame("permission.asked", planPrompt(child)))
	}
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan})
	r.send("m1", "plan it")
	waitFor(t, "the reply", func() bool { return len(f.permissionPaths()) >= 1 })
	if got, want := f.permissionPaths(), []string{"/api/session/" + child + "/permission/per_plan/reply"}; !slices.Equal(got, want) {
		t.Errorf("paths %q, want %q", got, want)
	}
	if n := count(r.events(), event.KindPlanProposed); n != 0 {
		t.Errorf("%d plan.proposed, want none", n)
	}
}

// A plan pending in a run an earlier host left is not shown again under the id its log expired: it is rejected, and
// the agent proposes it anew, which shows. Its approval reaches the running session, though this life posted nothing.
func TestPlanOfEarlierHostExpired(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.messageList = readMessages(t, backgroundShellMessages)[1:]
	f.active = true
	f.pendingPermissions = []map[string]any{planPrompt(f.sid)}
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan})
	waitFor(t, "the connect", func() bool { return f.connectedCount() >= 1 })
	f.closeStreams()
	earlierPlanExpired(t, r)
	again := planPrompt(f.sid)
	again["id"] = "per_again"
	f.push(jsonFrame("permission.asked", again))
	r.waitKind(event.KindPlanProposed, 1)
	if _, err := r.h.Command(command(t, "p1", event.CmdPlanReply, event.PlanReply{RequestID: "per_again",
		Decision: event.PlanReplyDecisionApproved, Mode: event.PermissionModeAuto})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the approval", func() bool { d, _ := f.permissionReplies(); return len(d) >= 2 })
	if d, _ := f.permissionReplies(); !slices.Equal(d, []string{"reject", "once"}) {
		t.Errorf("replies %v, want the expired plan's and the approval", d)
	}
	if got := f.agentCalls(); !slices.Equal(got, []string{"build"}) {
		t.Errorf("agents %v, want the approval's", got)
	}
}

// earlierPlanExpired waits for the reconnect to take the run up and checks that its pending plan was rejected unseen.
func earlierPlanExpired(t *testing.T, r *rig) {
	t.Helper()
	f := r.f
	r.waitKind(event.KindTurnStarted, 1)
	waitFor(t, "the reply", func() bool {
		d, _ := f.permissionReplies()
		return len(d) >= 1 || count(r.events(), event.KindPlanProposed) >= 1
	})
	if n := count(r.events(), event.KindPlanProposed); n != 0 {
		t.Fatalf("%d plan.proposed, want none", n)
	}
	if d, m := f.permissionReplies(); !slices.Equal(d, []string{"reject"}) ||
		m[0] != "The plan request expired: propose the plan again." {
		t.Errorf("reply %v %q", d, m)
	}
}

// A command of the owner's creates the session but posts no message, so an earlier host's run may still be the one
// that runs: its pending plan is expired all the same.
func TestPlanOfEarlierHostExpiredAfterShell(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.messageList = readMessages(t, backgroundShellMessages)[1:]
	f.active = true
	f.pendingPermissions = []map[string]any{planPrompt(f.sid)}
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan})
	r.shellRun(userShellRun, "true")
	waitFor(t, "the command", func() bool { posts, _ := f.shellCalls(); return len(posts) >= 1 })
	f.closeStreams()
	earlierPlanExpired(t, r)
}

// An expiry the server did not take is tried again after the reconnect wait, so the prompt does not stay pending.
func TestPlanOfEarlierHostExpiryRetried(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.messageList = readMessages(t, backgroundShellMessages)[1:]
	f.active = true
	f.pendingPermissions = []map[string]any{planPrompt(f.sid)}
	f.replyStatusFor = func(n int) int {
		if n < 2 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan})
	waitFor(t, "the connect", func() bool { return f.connectedCount() >= 1 })
	f.closeStreams()
	waitFor(t, "the reply taken", func() bool { d, _ := f.permissionReplies(); return len(d) >= 3 })
	if d, _ := f.permissionReplies(); !slices.Equal(d, []string{"reject", "reject", "reject"}) {
		t.Errorf("replies %v, want three rejections", d)
	}
	if n := count(r.events(), event.KindPlanProposed); n != 0 {
		t.Errorf("%d plan.proposed, want none", n)
	}
}

// approvedRestart is a new host life in auto, the mode an approval logged before the last host died, over a server
// session still in plan whose pending plan this life expired. The agent then proposes the plan again.
func approvedRestart(t *testing.T, f *fakeServe) *rig {
	t.Helper()
	f.messageList = readMessages(t, backgroundShellMessages)[1:]
	f.active = true
	f.pendingPermissions = []map[string]any{planPrompt(f.sid)}
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan, state: func() opencode.State {
		return opencode.State{Model: model, Mode: event.PermissionModeAuto, ModeCap: event.PermissionModeAuto}
	}})
	waitFor(t, "the connect", func() bool { return f.connectedCount() >= 1 })
	f.closeStreams()
	earlierPlanExpired(t, r)
	again := planPrompt(f.sid)
	again["id"] = "per_again"
	f.push(jsonFrame("permission.asked", again))
	waitFor(t, "the second reply", func() bool { d, _ := f.permissionReplies(); return len(d) >= 2 })
	if n := count(r.events(), event.KindPlanProposed); n != 0 {
		t.Errorf("%d plan.proposed, want none", n)
	}
	return r
}

// A host that died between the logged approval and the mode change leaves the server in plan: the next plan proposed
// has the change made up for, and the agent implements.
func TestPlanApprovedBeforeRestart(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	approvedRestart(t, f)
	if d, m := f.permissionReplies(); !slices.Equal(d, []string{"reject", "reject"}) ||
		m[1] != "The plan is approved and the session has left plan mode: implement it." {
		t.Errorf("replies %v %q", d, m)
	}
	if lists, agents := f.ruleLists(), f.agentCalls(); len(lists) != 1 ||
		!slices.Equal(lists[0], []opencode.Rule{secretRule, planDeny}) || !slices.Equal(agents, []string{"build"}) {
		t.Errorf("rules %+v, agents %v, want auto's", lists, agents)
	}
}

// A change that cannot be made up for is reported, and the agent does not implement.
func TestPlanApprovedBeforeRestartModeRefused(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.permissionsStatusFor = func(int) int { return http.StatusInternalServerError }
	r := approvedRestart(t, f)
	if d, m := f.permissionReplies(); !slices.Equal(d, []string{"reject", "reject"}) ||
		m[1] != "Not in plan mode: nothing to approve." {
		t.Errorf("replies %v %q", d, m)
	}
	if n := findNotice(t, r.waitNotice("mode_change_failed"), "mode_change_failed"); n == nil || n.Params["mode"] != "auto" {
		t.Errorf("notice %+v, want auto refused", n)
	}
}

// An answer the server did not take is sent again when the plan comes again: the owner has answered it, so it is not
// proposed a second time.
func TestPlanAnswerSentAgain(t *testing.T) {
	t.Parallel()
	for name, deliver := range map[string]func(f *fakeServe){
		"frame": func(f *fakeServe) { f.push(jsonFrame("permission.asked", planPrompt(f.sid))) },
		"pending after a reconnect": func(f *fakeServe) {
			f.mu.Lock()
			f.pendingPermissions = []map[string]any{planPrompt(f.sid)}
			f.active = true
			f.mu.Unlock()
			f.closeStreams()
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.replyStatusFor = func(n int) int {
				if n < 2 {
					return http.StatusInternalServerError
				}
				return 0
			}
			r := planRig(t, f)
			r.planReply(event.PlanReply{Decision: event.PlanReplyDecisionRejected, Feedback: "smaller"})
			r.waitNotice("reply_failed")
			deliver(f)
			waitFor(t, "the answer sent again", func() bool {
				d, _ := f.permissionReplies()
				return len(d) >= 3 || count(r.events(), event.KindPlanProposed) >= 2
			})
			const want = "The owner sent the plan back: smaller"
			if d, m := f.permissionReplies(); !slices.Equal(d, []string{"reject", "reject", "reject"}) ||
				!slices.Equal(m, []string{want, want, want}) {
				t.Errorf("replies %v %q", d, m)
			}
			if n := count(r.events(), event.KindPlanProposed); n != 1 {
				t.Errorf("%d plan.proposed, want the first alone", n)
			}
		})
	}
}

// A change into plan while the tool server's registration is in flight gets the plan entry once the registration is
// in place, without a further turn.
func TestPlanInstructionAfterRegistration(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpHold, f.mcpHeld, f.mcpHoldAt = make(chan struct{}), make(chan struct{}), 1
	r := newRig(t, opts{serve: f, mode: event.PermissionModeAuto, mcpCommand: flowdMCP})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	f.closeStreams()
	<-f.mcpHeld
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModePlan})
	// The model's call is the mark that the mode change before it is done.
	models := len(f.modelCalls())
	r.settings("s2", event.SettingsSet{Model: "anthropic/claude-sonnet-4"})
	waitFor(t, "the model", func() bool { return len(f.modelCalls()) > models })
	set := func() (n int) {
		for _, s := range f.instructionSets() {
			if s.key == "flow-plan" {
				n++
			}
		}
		return n
	}
	if n := set(); n != 0 {
		t.Errorf("%d sets while the registration is in flight, want none", n)
	}
	close(f.mcpHold)
	waitFor(t, "the plan entry", func() bool { return set() >= 1 })
	if n := set(); n != 1 {
		t.Errorf("%d sets, want one", n)
	}
}

// A plan the host cannot log (over event.MaxLine once encoded) is refused in Flow's name, not the owner's.
func TestPlanNotShown(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	plan := strings.Repeat("<", event.MaxLine/5)
	prompt := planPrompt(f.sid)
	prompt["metadata"] = map[string]any{"input": map[string]any{"plan": plan}}
	// Each < is one byte in the frame, six in the log.
	var frame strings.Builder
	enc := json.NewEncoder(&frame)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]any{"type": "permission.asked", "data": prompt}); err != nil {
		t.Fatal(err)
	}
	line, err := json.Marshal(event.PlanProposed{RequestID: "per_plan", Plan: plan})
	if err != nil {
		t.Fatal(err)
	}
	if frame.Len() >= event.MaxLine || len(line) < event.MaxLine {
		t.Fatalf("frame %d bytes, log line %d, want only the line over %d", frame.Len(), len(line), event.MaxLine)
	}
	f.onPrompt = func(_ int, id string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": id}))
		f.push(strings.TrimSpace(frame.String()))
	}
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan})
	r.send("m1", "plan it")
	waitFor(t, "the reply", func() bool { d, _ := f.permissionReplies(); return len(d) >= 1 })
	if d, m := f.permissionReplies(); !slices.Equal(d, []string{"reject"}) ||
		m[0] != "Flow could not show the plan to the owner. End your turn and say so." {
		t.Errorf("reply %v %q", d, m)
	}
	if n := count(r.events(), event.KindPlanProposed); n != 0 {
		t.Errorf("%d plan.proposed, want none", n)
	}
}

// A reply to a plan the adapter does not hold answers nothing on the server, but the host has logged the mode of an
// approval, so that mode is applied; nothing else is.
func TestPlanReplyNotHeld(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r, a := buildRig(t, opts{serve: f, mode: event.PermissionModePlan})
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() { r.done <- r.h.Pump(ctx) }()
	t.Cleanup(func() { r.stop() })
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	before := len(f.requests())
	for i, p := range []event.PlanReply{
		{Decision: event.PlanReplyDecisionRejected, Mode: event.PermissionModeAuto},
		{Decision: event.PlanReplyDecisionApproved},
		{Decision: event.PlanReplyDecisionApproved, Mode: event.PermissionModePlan},
		{Decision: event.PlanReplyDecisionApproved, Mode: event.PermissionModeAuto},
	} {
		p.RequestID = "per_gone"
		if err := a.Send(command(t, fmt.Sprintf("p%d", i), event.CmdPlanReply, p)); err != nil {
			t.Fatal(err)
		}
	}
	// The last reply's two calls; those before it are handled by then.
	waitFor(t, "the mode change", func() bool { return len(f.orderSince(before)) >= 2 })
	// A further turn is the mark that nothing follows them.
	r.send("m2", "two")
	waitFor(t, "the next prompt", func() bool { return f.promptCount() >= 2 })
	if got := f.orderSince(before); !slices.Equal(got, []string{"permissions", "agent", "prompt"}) {
		t.Errorf("requests %v, want the mode change and the next prompt alone", got)
	}
	if lists := f.ruleLists(); !slices.Equal(lists[len(lists)-1], []opencode.Rule{secretRule, planDeny}) {
		t.Errorf("rules %+v, want auto's last", lists)
	}
}

// implementerRules are an implementer's rules in a mode: the mode's own, the git denies, the flow tools' rules.
func implementerRules(own ...opencode.Rule) []opencode.Rule {
	return append(append(slices.Clone(own), opencode.WantImplementerDenies()...), secretRule, planDeny)
}

// An implementer gets the owner's entry and its own rules, never the tools entry, and never touches the registration in
// the directory it shares: not on connect, reconnect or before a turn, and not when its idle host stops. The next
// host's life sends entry and rules again.
func TestImplementer(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.assistantID = func(n int) string {
		return []string{fixtureMessage, "msg_second", "msg_third"}[n]
	}
	o := opts{serve: f, ownerPrompt: ownerPromptText, implementer: true, mcpCommand: flowdMCP,
		mcpEnv: map[string]string{"BACKEND_SESSION_ID": sid}}
	want := implementerRules()
	check := func(lives int) {
		t.Helper()
		var keys []string
		for _, s := range f.instructionSets() {
			keys = append(keys, s.key)
			if s.key == "flow-implementer" && (!strings.Contains(s.value, "Never git commit") ||
				!strings.Contains(s.value, "\nCHANGED: ")) {
				t.Errorf("implementer instruction %q", s.value)
			}
		}
		if w := slices.Repeat([]string{"flow-preferences", "flow-implementer"}, lives); !slices.Equal(keys, w) {
			t.Errorf("instruction sets %v, want %v", keys, w)
		}
		lists := f.ruleLists()
		if len(lists) != lives {
			t.Fatalf("%d rule lists, want %d", len(lists), lives)
		}
		for _, got := range lists {
			if !slices.Equal(got, want) {
				t.Errorf("rules %+v, want %+v", got, want)
			}
		}
		if puts, dels := f.mcpPuts(), f.mcpDeleted(); len(puts) != 0 || len(dels) != 0 {
			t.Errorf("registrations %+v, removals %+v, want none", puts, dels)
		}
	}

	r := newRig(t, o)
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	if got := f.createdBodies(); len(got) != 1 || !slices.Equal(*got[0].Permissions, want) {
		t.Errorf("creates %+v, want one with the implementer's rules", got)
	}
	connects := f.connectedCount()
	f.closeStreams()
	waitFor(t, "the reconnect", func() bool { return f.connectedCount() > connects })
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	check(1)
	r.stop()
	check(1)

	r = newRig(t, o)
	r.send("m3", "three")
	r.waitKind(event.KindTurnEnded, 1)
	check(2)
}

// An implementer that could not be told its rules does not start on the brief.
func TestImplementerInstructionFailure(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.instructionStatusFor = func(int) int { return http.StatusInternalServerError }
	r := newRig(t, opts{serve: f, implementer: true})
	r.send("m1", "hello")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeError {
		t.Errorf("turn.ended %+v, want an error", te)
	}
	if n := f.promptCount(); n != 0 {
		t.Errorf("%d prompts, want none", n)
	}
}

// A mode change keeps an implementer's denies, for the session and for its child.
func TestImplementerModeChange(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRigWith(t, opts{implementer: true}, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	r.waitJobReports(event.KindTaskEnded, 1)
	for i, step := range []struct {
		mode event.PermissionMode
		own  []opencode.Rule
	}{
		{event.PermissionModePlan, planRules[:len(planRules)-2]},
		{event.PermissionModeAuto, nil},
	} {
		want := implementerRules(step.own...)
		r.settings(fmt.Sprintf("s%d", i), event.SettingsSet{Mode: step.mode})
		waitFor(t, "the child's rules", func() bool { return len(f.childRuleLists(child)) >= i+1 })
		if got := f.childRuleLists(child)[i]; !slices.Equal(got, want) {
			t.Errorf("%s: child's rules %+v, want %+v", step.mode, got, want)
		}
		if lists := f.ruleLists(); !slices.Equal(lists[len(lists)-1], want) {
			t.Errorf("%s: session's rules %+v, want %+v last", step.mode, lists[len(lists)-1], want)
		}
	}
}

// reviewerRules are a reviewer's rules in every mode.
var reviewerRules = []opencode.Rule{{Action: "*", Resource: "*", Effect: "deny"}}

// A reviewer gets the owner's entry, its role's text and its own rules, never another entry, and never touches the
// registration in the directory it shares: not on connect, reconnect or before a turn, and not when its idle host stops.
func TestReviewer(t *testing.T) {
	t.Parallel()
	for _, mode := range []event.PermissionMode{event.PermissionModePlan, event.PermissionModeAuto} {
		t.Run(string(mode), func(t *testing.T) {
			f := newFake(t)
			f.assistantID = func(n int) string { return []string{fixtureMessage, "msg_second"}[n] }
			r := newRig(t, opts{serve: f, mode: mode, ownerPrompt: ownerPromptText, reviewer: "plan-reviewer",
				mcpCommand: flowdMCP, mcpEnv: map[string]string{"BACKEND_SESSION_ID": sid}})
			r.send("m1", "one")
			r.waitKind(event.KindTurnEnded, 1)
			connects := f.connectedCount()
			f.closeStreams()
			waittest.For(t, "the reconnect", func() bool { return f.connectedCount() > connects })
			r.send("m2", "two")
			r.waitKind(event.KindTurnEnded, 2)
			r.stop()

			if got := f.createdBodies(); len(got) != 1 || !slices.Equal(*got[0].Permissions, reviewerRules) {
				t.Errorf("creates %+v, want one with the reviewer's rules", got)
			}
			if lists := f.ruleLists(); len(lists) != 1 || !slices.Equal(lists[0], reviewerRules) {
				t.Errorf("rules %+v, want %+v once", lists, reviewerRules)
			}
			var keys []string
			for _, s := range f.instructionSets() {
				keys = append(keys, s.key)
				if s.key == "flow-reviewer" && s.value != adapterkit.PlanReviewerPrompt {
					t.Errorf("reviewer instruction %q", s.value)
				}
			}
			if w := []string{"flow-preferences", "flow-reviewer"}; !slices.Equal(keys, w) {
				t.Errorf("instruction sets %v, want %v", keys, w)
			}
			if dels := f.instructionDeleteKeys(); !slices.Contains(dels, "flow-tools") ||
				!slices.Contains(dels, "flow-plan") {
				t.Errorf("removals %v, want flow-tools and flow-plan", dels)
			}
			if puts, dels := f.mcpPuts(), f.mcpDeleted(); len(puts) != 0 || len(dels) != 0 {
				t.Errorf("registrations %+v, removals %+v, want none", puts, dels)
			}
		})
	}
}

// A reviewer that could not be told its role, or whose role is unknown, does not start on the brief.
func TestReviewerInstructionFailure(t *testing.T) {
	t.Parallel()
	for role, status := range map[string]int{
		"plan-reviewer": http.StatusInternalServerError,
		"reviewer":      http.StatusNoContent,
	} {
		t.Run(role, func(t *testing.T) {
			f := newFake(t)
			f.instructionStatusFor = func(int) int { return status }
			r := newRig(t, opts{serve: f, mode: event.PermissionModePlan, reviewer: role})
			r.send("m1", "hello")
			if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeError {
				t.Errorf("turn.ended %+v, want an error", te)
			}
			if n := f.promptCount(); n != 0 {
				t.Errorf("%d prompts, want none", n)
			}
		})
	}
}

// A mode change keeps a reviewer's denies, for the session and for a child.
func TestReviewerModeChange(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRigWith(t, opts{reviewer: "plan-reviewer"}, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	r.waitJobReports(event.KindTaskEnded, 1)
	for i, mode := range []event.PermissionMode{event.PermissionModePlan, event.PermissionModeAuto} {
		r.settings(fmt.Sprintf("s%d", i), event.SettingsSet{Mode: mode})
		waittest.For(t, "the child's rules", func() bool { return len(f.childRuleLists(child)) >= i+1 })
		if got := f.childRuleLists(child)[i]; !slices.Equal(got, reviewerRules) {
			t.Errorf("%s: child's rules %+v, want %+v", mode, got, reviewerRules)
		}
		if lists := f.ruleLists(); !slices.Equal(lists[len(lists)-1], reviewerRules) {
			t.Errorf("%s: session's rules %+v, want %+v last", mode, lists[len(lists)-1], reviewerRules)
		}
	}
}

// A mode change reaches the session: the rules follow the mode, and the agent switches with it: plan runs its own,
// auto the session's.
func TestSettingsSetMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, mode event.PermissionMode
		rules      []opencode.Rule
		agent      string
	}{
		{event.PermissionModePlan, event.PermissionModeAuto, autoRules, "build"},
		{event.PermissionModeAuto, event.PermissionModePlan, planRules, "plan"},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			f := newFake(t)
			r := newRig(t, opts{serve: f, mode: tc.from})
			r.send("m1", "one")
			r.waitKind(event.KindTurnEnded, 1)
			r.settings("s1", event.SettingsSet{Mode: tc.mode})
			// Leaving plan the rules come before the agent (TestSettingsModeCallOrder): wait for both calls.
			waitFor(t, "the mode's rules and agent", func() bool {
				return len(f.ruleLists()) >= 2 && len(f.agentCalls()) >= 2
			})
			if got := f.ruleLists(); len(got) != 2 || !slices.Equal(got[1], tc.rules) {
				t.Errorf("rules %+v, want %v", got, tc.rules)
			}
			if agents := f.agentCalls(); len(agents) != 2 || agents[1] != tc.agent {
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
	t.Parallel()
	f := newFake(t)
	// Call 0 is the first create's, call 1 the change's.
	f.permissionsStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f, mode: event.PermissionModePlan})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModeAuto})
	evs := r.waitNotice("mode_change_failed")
	if n := findNotice(t, evs, "mode_change_failed"); n == nil || n.Params["mode"] != "auto" {
		t.Errorf("notice %+v, want auto refused", n)
	}
	evs = r.waitSettings("s1", 2)
	if got := settingsBy(t, evs, "s1"); len(got) == 0 || got[len(got)-1].Mode != event.PermissionModePlan {
		t.Errorf("session.settings %+v, want the plan mode still in force", got)
	}
	r.settings("s2", event.SettingsSet{Mode: event.PermissionModeAuto})
	waitFor(t, "the second rules patch", func() bool { return len(f.ruleLists()) == 2 })
	if got := f.ruleLists()[1]; !slices.Equal(got, autoRules) {
		t.Errorf("rules %+v, want auto's", got)
	}
}

// A mode change holds the stricter state between its two calls: entering plan the agent comes first, since the plan
// agent decides what it may touch; leaving plan the rules come first, since they already narrow what the agent then
// allows.
func TestSettingsModeCallOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		from, to event.PermissionMode
		want     []string
	}{
		{"entering plan", event.PermissionModeAuto, event.PermissionModePlan, []string{"agent", "permissions"}},
		{"leaving plan", event.PermissionModePlan, event.PermissionModeAuto, []string{"permissions", "agent"}},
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
	t.Parallel()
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
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModeAuto})
	evs := r.waitNotice("mode_change_failed")
	if n := findNotice(t, evs, "mode_change_failed"); n == nil || n.Params["mode"] != "auto" {
		t.Errorf("notice %+v, want the auto mode refused", n)
	}
	// The create's rules, then the refused change's, then plan's again.
	got := f.ruleLists()
	if len(got) != 3 || !slices.Equal(got[0], planRules) || !slices.Equal(got[1], autoRules) ||
		!slices.Equal(got[2], planRules) {
		t.Errorf("rule sets %+v, want plan's, the change's and plan's again", got)
	}
	evs = r.waitSettings("s1", 2)
	if settings := settingsBy(t, evs, "s1"); len(settings) == 0 || settings[len(settings)-1].Mode != event.PermissionModePlan {
		t.Errorf("session.settings %+v, want the plan mode still in force", settings)
	}
}

// A cap that pulls the mode down but whose rules the server refuses leaves both the old mode and the old cap in force:
// the host's view must not claim a stricter mode than the rules OpenCode still runs.
func TestSettingsCapRefused(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	// Call 0 is the first create's, call 1 the change's.
	f.permissionsStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f, mode: event.PermissionModeAuto})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.settings("s1", event.SettingsSet{ModeCap: event.PermissionModePlan})
	r.waitNotice("mode_change_failed")
	evs := r.waitSettings("s1", 2)
	got := settingsBy(t, evs, "s1")
	if len(got) < 2 {
		t.Fatalf("session.settings %+v, want the host's and the adapter's correction", got)
	}
	if last := got[len(got)-1]; last.Mode != event.PermissionModeAuto || last.ModeCap != event.PermissionModeAuto {
		t.Errorf("session.settings %+v, want the auto mode and cap still in force", last)
	}
	if st := r.h.AgentState(); st.Mode != event.PermissionModeAuto || st.ModeCap != event.PermissionModeAuto {
		t.Errorf("host state mode %q cap %q, want auto and auto", st.Mode, st.ModeCap)
	}
}

// A model change is one call, with the variant the effort names; a change to the effort alone sets the model again when
// it changes the variant, and makes no call otherwise.
func TestSettingsSetModel(t *testing.T) {
	t.Parallel()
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
	const claude = "anthropic/claude-sonnet-4-5"
	flash := func(variant string) opencode.Model {
		return opencode.Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: variant}
	}
	for _, tc := range []struct {
		name  string
		start string
		set   event.SettingsSet
		// want are the model calls after the first create's.
		want []opencode.Model
	}{
		{"effort alone", model, event.SettingsSet{Effort: event.EffortLow}, []opencode.Model{flash("low")}},
		{"effort with the same model named", model, event.SettingsSet{Model: model, Effort: event.EffortMax},
			[]opencode.Model{flash("max")}},
		{"an effort at the same variant", model, event.SettingsSet{Effort: event.EffortMedium}, nil},
		{"model and effort", claude, event.SettingsSet{Model: model, Effort: event.EffortLow},
			[]opencode.Model{flash("low")}},
		{"an effort on a model without variants", claude, event.SettingsSet{Effort: event.EffortMax}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.assistantID = func(n int) string {
				if n == 0 {
					return fixtureMessage
				}
				return "msg_second"
			}
			r := newRig(t, opts{serve: f, staticModel: tc.start})
			r.send("m1", "one")
			r.waitKind(event.KindTurnEnded, 1)
			r.settings("s1", tc.set)
			// The second turn's prompt goes through the queue behind the settings command, so its end says the change
			// was handled.
			r.send("m2", "two")
			evs := r.waitKind(event.KindTurnEnded, 2)
			if got := f.modelCalls(); len(got) == 0 || !slices.Equal(got[1:], tc.want) {
				t.Errorf("model calls %+v, want the first create's and %+v", got, tc.want)
			}
			if n := findNotice(t, evs, "effort_change_failed"); n != nil {
				t.Errorf("notice %+v, want none", n)
			}
		})
	}
	// A refused effort change is reported, and the effort in force stays the old one: setting the old one again is no
	// change, trying the refused one again is.
	t.Run("a refusal keeps the old effort", func(t *testing.T) {
		f := newFake(t)
		f.modelStatusFor = func(n int) int {
			if n == 1 {
				return http.StatusBadGateway
			}
			return 0
		}
		r := newRig(t, opts{serve: f, effort: event.EffortMax})
		r.send("m1", "one")
		r.waitKind(event.KindTurnEnded, 1)
		r.settings("s1", event.SettingsSet{Effort: event.EffortLow})
		evs := r.waitSettings("s1", 2)
		if n := findNotice(t, evs, "effort_change_failed"); n == nil || n.Params["effort"] != "low" {
			t.Errorf("notice %+v, want the low effort refused", n)
		}
		if n := findNotice(t, evs, "model_change_failed"); n != nil {
			t.Errorf("notice %+v, want none: the model did not change", n)
		}
		if got := settingsBy(t, evs, "s1"); len(got) != 2 || got[1] != (event.SessionSettings{Effort: event.EffortMax}) {
			t.Errorf("session.settings %+v, want the old effort in force", got)
		}
		if st := r.h.AgentState(); st.Effort != event.EffortMax {
			t.Errorf("host state effort %q, want max", st.Effort)
		}
		r.settings("s2", event.SettingsSet{Effort: event.EffortMax})
		r.settings("s3", event.SettingsSet{Effort: event.EffortLow})
		waitFor(t, "the second try", func() bool { return len(f.modelCalls()) >= 2 })
		if got, want := f.modelCalls(), []opencode.Model{flash("max"), flash("low")}; !slices.Equal(got, want) {
			t.Errorf("model calls %+v, want %+v", got, want)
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
			t.Errorf("notice %+v, want the model's alone: it was one call", n)
		}
		got := settingsBy(t, evs, "s1")
		if len(got) != 2 || got[1].Model != model || got[1].Effort != event.EffortDefault {
			t.Errorf("session.settings %+v, want the old model and effort in force", got)
		}
	})
}

// A model change to a model without a variant for the effort in force puts the effort back to default, in the log and
// in the run; a model that has one keeps it.
func TestSettingsModelResetsEffort(t *testing.T) {
	t.Parallel()
	const claude = "anthropic/claude-sonnet-4-5"
	claudeModel := opencode.Model{ID: "claude-sonnet-4-5", ProviderID: "anthropic"}
	flash := func(variant string) opencode.Model {
		return opencode.Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: variant}
	}
	reset := event.SessionSettings{Effort: event.EffortDefault}
	for _, tc := range []struct {
		name   string
		start  string
		effort event.Effort
		set    event.SettingsSet
		// call is the change's model call, reset whether the effort goes back to default.
		call  opencode.Model
		reset bool
	}{
		{"a model without variants", model, event.EffortMax, event.SettingsSet{Model: claude}, claudeModel, true},
		{"effort and a model without variants", model, event.EffortDefault,
			event.SettingsSet{Model: claude, Effort: event.EffortLow}, claudeModel, true},
		{"effort and a model with variants, not this one", claude, event.EffortDefault,
			event.SettingsSet{Model: model, Effort: event.EffortXhigh}, flash("high"), true},
		{"a model that has the effort", claude, event.EffortMax, event.SettingsSet{Model: model}, flash("max"), false},
		{"default effort", model, event.EffortDefault, event.SettingsSet{Model: claude}, claudeModel, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.assistantID = func(n int) string {
				if n == 0 {
					return fixtureMessage
				}
				return "msg_second"
			}
			r := newRig(t, opts{serve: f, staticModel: tc.start, effort: tc.effort})
			r.send("m1", "one")
			r.waitKind(event.KindTurnEnded, 1)
			r.settings("s1", tc.set)
			// The second turn's end says the change before it was handled.
			r.send("m2", "two")
			evs := r.waitKind(event.KindTurnEnded, 2)
			if got := f.modelCalls(); len(got) != 2 || got[1] != tc.call {
				t.Errorf("model calls %+v, want the create's and %+v", got, tc.call)
			}
			got := settingsBy(t, evs, "s1")
			if !tc.reset {
				if len(got) != 1 {
					t.Errorf("session.settings %+v, want the host's own only", got)
				}
				return
			}
			if len(got) != 2 || got[1] != reset {
				t.Errorf("session.settings %+v, want the host's and the effort at default", got)
			}
			if st := r.h.AgentState(); st.Effort != event.EffortDefault {
				t.Errorf("host state effort %q, want default", st.Effort)
			}
			// The run holds default too: a model named alone next runs at its default variant.
			if tc.set.Model == claude {
				r.settings("s2", event.SettingsSet{Model: model})
				waitFor(t, "the model back", func() bool { return len(f.modelCalls()) == 3 })
				if got := f.modelCalls()[2]; got != flash("high") {
					t.Errorf("model call %+v, want %+v", got, flash("high"))
				}
			}
		})
	}
	// Before the first create the change makes no call, and the effort is reset the same way.
	for _, tc := range []struct {
		name string
		back bool
		want opencode.Model
	}{
		{"before the first create", false, claudeModel},
		{"before the first create and back", true, flash("high")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			r := newRig(t, opts{serve: f, effort: event.EffortMax})
			r.settings("s1", event.SettingsSet{Model: claude})
			if tc.back {
				r.settings("s2", event.SettingsSet{Model: model})
			}
			r.send("m1", "one")
			evs := r.waitKind(event.KindTurnEnded, 1)
			if got := settingsBy(t, evs, "s1"); len(got) != 2 || got[1] != reset {
				t.Errorf("session.settings %+v, want the host's and the effort at default", got)
			}
			if b := f.createdBodies(); len(b) != 1 || b[0].Model == nil || *b[0].Model != tc.want {
				t.Errorf("creates %+v, want one with %+v", b, tc.want)
			}
		})
	}
}

// A model the server cannot be told is a refused change, not a silent success: no call can name a model without a
// provider, so the owner hears it and the settings in force come back.
func TestSettingsSetModelWithoutProvider(t *testing.T) {
	t.Parallel()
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
	// The effort reaches no call without a model to name: the log's own frame says what Flow holds, and the adapter adds nothing.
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
	t.Parallel()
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
	t.Parallel()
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

// sendAttachments sends a message with attachments, as flowd hands it on after committing their files.
func (r *rig) sendAttachments(id, text string, as []event.Attachment) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
		Origin: event.MessageOriginUser, Attachments: as})); err != nil {
		r.t.Fatal(err)
	}
}

// A message's attachments go with its prompt as file: URLs into the attachments directory, under their names.
func TestPromptCarriesAttachments(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "attachments")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a1", "a2"} {
		if err := os.WriteFile(filepath.Join(dir, id), []byte("png"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	f := newFake(t)
	r := newRig(t, opts{serve: f, attachmentsDir: dir})
	r.sendAttachments("m1", "look", []event.Attachment{{ID: "a1", Name: "shot.png", MediaType: "image/png", Size: 3},
		{ID: "a2", Name: "two.png", MediaType: "image/png", Size: 3}})
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	want := []opencode.PromptFile{{URI: "file://" + filepath.Join(dir, "a1"), Name: "shot.png"},
		{URI: "file://" + filepath.Join(dir, "a2"), Name: "two.png"}}
	if got := f.promptFiles(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("prompt files %+v, want %+v", got, want)
	}
}

// An attachment the adapter cannot send fails the turn: no prompt goes out with the images left out.
func TestPromptAttachmentMissingFailsTheTurn(t *testing.T) {
	t.Parallel()
	as := []event.Attachment{{ID: "a1", Name: "shot.png", MediaType: "image/png", Size: 3}}
	for name, dir := range map[string]string{"missing file": t.TempDir(), "no directory": ""} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			r := newRig(t, opts{serve: f, attachmentsDir: dir})
			r.sendAttachments("m1", "look", as)
			te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1))
			if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeStart {
				t.Errorf("turn.ended %+v", te)
			}
			if n := f.promptCount(); n != 0 {
				t.Errorf("%d prompts", n)
			}
		})
	}
}

// A prompt the server answers as not found (its session is gone) creates the session again, so the next turn works,
// with this life's settings set on the new session: agent, rules, model and the owner's instruction entry.
func TestPromptNotFoundRecreates(t *testing.T) {
	t.Parallel()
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
	if len(got) != 2 || got[0].key != "flow-preferences" || got[0] != got[1] {
		t.Errorf("instruction sets %+v, want flow-preferences once per create", got)
	}
}

// A re-create that fails leaves the session's agent, rules and model unknown: the next turn's ensure applies them
// again instead of trusting a create that may have half finished.
func TestPromptNotFoundThenFailedRecreate(t *testing.T) {
	t.Parallel()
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
	if got := f.ruleLists(); len(got) != 2 || !slices.Equal(got[0], autoRules) || !slices.Equal(got[1], autoRules) {
		t.Errorf("rule sets %+v, want the auto rules once per create", got)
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
	t.Parallel()
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = turnRecord(withPrompt(readMessageList(t)))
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
	t.Parallel()
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = turnRecord(withPrompt(readMessageList(t)))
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
	r := newRig(t, opts{serve: f, reconnect: 2 * time.Second})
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
	t.Parallel()
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t))))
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
	t.Parallel()
	// The bound must hold the reconnect and two refused reads (retried every 10 ms), and it is waited out: long enough
	// for a stalled scheduler, short enough for the test.
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f, resyncTimeout: 3 * time.Second})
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
	t.Parallel()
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
	t.Parallel()
	f := newFake(t)
	f.messageList = turnRecord(withPrompt(readMessageList(t)))
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f, deliverTimeout: 100 * time.Millisecond})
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
	t.Parallel()
	// The catch-up and the active list must finish within the resync bound, and the bound is waited out: long enough
	// for a stalled scheduler, short enough for the test.
	const resync = 3 * time.Second
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t))))
	f.onPrompt = func(int, string) {}
	s := &script{t: t, f: f, frames: frames, inbox: "msg_m1", session: toolTurnSID}
	r := newRig(t, opts{serve: f, resyncTimeout: resync})
	r.send("m1", "probe")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	s.upTo("session.tool.success")
	broke := time.Now()
	f.closeStreams()

	waitFor(t, "the catch-up and the active list", func() bool {
		return f.activeCallCount() >= 1 && count(r.events(), event.KindAssistantText) == 1
	})
	// The frames of the turn's end arrive well after the catch-up's bound, armed when the adapter saw the break (no
	// later than the catch-up above), has passed: a timer still armed would have ended the turn as one that ran
	// unseen, and the frames would find no turn to complete.
	time.Sleep(max(time.Until(broke.Add(2*resync)), resync+500*time.Millisecond))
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
	t.Parallel()
	f := newFake(t)
	f.active = false
	frames := readFrames(t, toolTurn)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t))))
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
	t.Parallel()
	f := newFake(t)
	ended := turnRecord(withPrompt(readMessageList(t)))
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
	t.Parallel()
	f := newFake(t)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t))))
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
	t.Parallel()
	f := newFake(t)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t))))
	f.activeStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f, resyncTimeout: 100 * time.Millisecond})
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
	t.Parallel()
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

// A pending request of a subagent session is the owner's too after a break: a child's prompt nobody answers would hold the parent's turn open, so the catch-up asks the children's lists as well.
func TestStreamBreakShowsPendingSubagentPermission(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t))))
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
	t.Parallel()
	f := newFake(t)
	frames := readFrames(t, toolTurn)
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t))))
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
	t.Parallel()
	f := newFake(t)
	f.messageList = turnRecord(withPrompt(readMessageList(t)))
	f.messageStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f, deliverTimeout: 100 * time.Millisecond})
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
	t.Parallel()
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f, deliverTimeout: 100 * time.Millisecond})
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
	t.Parallel()
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.interruptReplyFor = func(int) bool { return true }
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f, resyncTimeout: 100 * time.Millisecond})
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
	t.Parallel()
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
	t.Parallel()
	f := newFake(t)
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f, deliverTimeout: 100 * time.Millisecond})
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
	// Serial. Each stop goes to a turn that is live with its step counted: one sent before the delivery is asked again
	// once the turn goes live (stopAgain), which under load ended the refused case and cut the confirmed one short.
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
		waitFor(t, "the turn live", func() bool { return count(r.events(), event.KindContextUpdated) >= 1 })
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
		f := newFake(t)
		f.onPrompt = func(_ int, prompt string) {
			f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
		}
		r := newRig(t, opts{serve: f, interruptGrace: 100 * time.Millisecond})
		r.send("m1", "hold")
		waitFor(t, "the turn live", func() bool { return count(r.events(), event.KindContextUpdated) >= 1 })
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
		waitFor(t, "the turn live", func() bool { return count(r.events(), event.KindContextUpdated) >= 1 })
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

// interruptedRecord is the recorded second turn's record: an execution that ended interrupted, its step cut off and
// the turn's rows with it, oldest first. The user entry carries the turn's prompt id, which is what the walk looks for.
func interruptedRecord(t *testing.T, prompt string) []map[string]any {
	t.Helper()
	list := readMessageList(t)
	if len(list) < 3 || list[0]["type"] != "idle" || list[0]["outcome"] != "interrupted" ||
		list[2]["type"] != "user" {
		t.Fatal("the recorded list does not hold the interrupted turn")
	}
	out := list[:3]
	out[2]["id"] = prompt
	return out
}

// A stop the server acknowledged whose end frame never comes: the grace asks the active list before it ends anything.
// A session that no longer executes ends the turn from the record, or as interrupted when the record cannot say; one
// that still executes leaves the turn open for the frame it ends with.
func TestInterruptAcknowledgedGrace(t *testing.T) {
	t.Parallel()
	// stopped runs a live turn and asks the owner's stop on it; every interrupt the server answers as taken, and no
	// end frame comes. grace is the rig's interrupt grace, resync its catch-up bound, zero for the default.
	const grace = 100 * time.Millisecond
	stopped := func(t *testing.T, f *fakeServe, grace, resync time.Duration) *rig {
		t.Helper()
		f.interruptReplyFor = func(int) bool { return true }
		f.onPrompt = func(_ int, prompt string) {
			f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
			f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
				"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
		}
		r := newRig(t, opts{serve: f, interruptGrace: grace, resyncTimeout: resync})
		r.send("m1", "hold")
		waitFor(t, "the turn live", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		return r
	}

	t.Run("ends from the record", func(t *testing.T) {
		f := newFake(t)
		f.active = false
		f.messageList = interruptedRecord(t, "msg_m1")
		r := stopped(t, f, grace, 0)
		evs := r.waitKind(event.KindTurnEnded, 1)
		if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted || te.ErrorCode != "" {
			t.Errorf("turn.ended %+v", te)
		}
		// The record's own row reached the log: the turn ended from it, not from an end of its own.
		texts := assistantTexts(t, evs)
		if len(texts) != 2 || texts[1].BlockID == "msg_a:0" {
			t.Errorf("texts %+v, want the frame's and the record's", texts)
		}
		if n := f.activeCallCount(); n == 0 {
			t.Error("the active list was not asked")
		}
	})
	t.Run("record unreadable ends as interrupted", func(t *testing.T) {
		f := newFake(t)
		f.active = false
		f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
		r := stopped(t, f, grace, 0)
		evs := r.waitKind(event.KindTurnEnded, 1)
		if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
			t.Errorf("turn.ended %+v", te)
		}
		if n := count(evs, event.KindTurnEnded); n != 1 {
			t.Errorf("%d turn.ended, want one", n)
		}
	})
	t.Run("still executing ends on the frame", func(t *testing.T) {
		f := newFake(t)
		f.active = true
		r := stopped(t, f, grace, 0)
		waitFor(t, "two graces", func() bool { return f.activeCallCount() >= 2 })
		if n := count(r.events(), event.KindTurnEnded); n != 0 {
			t.Fatalf("%d turn.ended while the session still executes", n)
		}
		if n := f.messageCallCount(); n != 0 {
			t.Errorf("%d message list calls, want none while the session executes", n)
		}
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
		if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
			t.Errorf("turn.ended %+v", te)
		}
	})
	t.Run("stream down lets the catch-up decide", func(t *testing.T) {
		f := newFake(t)
		f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
		// The stream breaks before the stop is answered, so the stream reader only has to see the break within the
		// grace the answer arms.
		f.beforeInterrupt = func(n int) {
			if n == 1 {
				f.closeStreams()
			}
		}
		// The grace stays below the catch-up bound: the break, not the grace, decides. Both generous: the reader
		// seeing the break is no event the test can wait on.
		r := stopped(t, f, 3*time.Second, 6*time.Second)
		if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
			t.Errorf("turn.ended %+v", te)
		}
		if strings.Contains(r.journal.String(), "opencode interrupt not confirmed") {
			t.Error("the grace ended the turn while the stream was down")
		}
	})
}

// A stop asked for before the prompt was delivered is asked again when the delivery arrives, and the interrupted
// frame before delivery still ends the turn; the grace cancels a prompt that never ran.
func TestInterruptBeforeDelivery(t *testing.T) {
	// Serial: the stop and its calls must come within the delivery bound.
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
	t.Run("interrupted frame of an earlier execution cancels the queued prompt", func(t *testing.T) {
		f := newFake(t)
		f.onPrompt = func(int, string) {}
		f.interruptReplyFor = func(int) bool { return true }
		f.onInterrupt = func(n int) {
			if n == 1 {
				// Before delivery nothing says whose execution the frame ends, so it may be an earlier one's: the
				// queued prompt has to go with it, or the server runs the stopped message with no turn open.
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
		if got := f.cancelledIDs(); len(got) != 1 || got[0] != "msg_m1" {
			t.Errorf("cancelled %v, want the queued prompt", got)
		}
	})
	t.Run("a cancel that fails keeps the turn open", func(t *testing.T) {
		f := newFake(t)
		f.cancelStatus = http.StatusInternalServerError
		f.onPrompt = func(int, string) {}
		f.interruptReplyFor = func(int) bool { return true }
		f.onInterrupt = func(n int) {
			if n == 1 {
				f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid,
					"reason": "user"}))
			}
		}
		r := newRig(t, opts{serve: f, interruptGrace: 100 * time.Millisecond})
		r.send("m1", "hold")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		// The frame alone does not end the turn: the queue still holds the prompt, and the grace found no way either.
		evs := r.waitNotice("interrupt_failed")
		if n := count(evs, event.KindTurnEnded); n != 0 {
			t.Fatalf("%d turn.ended after a failed cancel", n)
		}
	})
	t.Run("grace cancels the prompt", func(t *testing.T) {
		f := newFake(t)
		f.onPrompt = func(int, string) {}
		r := newRig(t, opts{serve: f, interruptGrace: 100 * time.Millisecond})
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
	t.Run("delivery timeout that cancels ends interrupted", func(t *testing.T) {
		f := newFake(t)
		// The stop's own call fails, so no grace runs: the delivery timeout's cancel is what stops the prompt.
		f.interruptStatusFor = func(n int) int {
			if n == 1 {
				return http.StatusInternalServerError
			}
			return 0
		}
		f.onPrompt = func(int, string) {}
		r := newRig(t, opts{serve: f, deliverTimeout: time.Second})
		r.send("m1", "hold")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		r.waitNotice("interrupt_failed")
		// The owner's stop stands: the prompt never ran and is cancelled, so the turn ends as they decided.
		if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted ||
			te.ErrorCode != "" {
			t.Errorf("turn.ended %+v", te)
		}
		if got := f.cancelledIDs(); len(got) != 1 || got[0] != "msg_m1" {
			t.Errorf("cancelled %v, want the queued prompt", got)
		}
	})
	t.Run("delivery timeout whose cancel fails ends not started", func(t *testing.T) {
		f := newFake(t)
		f.cancelStatus = http.StatusInternalServerError
		f.onPrompt = func(int, string) {}
		r := newRig(t, opts{serve: f, interruptGrace: 500 * time.Millisecond, deliverTimeout: 2 * time.Second})
		r.send("m1", "hold")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
			t.Fatal(err)
		}
		r.waitNotice("interrupt_failed")
		// Neither the stop nor a cancel took: the prompt may still run, so the turn is not reported as interrupted.
		if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeError ||
			te.ErrorCode != adapterkit.CodeStart {
			t.Errorf("turn.ended %+v", te)
		}
	})
}

// A second stop whose call fails keeps the grace of the first one the server acknowledged: the end frame never
// comes, and the grace still ends the turn.
func TestInterruptFailedKeepsGrace(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.active = false
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.interruptReplyFor = func(int) bool { return true }
	// Call 0 is the pre-post one, call 1 the first stop, call 2 the second stop, which fails.
	f.interruptStatusFor = func(n int) int {
		if n == 2 {
			return http.StatusInternalServerError
		}
		return 0
	}
	// The first stop is answered once the second is queued: the answer arms the grace, and the loop goes from there
	// straight to the second stop, whose failure is heard before the grace can end the turn, however slow the test.
	second := make(chan struct{})
	queued := sync.OnceFunc(func() { close(second) })
	t.Cleanup(queued)
	f.beforeInterrupt = func(n int) {
		if n == 1 {
			<-second
		}
	}
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
			"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
	}
	r := newRig(t, opts{serve: f, interruptGrace: 500 * time.Millisecond})
	r.send("m1", "hold")
	waitFor(t, "the turn live", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the first stop", func() bool { return f.interruptCount() >= 2 })
	if _, err := r.h.Command(command(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	queued()
	evs := r.waitNotice("interrupt_failed")
	if n := count(evs, event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended before the grace", n)
	}
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v", te)
	}
}

// A stop the server answered with nothing running, on a queued prompt: once the prompt is delivered, the stop is asked
// again, and when that call fails the first stop's grace must not end the turn that now runs unchecked.
func TestInterruptUnackedGraceGoneOnDelivery(t *testing.T) {
	t.Parallel()
	// Generous: the stream reader taking the delivery frame is no event the test can wait on.
	const grace = 3 * time.Second
	f := newFake(t)
	f.onPrompt = func(int, string) {}
	// Call 0 is the pre-post one, call 1 the stop (answered with nothing running), call 2 the stop on delivery.
	f.interruptStatusFor = func(n int) int {
		if n == 2 {
			return http.StatusInternalServerError
		}
		return 0
	}
	// The stop is answered once the delivery is on the stream: the answer arms the grace, and the delivery takes it
	// away once the stream reader hands it to the loop.
	pushed := make(chan struct{})
	answer := sync.OnceFunc(func() { close(pushed) })
	t.Cleanup(answer)
	f.beforeInterrupt = func(n int) {
		if n == 1 {
			<-pushed
		}
	}
	r := newRig(t, opts{serve: f, interruptGrace: grace})
	r.send("m1", "hold")
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop", func() bool { return f.interruptCount() >= 2 })
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_m1"}))
	answer()
	r.waitNotice("interrupt_failed")
	// Past the first stop's grace, armed before the failed second stop: the turn runs on, since nothing stopped it.
	time.Sleep(grace + 500*time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 0 {
		t.Fatalf("%d turn.ended while the delivered prompt runs unstopped", n)
	}
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v", te)
	}
}

// A prompt that never answers leaves a doubt whether it ran: the turn fails, and the next send stops it first.
func TestPromptTimeoutMarksDirty(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.dropPromptFor = func(n int) bool { return n == 0 }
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
	// The life's start read the inbox and the job list, so no turn end reads it here.
	reqs := f.requests()
	if len(reqs) < 5 || reqs[0] != "inbox" || reqs[1] != "jobs" || reqs[len(reqs)-2] != "interrupt" ||
		reqs[len(reqs)-1] != "prompt" {
		t.Errorf("requests %v, want the second prompt after an interrupt", reqs)
	}
}

// turnStarts are the logged turn.started payloads and the turns they opened, in order.
func turnStarts(t *testing.T, evs []event.Event) ([]event.TurnStarted, []string) {
	t.Helper()
	var out []event.TurnStarted
	var turns []string
	for _, e := range evs {
		if e.Kind != event.KindTurnStarted {
			continue
		}
		var p event.TurnStarted
		if err := json.Unmarshal(e.Data, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
		turns = append(turns, e.Turn)
	}
	return out, turns
}

// providerRig is a rig whose first message ran to its end, so the session is set up and no turn is open: what the
// server runs next by itself is a turn of its own. Later prompts reply with their own assistant message id.
func providerRig(t *testing.T, f *fakeServe) *rig {
	t.Helper()
	return providerRigWith(t, opts{serve: f})
}

// providerRigWith is providerRig with the rig's options; o.serve is the fake.
func providerRigWith(t *testing.T, o opts) *rig {
	t.Helper()
	f := o.serve
	f.assistantID = func(n int) string {
		if n == 0 {
			return fixtureMessage
		}
		return fmt.Sprintf("msg_second%d", n)
	}
	r := newRig(t, o)
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	return r
}

// startProviderRun pushes the start of an execution the server began by itself and waits for the host to open its
// turn, which it checks is marked as the provider's; it returns that turn's id.
func startProviderRun(t *testing.T, r *rig) string {
	t.Helper()
	before := count(r.events(), event.KindTurnStarted)
	r.f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": r.f.sid}))
	starts, turns := turnStarts(t, r.waitKind(event.KindTurnStarted, before+1))
	if got := starts[len(starts)-1]; got.Origin != event.TurnOriginProvider || got.MessageID != "" {
		t.Fatalf("turn.started %+v, want one the provider began", got)
	}
	return turns[len(turns)-1]
}

// An execution of the session that starts while no turn is open is the server's own: it is announced as a turn the
// provider began, its frames are that turn's, and its own end closes it, so the next post needs no stop first.
func TestExecutionStartedOutsideTurnAnnounced(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	turn := startProviderRun(t, r)
	f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid, "assistantMessageID": "msg_bg",
		"ordinal": 0, "text": "the job is done"}))
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeCompleted || te.Origin != "" {
		t.Errorf("provider turn.ended %+v", te)
	}
	var found bool
	for _, e := range evs {
		if e.Kind == event.KindAssistantText && e.Turn == turn {
			found = true
		}
	}
	if !found {
		t.Errorf("no assistant.text in the provider's turn %s: %v", turn, kinds(evs))
	}
	n := len(f.requests())
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 3)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("third turn.ended %+v", te)
	}
	if got := f.orderSince(n); !slices.Equal(got, []string{"prompt"}) {
		t.Errorf("requests %v, want the prompt alone: the provider's run ended by its own frame", got)
	}
}

// The recorded background shell: the owner's turn starts a command that outlives its timeout and ends; the command's
// result comes back as a synthetic inbox item, and the run the server starts for it is a turn of its own, with its
// text and usage.
func TestBackgroundShellReplay(t *testing.T) {
	t.Parallel()
	frames := readFrames(t, backgroundShell)
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.replay(frames, backgroundShellSID, backgroundShellInbox, prompt, "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "run it in the background")
	evs := r.waitKind(event.KindTurnEnded, 2)
	starts, turns := turnStarts(t, evs)
	if len(starts) != 2 || starts[0].MessageID != "m1" || starts[0].Origin != "" ||
		starts[1].Origin != event.TurnOriginProvider || starts[1].MessageID != "" {
		t.Fatalf("turn.started %+v", starts)
	}
	var ends []event.TurnEnded
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			var te event.TurnEnded
			if err := json.Unmarshal(e.Data, &te); err != nil {
				t.Fatal(err)
			}
			ends = append(ends, te)
		}
	}
	if ends[0].Outcome != event.TurnOutcomeCompleted {
		t.Errorf("owner's turn.ended %+v", ends[0])
	}
	want := event.Usage{InputTokens: 409, OutputTokens: 47 + 653, CacheReadTokens: 18432}
	if te := ends[1]; te.Outcome != event.TurnOutcomeCompleted || te.Origin != "" || te.Usage == nil ||
		*te.Usage != want || te.Model != "opencode/seaglass-alpha-free" {
		t.Errorf("provider's turn.ended %+v, want completed with the run's usage and no origin", te)
	}
	var texts []string
	for _, e := range evs {
		if e.Kind == event.KindAssistantText && e.Turn == turns[1] {
			var p event.AssistantText
			_ = json.Unmarshal(e.Data, &p)
			texts = append(texts, p.Text)
		}
	}
	if len(texts) != 1 || !strings.HasPrefix(texts[0], "The command finished after its 40-second sleep") {
		t.Errorf("provider turn's texts %q", texts)
	}
}

// A run the server started ends with its own end frame, whichever it is.
func TestProviderTurnEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		frame   string
		data    map[string]any
		outcome event.TurnOutcome
		code    string
	}{
		{"interrupted", "session.execution.interrupted", map[string]any{"reason": "user"},
			event.TurnOutcomeInterrupted, ""},
		{"failed", "session.execution.failed", map[string]any{"error": map[string]any{"type": "boom"}},
			event.TurnOutcomeError, "provider_error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			r := providerRig(t, f)
			startProviderRun(t, r)
			tc.data["sessionID"] = f.sid
			f.push(jsonFrame(tc.frame, tc.data))
			te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2))
			if te.Outcome != tc.outcome || te.ErrorCode != tc.code {
				t.Errorf("turn.ended %+v, want %s %q", te, tc.outcome, tc.code)
			}
		})
	}
}

// The owner's stop reaches a run the server started like any live turn: one interrupt, no prompt to cancel, and the
// frame the stop brings ends the turn interrupted.
func TestProviderTurnInterrupt(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	startProviderRun(t, r)
	f.mu.Lock()
	f.interruptReplyFor = func(int) bool { return true }
	f.onInterrupt = func(int) {
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	}
	f.mu.Unlock()
	before := f.interruptCount()
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := f.interruptCount() - before; n != 1 {
		t.Errorf("%d interrupts, want one", n)
	}
	if got := f.cancelledIDs(); len(got) != 0 {
		t.Errorf("cancelled %v, want nothing: the server queued no prompt of Flow's", got)
	}
}

// An own prompt's execution is never announced: the turn is open before its start frame is read, so the owner's turn
// is the only one.
func TestOwnPromptNotAnnounced(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.enqueued", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.sendFixture(fixtureMessage, prompt, "", "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.send("m2", "two")
	evs := r.waitKind(event.KindTurnEnded, 2)
	starts, _ := turnStarts(t, evs)
	if len(starts) != 2 || starts[0].MessageID != "m1" || starts[1].MessageID != "m2" {
		t.Errorf("turn.started %+v, want the two messages' own", starts)
	}
	for _, s := range starts {
		if s.Origin != "" {
			t.Errorf("turn.started %+v announced as the provider's", s)
		}
	}
	if n := count(evs, event.KindTurnEnded); n != 2 {
		t.Errorf("%d turn.ended, want two", n)
	}
}

// A stream that breaks while a run the server started is open, before its trigger was seen delivered, cannot catch it
// up from the record, which is found by that trigger: the turn ends there as a catch-up that gave out ends, its open
// tool closed, no message named, and the next post stops whatever of it may still run.
func TestProviderTurnStreamBreak(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	startProviderRun(t, r)
	f.push(jsonFrame("session.tool.input.started", map[string]any{"sessionID": f.sid, "id": "call_bg", "name": "shell"}))
	f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": f.sid, "id": "call_bg",
		"input": map[string]any{"command": "sleep 9"}}))
	r.waitKind(event.KindToolStarted, 1)
	lists := f.messageCallCount()
	opened := f.eventCount()
	f.closeStreams()
	evs := r.waitKind(event.KindTurnEnded, 2)
	te := lastTurnEnded(t, evs)
	if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited {
		t.Errorf("turn.ended %+v", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("notice %+v: a run the server started has no message", n)
	}
	var tf event.ToolFinished
	for _, e := range evs {
		if e.Kind == event.KindToolFinished {
			_ = json.Unmarshal(e.Data, &tf)
		}
	}
	if tf.ToolID != "call_bg" || tf.Status != event.ToolStatusInterrupted {
		t.Errorf("tool.finished %+v, want the open call closed as interrupted", tf)
	}
	waitFor(t, "the reconnect", func() bool { return f.eventCount() > opened })
	n := len(f.requests())
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 3)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("next turn.ended %+v", te)
	}
	if got := f.orderSince(n); !slices.Equal(got, []string{"interrupt", "prompt"}) {
		t.Errorf("requests %v, want the post after a stop", got)
	}
	if got := f.messageCallCount(); got != lists {
		t.Errorf("%d message list reads after the break, want none", got-lists)
	}
}

// shellRun splits the recorded background shell: owner is the owner's turn through its end, start the frames of the
// run the server started up to and including its trigger's delivery, rest that run's frames after it.
func shellRun(t *testing.T) (owner, start, rest []fixtureFrame) {
	t.Helper()
	frames := readFrames(t, backgroundShell)
	ownerEnd := slices.IndexFunc(frames, func(fr fixtureFrame) bool { return fr.typ == "session.execution.succeeded" })
	delivered := -1
	for i := ownerEnd + 1; i < len(frames); i++ {
		if frames[i].typ == "session.inbox.delivered" {
			delivered = i
			break
		}
	}
	if ownerEnd < 0 || delivered < 0 {
		t.Fatal("the recording holds no run of the server's own after the owner's turn")
	}
	return frames[:ownerEnd+1], frames[ownerEnd+1 : delivered+1], frames[delivered+1:]
}

// shellRig runs the recorded owner's turn of the background shell to its end; a later prompt runs the text turn under
// its own assistant message id.
func shellRig(t *testing.T, f *fakeServe, owner []fixtureFrame) *rig {
	t.Helper()
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.replay(owner, backgroundShellSID, backgroundShellInbox, prompt, "")
			return
		}
		f.sendFixture(fmt.Sprintf("msg_second%d", n), prompt, "", "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "run it in the background")
	r.waitKind(event.KindTurnEnded, 1)
	return r
}

// providerRunEnded checks the second turn: the provider's, its one text and one thinking block, and its end with the
// recorded run's usage counted once.
func providerRunEnded(t *testing.T, evs []event.Event) {
	t.Helper()
	starts, turns := turnStarts(t, evs)
	if len(starts) != 2 || starts[1].Origin != event.TurnOriginProvider || starts[1].MessageID != "" {
		t.Fatalf("turn.started %+v, want the owner's, then the provider's", starts)
	}
	if got := textsIn(t, evs, turns[1]); !slices.Equal(got, []string{"msg_236f61f6c001N2S7CSfdZbqoRM:0"}) {
		t.Errorf("texts in the provider's turn %v, want the run's one block once", got)
	}
	thinking := 0
	for _, e := range evs {
		if e.Kind == event.KindAssistantThinking && e.Turn == turns[1] {
			thinking++
		}
	}
	if thinking != 1 {
		t.Errorf("%d thinking blocks in the provider's turn, want one", thinking)
	}
	if n := count(evs, event.KindTurnEnded); n != 2 {
		t.Errorf("%d turn.ended, want two", n)
	}
	want := event.Usage{InputTokens: 409, OutputTokens: 47 + 653, CacheReadTokens: 18432}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted || te.ErrorCode != "" ||
		te.Usage == nil || *te.Usage != want || te.Model != "opencode/seaglass-alpha-free" {
		t.Errorf("provider's turn.ended %+v, want completed with the run's usage %+v", te, want)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("notice %+v: a run the server started has no message", n)
	}
}

// A stream that breaks while a run the server started is open, after its trigger was delivered, catches the run up
// like any live turn: the record found by the trigger brings the step the break hid, the run goes on live, and the
// frames that follow for that same step add no second row and no second count before its end frame ends it.
func TestProviderTurnStreamBreakCatchesUp(t *testing.T) {
	t.Parallel()
	owner, start, rest := shellRun(t)
	f := newFake(t)
	f.messageList = readMessages(t, backgroundShellMessages)[1:] // the run still going: no idle above it yet
	r := shellRig(t, f, owner)
	f.replay(start, backgroundShellSID, "", "", "")
	r.waitKind(event.KindTurnStarted, 2)
	lists := f.messageCallCount()
	f.closeStreams()
	// The owner's turn holds one text; the run's comes from the record.
	r.waitKind(event.KindAssistantText, 2)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended, want the break to leave the run open", n)
	}
	if f.messageCallCount() == lists {
		t.Error("the record was never read")
	}
	f.replay(rest, backgroundShellSID, "", "", "")
	providerRunEnded(t, r.waitKind(event.KindTurnEnded, 2))
}

// A run the server started that ends while the stream is down ends from the record once the stream is back, with the
// record's outcome and sums, and leaves nothing for the next post to stop.
func TestProviderTurnStreamBreakRecordEnds(t *testing.T) {
	t.Parallel()
	owner, start, _ := shellRun(t)
	f := newFake(t)
	f.messageList = readMessages(t, backgroundShellMessages)
	r := shellRig(t, f, owner)
	f.replay(start, backgroundShellSID, "", "", "")
	r.waitKind(event.KindTurnStarted, 2)
	f.mu.Lock()
	f.active = false
	f.mu.Unlock()
	f.closeStreams()
	providerRunEnded(t, r.waitKind(event.KindTurnEnded, 2))
	n := len(f.requests())
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 3)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("next turn.ended %+v", te)
	}
	if got := f.orderSince(n); !slices.Equal(got, []string{"prompt"}) {
		t.Errorf("requests %v, want the post alone: the record ended the run", got)
	}
}

// A stream that breaks with no turn open while the server starts a run of its own: the reconnect finds the session
// running and the record's running execution triggered by a synthetic item, so the run opens as the provider's, the
// step the break hid comes from the record, the frames that follow add nothing twice, and their end ends it. The next
// post needs no stop first.
func TestStreamBreakOutsideTurnResumesProviderRun(t *testing.T) {
	t.Parallel()
	owner, _, rest := shellRun(t)
	f := newFake(t)
	r := shellRig(t, f, owner)
	f.mu.Lock()
	f.messageList = readMessages(t, backgroundShellMessages)[1:]
	f.active = true
	f.mu.Unlock()
	f.closeStreams()
	starts, _ := turnStarts(t, r.waitKind(event.KindTurnStarted, 2))
	if starts[1].Origin != event.TurnOriginProvider {
		t.Fatalf("turn.started %+v, want the provider's", starts[1])
	}
	r.waitKind(event.KindAssistantText, 2)
	f.replay(rest, backgroundShellSID, "", "", "")
	providerRunEnded(t, r.waitKind(event.KindTurnEnded, 2))
	n := len(f.requests())
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 3)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("next turn.ended %+v", te)
	}
	if got := f.orderSince(n); !slices.Equal(got, []string{"prompt"}) {
		t.Errorf("requests %v, want the post alone: the run was seen to its end", got)
	}
}

// A session that runs after a break with no turn open, whose record does not show a run the server started for a
// synthetic item, or cannot be read, is not taken up: no turn is announced, and the next post stops it first.
func TestStreamBreakOutsideTurnRunNotResumed(t *testing.T) {
	t.Parallel()
	recorded := func(t *testing.T) []map[string]any { return readMessages(t, backgroundShellMessages) }
	for _, tc := range []struct {
		name   string
		list   func(t *testing.T) []map[string]any
		status int
	}{
		{"user first", func(t *testing.T) []map[string]any {
			// A run whose first entry is a prompt, above the owner's ended turn.
			return append([]map[string]any{{"id": "msg_run", "type": "assistant"},
				{"id": "msg_other", "type": "user", "text": "x"}}, recorded(t)[3:]...)
		}, 0},
		{"user shell first", func(t *testing.T) []map[string]any {
			// A run whose oldest entries are a command the owner ran and its result item, which the prompt above
			// them took in: the result starts no run, so the prompt is the run's first entry.
			return append([]map[string]any{{"id": "msg_run", "type": "assistant"},
				{"id": "msg_other", "type": "user", "text": "x"},
				{"id": "msg_shellresult", "type": "synthetic", "text": "The following shell command was executed by the user:",
					"metadata": map[string]any{"source": "shell", "shellID": "sh_1", "state": "completed"}},
				{"id": "msg_shell", "type": "shell", "shellID": "sh_1", "command": "ls"}}, recorded(t)[3:]...)
		}, 0},
		{"user shell result first", func(t *testing.T) []map[string]any {
			return append([]map[string]any{{"id": "msg_run", "type": "assistant"},
				{"id": "msg_other", "type": "user", "text": "x"},
				{"id": "msg_shellresult", "type": "synthetic", "text": "The following shell command was executed by the user:",
					"metadata": map[string]any{"source": "shell", "shellID": "sh_1", "state": "completed"}}},
				recorded(t)[3:]...)
		}, 0},
		{"no idle", func(t *testing.T) []map[string]any {
			// The list ends before any execution's end.
			return recorded(t)[4:]
		}, 0},
		{"list fails", recorded, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, _, _ := shellRun(t)
			f := newFake(t)
			r := shellRig(t, f, owner)
			f.mu.Lock()
			f.messageList, f.messageStatus, f.active = tc.list(t), tc.status, true
			lists := f.messageCalls
			f.mu.Unlock()
			f.closeStreams()
			waitFor(t, "the reconnect's read of the record", func() bool { return f.messageCallCount() > lists })
			n := len(f.requests())
			r.send("m2", "two")
			evs := r.waitKind(event.KindTurnEnded, 2)
			if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
				t.Errorf("second turn.ended %+v", te)
			}
			starts, _ := turnStarts(t, evs)
			if len(starts) != 2 || starts[1].MessageID != "m2" {
				t.Errorf("turn.started %+v, want the two messages' alone", starts)
			}
			// The turn's end reads the job list for the shell its call moved to the background, reported since.
			if got := f.orderSince(n); !slices.Equal(got, []string{"interrupt", "prompt", "jobs"}) {
				t.Errorf("requests %v, want the post after a stop", got)
			}
		})
	}
}

// A stream that breaks while no turn is open hides whatever the server started meanwhile (the frames of an execution of
// its own, the prompt it raised): the reconnect asks the active list, and the next post stops the session before it
// posts when it runs or the list cannot say. An idle session is posted to straight away.
func TestStreamBreakOutsideTurnMarksDirty(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		active    bool
		status    int
		interrupt bool
	}{
		{"running", true, 0, true},
		{"idle", false, 0, false},
		{"list fails", false, http.StatusInternalServerError, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			f.mu.Lock()
			f.active, f.activeStatus = tc.active, tc.status
			asked := f.activeCalls
			f.mu.Unlock()
			opened := f.eventCount()
			f.closeStreams()
			waitFor(t, "the reconnect and its check", func() bool {
				return f.eventCount() > opened && f.activeCallCount() > asked
			})
			r.send("m2", "two")
			if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeCompleted {
				t.Errorf("second turn.ended %+v", te)
			}
			reqs := f.requests()
			if len(reqs) < 2 || reqs[len(reqs)-1] != "prompt" ||
				(reqs[len(reqs)-2] == "interrupt") != tc.interrupt {
				t.Errorf("requests %v, interrupt before the second prompt: want %v", reqs, tc.interrupt)
			}
		})
	}
}

// An interrupt before the post that fails does not post: the earlier execution may still run, so the new message
// waits and the following send tries the interrupt again.
func TestInterruptBeforePostFailure(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f, resyncTimeout: 100 * time.Millisecond})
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
	t.Parallel()
	f := newFake(t)
	f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
	f.onPrompt = func(int, string) { f.closeStreams() }
	r := newRig(t, opts{serve: f, resyncTimeout: 100 * time.Millisecond})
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
	t.Parallel()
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
	for len(ended) < 2 {
		d := waittest.Recv(t, fmt.Sprintf("turn.ended draft %d of two", len(ended)+1), out)
		if d.Kind == event.KindTurnEnded {
			var te event.TurnEnded
			_ = json.Unmarshal(d.Data, &te)
			ended = append(ended, te)
		}
	}
}

// Frames of another session and frames without a session change nothing; a form of another session is not this
// one's to show.
func TestOtherSessionsDropped(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": "ses_other",
			"assistantMessageID": "msg_other", "ordinal": 0, "text": "other"}))
		f.push(jsonFrame("session.text.ended", map[string]any{"assistantMessageID": "msg_bare", "ordinal": 0,
			"text": "no session"}))
		f.sendFixture(fixtureMessage, prompt, "", "session.step.ended")
		// Inside the live turn, where a form of this session would be shown.
		f.push(jsonFrame("form.created", map[string]any{"form": map[string]any{"id": "frm_b",
			"sessionID": "ses_other", "metadata": map[string]any{"kind": "question"}}}))
		f.sendFixture(fixtureMessage, prompt, "session.step.ended", "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "hello")
	evs := r.waitKind(event.KindTurnEnded, 1)
	texts := assistantTexts(t, evs)
	if len(texts) != 1 || texts[0].Text != "pong" {
		t.Errorf("texts %+v", texts)
	}
	if n := count(evs, event.KindQuestionAsked); n != 0 {
		t.Errorf("%d question.asked for another session's form, want none", n)
	}
}

// A frame the envelope cannot hold is skipped, and nothing of its bytes reaches the journal or the log.
func TestBadFrameSkipped(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	// Every bound a stop could wait out is a minute, the wait to reconnect 30 s (the adapter's most): a stop that
	// waits for any of them takes longer than limit.
	const limit = 20 * time.Second
	far := opts{callTimeout: time.Minute, deliverTimeout: time.Minute, interruptGrace: time.Minute,
		resyncTimeout: time.Minute, jobListTimeout: time.Minute, reportTimeout: time.Minute,
		reportStopBound: time.Minute, shellStopWait: time.Minute, shellKillGrace: time.Minute,
		reconnect: 30 * time.Second}
	t.Run("stream open", func(t *testing.T) {
		r := newRig(t, far)
		waitFor(t, "an open stream", func() bool { return r.f.streamCount() >= 1 })
		if took := r.stop(); took > limit {
			t.Errorf("stop took %s", took)
		}
	})
	t.Run("waiting to reconnect", func(t *testing.T) {
		f := newFake(t)
		f.eventStatus = http.StatusInternalServerError
		o := far
		o.serve = f
		r := newRig(t, o)
		waitFor(t, "a failed open", func() bool {
			return strings.Contains(r.journal.String(), "opencode event stream not opened")
		})
		if took := r.stop(); took > limit {
			t.Errorf("stop took %s", took)
		}
	})
}

// The recorded tool turn through a real host: the tool rows reach the log under the ids they started with, progress
// stays ephemeral, and a stream that breaks with a tool open finishes that tool as interrupted before the turn's end.
func TestToolTurn(t *testing.T) {
	t.Parallel()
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
		// No list to catch up from: the catch-up gives out with the shell call still open.
		f.messageStatusFor = func(int) int { return http.StatusInternalServerError }
		frames := readFrames(t, toolTurn)
		f.onPrompt = func(_ int, prompt string) {
			f.replay(frames, toolTurnSID, toolTurnInbox, prompt, "session.tool.progress")
			f.closeStreams()
		}
		r := newRig(t, opts{serve: f, resyncTimeout: 100 * time.Millisecond})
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// A subagent's request_secret call is asked in the child's session: it reaches this session's owner as a secret
// request, and the answer goes to the child's permission route, as any child prompt's does.
func TestSubagentSecretRequestAnswered(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
		f.push(jsonFrame("permission.asked", map[string]any{"id": "per_secret", "sessionID": child,
			"action": "flow_request_secret", "resources": []string{"*"}, "save": []string{"*"},
			"metadata": map[string]any{"input": map[string]any{"name": "github-token", "purpose": "push"}},
			"source":   map[string]any{"type": "tool", "messageID": "msg_c", "id": "call_secret"}}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	evs := r.waitKind(event.KindPermissionRequested, 1)
	var asked event.PermissionRequested
	turnEvent(t, evs, event.KindPermissionRequested, &asked)
	if asked.RequestID != "per_secret" || asked.Kind != event.PermissionKindSecret ||
		asked.Tool != "flow_request_secret" || asked.CanAlwaysAllow ||
		string(asked.Input) != `{"name":"github-token","purpose":"push"}` {
		t.Errorf("request %+v, want the child's secret request", asked)
	}
	// The owner's value, staged by flowd (the host's Root is the rig's directory).
	staged := filepath.Join(filepath.Dir(r.logPath), layout.SecretPendingFile(sid, layout.SecretKey(asked.RequestID)))
	if err := os.MkdirAll(filepath.Dir(staged), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("v"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Command(command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: asked.RequestID, Decision: event.ReplyDecisionAllowOnce, Provided: true})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the child's reply", func() bool { return len(f.permissionPaths()) == 1 })
	if got, want := f.permissionPaths()[0], "/api/session/"+child+"/permission/per_secret/reply"; got != want {
		t.Errorf("path %q, want %q", got, want)
	}
	if decisions, _ := f.permissionReplies(); !slices.Equal(decisions, []string{"once"}) {
		t.Errorf("decisions %v, want once", decisions)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(r.logPath), layout.SecretFile(sid, "github-token"))); err != nil {
		t.Errorf("the staged value was not moved in: %v", err)
	}
}

// A subagent's prompts wait one behind the other like this session's: the frames that follow its reply carry the
// subagent's id, so they are what ends the wait and shows the prompt it asked next.
func TestSubagentSecondRequestShown(t *testing.T) {
	t.Parallel()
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

// crossRig is a rig whose drafts reach the host through the test's own pump instead of the host's, which parks the
// first turn.started until the test releases it: the host opens the owner's turn before it reads the announcement of
// the run the server started, as when the owner's message.send and that announcement cross.
type crossRig struct {
	*rig
	held    chan struct{}
	release chan struct{}
}

func newCrossRig(t *testing.T, f *fakeServe) *crossRig {
	t.Helper()
	return newCrossRigWith(t, opts{serve: f})
}

// newCrossRigWith is newCrossRig built with o.
func newCrossRigWith(t *testing.T, o opts) *crossRig {
	t.Helper()
	r, a := buildRig(t, o)
	c := &crossRig{rig: r, held: make(chan struct{}), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	out := make(chan event.EventDraft, 64)
	errc := make(chan error, 1)
	go func() { errc <- a.Run(ctx, out) }()
	go func() {
		parked := false
		for {
			select {
			case d := <-out:
				if !parked && d.Kind == event.KindTurnStarted {
					parked = true
					close(c.held)
					select {
					case <-c.release:
					case <-ctx.Done():
					}
				}
				r.h.Draft(d)
			case err := <-errc:
				r.done <- err
				return
			}
		}
	}()
	t.Cleanup(func() { r.stop() })
	return c
}

// cross starts a run of the server's own, lets the adapter announce it, then sends the owner's message through the
// host before the host reads that announcement: the host opens the message's turn and drops the announcement, while
// the adapter has the run open when the message reaches it. It returns once the message was posted.
func (c *crossRig) cross(id, text string) {
	c.t.Helper()
	waitFor(c.t, "the stream", func() bool { return c.f.connectedCount() > 0 })
	c.f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": c.f.sid}))
	waittest.Done(c.t, "the run's announcement", c.held)
	n := c.f.promptCount()
	c.send(id, text)
	waitFor(c.t, "the post", func() bool { return c.f.promptCount() > n })
	close(c.release)
}

func (f *fakeServe) connectedCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected
}

// enqueueOnly answers a prompt the way the server answers one posted during a run: queued, nothing delivered yet.
func enqueueOnly(f *fakeServe) {
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.enqueued", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
	}
}

// pushStep pushes one model step of the session: its text, then its end with the step's tokens and cost.
func pushStep(f *fakeServe, messageID, text string, input, output int) {
	f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid, "assistantMessageID": messageID,
		"ordinal": 0, "text": text}))
	f.push(jsonFrame("session.step.ended", map[string]any{"sessionID": f.sid, "assistantMessageID": messageID,
		"tokens": map[string]any{"input": input, "output": output, "reasoning": 0,
			"cache": map[string]any{"read": 0, "write": 0}}, "cost": 0.01}))
}

// textsIn are the block ids of the assistant texts logged in the turn.
func textsIn(t *testing.T, evs []event.Event, turn string) []string {
	t.Helper()
	var out []string
	for _, e := range evs {
		if e.Kind != event.KindAssistantText || e.Turn != turn {
			continue
		}
		var p event.AssistantText
		if err := json.Unmarshal(e.Data, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p.BlockID)
	}
	return out
}

// A message that crosses a run the server started is posted into it without a stop, and the server's delivery makes
// the run the message's turn: the host logs one turn, the message's, ended completed with the usage of the whole run.
func TestCrossedMessageDelivered(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	enqueueOnly(f)
	c := newCrossRig(t, f)
	c.cross("m1", "one")
	pushStep(f, "msg_run", "before the delivery", 100, 10)
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_m1"}))
	pushStep(f, "msg_next", "after the delivery", 200, 20)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := c.waitKind(event.KindTurnEnded, 1)
	starts, turns := turnStarts(t, evs)
	if len(starts) != 1 || starts[0].MessageID != "m1" || starts[0].Origin != "" {
		t.Fatalf("turn.started %+v, want the message's alone", starts)
	}
	te := lastTurnEnded(t, evs)
	want := event.Usage{InputTokens: 300, OutputTokens: 30}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != want {
		t.Errorf("turn.ended %+v, want completed with the whole run's usage %+v", te, want)
	}
	if got := textsIn(t, evs, turns[0]); !slices.Equal(got, []string{"msg_run:0", "msg_next:0"}) {
		t.Errorf("texts in the message's turn %v, want both steps'", got)
	}
	if got := f.requests(); slices.Contains(got, "interrupt") {
		t.Errorf("requests %v, want the post without a stop", got)
	}
	if got := f.promptIDs(); !slices.Equal(got, []string{"msg_m1"}) {
		t.Errorf("prompts %v", got)
	}
}

// A run that ends before it took the crossed message in hands the turn over: its marked end is dropped by the host,
// the run the server starts for the queued message is not announced, and the message's turn ends with the sums of
// both runs.
func TestCrossedMessageAfterRun(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	enqueueOnly(f)
	c := newCrossRig(t, f)
	c.cross("m1", "one")
	pushStep(f, "msg_run", "the run's own", 100, 10)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_m1"}))
	pushStep(f, "msg_next", "the message's", 200, 20)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := c.waitKind(event.KindTurnEnded, 1)
	starts, turns := turnStarts(t, evs)
	if len(starts) != 1 || starts[0].MessageID != "m1" || starts[0].Origin != "" {
		t.Fatalf("turn.started %+v, want the message's alone", starts)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want one", n)
	}
	te := lastTurnEnded(t, evs)
	want := event.Usage{InputTokens: 300, OutputTokens: 30}
	if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != want {
		t.Errorf("turn.ended %+v, want completed with both runs' usage %+v", te, want)
	}
	if got := textsIn(t, evs, turns[0]); !slices.Equal(got, []string{"msg_run:0", "msg_next:0"}) {
		t.Errorf("texts in the message's turn %v, want both runs'", got)
	}
	if got := f.requests(); slices.Contains(got, "interrupt") || slices.Contains(got, "cancel") {
		t.Errorf("requests %v, want neither a stop nor a cancel", got)
	}
}

// The owner stops their turn while the crossed message is still queued: one stop for the run, the queued message is
// taken back, and the run's end is the end of the owner's turn.
func TestCrossedMessageInterrupt(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	enqueueOnly(f)
	f.interruptReplyFor = func(int) bool { return true }
	f.onInterrupt = func(int) {
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	}
	c := newCrossRig(t, f)
	c.cross("m1", "one")
	before := f.interruptCount()
	if _, err := c.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	evs := c.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v", te)
	}
	if n := f.interruptCount() - before; n != 1 {
		t.Errorf("%d interrupts, want one", n)
	}
	if got := f.cancelledIDs(); !slices.Equal(got, []string{"msg_m1"}) {
		t.Errorf("cancelled %v, want the crossed message", got)
	}
	if starts, _ := turnStarts(t, evs); len(starts) != 1 || starts[0].MessageID != "m1" {
		t.Errorf("turn.started %+v, want the message's alone", starts)
	}
}

// A post that fails while a run of the server's own is open ends the owner's turn as not started; the run is announced
// again, and its remaining frames land in a turn of the provider's.
func TestCrossedMessagePostFails(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.promptStatusFor = func(int) int { return http.StatusBadRequest }
	c := newCrossRig(t, f)
	c.cross("m1", "one")
	first := lastTurnEnded(t, c.waitKind(event.KindTurnEnded, 1))
	if first.Outcome != event.TurnOutcomeError || first.ErrorCode != adapterkit.CodeStart {
		t.Errorf("message's turn.ended %+v, want not started", first)
	}
	c.waitKind(event.KindTurnStarted, 2)
	pushStep(f, "msg_run", "the rest of the run", 100, 10)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := c.waitKind(event.KindTurnEnded, 2)
	starts, turns := turnStarts(t, evs)
	if len(starts) != 2 || starts[0].MessageID != "m1" || starts[1].Origin != event.TurnOriginProvider {
		t.Fatalf("turn.started %+v, want the message's, then the provider's", starts)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil ||
		te.Usage.InputTokens != 100 {
		t.Errorf("provider's turn.ended %+v", te)
	}
	if got := textsIn(t, evs, turns[1]); !slices.Equal(got, []string{"msg_run:0"}) {
		t.Errorf("texts in the provider's turn %v", got)
	}
}

// A stream that breaks while the crossed message waits for its delivery takes the run as the message's turn: the
// catch-up finds the record by the message's prompt and ends the turn from it, with nothing said about a message that
// did not run.
func TestCrossedMessageStreamBreak(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.messageList = turnRecord(withPrompt(readMessageList(t)))
	enqueueOnly(f)
	c := newCrossRig(t, f)
	c.cross("m1", "probe")
	f.closeStreams()
	evs := c.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	wantUsage := event.Usage{InputTokens: 5214, OutputTokens: 100, CacheReadTokens: 36992}
	if te.Outcome != event.TurnOutcomeCompleted || te.Origin != "" || te.Usage == nil || *te.Usage != wantUsage {
		t.Errorf("turn.ended %+v, want completed from the record %+v", te, wantUsage)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
		t.Errorf("notice %+v, want none once the record was read", n)
	}
	if starts, _ := turnStarts(t, evs); len(starts) != 1 || starts[0].MessageID != "m1" {
		t.Errorf("turn.started %+v, want the message's alone", starts)
	}
	if f.messageCallCount() == 0 {
		t.Error("the record was never read")
	}
}

// runningJob is a job as the job list serves a running shell command.
func runningJob(f *fakeServe, id string) map[string]any {
	return map[string]any{"kind": "shell", "id": id, "sessionID": f.sid, "status": "running",
		"title": "sleep 300; echo finished", "time": map[string]any{"started": 1796218990989}, "shellID": id,
		"command": "sleep 300; echo finished"}
}

// backgroundStop sends the owner's stop of the background work.
func (r *rig) backgroundStop(id string) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdTurnInterrupt, event.TurnInterrupt{Background: true})); err != nil {
		r.t.Fatal(err)
	}
}

// jobResult is the inbox item the server enqueues with a background job's result, as it did for a cancelled one.
func jobResult(f *fakeServe, inbox, job, state string) string {
	return jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": inbox, "sessionID": f.sid,
		"item": map[string]any{"type": "synthetic", "delivery": "steer", "payload": map[string]any{
			"text":        "<background-result kind=\"shell\" id=\"" + job + "\" state=\"" + state + "\">\n</background-result>",
			"description": "sleep 300; echo finished",
			"metadata":    map[string]any{"source": "shell", "shellID": job, "jobID": job, "state": state}}}})
}

// The owner's background stop with no turn open cancels the session's running jobs, and the run the server starts for
// a cancelled job's result is stopped before the model is called: no turn is announced, and the next message is posted
// without a stop first.
func TestBackgroundStopCancelsJobs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		jobs []string
	}{
		{"one job", []string{"sh_1"}},
		{"two jobs", []string{"sh_1", "sh_2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			r := providerRig(t, f)
			f.mu.Lock()
			for _, id := range tc.jobs {
				f.jobs = append(f.jobs, runningJob(f, id))
			}
			// A job that ended meanwhile is listed with its end: it is not cancelled.
			done := runningJob(f, "sh_done")
			done["status"] = "completed"
			f.jobs = append(f.jobs, done)
			// The server answers the stop of the wake-up with the run it stopped.
			f.interruptReplyFor = func(int) bool { return true }
			f.mu.Unlock()
			n := len(f.requests())
			interrupts := f.interruptCount()
			r.backgroundStop("i1")
			waitFor(t, "the cancels", func() bool { return len(f.jobCancelIDs()) == len(tc.jobs) })
			if got := f.jobCancelIDs(); !slices.Equal(got, tc.jobs) {
				t.Errorf("cancelled %v, want %v", got, tc.jobs)
			}
			// The server enqueues each result, starts one run, and delivers the results into it.
			for i, id := range tc.jobs {
				f.push(jobResult(f, fmt.Sprintf("msg_wake%d", i), id, "cancelled"))
			}
			f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
			for i := range tc.jobs {
				f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid,
					"inboxID": fmt.Sprintf("msg_wake%d", i)}))
			}
			waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() > interrupts })
			f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
			r.send("m2", "two")
			evs := r.waitKind(event.KindTurnEnded, 2)
			if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
				t.Errorf("next turn.ended %+v", te)
			}
			starts, _ := turnStarts(t, evs)
			if len(starts) != 2 || starts[0].MessageID != "m1" || starts[1].MessageID != "m2" {
				t.Errorf("turn.started %+v, want the two messages' alone", starts)
			}
			want := []string{"jobs"}
			for range tc.jobs {
				want = append(want, "jobcancel")
			}
			want = append(want, "interrupt", "prompt")
			if got := f.orderSince(n); !slices.Equal(got, want) {
				t.Errorf("requests %v, want %v: one stop of the wake-up, the post without another", got, want)
			}
			for _, nt := range notices(t, evs) {
				if nt.Code == "interrupt_failed" {
					t.Errorf("notice %+v", nt)
				}
			}
		})
	}
}

// A run the server starts for a result it did not get from a cancel is the provider's like any other, after a
// background stop that found nothing to cancel too.
func TestBackgroundStopLeavesOtherRuns(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	n := len(f.requests())
	r.backgroundStop("i1")
	waitFor(t, "the job list", func() bool { return slices.Contains(f.orderSince(n), "jobs") })
	f.push(jobResult(f, "msg_result", "sh_9", "completed"))
	startProviderRun(t, r)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	r.waitKind(event.KindTurnEnded, 2)
	if got := f.orderSince(n); !slices.Equal(got, []string{"jobs"}) {
		t.Errorf("requests %v, want the job list alone", got)
	}
}

// A plain stop with no turn open touches no background job.
func TestPlainStopLeavesJobs(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	f.mu.Unlock()
	n := len(f.requests())
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	if got := f.orderSince(n); !slices.Equal(got, []string{"prompt"}) {
		t.Errorf("requests %v, want the post alone", got)
	}
}

// A job list or a cancel that fails is a stop that did not take; the other jobs are still cancelled.
func TestBackgroundStopFails(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		list    int
		cancel  func(id string) int
		cancels []string
	}{
		{"list fails", http.StatusInternalServerError, nil, nil},
		{"cancel fails", 0, func(id string) int {
			if id == "sh_1" {
				return http.StatusInternalServerError
			}
			return 0
		}, []string{"sh_1", "sh_2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			r := providerRig(t, f)
			f.mu.Lock()
			f.jobs = []map[string]any{runningJob(f, "sh_1"), runningJob(f, "sh_2")}
			f.jobsStatus, f.jobCancelStatusFor = tc.list, tc.cancel
			f.mu.Unlock()
			r.backgroundStop("i1")
			r.waitNotice("interrupt_failed")
			if got := f.jobCancelIDs(); !slices.Equal(got, tc.cancels) {
				t.Errorf("cancels %v, want %v", got, tc.cancels)
			}
		})
	}
}

// A background stop the adapter gets while a turn is open is ignored: the turn's work is not what the owner stopped.
// The host never forwards one then, so the adapter is driven on its own here. A stop whose payload cannot be read
// counts as the plain one.
func TestBackgroundStopInTurnIgnored(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	f.mu.Unlock()
	f.onPrompt = func(int, string) {} // the prompt stays queued: the turn stays open
	a := opencode.New(opencode.Config{Client: opencode.NewClient(f.URL(), password), Session: sid,
		Dir: t.TempDir(), Model: model, Reconnect: 10 * time.Millisecond,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan event.EventDraft, 64)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = a.Run(ctx, out)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	_ = a.Send(command(t, "c1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "one",
		Origin: event.MessageOriginUser}))
	waitFor(t, "the post", func() bool { return f.promptCount() == 1 })
	before := f.interruptCount()
	// The life's start read the job list already; the stops read none.
	n := len(f.requests())
	_ = a.Send(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Background: true}))
	_ = a.Send(event.Command{V: event.Version, ID: "i2", Session: sid, Kind: event.CmdTurnInterrupt,
		Data: json.RawMessage(`{"background":"yes"}`)})
	waitFor(t, "the plain stop", func() bool { return f.interruptCount() > before })
	if got := f.orderSince(n); slices.Contains(got, "jobs") || len(f.jobCancelIDs()) != 0 {
		t.Errorf("requests %v, cancels %v: want no job touched", got, f.jobCancelIDs())
	}
}

// A cancelled job's result whose run the server started while the stream was down is found by the reconnect's record
// read and stopped there, not taken up as a turn of the provider's.
func TestBackgroundStopWakeDuringBreak(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	// The server answers the stop of the wake-up with the run it stopped.
	f.interruptReplyFor = func(int) bool { return true }
	f.mu.Unlock()
	n := len(f.requests())
	r.backgroundStop("i1")
	waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) == 1 })
	f.mu.Lock()
	f.messageList = []map[string]any{
		{"id": "msg_wake", "type": "synthetic", "time": map[string]any{"created": 1796219023912},
			"metadata": map[string]any{"source": "shell", "shellID": "sh_1", "jobID": "sh_1", "state": "cancelled"}},
		{"id": "msg_idle", "type": "idle", "outcome": "succeeded"},
	}
	f.active = true
	interrupts := f.interruptCalls
	f.mu.Unlock()
	f.closeStreams()
	waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() > interrupts })
	r.send("m2", "two")
	evs := r.waitKind(event.KindTurnEnded, 2)
	starts, _ := turnStarts(t, evs)
	if len(starts) != 2 || starts[1].MessageID != "m2" {
		t.Errorf("turn.started %+v, want the two messages' alone", starts)
	}
	if got := f.orderSince(n); !slices.Equal(got, []string{"jobs", "jobcancel", "interrupt", "prompt"}) {
		t.Errorf("requests %v, want one stop of the wake-up, the post without another", got)
	}
}

// The recorded background shell's call and the shell it moved to the background.
const (
	backgroundCall = "call_ff0ac2dd6a084940a4255c43"
	shellJob       = "sh_236f582fa001X7KFM26MvtVCxm"
)

// jobReport is one task report the adapter logged for a job: the event and its payload, the task id also as "id"
// and a task.ended's exit as 0 when the payload leaves it out.
type jobReport struct {
	ev  event.Event
	raw map[string]any
}

// jobReports are the logged task reports of one kind, in order.
func jobReports(t *testing.T, evs []event.Event, kind event.EventKind) []jobReport {
	t.Helper()
	var out []jobReport
	for _, e := range evs {
		if e.Kind != kind {
			continue
		}
		var raw map[string]any
		if err := json.Unmarshal(e.Data, &raw); err != nil {
			t.Fatal(err)
		}
		raw["id"] = raw["taskId"]
		if _, ok := raw["exit"]; !ok && kind == event.KindTaskEnded {
			raw["exit"] = float64(0)
		}
		out = append(out, jobReport{ev: e, raw: raw})
	}
	return out
}

// waitJobReports waits until n task reports of the kind are logged.
func (r *rig) waitJobReports(kind event.EventKind, n int) []jobReport {
	r.t.Helper()
	var got []jobReport
	r.waitLog(fmt.Sprintf("%d× %s", n, kind), func(evs []event.Event) bool {
		got = jobReports(r.t, evs, kind)
		return len(got) >= n
	})
	return got
}

// shellResult is the inbox item the server enqueues with a background shell's result; exit nil leaves it out, as
// for a cancelled one.
func shellResult(f *fakeServe, inbox, job, state string, exit *int) string {
	md := map[string]any{"source": "shell", "shellID": job, "jobID": job, "state": state, "truncated": false}
	if exit != nil {
		md["exit"] = *exit
	}
	return jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": inbox, "sessionID": f.sid,
		"item": map[string]any{"type": "synthetic", "delivery": "steer", "payload": map[string]any{
			"text":        "<background-result kind=\"shell\" id=\"" + job + "\" state=\"" + state + "\">\n</background-result>",
			"description": "sleep 40", "metadata": md}}})
}

// jobShellRig runs the recorded owner's turn of the background shell with its shell listed as a running job, and
// checks the job is reported started once, at the call's success frame behind the call's own drafts, under that call,
// and that the list read at the turn's end adds the title, before the turn's end.
func jobShellRig(t *testing.T, f *fakeServe) *rig {
	t.Helper()
	owner, _, _ := shellRun(t)
	r := shellJobRig(t, f, owner)
	evs := r.events()
	started := jobReports(t, evs, event.KindTaskStarted)
	if len(started) != 1 {
		t.Fatalf("%d task.started, want one: %v", len(started), kinds(evs))
	}
	s := started[0]
	if s.ev.ParentTool != backgroundCall || s.raw["id"] != shellJob || s.raw["kind"] != "shell" ||
		s.raw["title"] != nil || s.raw["background"] != true || s.raw["output"] != true || s.raw["noStop"] != nil {
		t.Errorf("task.started %+v parent %q", s.raw, s.ev.ParentTool)
	}
	_, turns := turnStarts(t, evs)
	var endSeq, callSeq, titleSeq int64
	for _, e := range evs {
		switch {
		case e.Kind == event.KindTurnEnded:
			endSeq = e.Seq
		case (e.Kind == event.KindToolStarted || e.Kind == event.KindToolFinished) && e.Seq < s.ev.Seq &&
			strings.Contains(string(e.Data), backgroundCall):
			callSeq = e.Seq
		case e.Kind == event.KindTaskUpdated:
			var u event.TaskUpdated
			if err := json.Unmarshal(e.Data, &u); err != nil {
				t.Fatal(err)
			}
			if u.TaskID != shellJob || u.Title != "sleep 300; echo finished" || e.ParentTool != backgroundCall ||
				titleSeq != 0 {
				t.Errorf("task.updated %+v parent %q, want the list's title once", u, e.ParentTool)
			}
			titleSeq = e.Seq
		}
	}
	if callSeq == 0 {
		t.Errorf("task.started at %d before its call's drafts: %v", s.ev.Seq, kinds(evs))
	}
	if s.ev.Turn != turns[0] || s.ev.Seq > endSeq {
		t.Errorf("task.started in turn %q at %d, want in %q before its end at %d", s.ev.Turn, s.ev.Seq, turns[0], endSeq)
	}
	if titleSeq < s.ev.Seq || titleSeq > endSeq {
		t.Errorf("title at %d, want between the start at %d and the turn's end at %d", titleSeq, s.ev.Seq, endSeq)
	}
	f.mu.Lock()
	f.jobs = nil // the job ended: the list no longer holds it
	f.mu.Unlock()
	return r
}

// shellJobRig is shellRig whose job list holds the shell as a running job from the owner's prompt on: the life's start
// reads the list before any turn, when the job does not exist yet.
func shellJobRig(t *testing.T, f *fakeServe, owner []fixtureFrame) *rig {
	t.Helper()
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.mu.Lock()
			f.jobs = []map[string]any{runningJob(f, shellJob)}
			f.mu.Unlock()
			f.replay(owner, backgroundShellSID, backgroundShellInbox, prompt, "")
			return
		}
		f.sendFixture(fmt.Sprintf("msg_second%d", n), prompt, "", "")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "run it in the background")
	r.waitKind(event.KindTurnEnded, 1)
	return r
}

// A shell the owner's turn moved to the background is reported started at that turn's end, and ended when its result
// is enqueued, with no turn open: a non-zero exit is a failure.
func TestJobReportsBackgroundShell(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		exit   int
		status string
	}{
		{"exit 0", 0, "completed"},
		{"exit 3", 3, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			r := jobShellRig(t, f)
			f.push(shellResult(f, "msg_result", shellJob, "completed", &tc.exit))
			ended := r.waitJobReports(event.KindTaskEnded, 1)
			e := ended[0]
			if e.ev.ParentTool != backgroundCall || e.ev.Turn != "" || e.raw["id"] != shellJob ||
				e.raw["status"] != tc.status || e.raw["exit"] != float64(tc.exit) {
				t.Errorf("task.ended %+v parent %q turn %q", e.raw, e.ev.ParentTool, e.ev.Turn)
			}
			// A second result of the same job reports nothing more.
			f.push(shellResult(f, "msg_again", shellJob, "completed", &tc.exit))
			f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
			r.waitKind(event.KindTurnStarted, 2)
			if n := len(jobReports(t, r.events(), event.KindTaskEnded)); n != 1 {
				t.Errorf("%d task.ended, want one", n)
			}
		})
	}
}

// A job the owner's background stop cancelled is reported stopped, and the run its result wakes is still not
// announced.
func TestJobReportsCancelled(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := jobShellRig(t, f)
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, shellJob)}
	f.mu.Unlock()
	r.backgroundStop("i1")
	waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) == 1 })
	interrupts := f.interruptCount()
	f.push(shellResult(f, "msg_wake", shellJob, "cancelled", nil))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() > interrupts })
	ended := r.waitJobReports(event.KindTaskEnded, 1)
	if e := ended[0]; e.raw["status"] != "stopped" || e.ev.ParentTool != backgroundCall {
		t.Errorf("task.ended %+v parent %q", e.raw, e.ev.ParentTool)
	}
	if ended[0].raw["exit"] != float64(0) {
		t.Errorf("task.ended %+v carries an exit", ended[0].raw)
	}
	if n := count(r.events(), event.KindTurnStarted); n != 1 {
		t.Errorf("%d turn.started, want the owner's alone", n)
	}
}

// A job list that cannot be read reports nothing, and the turn ends as it would without one.
func TestJobReportsListFails(t *testing.T) {
	t.Parallel()
	owner, _, _ := shellRun(t)
	f := newFake(t)
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, shellJob)}
	f.jobsStatus = http.StatusInternalServerError
	f.mu.Unlock()
	r := shellRig(t, f, owner)
	evs := r.events()
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	// The call's frame announced the shell; the list that failed adds nothing, not even its title.
	if n := len(jobReports(t, evs, event.KindTaskStarted)); n != 1 {
		t.Errorf("%d task.started, want the frame's alone", n)
	}
	if n := count(evs, event.KindTaskUpdated); n != 0 {
		t.Errorf("%d task.updated from a list that failed", n)
	}
	if !slices.Contains(f.requests(), "jobs") {
		t.Error("the job list was never asked")
	}
}

// A job reported running that the list no longer holds, with no result enqueued (the server lost it), is reported
// stopped once a second read misses it too, inside the turn whose end made that read: the first miss may be a job that
// just completed, whose result is still on its way.
func TestJobReportsLostJob(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := jobShellRig(t, f)
	r.send("m2", "two")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 0 {
		t.Fatalf("task.ended %+v after the first read that missed the job, want none", ended[0].raw)
	}
	r.send("m3", "three")
	evs = r.waitKind(event.KindTurnEnded, 3)
	ended := jobReports(t, evs, event.KindTaskEnded)
	if len(ended) != 1 {
		t.Fatalf("%d task.ended, want one: %v", len(ended), kinds(evs))
	}
	_, turns := turnStarts(t, evs)
	if e := ended[0]; e.raw["status"] != "stopped" || e.raw["id"] != shellJob || e.ev.Turn != turns[2] ||
		e.ev.ParentTool != backgroundCall {
		t.Errorf("task.ended %+v in turn %q parent %q, want stopped in %q", e.raw, e.ev.Turn, e.ev.ParentTool, turns[2])
	}
}

// A job that completed between two reads of the list, whose result frame comes only after the next turn's end read
// it, is reported completed from that result, not stopped.
func TestJobReportsCompletedNotStopped(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := jobShellRig(t, f)
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	exit := 0
	f.push(shellResult(f, "msg_result", shellJob, "completed", &exit))
	ended := r.waitJobReports(event.KindTaskEnded, 1)
	if e := ended[0]; e.raw["status"] != "completed" {
		t.Errorf("task.ended %+v, want completed", e.raw)
	}
	r.send("m3", "three")
	evs := r.waitKind(event.KindTurnEnded, 3)
	if n := len(jobReports(t, evs, event.KindTaskEnded)); n != 1 {
		t.Errorf("%d task.ended, want the one result's", n)
	}
}

// After the life's first read of the job list, a turn with nothing to list reads none.
func TestJobReportsListOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	if !slices.Contains(f.requests(), "jobs") {
		t.Errorf("requests %v, want the job list at the life's start", f.requests())
	}
	n := len(f.requests())
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	if got := f.orderSince(n); !slices.Equal(got, []string{"prompt"}) {
		t.Errorf("requests %v, want the post alone", got)
	}
}

// recordStep is a finished model step as the message list holds it: one text block and the step's tokens and cost.
func recordStep(id, text string, input, output int) map[string]any {
	return map[string]any{"id": id, "type": "assistant",
		"content": []map[string]any{{"type": "text", "text": text, "time": map[string]any{"completed": 2}}},
		"tokens": map[string]any{"input": input, "output": output, "reasoning": 0,
			"cache": map[string]any{"read": 0, "write": 0}},
		"cost": 0.01, "time": map[string]any{"created": 1, "completed": 2}}
}

// recordTrigger is the synthetic item a run the server started was delivered for.
func recordTrigger(id string) map[string]any {
	return map[string]any{"id": id, "type": "synthetic",
		"metadata": map[string]any{"source": "shell", "jobID": "sh_other", "state": "completed", "exit": 0}}
}

// delivered is the frame that says the server took the inbox item into the running execution.
func delivered(f *fakeServe, inbox string) string {
	return jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": inbox})
}

// A run of the server's own whose crossed message is still queued, the owner stopped, and whose end frame is lost:
// the grace ends it from the record, and the message is taken back first, so that end is the end of the owner's turn
// and not a marked one the host drops.
func TestCrossedMessageStopEndFromRecord(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	enqueueOnly(f)
	f.interruptReplyFor = func(int) bool { return true }
	f.messageList = []map[string]any{
		{"id": "msg_end", "type": "idle", "outcome": "interrupted"},
		recordStep("msg_run", "the run's own", 100, 10),
		recordTrigger("msg_trigger"),
	}
	c := newCrossRigWith(t, opts{serve: f, interruptGrace: 100 * time.Millisecond})
	c.cross("m1", "one")
	f.push(delivered(f, "msg_trigger"))
	pushStep(f, "msg_run", "the run's own", 100, 10)
	c.waitKind(event.KindAssistantText, 1)
	f.mu.Lock()
	f.active = false
	f.mu.Unlock()
	if _, err := c.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	evs := c.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted || te.Origin != "" {
		t.Errorf("turn.ended %+v, want the owner's turn interrupted", te)
	}
	if got := f.cancelledIDs(); !slices.Equal(got, []string{"msg_m1"}) {
		t.Errorf("cancelled %v, want the crossed message", got)
	}
	if starts, _ := turnStarts(t, evs); len(starts) != 1 || starts[0].MessageID != "m1" {
		t.Errorf("turn.started %+v, want the message's alone", starts)
	}
}

// A message crosses a run of the server's own whose catch-up is still pending, and the record then shows the run ended
// without taking the message in: the run's end is handed over, and the message's turn goes on to the run the server
// starts for it, with the sums of both runs.
func TestCrossedMessageRecordEndHandsOver(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	enqueueOnly(f)
	var ready atomic.Bool
	f.messageStatusFor = func(int) int {
		if ready.Load() {
			return 0
		}
		return http.StatusInternalServerError
	}
	f.messageList = []map[string]any{
		{"id": "msg_end", "type": "idle", "outcome": "succeeded"},
		recordStep("msg_run", "the run's own", 100, 10),
		recordTrigger("msg_trigger"),
	}
	f.active = false
	c := newCrossRig(t, f)
	waitFor(t, "the stream", func() bool { return f.connectedCount() > 0 })
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	waittest.Done(t, "the run's announcement", c.held)
	f.push(delivered(f, "msg_trigger"))
	connected := f.connectedCount()
	f.closeStreams()
	waitFor(t, "a failed catch-up read", func() bool {
		return f.connectedCount() > connected && f.messageCallCount() > 0
	})
	c.send("m1", "one")
	waitFor(t, "the post", func() bool { return f.promptCount() == 1 })
	close(c.release)
	reads := f.messageCallCount()
	ready.Store(true)
	waitFor(t, "the record read", func() bool { return f.messageCallCount() > reads })
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(delivered(f, "msg_m1"))
	pushStep(f, "msg_next", "the message's", 200, 20)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := c.waitKind(event.KindTurnEnded, 1)
	te := lastTurnEnded(t, evs)
	want := event.Usage{InputTokens: 300, OutputTokens: 30}
	if te.Outcome != event.TurnOutcomeCompleted || te.Origin != "" || te.Usage == nil || *te.Usage != want {
		t.Errorf("turn.ended %+v, want the message's completed with both runs' usage %+v", te, want)
	}
	starts, turns := turnStarts(t, evs)
	if len(starts) != 1 || starts[0].MessageID != "m1" {
		t.Fatalf("turn.started %+v, want the message's alone", starts)
	}
	if got := textsIn(t, evs, turns[0]); !slices.Equal(got, []string{"msg_run:0", "msg_next:0"}) {
		t.Errorf("texts in the message's turn %v, want both runs'", got)
	}
	if got := f.cancelledIDs(); len(got) != 0 {
		t.Errorf("cancelled %v, want nothing", got)
	}
}

// A stream that breaks while a crossed message waits for its delivery and the run it crossed goes on keeps the run
// live past the delivery bound: with the run's trigger known it catches up as the provider's and is the message's turn
// once the delivery shows; without it the message's turn waits for the delivery for as long as the session runs. The
// message is not cancelled either way.
func TestCrossedMessageStreamBreakRunGoesOn(t *testing.T) {
	t.Parallel()
	const deliver = time.Second
	for _, tc := range []struct {
		name    string
		trigger bool
		texts   []string
		usage   event.Usage
	}{
		{"trigger known", true, []string{"msg_run:0", "msg_next:0"}, event.Usage{InputTokens: 300, OutputTokens: 30}},
		{"no trigger", false, []string{"msg_next:0"}, event.Usage{InputTokens: 200, OutputTokens: 20}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			enqueueOnly(f)
			if tc.trigger {
				// The record of the run going on: the step the break hid, above its trigger, no end yet.
				f.messageList = []map[string]any{recordStep("msg_run", "during the break", 100, 10),
					recordTrigger("msg_trigger")}
			}
			c := newCrossRigWith(t, opts{serve: f, deliverTimeout: deliver})
			c.cross("m1", "one")
			if tc.trigger {
				f.push(delivered(f, "msg_trigger"))
			}
			connected := f.connectedCount()
			f.closeStreams()
			waitFor(t, "the reconnect's record read", func() bool {
				return f.connectedCount() > connected && f.messageCallCount() > 0
			})
			time.Sleep(4 * deliver)
			f.push(delivered(f, "msg_m1"))
			pushStep(f, "msg_next", "after the delivery", 200, 20)
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
			evs := c.waitKind(event.KindTurnEnded, 1)
			te := lastTurnEnded(t, evs)
			if te.Outcome != event.TurnOutcomeCompleted || te.Origin != "" || te.Usage == nil || *te.Usage != tc.usage {
				t.Errorf("turn.ended %+v, want completed with %+v", te, tc.usage)
			}
			starts, turns := turnStarts(t, evs)
			if len(starts) != 1 || starts[0].MessageID != "m1" {
				t.Fatalf("turn.started %+v, want the message's alone", starts)
			}
			if got := textsIn(t, evs, turns[0]); !slices.Equal(got, tc.texts) {
				t.Errorf("texts %v, want %v", got, tc.texts)
			}
			if got := f.cancelledIDs(); len(got) != 0 {
				t.Errorf("cancelled %v, want the message left to the run", got)
			}
		})
	}
}

// The sums of a turn a crossed message took over cover the whole run after a catch-up: the steps before the message
// went in (adopted) or before the run ended and handed it over are not lost when the record is read.
func TestCrossedMessageSumsAfterCatchUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// run pushes what the stream shows before the break.
		run  func(f *fakeServe)
		list []map[string]any
	}{
		{"adopted", func(f *fakeServe) {
			f.push(delivered(f, "msg_trigger"))
			pushStep(f, "msg_run", "before the delivery", 100, 10)
			f.push(delivered(f, "msg_m1"))
		}, []map[string]any{
			{"id": "msg_end", "type": "idle", "outcome": "succeeded"},
			recordStep("msg_next", "after the delivery", 200, 20),
			{"id": "msg_m1", "type": "user"},
			recordStep("msg_run", "before the delivery", 100, 10),
			recordTrigger("msg_trigger"),
		}},
		{"handed over", func(f *fakeServe) {
			f.push(delivered(f, "msg_trigger"))
			pushStep(f, "msg_run", "the run's own", 100, 10)
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
			f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
			f.push(delivered(f, "msg_m1"))
		}, []map[string]any{
			{"id": "msg_end", "type": "idle", "outcome": "succeeded"},
			recordStep("msg_next", "the message's", 200, 20),
			{"id": "msg_m1", "type": "user"},
			{"id": "msg_end0", "type": "idle", "outcome": "succeeded"},
			recordStep("msg_run", "the run's own", 100, 10),
			recordTrigger("msg_trigger"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			enqueueOnly(f)
			c := newCrossRig(t, f)
			c.cross("m1", "one")
			f.mu.Lock()
			f.messageList, f.active = tc.list, false
			f.mu.Unlock()
			tc.run(f)
			f.closeStreams()
			evs := c.waitKind(event.KindTurnEnded, 1)
			want := event.Usage{InputTokens: 300, OutputTokens: 30}
			if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil ||
				*te.Usage != want || te.Origin != "" {
				t.Errorf("turn.ended %+v, want completed with %+v", te, want)
			}
			_, turns := turnStarts(t, evs)
			if got := textsIn(t, evs, turns[0]); !slices.Equal(got, []string{"msg_run:0", "msg_next:0"}) {
				t.Errorf("texts %v, want both steps' once", got)
			}
		})
	}
}

// A run the server started for a job's result while the stream was down is taken up from the record, and the record's
// result reports that job's end: the inbox frame that carried it was lost in the break.
func TestJobReportsEndFromRecord(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := jobShellRig(t, f)
	f.mu.Lock()
	f.messageList = readMessages(t, backgroundShellMessages)[1:] // the run still going: no idle above it yet
	f.active = true
	f.mu.Unlock()
	f.closeStreams()
	ended := r.waitJobReports(event.KindTaskEnded, 1)
	_, turns := turnStarts(t, r.waitKind(event.KindTurnStarted, 2))
	if e := ended[0]; e.raw["status"] != "completed" || e.raw["exit"] != float64(0) || e.raw["id"] != shellJob ||
		e.ev.ParentTool != backgroundCall || e.ev.Turn != turns[1] {
		t.Errorf("task.ended %+v parent %q turn %q, want completed in the run's turn %q", e.raw, e.ev.ParentTool,
			e.ev.Turn, turns[1])
	}
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	if n := len(jobReports(t, evs, event.KindTaskEnded)); n != 1 {
		t.Errorf("%d task.ended, want one", n)
	}
}

// A shell the turn moved to the background while the stream was down, its progress frame lost, shows from the record:
// the turn that caught up reads the job list at its end, and the record's call is the job's parent.
func TestJobReportsShellDuringBreak(t *testing.T) {
	t.Parallel()
	owner, _, _ := shellRun(t)
	f := newFake(t)
	list := readMessages(t, backgroundShellMessages)[3:] // the owner's turn: its end, two steps, its prompt
	list[len(list)-1]["id"] = "msg_m2"
	f.messageList = list
	f.active = false
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.sendFixture(fixtureMessage, prompt, "", "")
			return
		}
		f.mu.Lock()
		f.jobs = []map[string]any{runningJob(f, shellJob)}
		f.mu.Unlock()
		f.replay(owner, backgroundShellSID, backgroundShellInbox, prompt, "session.tool.called")
		f.closeStreams()
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.send("m2", "run it in the background")
	evs := r.waitKind(event.KindTurnEnded, 2)
	started := jobReports(t, evs, event.KindTaskStarted)
	if len(started) != 1 {
		t.Fatalf("%d task.started, want one: %v", len(started), kinds(evs))
	}
	_, turns := turnStarts(t, evs)
	if s := started[0]; s.raw["id"] != shellJob || s.ev.ParentTool != backgroundCall || s.ev.Turn != turns[1] {
		t.Errorf("task.started %+v parent %q turn %q, want under %q in %q", s.raw, s.ev.ParentTool, s.ev.Turn,
			backgroundCall, turns[1])
	}
}

// A life's start reports the session's jobs that still run, which a host restart left running in the server, and
// their ends follow like any job's.
func TestJobReportsAtLifeStart(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	r := newRig(t, opts{serve: f})
	started := r.waitJobReports(event.KindTaskStarted, 1)
	if s := started[0]; s.raw["id"] != "sh_1" || s.ev.Turn != "" {
		t.Errorf("task.started %+v in turn %q, want sh_1 outside a turn", s.raw, s.ev.Turn)
	}
	exit := 0
	f.push(shellResult(f, "msg_result", "sh_1", "completed", &exit))
	ended := r.waitJobReports(event.KindTaskEnded, 1)
	if e := ended[0]; e.raw["id"] != "sh_1" || e.raw["status"] != "completed" {
		t.Errorf("task.ended %+v", e.raw)
	}
}

// A message whose post got no answer ends as not started, yet the server may have queued it, and taking it back failed:
// the run the server starts for it later is stopped as soon as its delivery shows, and ends as an interrupted turn of
// the provider's.
func TestUnsurePromptRunStopped(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.dropPromptFor = func(n int) bool { return n == 0 }
	f.interruptReplyFor = func(int) bool { return true }
	f.cancelStatus = http.StatusInternalServerError
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.ErrorCode != adapterkit.CodeStart {
		t.Fatalf("first turn.ended %+v, want not started", te)
	}
	interrupts := f.interruptCount()
	f.mu.Lock()
	f.onInterrupt = func(int) {
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	}
	f.mu.Unlock()
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(delivered(f, "msg_m1"))
	evs := r.waitKind(event.KindTurnEnded, 2)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want the run stopped", te)
	}
	if starts, _ := turnStarts(t, evs); len(starts) != 2 || starts[1].Origin != event.TurnOriginProvider {
		t.Errorf("turn.started %+v, want the provider's second", starts)
	}
	if f.interruptCount() == interrupts {
		t.Error("the run was never stopped")
	}
}

// A run woken by a cancelled job's result that the server answers with nothing stopped may still run: the next post
// stops the session first.
func TestBackgroundStopWakeNotConfirmed(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	f.mu.Lock()
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	f.mu.Unlock()
	n := len(f.requests())
	interrupts := f.interruptCount()
	r.backgroundStop("i1")
	waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) == 1 })
	f.push(jobResult(f, "msg_wake", "sh_1", "cancelled"))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() > interrupts })
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 2)
	want := []string{"jobs", "jobcancel", "interrupt", "interrupt", "prompt"}
	if got := f.orderSince(n); !slices.Equal(got, want) {
		t.Errorf("requests %v, want %v: the post after another stop", got, want)
	}
}

// A slow job list holds a turn's end no longer than its own short bound, and an end reached because the server is
// unreachable does not ask for it at all.
func TestJobListBounded(t *testing.T) {
	t.Parallel()
	// The bound also covers the job list reads of the rig's setup, which must succeed: generous, and the slow read is
	// held until the adapter gives up on it.
	const jobList = 5 * time.Second
	shell := func(f *fakeServe) {
		f.push(jsonFrame("session.tool.progress", map[string]any{"sessionID": f.sid, "id": "call_bg",
			"metadata": map[string]any{"shellID": "sh_bg"}}))
	}
	t.Run("slow", func(t *testing.T) {
		f := newFake(t)
		r := providerRigWith(t, opts{serve: f, jobListTimeout: jobList})
		f.mu.Lock()
		f.jobsDelay = time.Hour
		f.mu.Unlock()
		startProviderRun(t, r)
		shell(f)
		n := len(f.requests())
		t0 := time.Now()
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
		r.waitKind(event.KindTurnEnded, 2)
		// Below the client's 30 s call timeout, all a defect (waiting the server out) would wait, far above the 5 s
		// bound plus load noise.
		if d := time.Since(t0); d > 20*time.Second {
			t.Errorf("the end took %v, want it bounded by the job list's own timeout", d)
		}
		if !slices.Contains(f.orderSince(n), "jobs") {
			t.Error("the job list was never asked")
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		f := newFake(t)
		r := providerRigWith(t, opts{serve: f})
		startProviderRun(t, r)
		shell(f)
		n := len(f.requests())
		opened := f.eventCount()
		f.closeStreams()
		r.waitKind(event.KindTurnEnded, 2)
		waitFor(t, "the reconnect", func() bool { return f.connectedCount() > 1 && f.eventCount() > opened })
		if got := f.orderSince(n); slices.Contains(got, "jobs") {
			t.Errorf("requests %v, want no job list for an end the break forced", got)
		}
	})
}

// A job's end state maps to the row's: completed with exit 0 or none is completed, any other exit failed, cancelled
// stopped, and a state this build does not know failed.
func TestJobReportsEndStates(t *testing.T) {
	t.Parallel()
	one := 1
	for _, tc := range []struct {
		name, state string
		exit        *int
		status      string
	}{
		{"completed without exit", "completed", nil, "completed"},
		{"completed exit 1", "completed", &one, "failed"},
		{"cancelled", "cancelled", nil, "stopped"},
		{"unknown", "killed", nil, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			r := jobShellRig(t, f)
			f.push(shellResult(f, "msg_result", shellJob, tc.state, tc.exit))
			if e := r.waitJobReports(event.KindTaskEnded, 1)[0]; e.raw["status"] != tc.status {
				t.Errorf("task.ended %+v, want %s", e.raw, tc.status)
			}
		})
	}
}

// A job whose exit cannot be read ended, but not as a success: its result says failed, on the stream and in the record.
func TestJobReportsUnreadableExit(t *testing.T) {
	t.Parallel()
	for _, record := range []bool{false, true} {
		t.Run(fmt.Sprintf("record %v", record), func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			r := jobShellRig(t, f)
			if record {
				list := readMessages(t, backgroundShellMessages)[1:] // the run still going, as in the test above
				for _, m := range list {
					if m["type"] == "synthetic" {
						m["metadata"].(map[string]any)["exit"] = "0"
					}
				}
				f.mu.Lock()
				f.messageList = list
				f.active = true
				f.mu.Unlock()
				f.closeStreams()
			} else {
				f.push(jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": "msg_result", "sessionID": f.sid,
					"item": map[string]any{"type": "synthetic", "payload": map[string]any{"text": "done",
						"metadata": map[string]any{"source": "shell", "jobID": shellJob, "state": "completed",
							"exit": "0"}}}}))
			}
			if e := r.waitJobReports(event.KindTaskEnded, 1)[0]; e.raw["id"] != shellJob || e.raw["status"] != "failed" {
				t.Errorf("task.ended %+v, want failed", e.raw)
			}
		})
	}
}

// selfStopRig: m1's post gets no answer and cannot be taken back, so it ends as not started; the server then runs m1
// by itself, the adapter stops that run at m1's delivery, and m2 crosses the run while it winds down. It returns once
// m2 is posted.
func selfStopRig(t *testing.T) (*fakeServe, *crossRig) {
	t.Helper()
	f := newFake(t)
	f.dropPromptFor = func(n int) bool { return n == 0 }
	f.cancelStatus = http.StatusInternalServerError
	f.interruptReplyFor = func(int) bool { return true }
	enqueueOnly(f)
	c := newCrossRigWith(t, opts{serve: f})
	c.send("m1", "one")
	if te := lastTurnEnded(t, c.waitKind(event.KindTurnEnded, 1)); te.ErrorCode != adapterkit.CodeStart {
		t.Fatalf("m1's turn.ended %+v, want not started", te)
	}
	interrupts := f.interruptCount()
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	waittest.Done(t, "the run's announcement", c.held)
	f.push(delivered(f, "msg_m1"))
	waitFor(t, "the stop of m1's run", func() bool { return f.interruptCount() > interrupts })
	n := f.promptCount()
	c.send("m2", "two")
	waitFor(t, "m2's post", func() bool { return f.promptCount() > n })
	close(c.release)
	return f, c
}

// The adapter's own stop of a run is not the owner's: a message that crossed that run and is handed its own run once
// the stopped one ends is not stopped in turn.
func TestSelfStopHandOverNotStopped(t *testing.T) {
	t.Parallel()
	f, c := selfStopRig(t)
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	interrupts := f.interruptCount()
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(delivered(f, "msg_m2"))
	pushStep(f, "msg_next", "m2's answer", 200, 20)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := c.waitKind(event.KindTurnEnded, 2)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted || te.Origin != "" {
		t.Errorf("m2's turn.ended %+v, want completed", te)
	}
	if n := f.interruptCount() - interrupts; n != 0 {
		t.Errorf("%d interrupts after the hand-over, want none: nobody stopped m2", n)
	}
}

// A message delivered into a run the adapter already stopped went into a run that answers nothing: its turn ends at
// once, and the owner hears it may not have run.
func TestSelfStopCrossedDeliveredIntoStoppedRun(t *testing.T) {
	t.Parallel()
	f, c := selfStopRig(t)
	f.push(delivered(f, "msg_m2"))
	evs := c.waitKind(event.KindTurnEnded, 2)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeExited ||
		te.Origin != "" {
		t.Errorf("m2's turn.ended %+v, want an error", te)
	}
	if n := findNotice(t, evs, adapterkit.NoticeNotRun); n == nil || n.Params["messageId"] != "m2" {
		t.Errorf("notices %+v, want the not-run one for m2", notices(t, evs))
	}
}

// A post without a definite answer is taken back at once; when that fails, the next post takes it back first, so it
// cannot be delivered with the new message and answered in its turn.
func TestUnsurePromptTakenBackBeforeNextPost(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.dropPromptFor = func(n int) bool { return n == 0 }
	f.cancelStatusFor = func(n int) int {
		if n == 0 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	if got := f.requests(); got[len(got)-1] != "cancel" {
		t.Errorf("requests %v, want the take-back after the post", got)
	}
	n := len(f.requests())
	r.send("m2", "two")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("m2's turn.ended %+v", te)
	}
	if got := f.orderSince(n); !slices.Equal(got, []string{"interrupt", "cancel", "prompt"}) {
		t.Errorf("requests %v, want the stop, the take-back, the post", got)
	}
	if got := f.cancelledIDs(); !slices.Equal(got, []string{"msg_m1"}) {
		t.Errorf("cancelled %v, want m1's prompt", got)
	}
}

// A run of the server's own that ends while a crossed message waits closes the request it showed: the host drops the
// run's marked end, so nothing else would.
func TestHandOverExpiresRequest(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	enqueueOnly(f)
	c := newCrossRig(t, f)
	c.cross("m1", "one")
	f.push(jsonFrame("permission.asked", map[string]any{"id": "per_1", "sessionID": f.sid, "action": "shell",
		"resources": []string{"uname"}, "save": []string{"*"},
		"source": map[string]any{"type": "tool", "messageID": "msg_run", "id": "call_9"}}))
	c.waitKind(event.KindPermissionRequested, 1)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := c.waitKind(event.KindPermissionResolved, 1)
	for _, e := range evs {
		if e.Kind != event.KindPermissionResolved {
			continue
		}
		var p event.PermissionResolved
		if err := json.Unmarshal(e.Data, &p); err != nil {
			t.Fatal(err)
		}
		if p.RequestID != "per_1" || p.Decision != event.PermissionDecisionExpired {
			t.Errorf("permission.resolved %+v, want per_1 expired", p)
		}
	}
	if n := count(evs, event.KindTurnEnded); n != 0 {
		t.Errorf("%d turn.ended, want the message's turn open", n)
	}
}

// The adapter's own stop that fails tells the owner nothing (they stopped nothing): the run goes on as the provider's,
// and the next post stops the session first.
func TestSelfStopFails(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.dropPromptFor = func(n int) bool { return n == 0 }
	f.cancelStatus = http.StatusInternalServerError
	f.interruptStatusFor = func(n int) int {
		if n == 1 {
			return http.StatusInternalServerError
		}
		return 0
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(delivered(f, "msg_m1"))
	waitFor(t, "the failed stop", func() bool { return f.interruptCount() == 2 })
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("provider's turn.ended %+v, want completed", te)
	}
	if n := findNotice(t, evs, "interrupt_failed"); n != nil {
		t.Errorf("notice %+v: the owner stopped nothing", n)
	}
	n := len(f.requests())
	r.send("m2", "two")
	r.waitKind(event.KindTurnEnded, 3)
	if got := f.orderSince(n); !slices.Equal(got, []string{"interrupt", "prompt"}) {
		t.Errorf("requests %v, want the post after a stop", got)
	}
}

// A provider turn the owner stopped that the grace ended while its execution ran on is not announced again when a
// break with no turn open finds that same run going: the next post stops it instead.
func TestStaleProviderRunNotResumed(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRigWith(t, opts{serve: f, interruptGrace: 100 * time.Millisecond})
	startProviderRun(t, r)
	f.push(delivered(f, "msg_trigger"))
	texts := count(r.events(), event.KindAssistantText)
	pushStep(f, "msg_bg", "the run's own", 100, 10)
	r.waitKind(event.KindAssistantText, texts+1)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeInterrupted {
		t.Fatalf("provider's turn.ended %+v", te)
	}
	f.mu.Lock()
	f.messageList = []map[string]any{recordStep("msg_bg", "the run's own", 100, 10), recordTrigger("msg_trigger"),
		{"id": "msg_idle", "type": "idle", "outcome": "succeeded"}}
	f.active = true
	lists := f.messageCalls
	f.mu.Unlock()
	f.closeStreams()
	waitFor(t, "the reconnect's record read", func() bool { return f.messageCallCount() > lists })
	n := len(f.requests())
	r.send("m3", "three")
	evs := r.waitKind(event.KindTurnEnded, 3)
	if starts, _ := turnStarts(t, evs); len(starts) != 3 || starts[2].MessageID != "m3" {
		t.Errorf("turn.started %+v, want m3's third", starts)
	}
	if got := f.orderSince(n); !slices.Equal(got, []string{"interrupt", "prompt"}) {
		t.Errorf("requests %v, want the post after a stop", got)
	}
}

// A job whose result came, and whose result run began and ended, while the stream was down with no turn open is
// reported ended from the record once the stream is back.
func TestJobReportsEndDuringIdleBreak(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := jobShellRig(t, f)
	list := readMessages(t, backgroundShellMessages)
	list[len(list)-1]["id"] = "msg_m1" // the owner's prompt, the anchor of the last turn
	f.mu.Lock()
	f.messageList, f.active = list, false
	f.mu.Unlock()
	f.closeStreams()
	ended := r.waitJobReports(event.KindTaskEnded, 1)
	if e := ended[0]; e.raw["status"] != "completed" || e.raw["exit"] != float64(0) || e.ev.Turn != "" {
		t.Errorf("task.ended %+v in turn %q, want completed outside a turn", e.raw, e.ev.Turn)
	}
}

// stepSums are the usage and cost of the recorded step.ended frames, split the way the adapter counts them: steps of
// the parent session and of the child up to the parent's first execution end go into the owner's turn, everything after
// it into the run the server starts for the child's result.
func stepSums(t *testing.T, frames []fixtureFrame) (owner, provider event.Usage, ownerCost, providerCost float64) {
	t.Helper()
	ended := false
	for _, fr := range frames {
		if fr.typ == "session.execution.succeeded" && fr.session == subagentSID {
			ended = true
		}
		if fr.typ != "session.step.ended" {
			continue
		}
		var d struct {
			Data struct {
				Tokens opencode.Tokens `json:"tokens"`
				Cost   float64         `json:"cost"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(fr.raw), &d); err != nil {
			t.Fatal(err)
		}
		u, c := &owner, &ownerCost
		if ended {
			u, c = &provider, &providerCost
		}
		u.InputTokens += d.Data.Tokens.Input
		u.OutputTokens += d.Data.Tokens.Output + d.Data.Tokens.Reasoning
		u.CacheReadTokens += d.Data.Tokens.Cache.Read
		u.CacheWriteTokens += d.Data.Tokens.Cache.Write
		*c += d.Data.Cost
	}
	return owner, provider, ownerCost, providerCost
}

func near(a, b float64) bool { return a-b < 1e-12 && b-a < 1e-12 }

// The recorded subagent: the child's rows and text nest under the call that started it. The child works on after the
// owner's turn ended, so its first frame after that opens a turn of the provider's, which holds the child's rows and
// the parent's report and ends once, with the report run's end; its cost is the child's steps after the owner's turn
// and the report's. The child's job row starts in the owner's turn and ends in the provider's.
func TestSubagentReplay(t *testing.T) {
	t.Parallel()
	frames := readFrames(t, subagentTurn)
	f := newFake(t)
	f.onPrompt = func(_ int, prompt string) {
		f.replayAll(frames, subagentSID, subagentInbox, prompt)
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "use a subagent")
	evs := r.waitKind(event.KindTurnEnded, 2)
	starts, turns := turnStarts(t, evs)
	if len(starts) != 2 || starts[0].MessageID != "m1" || starts[1].Origin != event.TurnOriginProvider {
		t.Fatalf("turn.started %+v, want the owner's, then the provider's", starts)
	}
	childTools := map[string]int{}
	var childTexts []string
	for _, e := range evs {
		switch e.Kind {
		case event.KindToolStarted, event.KindToolFinished:
			var p struct {
				ToolID string `json:"toolId"`
			}
			_ = json.Unmarshal(e.Data, &p)
			if p.ToolID != subagentShell && p.ToolID != subagentRead {
				if e.ParentTool != "" {
					t.Errorf("%s of %s with parent %q, want none", e.Kind, p.ToolID, e.ParentTool)
				}
				continue
			}
			childTools[p.ToolID]++
			if e.ParentTool != subagentCall || e.Turn != turns[1] {
				t.Errorf("child's %s of %s: parent %q turn %q, want the subagent call in the provider's turn", e.Kind,
					p.ToolID, e.ParentTool, e.Turn)
			}
		case event.KindAssistantText:
			if e.ParentTool == "" {
				continue
			}
			var p event.AssistantText
			_ = json.Unmarshal(e.Data, &p)
			childTexts = append(childTexts, p.BlockID)
			if e.ParentTool != subagentCall || e.Turn != turns[1] {
				t.Errorf("child's text %s: parent %q turn %q", p.BlockID, e.ParentTool, e.Turn)
			}
		}
	}
	if childTools[subagentShell] != 2 || childTools[subagentRead] != 2 {
		t.Errorf("child's tool rows %v, want a start and an end of each call", childTools)
	}
	if want := []string{"msg_237fd2e18001TaBcU07ZCOhRsp:0", "msg_237fd510d001UszvLBUto5cB4y:0"}; !slices.Equal(childTexts, want) {
		t.Errorf("child's texts %v, want %v", childTexts, want)
	}
	if got := textsIn(t, evs, turns[1]); !slices.Equal(got, []string{"msg_237fd2e18001TaBcU07ZCOhRsp:0",
		"msg_237fd510d001UszvLBUto5cB4y:0", "msg_237fd5555001fprPM9dMbo6Czb:0"}) {
		t.Errorf("texts in the provider's turn %v, want the child's, then the parent's report", got)
	}
	// The provider's turn opens at the child's first frame after the owner's turn ended: nothing of it comes before.
	for _, e := range evs {
		if e.Turn == turns[1] {
			if e.Kind != event.KindTurnStarted {
				t.Errorf("first event of the provider's turn %s, want its turn.started", e.Kind)
			}
			break
		}
	}
	started := jobReports(t, evs, event.KindTaskStarted)
	ended := jobReports(t, evs, event.KindTaskEnded)
	if len(started) != 1 || started[0].raw["id"] != subagentChild || started[0].raw["kind"] != "agent" ||
		started[0].ev.ParentTool != subagentCall || started[0].ev.Turn != turns[0] {
		t.Errorf("task.started %+v, want the child's once, under its call, in the owner's turn", started)
	} else if started[0].raw["title"] == "" {
		t.Errorf("task.started %+v, want the call's description as the title", started[0].raw)
	}
	if len(ended) != 1 || ended[0].raw["id"] != subagentChild || ended[0].raw["status"] != "completed" ||
		ended[0].ev.ParentTool != subagentCall || ended[0].ev.Turn != turns[1] {
		t.Errorf("task.ended %+v, want the child's completed in the provider's turn", ended)
	}
	var ends []event.TurnEnded
	for _, e := range evs {
		if e.Kind == event.KindTurnEnded {
			var te event.TurnEnded
			_ = json.Unmarshal(e.Data, &te)
			ends = append(ends, te)
		}
	}
	owner, provider, ownerCost, providerCost := stepSums(t, frames)
	for i, want := range []struct {
		usage event.Usage
		cost  float64
	}{{owner, ownerCost}, {provider, providerCost}} {
		te := ends[i]
		if te.Outcome != event.TurnOutcomeCompleted || te.Usage == nil || *te.Usage != want.usage ||
			te.CostUSD == nil || !near(*te.CostUSD, want.cost) {
			t.Errorf("turn.ended %d %+v, want usage %+v cost %v", i, te, want.usage, want.cost)
		}
	}
	if *ends[0].CostUSD+*ends[1].CostUSD <= ownerCost {
		t.Errorf("costs %v + %v hold no child step", *ends[0].CostUSD, *ends[1].CostUSD)
	}
	if n := len(ends); n != 2 {
		t.Errorf("%d turn.ended, want two: the child's end ends no turn", n)
	}
}

// subagentStart pushes a parent call that starts a subagent: the call's name and input, the child's session when
// created, and the call's success, which names the child at once.
func subagentStart(f *fakeServe, call, child string, created bool) {
	f.push(jsonFrame("session.tool.input.started", map[string]any{"sessionID": f.sid, "id": call, "name": "subagent"}))
	f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": f.sid, "id": call,
		"input": map[string]any{"agent": "general", "description": "probe", "prompt": "do it"}}))
	if created {
		f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
	}
	f.push(jsonFrame("session.tool.success", map[string]any{"sessionID": f.sid, "id": call,
		"content":  []any{map[string]any{"type": "text", "text": "working in the background"}},
		"metadata": map[string]any{"sessionID": child, "status": "running"}}))
}

// childText pushes a text block of a session.
func childText(f *fakeServe, session, message, text string) {
	f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": session, "assistantMessageID": message,
		"ordinal": 0, "text": text}))
}

// parentOf is the parent tool of the logged text block, false when the log does not hold it.
func parentOf(evs []event.Event, block string) (parent, turn string, ok bool) {
	for _, e := range evs {
		if e.Kind != event.KindAssistantText {
			continue
		}
		var p event.AssistantText
		_ = json.Unmarshal(e.Data, &p)
		if p.BlockID == block {
			return e.ParentTool, e.Turn, true
		}
	}
	return "", "", false
}

// subagentRig runs a turn whose frames the test pushes from the prompt on: the delivery first, then what push sends,
// then the end of the parent's execution. Later prompts get the delivery and the end alone.
func subagentRig(t *testing.T, push func(f *fakeServe)) *rig {
	t.Helper()
	return subagentRigWith(t, opts{}, push)
}

// A child's execution end closes the child's open calls as interrupted and ends no turn: the owner's turn goes on to its
// own end, which counts the child's step that arrived while it was open.
func TestSubagentEndClosesTools(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRig(t, func(f *fakeServe) {
		subagentStart(f, "call_sub", child, true)
		f.push(jsonFrame("session.step.started", map[string]any{"sessionID": child, "assistantMessageID": "msg_c1",
			"model": map[string]any{"id": "deepseek-flash", "providerID": "deepseek"}}))
		f.push(jsonFrame("session.tool.input.started", map[string]any{"sessionID": child, "id": "call_c", "name": "shell"}))
		f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": child, "id": "call_c",
			"input": map[string]any{"command": "sleep 9"}}))
		f.push(jsonFrame("session.step.ended", map[string]any{"sessionID": child, "assistantMessageID": "msg_c1",
			"tokens": map[string]any{"input": 100, "output": 10, "reasoning": 0, "cache": map[string]any{"read": 50, "write": 0}},
			"cost":   0.5}))
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": child}))
		f.push(jsonFrame("session.step.ended", map[string]any{"sessionID": f.sid, "assistantMessageID": "msg_p1",
			"tokens": map[string]any{"input": 7, "output": 3, "reasoning": 0, "cache": map[string]any{"read": 0, "write": 0}},
			"cost":   0.25}))
	})
	evs := r.events()
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want the owner's alone", n)
	}
	_, turns := turnStarts(t, evs)
	var closed *event.ToolFinished
	for _, e := range evs {
		if e.Kind != event.KindToolFinished {
			continue
		}
		var tf event.ToolFinished
		_ = json.Unmarshal(e.Data, &tf)
		if tf.ToolID == "call_c" {
			closed = &tf
			if e.ParentTool != "call_sub" || e.Turn != turns[0] {
				t.Errorf("child's tool.finished parent %q turn %q, want the subagent call in the owner's turn",
					e.ParentTool, e.Turn)
			}
		}
	}
	if closed == nil || closed.Status != event.ToolStatusInterrupted {
		t.Errorf("child's tool.finished %+v, want its open call closed as interrupted", closed)
	}
	te := lastTurnEnded(t, evs)
	want := event.Usage{InputTokens: 107, OutputTokens: 13, CacheReadTokens: 50}
	if te.Usage == nil || *te.Usage != want || te.CostUSD == nil || !near(*te.CostUSD, 0.75) {
		t.Errorf("turn.ended %+v, want the child's step counted with the parent's", te)
	}
}

// A child's step the interrupt cut off after the model answered is counted in the owner's open turn, once even when
// its frame repeats; a cut-off step that carries nothing adds nothing.
func TestSubagentFailedStepCounted(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	failed := map[string]any{"sessionID": child, "assistantMessageID": "msg_c1",
		"error": map[string]any{"type": "aborted", "message": "Step interrupted"}, "rawFinish": "tool_calls",
		"tokens": map[string]any{"input": 100, "output": 10, "reasoning": 0, "cache": map[string]any{"read": 50, "write": 0}},
		"cost":   0.5}
	r := subagentRig(t, func(f *fakeServe) {
		subagentStart(f, "call_sub", child, true)
		f.push(jsonFrame("session.step.started", map[string]any{"sessionID": child, "assistantMessageID": "msg_c1",
			"model": map[string]any{"id": "deepseek-flash", "providerID": "deepseek"}}))
		f.push(jsonFrame("session.step.failed", failed))
		f.push(jsonFrame("session.step.failed", failed))
		f.push(jsonFrame("session.step.failed", map[string]any{"sessionID": child, "assistantMessageID": "msg_c2",
			"error": map[string]any{"type": "aborted", "message": "Step interrupted"}}))
		f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": child}))
		f.push(jsonFrame("session.step.ended", map[string]any{"sessionID": f.sid, "assistantMessageID": "msg_p1",
			"tokens": map[string]any{"input": 7, "output": 3, "reasoning": 0, "cache": map[string]any{"read": 0, "write": 0}},
			"cost":   0.25}))
	})
	te := lastTurnEnded(t, r.events())
	want := event.Usage{InputTokens: 107, OutputTokens: 13, CacheReadTokens: 50}
	if te.Usage == nil || *te.Usage != want || te.CostUSD == nil || !near(*te.CostUSD, 0.75) {
		t.Errorf("turn.ended %+v, want the child's failed step counted once with the parent's", te)
	}
}

// Two subagents at once: each child's rows carry the call that started it.
func TestSubagentTwoChildren(t *testing.T) {
	t.Parallel()
	r := subagentRig(t, func(f *fakeServe) {
		subagentStart(f, "call_a", "ses_a", true)
		subagentStart(f, "call_b", "ses_b", true)
		childText(f, "ses_b", "msg_b", "from b")
		childText(f, "ses_a", "msg_a", "from a")
	})
	evs := r.events()
	for block, want := range map[string]string{"msg_a:0": "call_a", "msg_b:0": "call_b"} {
		if parent, _, ok := parentOf(evs, block); !ok || parent != want {
			t.Errorf("text %s parent %q (logged %t), want %q", block, parent, ok, want)
		}
	}
}

// A child used again by a later call is tied to that call: the second round's rows carry the new call.
func TestSubagentSecondRound(t *testing.T) {
	t.Parallel()
	r := subagentRig(t, func(f *fakeServe) {
		subagentStart(f, "call_one", "ses_child", true)
		childText(f, "ses_child", "msg_r1", "round one")
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": "ses_child"}))
		// No session.created: the server runs the same child again.
		subagentStart(f, "call_two", "ses_child", false)
		childText(f, "ses_child", "msg_r2", "round two")
	})
	evs := r.events()
	for block, want := range map[string]string{"msg_r1:0": "call_one", "msg_r2:0": "call_two"} {
		if parent, _, ok := parentOf(evs, block); !ok || parent != want {
			t.Errorf("text %s parent %q (logged %t), want %q", block, parent, ok, want)
		}
	}
}

// A child's frames before its call named it, and frames of a session this one never created, are dropped, even one a
// subagent call named.
func TestSubagentUnmappedDropped(t *testing.T) {
	t.Parallel()
	r := subagentRig(t, func(f *fakeServe) {
		f.push(jsonFrame("session.created", map[string]any{"sessionID": "ses_child", "parentID": f.sid}))
		childText(f, "ses_child", "msg_early", "before the call named it")
		childText(f, "ses_other", "msg_other", "another session")
		subagentStart(f, "call_stranger", "ses_stranger", false)
		childText(f, "ses_stranger", "msg_stranger", "never created")
		subagentStart(f, "call_sub", "ses_child", false)
		childText(f, "ses_child", "msg_late", "after the call named it")
	})
	evs := r.events()
	for _, block := range []string{"msg_early:0", "msg_other:0", "msg_stranger:0"} {
		if _, _, ok := parentOf(evs, block); ok {
			t.Errorf("text %s logged, want it dropped", block)
		}
	}
	if parent, _, ok := parentOf(evs, "msg_late:0"); !ok || parent != "call_sub" {
		t.Errorf("text msg_late:0 parent %q (logged %t), want call_sub", parent, ok)
	}
}

// A mapped child's thinking is not logged; its calls and text are, under its call, and its step counts into the turn.
func TestSubagentThinkingDropped(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRig(t, func(f *fakeServe) {
		subagentStart(f, "call_sub", child, true)
		f.push(jsonFrame("session.reasoning.ended", map[string]any{"sessionID": child, "assistantMessageID": "msg_c1",
			"ordinal": 0, "text": "the child thinks"}))
		f.push(jsonFrame("session.tool.input.started", map[string]any{"sessionID": child, "id": "call_c", "name": "shell"}))
		f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": child, "id": "call_c",
			"input": map[string]any{"command": "true"}}))
		childStep(f, child, "msg_c1", "the child's text", 100, 10)
	})
	evs := r.events()
	if n := count(evs, event.KindAssistantThinking); n != 0 {
		t.Errorf("%d assistant.thinking, want the child's dropped", n)
	}
	if parent, _, ok := parentOf(evs, "msg_c1:0"); !ok || parent != "call_sub" {
		t.Errorf("child's text parent %q (logged %t), want call_sub", parent, ok)
	}
	tool := false
	for _, e := range evs {
		var p event.ToolStarted
		if e.Kind == event.KindToolStarted && json.Unmarshal(e.Data, &p) == nil && p.ToolID == "call_c" {
			tool = e.ParentTool == "call_sub"
		}
	}
	if !tool {
		t.Error("child's tool.started not logged under call_sub")
	}
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 100, OutputTokens: 10}); te.Usage == nil || *te.Usage != want {
		t.Errorf("turn.ended %+v, want the child's step counted", te)
	}
}

// A child's thinking a stream break hid is not logged from its record either.
func TestSubagentBreakThinkingDropped(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe"}}
	step := recordStep("msg_c2", "after the break", 200, 20)
	step["content"] = []map[string]any{
		{"type": "reasoning", "text": "the child thinks", "time": map[string]any{"created": 1, "completed": 2}},
		{"type": "text", "text": "after the break"},
	}
	f.messageBySession = map[string][]map[string]any{child: {step, childPrompt()}}
	r := breakRig(t, opts{serve: f})
	f.closeStreams()
	waitFor(t, "the child's step from the record", func() bool { return blockCount(r.events(), "msg_c2:0") == 1 })
	if n := count(r.events(), event.KindAssistantThinking); n != 0 {
		t.Errorf("%d assistant.thinking, want the child's dropped", n)
	}
}

// A mapped child's frame with no turn open stays outside a turn while the child is not seen running; its execution
// start opens a turn of the provider's, which the child's frames from there on go into.
func TestSubagentStartOpensCoverTurn(t *testing.T) {
	t.Parallel()
	r := subagentRig(t, func(f *fakeServe) {
		subagentStart(f, "call_sub", "ses_child", true)
	})
	childText(r.f, "ses_child", "msg_idle", "not seen running")
	r.f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": "ses_child"}))
	childText(r.f, "ses_child", "msg_c", "child at work")
	var evs []event.Event
	waitFor(t, "the child's text", func() bool {
		evs = r.events()
		_, _, ok := parentOf(evs, "msg_c:0")
		return ok
	})
	starts, turns := turnStarts(t, evs)
	if len(starts) != 2 || starts[1].Origin != event.TurnOriginProvider || starts[1].MessageID != "" {
		t.Fatalf("turn.started %+v, want the owner's, then the provider's", starts)
	}
	if parent, turn, _ := parentOf(evs, "msg_idle:0"); parent != "call_sub" || turn != "" {
		t.Errorf("text before the start: parent %q turn %q, want the call outside a turn", parent, turn)
	}
	if parent, turn, _ := parentOf(evs, "msg_c:0"); parent != "call_sub" || turn != turns[1] {
		t.Errorf("child's text parent %q turn %q, want the call in the provider's turn", parent, turn)
	}
}

// subagentRigWith is subagentRig with the rig's options.
func subagentRigWith(t *testing.T, o opts, push func(f *fakeServe)) *rig {
	t.Helper()
	if o.serve == nil {
		o.serve = newFake(t)
	}
	f := o.serve
	f.onPrompt = func(n int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		if n == 0 {
			push(f)
		}
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, o)
	r.send("m1", "use a subagent")
	r.waitKind(event.KindTurnEnded, 1)
	return r
}

// launch starts a subagent inside the owner's turn: its call names it, and its execution starts.
func launch(f *fakeServe, call, child string) {
	subagentStart(f, call, child, true)
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
}

// childEnds pushes a child's execution end, then, the way the server follows it, the item with its result that the
// parent's report run is started for.
func childEnds(f *fakeServe, child, inbox string) {
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	f.push(jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": inbox, "sessionID": f.sid,
		"item": map[string]any{"type": "synthetic", "payload": map[string]any{
			"text":     "<background-result kind=\"subagent\">\n</background-result>",
			"metadata": map[string]any{"source": "subagent", "childID": child, "state": "completed"}}}}))
}

// reportRun pushes the parent's run for a child's result: its start, the item's delivery, one step, its end.
func reportRun(f *fakeServe, inbox, message, text string) {
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": inbox}))
	pushStep(f, message, text, 10, 1)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
}

// turnEnds are the logged turn.ended payloads with their turn ids, in order.
func turnEnds(t *testing.T, evs []event.Event) ([]event.TurnEnded, []string) {
	t.Helper()
	var out []event.TurnEnded
	var turns []string
	for _, e := range evs {
		if e.Kind != event.KindTurnEnded {
			continue
		}
		var te event.TurnEnded
		if err := json.Unmarshal(e.Data, &te); err != nil {
			t.Fatal(err)
		}
		out = append(out, te)
		turns = append(turns, e.Turn)
	}
	return out, turns
}

// A child's permission prompt with no turn open opens the provider's turn first, so the host shows the prompt instead
// of refusing it, and the owner's reply goes to the child's session.
func TestSubagentCoverTurnTakesRequest(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRig(t, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	f.push(jsonFrame("permission.asked", map[string]any{"id": "per_child", "sessionID": child,
		"action": "shell", "resources": []string{"ls -la"}, "save": []string{"*"},
		"source": map[string]any{"type": "tool", "messageID": "msg_c", "id": "call_child"}}))
	evs := r.waitKind(event.KindPermissionRequested, 1)
	starts, turns := turnStarts(t, evs)
	if len(starts) != 2 || starts[1].Origin != event.TurnOriginProvider {
		t.Fatalf("turn.started %+v, want the owner's, then the provider's", starts)
	}
	var asked event.PermissionRequested
	for _, e := range evs {
		if e.Kind == event.KindPermissionRequested {
			_ = json.Unmarshal(e.Data, &asked)
			if e.Turn != turns[1] {
				t.Errorf("request in turn %q, want the provider's %q", e.Turn, turns[1])
			}
		}
	}
	if asked.RequestID != "per_child" {
		t.Fatalf("request %+v, want the child's", asked)
	}
	if decisions, _ := f.permissionReplies(); len(decisions) != 0 {
		t.Fatalf("replies %v before the owner answered, want the request held for the owner", decisions)
	}
	if _, err := r.h.Command(command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: asked.RequestID, Decision: event.ReplyDecisionAllowOnce})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the child's reply", func() bool { return len(f.permissionPaths()) == 1 })
	if got, want := f.permissionPaths()[0], "/api/session/"+child+"/permission/per_child/reply"; got != want {
		t.Errorf("path %q, want %q", got, want)
	}
	childEnds(f, child, "msg_result")
	reportRun(f, "msg_result", "msg_report", "the report")
	evs = r.waitKind(event.KindTurnEnded, 2)
	if ends, endTurns := turnEnds(t, evs); ends[1].Outcome != event.TurnOutcomeCompleted || endTurns[1] != turns[1] {
		t.Errorf("turn.ended %+v in %q, want the provider's turn completed by the report", ends[1], endTurns[1])
	}
}

// The last child ends and no report run starts within the report wait: the provider's turn ends completed there.
func TestSubagentCoverTurnReportTimeout(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRigWith(t, opts{reportTimeout: 50 * time.Millisecond},
		func(f *fakeServe) { launch(f, "call_sub", child) })
	childText(r.f, child, "msg_c", "child at work")
	r.f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	ends, endTurns := turnEnds(t, evs)
	if len(ends) != 2 || ends[1].Outcome != event.TurnOutcomeCompleted || endTurns[1] != turns[1] {
		t.Errorf("turn.ended %+v in %v, want the provider's turn ended completed", ends, endTurns)
	}
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 1 || ended[0].raw["status"] != "completed" ||
		ended[0].ev.Turn != turns[1] {
		t.Errorf("task.ended %+v, want the child's completed in the provider's turn", ended)
	}
}

// Two children: the report run of the first ends the provider's turn while the second still runs; the second child's
// next frame opens the next provider turn, and its own report ends that one.
func TestSubagentCoverTurnTwoChildren(t *testing.T) {
	t.Parallel()
	r := subagentRig(t, func(f *fakeServe) {
		launch(f, "call_a", "ses_a")
		launch(f, "call_b", "ses_b")
	})
	f := r.f
	childText(f, "ses_a", "msg_a", "a at work")
	childEnds(f, "ses_a", "msg_ra")
	reportRun(f, "msg_ra", "msg_rep_a", "a's report")
	r.waitKind(event.KindTurnEnded, 2)
	childText(f, "ses_b", "msg_b", "b at work")
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": "ses_b"}))
	f.push(jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": "msg_rb", "sessionID": f.sid,
		"item": map[string]any{"type": "synthetic", "payload": map[string]any{
			"metadata": map[string]any{"source": "subagent", "childID": "ses_b", "state": "completed"}}}}))
	reportRun(f, "msg_rb", "msg_rep_b", "b's report")
	evs := r.waitKind(event.KindTurnEnded, 3)
	starts, turns := turnStarts(t, evs)
	if len(starts) != 3 || starts[1].Origin != event.TurnOriginProvider || starts[2].Origin != event.TurnOriginProvider {
		t.Fatalf("turn.started %+v, want the owner's, then two of the provider's", starts)
	}
	if got := textsIn(t, evs, turns[1]); !slices.Equal(got, []string{"msg_a:0", "msg_rep_a:0"}) {
		t.Errorf("texts in the first provider turn %v, want a's work and its report", got)
	}
	if got := textsIn(t, evs, turns[2]); !slices.Equal(got, []string{"msg_b:0", "msg_rep_b:0"}) {
		t.Errorf("texts in the second provider turn %v, want b's work and its report", got)
	}
	ends, endTurns := turnEnds(t, evs)
	if len(ends) != 3 || !slices.Equal(endTurns, turns) {
		t.Errorf("turn.ended in %v, want one per turn %v", endTurns, turns)
	}
	for i, te := range ends {
		if te.Outcome != event.TurnOutcomeCompleted {
			t.Errorf("turn.ended %d %+v, want completed", i, te)
		}
	}
	ended := jobReports(t, evs, event.KindTaskEnded)
	if len(ended) != 2 || ended[0].raw["id"] != "ses_a" || ended[0].ev.Turn != turns[1] ||
		ended[1].raw["id"] != "ses_b" || ended[1].ev.Turn != turns[2] {
		t.Errorf("task.ended %+v, want a's in the first provider turn, b's in the second", ended)
	}
}

// A child used again inside a later owner's turn: the second round starts the child's job row again under the new call,
// and the child's work after that turn opens a provider turn whose rows carry the new call.
func TestSubagentCoverTurnSecondRound(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		if n == 0 {
			launch(f, "call_one", child)
			childText(f, child, "msg_r1", "round one")
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
		} else {
			subagentStart(f, "call_two", child, false)
			f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
		}
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "use a subagent")
	r.waitKind(event.KindTurnEnded, 1)
	r.send("m2", "use it again")
	r.waitKind(event.KindTurnEnded, 2)
	childText(f, child, "msg_r2", "round two")
	childEnds(f, child, "msg_result")
	reportRun(f, "msg_result", "msg_report", "the report")
	evs := r.waitKind(event.KindTurnEnded, 3)
	starts, turns := turnStarts(t, evs)
	if len(starts) != 3 || starts[1].MessageID != "m2" || starts[2].Origin != event.TurnOriginProvider {
		t.Fatalf("turn.started %+v, want the two messages', then the provider's", starts)
	}
	if parent, turn, _ := parentOf(evs, "msg_r1:0"); parent != "call_one" || turn != turns[0] {
		t.Errorf("round one's text parent %q turn %q", parent, turn)
	}
	if parent, turn, _ := parentOf(evs, "msg_r2:0"); parent != "call_two" || turn != turns[2] {
		t.Errorf("round two's text parent %q turn %q, want call_two in the provider's turn", parent, turn)
	}
	started := jobReports(t, evs, event.KindTaskStarted)
	if len(started) != 2 || started[0].ev.ParentTool != "call_one" || started[0].ev.Turn != turns[0] ||
		started[1].ev.ParentTool != "call_two" || started[1].ev.Turn != turns[1] {
		t.Errorf("task.started %+v, want one per round under its call", started)
	}
	ended := jobReports(t, evs, event.KindTaskEnded)
	if len(ended) != 2 || ended[0].ev.ParentTool != "call_one" || ended[0].ev.Turn != turns[0] ||
		ended[1].ev.ParentTool != "call_two" || ended[1].ev.Turn != turns[2] {
		t.Errorf("task.ended %+v, want one per round under its call", ended)
	}
}

// A message sent while a provider turn covers a child's work, the parent idle: it is posted without a stop, the last
// child ends with the message still queued, and the report wait hands the turn to the message instead of ending it;
// the run the server starts for the message ends the message's turn, and the host logs that turn alone.
func TestSubagentCoverTurnCrossedMessage(t *testing.T) {
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
			launch(f, "call_sub", child)
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
			return
		}
		f.push(jsonFrame("session.inbox.enqueued", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
	}
	r, a := buildRig(t, opts{serve: f, reportTimeout: 50 * time.Millisecond})
	c := &crossRig{rig: r, held: make(chan struct{}), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	out := make(chan event.EventDraft, 64)
	errc := make(chan error, 1)
	go func() { errc <- a.Run(ctx, out) }()
	go func() {
		parked := false
		for {
			select {
			case d := <-out:
				if !parked && d.Kind == event.KindTurnStarted {
					// The cover turn's announcement: the host reads it only after the owner's message opened a turn.
					parked = true
					close(c.held)
					select {
					case <-c.release:
					case <-ctx.Done():
					}
				}
				r.h.Draft(d)
			case err := <-errc:
				r.done <- err
				return
			}
		}
	}()
	t.Cleanup(func() { r.stop() })
	c.send("m1", "use a subagent")
	c.waitKind(event.KindTurnEnded, 1)
	childText(f, child, "msg_c", "child at work")
	waittest.Done(t, "the cover turn's announcement", c.held)
	n := len(f.requests())
	c.send("m2", "a question meanwhile")
	waitFor(t, "the post", func() bool { return f.promptCount() == 2 })
	close(c.release)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	// Longer than the report wait: the hand-over happened before the run for the message starts.
	time.Sleep(200 * time.Millisecond)
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_m2"}))
	pushStep(f, "msg_answer", "the answer", 10, 1)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := c.waitKind(event.KindTurnEnded, 2)
	starts, turns := turnStarts(t, evs)
	if len(starts) != 2 || starts[1].MessageID != "m2" {
		t.Fatalf("turn.started %+v, want the two messages' alone", starts)
	}
	ends, endTurns := turnEnds(t, evs)
	if len(ends) != 2 || endTurns[1] != turns[1] || ends[1].Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v in %v, want the message's completed", ends, endTurns)
	}
	if got := textsIn(t, evs, turns[1]); !slices.Equal(got, []string{"msg_c:0", "msg_answer:0"}) {
		t.Errorf("texts in the message's turn %v, want the child's and the answer", got)
	}
	if got := f.orderSince(n); slices.Contains(got, "interrupt") {
		t.Errorf("requests %v, want the post without a stop", got)
	}
}

// A run woken for a cancelled job's result while a provider turn covers a child's work is stopped before the model is
// called, and the cover turn ends completed with that run's end; the child's next frame opens the next provider turn.
// The call names the child before its execution starts, so no turn is open for the background stop.
func TestSubagentCoverTurnMutedRun(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	f.interruptReplyFor = func(int) bool { return true }
	r := subagentRigWith(t, opts{serve: f}, func(f *fakeServe) { subagentStart(f, "call_sub", child, true) })
	r.backgroundStop("i1")
	waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) == 1 })
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
	childText(f, child, "msg_c1", "child at work")
	interrupts := f.interruptCount()
	f.mu.Lock()
	// The stop of the wake-up stops a run; a later one finds nothing running.
	f.interruptReplyFor = func(n int) bool { return n <= interrupts }
	f.mu.Unlock()
	f.push(jobResult(f, "msg_wake", "sh_1", "cancelled"))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": "msg_wake"}))
	waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() > interrupts })
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	if ends, endTurns := turnEnds(t, evs); ends[1].Outcome != event.TurnOutcomeCompleted || endTurns[1] != turns[1] {
		t.Errorf("turn.ended %+v in %q, want the cover turn completed", ends[1], endTurns[1])
	}
	if parent, turn, _ := parentOf(evs, "msg_c1:0"); parent != "call_sub" || turn != turns[1] {
		t.Errorf("child's text parent %q turn %q, want the cover turn", parent, turn)
	}
	childText(f, child, "msg_c2", "still at work")
	evs = r.waitKind(event.KindTurnStarted, 3)
	starts, turns := turnStarts(t, evs)
	if starts[2].Origin != event.TurnOriginProvider {
		t.Errorf("turn.started %+v, want the provider's", starts[2])
	}
	waitFor(t, "the child's second text", func() bool {
		_, turn, ok := parentOf(r.events(), "msg_c2:0")
		return ok && turn == turns[2]
	})
}

// plainStop sends the owner's stop of the open turn.
func (r *rig) plainStop(id string) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		r.t.Fatal(err)
	}
}

// childStep pushes one finished step of a subagent session: a text block and the step's end with its tokens.
func childStep(f *fakeServe, child, message, text string, input, output int) {
	childText(f, child, message, text)
	f.push(jsonFrame("session.step.ended", map[string]any{"sessionID": child, "assistantMessageID": message,
		"tokens": map[string]any{"input": input, "output": output, "reasoning": 0,
			"cache": map[string]any{"read": 0, "write": 0}}, "cost": 0.01}))
}

// childStopped pushes what the server sends for a subagent its own interrupt stopped: the aborted step, then the
// interrupted end.
func childStopped(f *fakeServe, child string) {
	f.push(jsonFrame("session.step.failed", map[string]any{"sessionID": child, "assistantMessageID": "msg_cut",
		"error": map[string]any{"type": "aborted", "message": "Step interrupted"}}))
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": child, "reason": "user"}))
}

// childResult is the item the server enqueues for the parent with a subagent's result.
func childResult(f *fakeServe, child, inbox, state string) string {
	return jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": inbox, "sessionID": f.sid,
		"item": map[string]any{"type": "synthetic", "delivery": "steer", "payload": map[string]any{
			"text":     "<background-result kind=\"subagent\">\n</background-result>",
			"metadata": map[string]any{"source": "subagent", "childID": child, "agent": "General", "state": state}}}})
}

// muteWakeUp pushes the run the server starts for a muted result, waits for the adapter's stop of it, and pushes the
// run's interrupted end.
func muteWakeUp(t *testing.T, f *fakeServe, inbox string) {
	t.Helper()
	interrupts := f.interruptCount()
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(delivered(f, inbox))
	waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() > interrupts })
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
}

// coverText waits until the child's text block is logged inside a turn.
func coverText(t *testing.T, r *rig, block string) {
	t.Helper()
	waitFor(t, "the child's text in a turn", func() bool {
		_, turn, ok := parentOf(r.events(), block)
		return ok && turn != ""
	})
}

// A stop in a cover turn while the child runs and the parent is idle: the child is stopped on its own session before
// the parent, the turn ends interrupted once the child ended, the child's open call closes and its job row ends
// stopped, and the run its result wakes is stopped and not announced: the next message is the only turn after.
func TestSubagentStopCoverTurn(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRig(t, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	f.push(jsonFrame("session.tool.input.started", map[string]any{"sessionID": child, "id": "call_c", "name": "shell"}))
	f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": child, "id": "call_c",
		"input": map[string]any{"command": "sleep 90"}}))
	childText(f, child, "msg_c", "child at work")
	coverText(t, r, "msg_c:0")
	n := len(f.requests())
	interrupts := f.interruptCount()
	f.mu.Lock()
	// The parent's stop finds nothing running; the stop of the wake-up stops the run.
	f.interruptReplyFor = func(i int) bool { return i > interrupts }
	f.mu.Unlock()
	r.plainStop("i1")
	waitFor(t, "the parent's stop", func() bool { return f.interruptCount() == interrupts+1 })
	if got := f.orderSince(n); len(got) < 2 || !slices.Equal(got[:2], []string{"interrupt " + child, "interrupt"}) {
		t.Errorf("requests %v, want the child's stop, then the parent's", got)
	}
	childStopped(f, child)
	f.push(childResult(f, child, "msg_res", "cancelled"))
	muteWakeUp(t, f, "msg_res")
	evs := r.waitKind(event.KindTurnEnded, 2)
	starts, turns := turnStarts(t, evs)
	ends, endTurns := turnEnds(t, evs)
	if len(ends) != 2 || endTurns[1] != turns[1] || ends[1].Outcome != event.TurnOutcomeInterrupted ||
		starts[1].Origin != event.TurnOriginProvider {
		t.Errorf("turn.ended %+v in %v, want the cover turn interrupted", ends, endTurns)
	}
	var closed bool
	for _, e := range evs {
		var tf event.ToolFinished
		if e.Kind == event.KindToolFinished && json.Unmarshal(e.Data, &tf) == nil && tf.ToolID == "call_c" {
			closed = tf.Status == event.ToolStatusInterrupted && e.ParentTool == "call_sub" && e.Turn == turns[1]
		}
	}
	if !closed {
		t.Error("the child's open call was not closed as interrupted in the cover turn")
	}
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 1 || ended[0].raw["status"] != "stopped" ||
		ended[0].ev.Turn != turns[1] {
		t.Errorf("task.ended %+v, want the child's stopped in the cover turn", ended)
	}
	r.send("m2", "next")
	evs = r.waitKind(event.KindTurnEnded, 3)
	if starts, _ = turnStarts(t, evs); len(starts) != 3 || starts[2].MessageID != "m2" {
		t.Errorf("turn.started %+v, want no turn for the wake-up", starts)
	}
}

// A stop in the turn that launched the child, the parent still running: both are stopped, the child first, the turn
// ends interrupted once, and the run the child's result wakes is stopped and not announced.
func TestSubagentStopLaunchingTurn(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.onPrompt = func(n int, prompt string) {
		f.push(delivered(f, prompt))
		if n == 0 {
			launch(f, "call_sub", child)
			childText(f, child, "msg_c", "child at work")
			return
		}
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "use a subagent")
	coverText(t, r, "msg_c:0")
	n := len(f.requests())
	interrupts := f.interruptCount()
	r.plainStop("i1")
	waitFor(t, "the parent's stop", func() bool { return f.interruptCount() > interrupts })
	if got := f.orderSince(n); len(got) < 2 || !slices.Equal(got[:2], []string{"interrupt " + child, "interrupt"}) {
		t.Errorf("requests %v, want the child's stop, then the parent's", got)
	}
	childStopped(f, child)
	f.push(childResult(f, child, "msg_res", "cancelled"))
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want interrupted", te)
	}
	muteWakeUp(t, f, "msg_res")
	r.send("m2", "next")
	evs = r.waitKind(event.KindTurnEnded, 2)
	starts, _ := turnStarts(t, evs)
	if len(starts) != 2 || starts[1].MessageID != "m2" {
		t.Errorf("turn.started %+v, want the two messages' alone", starts)
	}
	if ends, _ := turnEnds(t, evs); ends[0].Outcome != event.TurnOutcomeInterrupted || len(ends) != 2 {
		t.Errorf("turn.ended %+v, want one interrupted end of the stopped turn", ends)
	}
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 1 || ended[0].raw["status"] != "stopped" {
		t.Errorf("task.ended %+v, want the child's stopped", ended)
	}
}

// Two children run under a cover turn and the owner stops it: both are stopped, the first result's wake-up is stopped
// with the turn open and ends it interrupted, the second's with none open; neither is announced.
func TestSubagentStopTwoChildren(t *testing.T) {
	t.Parallel()
	r := subagentRig(t, func(f *fakeServe) {
		launch(f, "call_a", "ses_a")
		launch(f, "call_b", "ses_b")
	})
	f := r.f
	childText(f, "ses_a", "msg_a", "a at work")
	coverText(t, r, "msg_a:0")
	interrupts := f.interruptCount()
	f.mu.Lock()
	f.interruptReplyFor = func(i int) bool { return i > interrupts }
	f.mu.Unlock()
	r.plainStop("i1")
	waitFor(t, "the parent's stop", func() bool { return f.interruptCount() == interrupts+1 })
	if got := f.childInterrupts(); !slices.Equal(got, []string{"ses_a", "ses_b"}) {
		t.Errorf("children stopped %v, want both", got)
	}
	childStopped(f, "ses_a")
	f.push(childResult(f, "ses_a", "msg_ra", "cancelled"))
	muteWakeUp(t, f, "msg_ra")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("cover turn.ended %+v, want interrupted", te)
	}
	childStopped(f, "ses_b")
	f.push(childResult(f, "ses_b", "msg_rb", "cancelled"))
	muteWakeUp(t, f, "msg_rb")
	if got := f.interruptCount(); got != interrupts+3 {
		t.Errorf("%d stops of the parent after the owner's, want one per wake-up", got-interrupts-1)
	}
	r.send("m2", "next")
	evs = r.waitKind(event.KindTurnEnded, 3)
	starts, _ := turnStarts(t, evs)
	if len(starts) != 3 || starts[2].MessageID != "m2" {
		t.Errorf("turn.started %+v, want no turn for either wake-up", starts)
	}
	ended := jobReports(t, evs, event.KindTaskEnded)
	if len(ended) != 2 || ended[0].raw["status"] != "stopped" || ended[1].raw["status"] != "stopped" {
		t.Errorf("task.ended %+v, want both children stopped", ended)
	}
}

// A stop in a cover turn after the last child ended and before its report run started: no child is left to stop, the
// turn ends interrupted at once, and the report run the server starts next is stopped and not announced, whether the
// child's result item was enqueued before the stop or after it.
func TestSubagentStopReportWait(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	for _, tc := range []struct {
		name     string
		enqueued bool
	}{
		{"result enqueued before the stop", true},
		{"result enqueued after the stop", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := subagentRig(t, func(f *fakeServe) { launch(f, "call_sub", child) })
			f := r.f
			childText(f, child, "msg_c", "child at work")
			coverText(t, r, "msg_c:0")
			if tc.enqueued {
				// Pushed ahead of the child's end, so the job row's end below says the adapter read the item too.
				f.push(childResult(f, child, "msg_res", "completed"))
			}
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
			waitFor(t, "the child's end", func() bool {
				return len(jobReports(t, r.events(), event.KindTaskEnded)) == 1
			})
			interrupts := f.interruptCount()
			f.mu.Lock()
			// The parent's stop finds nothing running; the stop of the wake-up stops the run.
			f.interruptReplyFor = func(i int) bool { return i > interrupts }
			f.mu.Unlock()
			r.plainStop("i1")
			evs := r.waitKind(event.KindTurnEnded, 2)
			if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
				t.Errorf("cover turn.ended %+v, want interrupted", te)
			}
			if got := f.childInterrupts(); len(got) != 0 {
				t.Errorf("children stopped %v, want none: the child had ended", got)
			}
			if !tc.enqueued {
				f.push(childResult(f, child, "msg_res", "completed"))
			}
			muteWakeUp(t, f, "msg_res")
			r.send("m2", "next")
			evs = r.waitKind(event.KindTurnEnded, 3)
			if starts, _ := turnStarts(t, evs); len(starts) != 3 || starts[2].MessageID != "m2" {
				t.Errorf("turn.started %+v, want no turn for the report run", starts)
			}
		})
	}
}

// The background stop with no turn open while a child runs (the owner's stop of the launching turn did not reach the
// child, so no turn carries it): the child is stopped on its own session, its end opens no turn, and its result's
// wake-up is stopped.
func TestSubagentBackgroundStopNoTurn(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.childInterruptStatus = map[string]int{child: http.StatusInternalServerError}
	f.onPrompt = func(n int, prompt string) {
		f.push(delivered(f, prompt))
		if n == 0 {
			launch(f, "call_sub", child)
			return
		}
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "use a subagent")
	waitFor(t, "the child's job row", func() bool { return len(jobReports(t, r.events(), event.KindTaskStarted)) == 1 })
	interrupts := f.interruptCount()
	r.plainStop("p1")
	waitFor(t, "the parent's stop", func() bool { return f.interruptCount() > interrupts })
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	r.waitKind(event.KindTurnEnded, 1)
	f.mu.Lock()
	f.childInterruptStatus = nil
	f.mu.Unlock()
	n := len(f.requests())
	r.backgroundStop("i1")
	waitFor(t, "the job list", func() bool { return slices.Contains(f.orderSince(n), "jobs") })
	if got := f.orderSince(n); !slices.Equal(got, []string{"interrupt " + child, "jobs"}) {
		t.Errorf("requests %v, want the child's stop, then the job list", got)
	}
	childStopped(f, child)
	f.push(childResult(f, child, "msg_res", "cancelled"))
	muteWakeUp(t, f, "msg_res")
	r.send("m2", "next")
	evs := r.waitKind(event.KindTurnEnded, 2)
	starts, _ := turnStarts(t, evs)
	if len(starts) != 2 || starts[1].MessageID != "m2" {
		t.Errorf("turn.started %+v, want the two messages' alone", starts)
	}
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 1 || ended[0].raw["status"] != "stopped" ||
		ended[0].ev.Turn != "" {
		t.Errorf("task.ended %+v, want the child's stopped outside a turn", ended)
	}
}

// A child the owner stopped and a later call uses again works for that call: its next result is not muted, and the
// report run it wakes is shown.
func TestSubagentStoppedChildMappedAgain(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		f.push(delivered(f, prompt))
		if n == 0 {
			launch(f, "call_one", child)
		} else {
			subagentStart(f, "call_two", child, false)
			f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
		}
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "use a subagent")
	r.waitKind(event.KindTurnStarted, 2)
	// The stop of the turn that carries the child's work: the child is stopped, and its end ends the turn.
	r.plainStop("i1")
	waitFor(t, "the child's stop", func() bool { return len(f.childInterrupts()) == 1 })
	childStopped(f, child)
	r.waitKind(event.KindTurnEnded, 2)
	r.send("m2", "use it again")
	r.waitKind(event.KindTurnEnded, 3)
	interrupts := f.interruptCount()
	childText(f, child, "msg_r2", "round two")
	childEnds(f, child, "msg_result")
	reportRun(f, "msg_result", "msg_report", "the report")
	evs := r.waitKind(event.KindTurnEnded, 4)
	_, turns := turnStarts(t, evs)
	if ends, _ := turnEnds(t, evs); ends[1].Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("stopped turn.ended %+v, want interrupted", ends[1])
	}
	if got := textsIn(t, evs, turns[3]); !slices.Equal(got, []string{"msg_r2:0", "msg_report:0"}) {
		t.Errorf("texts in the provider's turn %v, want the child's work and the report", got)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the report run's completed end", te)
	}
	if got := f.interruptCount(); got != interrupts {
		t.Errorf("%d stops of the parent, want the report run left alone", got-interrupts)
	}
}

// The child's stop fails: the parent's stop still goes out, and the turn ends interrupted with the parent's end.
func TestSubagentStopChildFails(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.childInterruptStatus = map[string]int{child: http.StatusInternalServerError}
	f.onPrompt = func(_ int, prompt string) {
		f.push(delivered(f, prompt))
		launch(f, "call_sub", child)
		childText(f, child, "msg_c", "child at work")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "use a subagent")
	coverText(t, r, "msg_c:0")
	n := len(f.requests())
	interrupts := f.interruptCount()
	f.mu.Lock()
	// The owner's stop stops the parent's run; a later one finds nothing running.
	f.interruptReplyFor = func(i int) bool { return i <= interrupts }
	f.mu.Unlock()
	r.plainStop("i1")
	waitFor(t, "the parent's stop", func() bool { return slices.Contains(f.orderSince(n), "interrupt") })
	if got := f.orderSince(n); !slices.Equal(got, []string{"interrupt " + child, "interrupt"}) {
		t.Errorf("requests %v, want the failed stop of the child, then the parent's", got)
	}
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	evs := r.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want interrupted", te)
	}
	if n := findNotice(t, evs, "interrupt_failed"); n == nil {
		t.Error("no interrupt_failed notice, want the owner told the child's stop did not take")
	}
}

// breakRig opens a cover turn for a child whose round's delivery and one step were seen, and returns with the turn
// open: the owner's turn launched it and ended.
func breakRig(t *testing.T, o opts) *rig {
	t.Helper()
	const child = "ses_child"
	r := subagentRigWith(t, o, func(f *fakeServe) {
		launch(f, "call_sub", child)
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": child, "inboxID": "msg_cp"}))
	})
	childStep(r.f, child, "msg_c1", "child at work", 100, 10)
	coverText(t, r, "msg_c1:0")
	return r
}

// childPrompt is the user entry a subagent's round starts with in its record.
func childPrompt() map[string]any {
	return map[string]any{"id": "msg_cp", "type": "user", "time": map[string]any{"created": 1}}
}

// idleEntry is the record's execution end.
func idleEntry(id, outcome string) map[string]any {
	return map[string]any{"id": id, "type": "idle", "outcome": outcome, "time": map[string]any{"created": 3}}
}

// blockCount is how often the text block is logged.
func blockCount(evs []event.Event, block string) int {
	n := 0
	for _, e := range evs {
		var p event.AssistantText
		if e.Kind == event.KindAssistantText && json.Unmarshal(e.Data, &p) == nil && p.BlockID == block {
			n++
		}
	}
	return n
}

// A break while a cover turn carries a child that goes on running: the child's step the break hid comes from its record
// under the child's call, the turn stays open, and the same frames arriving after are not shown or counted again.
func TestSubagentBreakChildRuns(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe"}}
	f.messageBySession = map[string][]map[string]any{child: {
		recordStep("msg_c2", "after the break", 200, 20),
		recordStep("msg_c1", "child at work", 100, 10),
		childPrompt(),
	}}
	r := breakRig(t, opts{serve: f})
	f.closeStreams()
	waitFor(t, "the child's step from the record", func() bool { return blockCount(r.events(), "msg_c2:0") == 1 })
	evs := r.events()
	_, turns := turnStarts(t, evs)
	if parent, turn, _ := parentOf(evs, "msg_c2:0"); parent != "call_sub" || turn != turns[1] {
		t.Errorf("text from the record: parent %q turn %q, want the call in the cover turn", parent, turn)
	}
	childStep(f, child, "msg_c2", "after the break", 200, 20)
	childText(f, child, "msg_c3", "still at work")
	waitFor(t, "the child's next text", func() bool { return blockCount(r.events(), "msg_c3:0") == 1 })
	evs = r.events()
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended, want the cover turn open", n)
	}
	if n := blockCount(evs, "msg_c2:0"); n != 1 {
		t.Errorf("text msg_c2:0 logged %d times, want once", n)
	}
	childEnds(f, child, "msg_res")
	reportRun(f, "msg_res", "msg_rep", "the report")
	evs = r.waitKind(event.KindTurnEnded, 2)
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 310, OutputTokens: 31}); te.Usage == nil || *te.Usage != want ||
		te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want each child step and the report counted once", te)
	}
}

// A break during which the child ended and its report run ran and ended: the child's rest and its end come from its
// record, the report run's from the parent's, and the cover turn ends once with the sums of both.
func TestSubagentBreakChildAndReportEnded(t *testing.T) {
	t.Parallel()
	t.Run("plain", func(t *testing.T) { subagentBreakChildAndReportEnded(t, nil) })
	// A command the owner ran between the last end and the report, and its result item, start no run: the report run
	// after them is still found.
	t.Run("user shell before the report", func(t *testing.T) {
		subagentBreakChildAndReportEnded(t, []map[string]any{
			{"id": "msg_shellresult", "type": "synthetic",
				"metadata": map[string]any{"source": "shell", "shellID": "sh_1", "state": "completed"}},
			{"id": "msg_shell", "type": "shell", "shellID": "sh_1", "command": "ls"},
		})
	})
}

// subagentBreakChildAndReportEnded runs that break; between are record entries that sit between the last turn's end and
// the report's trigger, newest first.
func subagentBreakChildAndReportEnded(t *testing.T, between []map[string]any) {
	const child = "ses_child"
	f := newFake(t)
	f.active = false
	f.messageBySession = map[string][]map[string]any{child: {
		idleEntry("msg_cidle", "succeeded"),
		recordStep("msg_c2", "after the break", 200, 20),
		recordStep("msg_c1", "child at work", 100, 10),
		childPrompt(),
	}}
	f.messageList = []map[string]any{
		idleEntry("msg_ridle", "succeeded"),
		recordStep("msg_rep", "the report", 10, 1),
		{"id": "msg_res", "type": "synthetic",
			"metadata": map[string]any{"source": "subagent", "childID": child, "state": "completed"}},
	}
	f.messageList = append(f.messageList, between...)
	f.messageList = append(f.messageList, idleEntry("msg_lidle", "succeeded"), map[string]any{"id": firstPrompt, "type": "user"})
	r := breakRig(t, opts{serve: f})
	f.closeStreams()
	r.waitKind(event.KindTurnEnded, 2)
	// Long enough for a second end to show, should the turn end twice.
	time.Sleep(100 * time.Millisecond)
	evs := r.events()
	ends, endTurns := turnEnds(t, evs)
	_, turns := turnStarts(t, evs)
	if len(ends) != 2 || endTurns[1] != turns[1] || ends[1].Outcome != event.TurnOutcomeCompleted {
		t.Fatalf("turn.ended %+v in %v, want the cover turn's one end", ends, endTurns)
	}
	if want := (event.Usage{InputTokens: 310, OutputTokens: 31}); ends[1].Usage == nil || *ends[1].Usage != want {
		t.Errorf("turn.ended usage %+v, want %+v: the child's steps and the report's", ends[1].Usage, want)
	}
	if got := textsIn(t, evs, turns[1]); !slices.Equal(got, []string{"msg_c1:0", "msg_c2:0", "msg_rep:0"}) {
		t.Errorf("texts in the cover turn %v, want the child's, then the report", got)
	}
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 1 || ended[0].raw["status"] != "completed" ||
		ended[0].ev.Turn != turns[1] {
		t.Errorf("task.ended %+v, want the child's completed in the cover turn", ended)
	}
}

// A break during which the child ended and no report came: the child's job row ends, and the cover turn ends completed,
// not as a run that may not have run; the next message is posted without a stop first.
func TestSubagentBreakChildEndedNoReport(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.active = false
	f.messageBySession = map[string][]map[string]any{child: {
		idleEntry("msg_cidle", "succeeded"),
		recordStep("msg_c1", "child at work", 100, 10),
		childPrompt(),
	}}
	f.messageList = []map[string]any{idleEntry("msg_lidle", "succeeded"), {"id": firstPrompt, "type": "user"}}
	r := breakRig(t, opts{serve: f})
	f.closeStreams()
	evs := r.waitKind(event.KindTurnEnded, 2)
	ends, _ := turnEnds(t, evs)
	if ends[1].Outcome != event.TurnOutcomeCompleted || ends[1].ErrorCode != "" {
		t.Errorf("cover turn.ended %+v, want completed", ends[1])
	}
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 1 || ended[0].raw["status"] != "completed" {
		t.Errorf("task.ended %+v, want the child's completed", ended)
	}
	if nt := findNotice(t, evs, "not_run"); nt != nil {
		t.Errorf("notice %+v, want none", nt)
	}
	n := len(f.requests())
	f.mu.Lock()
	f.active = true
	f.mu.Unlock()
	r.send("m2", "next")
	r.waitKind(event.KindTurnEnded, 3)
	if got := f.orderSince(n); slices.Contains(got, "interrupt") {
		t.Errorf("requests %v, want the post without a stop first", got)
	}
}

// A subagent that runs when the adapter starts is reported as a job with no parent call, its frames are not shown,
// and it ends once the job list missed it twice.
func TestSubagentAtLifeStart(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe"}}
	r := newRig(t, opts{serve: f})
	started := r.waitJobReports(event.KindTaskStarted, 1)
	if s := started[0]; s.raw["id"] != child || s.raw["kind"] != "agent" || s.ev.ParentTool != "" || s.ev.Turn != "" {
		t.Errorf("task.started %+v parent %q turn %q, want the child's with no parent outside a turn", s.raw,
			s.ev.ParentTool, s.ev.Turn)
	}
	childText(f, child, "msg_c", "not translated")
	f.mu.Lock()
	f.jobs = nil
	f.mu.Unlock()
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.send("m2", "two")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if _, _, ok := parentOf(evs, "msg_c:0"); ok {
		t.Error("the child's text was logged, want its frames dropped")
	}
	if ended := r.waitJobReports(event.KindTaskEnded, 1); ended[0].raw["id"] != child || ended[0].raw["status"] != "stopped" {
		t.Errorf("task.ended %+v, want the child's stopped", ended[0].raw)
	}
}

// The turn that launched a child ends while the child works without sending a frame (a long shell call): the provider's
// turn for the child's work opens at once, not at the child's next frame.
func TestSubagentCoverTurnOpensAtTurnEnd(t *testing.T) {
	t.Parallel()
	r := subagentRig(t, func(f *fakeServe) { launch(f, "call_sub", "ses_child") })
	evs := r.waitKind(event.KindTurnStarted, 2)
	if starts, _ := turnStarts(t, evs); starts[1].Origin != event.TurnOriginProvider || starts[1].MessageID != "" {
		t.Errorf("turn.started %+v, want the provider's", starts[1])
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want the provider's turn open", n)
	}
}

// A child's prompt shown in the turn that launched it goes with that turn's end, while the child waits on it and sends
// nothing: the provider's turn that opens for the child reads the child's pending lists and shows the prompt again, and
// the owner's answer goes to the child.
func TestSubagentCoverTurnShowsPendingAgain(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	perm := map[string]any{"id": "per_child", "sessionID": child, "action": "shell", "resources": []string{"sleep 8"},
		"save": []string{}, "source": map[string]any{"type": "tool", "messageID": "msg_c", "id": "call_child"}}
	f := newFake(t)
	f.pendingBySession = map[string][]map[string]any{child: {perm}}
	f.pendingFormsBySession = map[string][]map[string]any{child: {}}
	r := subagentRigWith(t, opts{serve: f}, func(f *fakeServe) {
		launch(f, "call_sub", child)
		f.push(jsonFrame("permission.asked", perm))
	})
	evs := r.waitKind(event.KindPermissionRequested, 2)
	_, turns := turnStarts(t, evs)
	var in []string
	for _, e := range evs {
		var p event.PermissionRequested
		if e.Kind == event.KindPermissionRequested && json.Unmarshal(e.Data, &p) == nil && p.RequestID == "per_child" {
			in = append(in, e.Turn)
		}
	}
	if len(turns) != 2 || !slices.Equal(in, turns) {
		t.Fatalf("the child's request in turns %v, want the launching turn's, then the provider's %v", in, turns)
	}
	if _, err := r.h.Command(command(t, "r1", event.CmdPermissionReply, event.PermissionReply{
		RequestID: "per_child", Decision: event.ReplyDecisionAllowOnce})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the child's reply", func() bool { return len(f.permissionPaths()) == 1 })
	if got, want := f.permissionPaths()[0], "/api/session/"+child+"/permission/per_child/reply"; got != want {
		t.Errorf("path %q, want %q", got, want)
	}
}

// A message crosses the provider's turn that carries a child's work, the last child ends, and the owner stops the turn
// while it waits for the report run: the message is taken back before the end is built, so the end closes the owner's
// turn interrupted instead of being a marked end the host drops as stray.
func TestSubagentCoverTurnCrossedMessageStopped(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.onPrompt = func(n int, prompt string) {
		if n == 0 {
			f.push(delivered(f, prompt))
			launch(f, "call_sub", child)
			f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
			return
		}
		f.push(jsonFrame("session.inbox.enqueued", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
	}
	c := newCrossRig(t, f)
	c.send("m1", "use a subagent")
	c.waitKind(event.KindTurnEnded, 1)
	waittest.Done(t, "the cover turn's announcement", c.held)
	c.send("m2", "a question meanwhile")
	waitFor(t, "the post", func() bool { return f.promptCount() == 2 })
	close(c.release)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	waitFor(t, "the child's end", func() bool { return len(jobReports(t, c.events(), event.KindTaskEnded)) == 1 })
	c.plainStop("i1")
	evs := c.waitKind(event.KindTurnEnded, 2)
	starts, turns := turnStarts(t, evs)
	ends, endTurns := turnEnds(t, evs)
	if len(starts) != 2 || starts[1].MessageID != "m2" || endTurns[1] != turns[1] ||
		ends[1].Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v in %v, want the message's turn interrupted", ends, endTurns)
	}
	if got := f.cancelledIDs(); !slices.Contains(got, "msg_m2") {
		t.Errorf("cancelled %v, want the message taken back", got)
	}
}

// subagentToolEntry is the record's step whose subagent call launched the child: the call returned at once.
func subagentToolEntry(id, call string) map[string]any {
	return map[string]any{"id": id, "type": "assistant",
		"content": []map[string]any{{"type": "tool", "id": call, "name": "subagent",
			"state": map[string]any{"status": "completed",
				"input":   map[string]any{"agent": "general", "description": "probe", "prompt": "do it"},
				"content": []map[string]any{{"type": "text", "text": "working in the background"}}},
			"time": map[string]any{"created": 1, "ran": 1, "completed": 2}}},
		"tokens": map[string]any{"input": 10, "output": 1, "reasoning": 0, "cache": map[string]any{"read": 0, "write": 0}},
		"cost":   0.01, "time": map[string]any{"created": 1, "completed": 2}}
}

// The stream breaks before any frame of the turn's subagent call: the catch-up finds the call in the record and the
// child in the job list, maps the child to the call, shows its work from its own record under that call in the owner's
// turn, and the child's work goes on in a provider's turn once the owner's turn ended.
func TestSubagentBreakMapsChildFromRecord(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.messageList = []map[string]any{
		idleEntry("msg_pidle", "succeeded"),
		subagentToolEntry("msg_p1", "call_sub"),
		{"id": firstPrompt, "type": "user"},
	}
	// The child's first round: no idle entry before it, and no delivery seen to find it by.
	f.messageBySession = map[string][]map[string]any{child: {
		recordStep("msg_c1", "child at work", 100, 10),
		childPrompt(),
	}}
	f.dropJobOnStop()
	f.onPrompt = func(_ int, prompt string) {
		f.mu.Lock()
		// Listed from here on: the life's start read no child.
		f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe"}}
		f.mu.Unlock()
		f.push(delivered(f, prompt))
		f.closeStreams()
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "use a subagent")
	evs := r.waitKind(event.KindTurnStarted, 2)
	_, turns := turnStarts(t, evs)
	if parent, turn, ok := parentOf(evs, "msg_c1:0"); !ok || parent != "call_sub" || turn != turns[0] {
		t.Errorf("child's text from its record: parent %q turn %q (logged %t), want the call in the owner's turn",
			parent, turn, ok)
	}
	if started := jobReports(t, evs, event.KindTaskStarted); len(started) != 1 || started[0].raw["id"] != child ||
		started[0].ev.ParentTool != "call_sub" {
		t.Errorf("task.started %+v, want the child's under the call", started)
	}
	childText(f, child, "msg_c2", "still at work")
	waitFor(t, "the child's next text", func() bool {
		parent, turn, ok := parentOf(r.events(), "msg_c2:0")
		return ok && parent == "call_sub" && turn == turns[1]
	})
}

// A child no call maps runs beside a mapped one when the stream breaks, and ends in the break: the job list no longer
// holds it, so it leaves the running set, and the mapped child's end ends the provider's turn after the report wait, as
// the last child's end does.
func TestSubagentBreakUnmappedChildEnds(t *testing.T) {
	t.Parallel()
	const child, stray = "ses_child", "ses_stray"
	f := newFake(t)
	r := subagentRigWith(t, opts{serve: f, reportTimeout: 50 * time.Millisecond}, func(f *fakeServe) {
		launch(f, "call_sub", child)
		f.push(jsonFrame("session.created", map[string]any{"sessionID": stray, "parentID": f.sid}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": stray}))
	})
	r.waitKind(event.KindTurnStarted, 2)
	f.mu.Lock()
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe"}}
	f.active = false
	f.mu.Unlock()
	f.closeStreams()
	waitFor(t, "the reconnect", func() bool { return f.connectedCount() >= 2 })
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	if ends, endTurns := turnEnds(t, evs); endTurns[1] != turns[1] || ends[1].Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v in %v, want the provider's turn completed", ends, endTurns)
	}
}

// Two children run under a provider's turn when the stream breaks; one ends in the break, and the report run its end
// started still runs at the reconnect. The catch-up asks the parent although the other child runs, and takes the run up:
// the other child's end does not end the turn under it, the report's step lands in the turn, and its end ends it.
func TestSubagentBreakReportRunWhileChildRuns(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := subagentRigWith(t, opts{serve: f, reportTimeout: 200 * time.Millisecond}, func(f *fakeServe) {
		launch(f, "call_a", "ses_a")
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": "ses_a", "inboxID": "msg_ap"}))
		launch(f, "call_b", "ses_b")
	})
	r.waitKind(event.KindTurnStarted, 2)
	f.mu.Lock()
	f.jobs = []map[string]any{{"kind": "subagent", "id": "ses_b", "sessionID": f.sid, "status": "running"}}
	f.messageBySession = map[string][]map[string]any{"ses_a": {
		idleEntry("msg_aidle", "succeeded"),
		{"id": "msg_ap", "type": "user", "time": map[string]any{"created": 1}},
	}}
	f.messageList = []map[string]any{
		{"id": "msg_ra", "type": "synthetic",
			"metadata": map[string]any{"source": "subagent", "childID": "ses_a", "state": "completed"}},
		idleEntry("msg_lidle", "succeeded"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	f.closeStreams()
	waitFor(t, "the reconnect", func() bool { return f.connectedCount() >= 2 })
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": "ses_b"}))
	// Longer than the report wait: a wait armed by b's end would have ended the turn by now.
	time.Sleep(800 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended, want the provider's turn open under the report run", n)
	}
	pushStep(f, "msg_rep", "a's report", 10, 1)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	if got := textsIn(t, evs, turns[1]); !slices.Contains(got, "msg_rep:0") {
		t.Errorf("texts in the provider's turn %v, want the report", got)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the report run's completed end", te)
	}
}

// The last child ended and the provider's turn waits for the report run when the stream breaks, and it stays down for
// longer than that wait: the wait does not end the turn meanwhile. The reconnect finds the report run running and takes
// it up, and its end ends the turn.
func TestSubagentBreakDuringReportWait(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	r := subagentRigWith(t, opts{serve: f, reportTimeout: 100 * time.Millisecond},
		func(f *fakeServe) { launch(f, "call_sub", child) })
	r.waitKind(event.KindTurnStarted, 2)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	waitFor(t, "the child's end", func() bool { return len(jobReports(t, r.events(), event.KindTaskEnded)) == 1 })
	f.mu.Lock()
	// The stream stays down until the gate opens.
	gate := make(chan struct{})
	f.gate = gate
	f.messageList = []map[string]any{
		{"id": "msg_res", "type": "synthetic",
			"metadata": map[string]any{"source": "subagent", "childID": child, "state": "completed"}},
		idleEntry("msg_lidle", "succeeded"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	f.closeStreams()
	time.Sleep(300 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended, want the provider's turn open while the stream is down", n)
	}
	close(gate)
	waitFor(t, "the reconnect", func() bool { return f.connectedCount() >= 2 })
	pushStep(f, "msg_rep", "the report", 10, 1)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	if got := textsIn(t, evs, turns[1]); !slices.Contains(got, "msg_rep:0") {
		t.Errorf("texts in the provider's turn %v, want the report", got)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the report run's completed end", te)
	}
}

// The owner stops a provider's turn that carries a child's work and the child's stop fails: the owner hears the stop
// did not take, and the grace does not end the turn while the child works on; the child's end ends it interrupted.
func TestSubagentStopChildFailsCoverTurnStays(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.childInterruptStatus = map[string]int{child: http.StatusInternalServerError}
	r := subagentRigWith(t, opts{serve: f, interruptGrace: 100 * time.Millisecond}, func(f *fakeServe) { launch(f, "call_sub", child) })
	r.waitKind(event.KindTurnStarted, 2)
	r.plainStop("i1")
	r.waitNotice("interrupt_failed")
	// Longer than the grace.
	time.Sleep(300 * time.Millisecond)
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended, want the provider's turn open while the child works", n)
	}
	childText(f, child, "msg_c", "still at work")
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	if parent, turn, _ := parentOf(evs, "msg_c:0"); parent != "call_sub" || turn != turns[1] {
		t.Errorf("child's text parent %q turn %q, want the provider's turn", parent, turn)
	}
	if ends, endTurns := turnEnds(t, evs); endTurns[1] != turns[1] || ends[1].Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v in %v, want the provider's turn interrupted", ends, endTurns)
	}
}

// The owner's stop reached a child, and the stream breaks before the child's result item is seen enqueued; the run the
// server starts for that result runs at the reconnect: it is stopped, not announced.
func TestSubagentBreakStoppedChildResultMuted(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.onPrompt = func(n int, prompt string) {
		f.push(delivered(f, prompt))
		if n == 0 {
			launch(f, "call_sub", child)
			return
		}
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "use a subagent")
	waitFor(t, "the child's job row", func() bool { return len(jobReports(t, r.events(), event.KindTaskStarted)) == 1 })
	interrupts := f.interruptCount()
	r.plainStop("i1")
	waitFor(t, "the parent's stop", func() bool { return f.interruptCount() > interrupts })
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	r.waitKind(event.KindTurnEnded, 1)
	f.mu.Lock()
	f.messageList = []map[string]any{
		{"id": "msg_res", "type": "synthetic",
			"metadata": map[string]any{"source": "subagent", "childID": child, "state": "cancelled"}},
		idleEntry("msg_lidle", "interrupted"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	interrupts = f.interruptCount()
	f.closeStreams()
	waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() > interrupts })
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	r.send("m2", "next")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if starts, _ := turnStarts(t, evs); len(starts) != 2 || starts[1].MessageID != "m2" {
		t.Errorf("turn.started %+v, want the two messages' alone", starts)
	}
}

// A subagent that runs when the adapter starts is a child from there: a prompt it raised before this life is read from
// its pending list and refused with no turn open, and one it raises later is refused too, so the child goes on instead
// of waiting for good.
func TestSubagentAtLifeStartPromptsRefused(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	asked := func(id string) map[string]any {
		return map[string]any{"id": id, "sessionID": child, "action": "shell", "resources": []string{"ls"},
			"save": []string{}, "source": map[string]any{"type": "tool", "messageID": "msg_c", "id": "call_c"}}
	}
	f := newFake(t)
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe"}}
	f.pendingBySession = map[string][]map[string]any{child: {asked("per_old")}}
	f.pendingFormsBySession = map[string][]map[string]any{child: {}}
	newRig(t, opts{serve: f})
	waitFor(t, "the pending prompt refused", func() bool { return len(f.permissionPaths()) == 1 })
	f.push(jsonFrame("permission.asked", asked("per_new")))
	waitFor(t, "the new prompt refused", func() bool { return len(f.permissionPaths()) == 2 })
	want := []string{"/api/session/" + child + "/permission/per_old/reply", "/api/session/" + child + "/permission/per_new/reply"}
	if got := f.permissionPaths(); !slices.Equal(got, want) {
		t.Errorf("replies %v, want %v", got, want)
	}
	if decisions, _ := f.permissionReplies(); !slices.Equal(decisions, []string{"reject", "reject"}) {
		t.Errorf("decisions %v, want both refused", decisions)
	}
}

// The host goes away while a child runs with no turn open (one the adapter found at its start): the child is
// interrupted on its own session, since the parent's interrupt would not reach it.
func TestSubagentRunEndsInterruptsChild(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe"}}
	f.dropJobOnStop()
	r := newRig(t, opts{serve: f})
	r.waitJobReports(event.KindTaskStarted, 1)
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
	// A prompt behind the start: its refusal says the start was read.
	f.push(jsonFrame("permission.asked", map[string]any{"id": "per_c", "sessionID": child, "action": "shell",
		"resources": []string{"ls"}, "save": []string{}}))
	waitFor(t, "the refusal", func() bool { return len(f.permissionPaths()) == 1 })
	r.stop()
	if got := f.childInterrupts(); !slices.Equal(got, []string{child}) {
		t.Errorf("children interrupted %v, want the running child", got)
	}
}

// The host goes away while a child runs and no turn is open: after the child's interrupt, the run the server starts for
// the child's result does not exist yet, so the parent is interrupted again. An interrupted: true does not end that:
// only an interrupt that stops nothing once the job list no longer holds the child does.
func TestSubagentRunEndsStopsReportRun(t *testing.T) {
	// Serial: the stop's request order is paced by the bound's tries, a wall-clock bound.
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe"}}
	// The child's job goes with the parent's second interrupt, and its report run is what the third stops.
	f.interruptReplyFor = func(n int) bool { return n == 2 }
	f.onInterrupt = func(n int) {
		if n == 1 {
			f.mu.Lock()
			f.jobs = nil
			f.mu.Unlock()
		}
	}
	r := newRig(t, opts{serve: f, reportStopBound: 5 * time.Second})
	r.waitJobReports(event.KindTaskStarted, 1)
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
	f.push(jsonFrame("permission.asked", map[string]any{"id": "per_c", "sessionID": child, "action": "shell",
		"resources": []string{"ls"}, "save": []string{}}))
	waitFor(t, "the refusal", func() bool { return len(f.permissionPaths()) == 1 })
	n := len(f.requests())
	r.stop()
	want := []string{"interrupt " + child, "jobs", "interrupt", "jobs", "interrupt", "jobs", "interrupt", "interrupt"}
	if got := f.orderSince(n); !slices.Equal(got, want) {
		t.Errorf("requests %v, want the child's stop, then the parent's until one stopped nothing with the child gone",
			got)
	}
}

// A child whose round's delivery was not seen and whose list holds no idle entry before the round (its first round) is
// caught up from its whole list after a break: its step the break hid is shown and counted; ended in the break, its job
// row ends with the record's outcome, not as stopped.
func TestSubagentBreakFirstRoundNoAnchor(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	for _, tc := range []struct {
		name  string
		ended bool
	}{
		{"still running", false},
		{"ended in the break", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.active = false
			f.dropJobOnStop()
			r := subagentRigWith(t, opts{serve: f}, func(f *fakeServe) { launch(f, "call_sub", child) })
			childStep(f, child, "msg_c1", "child at work", 100, 10)
			coverText(t, r, "msg_c1:0")
			record := []map[string]any{
				recordStep("msg_c2", "after the break", 200, 20),
				recordStep("msg_c1", "child at work", 100, 10),
				childPrompt(),
			}
			f.mu.Lock()
			if tc.ended {
				f.messageBySession = map[string][]map[string]any{child: append(
					[]map[string]any{idleEntry("msg_cidle", "succeeded")}, record...)}
			} else {
				f.messageBySession = map[string][]map[string]any{child: record}
				f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running"}}
			}
			f.messageList = []map[string]any{idleEntry("msg_lidle", "succeeded"), {"id": firstPrompt, "type": "user"}}
			f.mu.Unlock()
			f.closeStreams()
			waitFor(t, "the child's step from its record", func() bool { return blockCount(r.events(), "msg_c2:0") == 1 })
			evs := r.events()
			_, turns := turnStarts(t, evs)
			if parent, turn, _ := parentOf(evs, "msg_c2:0"); parent != "call_sub" || turn != turns[1] {
				t.Errorf("text from the record: parent %q turn %q, want the call in the cover turn", parent, turn)
			}
			if !tc.ended {
				return
			}
			evs = r.waitKind(event.KindTurnEnded, 2)
			if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 1 || ended[0].raw["status"] != "completed" {
				t.Errorf("task.ended %+v, want the child's completed", ended)
			}
			te := lastTurnEnded(t, evs)
			if want := (event.Usage{InputTokens: 300, OutputTokens: 30}); te.Usage == nil || *te.Usage != want ||
				te.Outcome != event.TurnOutcomeCompleted {
				t.Errorf("turn.ended %+v, want both child steps counted, completed", te)
			}
		})
	}
}

// The job list cannot be read after a break and the child's record shows no end yet: the child may have ended in the
// break, so its record is read again until it shows the end, and the cover turn ends then.
func TestSubagentBreakJobListFailsRetried(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.active = false
	f.jobsStatus = http.StatusInternalServerError
	f.messageBySession = map[string][]map[string]any{child: {
		recordStep("msg_c1", "child at work", 100, 10),
		childPrompt(),
	}}
	f.messageList = []map[string]any{idleEntry("msg_lidle", "succeeded"), {"id": firstPrompt, "type": "user"}}
	r := breakRig(t, opts{serve: f, reportTimeout: 50 * time.Millisecond})
	f.closeStreams()
	waitFor(t, "the child's record read", func() bool { return f.childMessageCallCount(child) >= 1 })
	f.mu.Lock()
	f.messageBySession = map[string][]map[string]any{child: {
		idleEntry("msg_cidle", "succeeded"),
		recordStep("msg_c1", "child at work", 100, 10),
		childPrompt(),
	}}
	f.mu.Unlock()
	evs := r.waitKind(event.KindTurnEnded, 2)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("cover turn.ended %+v, want completed", te)
	}
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 1 || ended[0].raw["status"] != "completed" {
		t.Errorf("task.ended %+v, want the child's completed", ended)
	}
}

// Two children run under a cover turn when the stream breaks; one ends in the break, and the report run its end started
// runs and ends there too. The other child still runs at the reconnect: the report's rows and steps go into the turn,
// which goes on, and the other child's end ends it after the report wait.
func TestSubagentBreakReportEndedWhileChildRuns(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := subagentRigWith(t, opts{serve: f, reportTimeout: 200 * time.Millisecond}, func(f *fakeServe) {
		launch(f, "call_a", "ses_a")
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": "ses_a", "inboxID": "msg_ap"}))
		launch(f, "call_b", "ses_b")
	})
	r.waitKind(event.KindTurnStarted, 2)
	f.mu.Lock()
	f.active = false
	f.jobs = []map[string]any{{"kind": "subagent", "id": "ses_b", "sessionID": f.sid, "status": "running"}}
	f.messageBySession = map[string][]map[string]any{"ses_a": {
		idleEntry("msg_aidle", "succeeded"),
		{"id": "msg_ap", "type": "user", "time": map[string]any{"created": 1}},
	}}
	f.messageList = []map[string]any{
		idleEntry("msg_ridle", "succeeded"),
		recordStep("msg_rep", "a's report", 10, 1),
		{"id": "msg_ra", "type": "synthetic",
			"metadata": map[string]any{"source": "subagent", "childID": "ses_a", "state": "completed"}},
		idleEntry("msg_lidle", "succeeded"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	f.closeStreams()
	waitFor(t, "the reconnect", func() bool { return f.connectedCount() >= 2 })
	waitFor(t, "the report from the record", func() bool { return blockCount(r.events(), "msg_rep:0") == 1 })
	if n := count(r.events(), event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended, want the cover turn open while b runs", n)
	}
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": "ses_b"}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	if got := textsIn(t, evs, turns[1]); !slices.Equal(got, []string{"msg_rep:0"}) {
		t.Errorf("texts in the cover turn %v, want the report", got)
	}
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 10, OutputTokens: 1}); te.Usage == nil || *te.Usage != want ||
		te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the report's step counted, completed", te)
	}
}

// The background stop cancels this session's own jobs only: a subagent's background shell, listed with the child's
// session, is not cancelled, since its result would wake the child and through it the parent's model.
func TestBackgroundStopLeavesChildJobs(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := providerRig(t, f)
	f.mu.Lock()
	childJob := runningJob(f, "sh_child")
	childJob["sessionID"] = "ses_child"
	f.jobs = []map[string]any{runningJob(f, "sh_own"), childJob}
	f.mu.Unlock()
	n := len(f.requests())
	r.backgroundStop("i1")
	waitFor(t, "the job list", func() bool { return slices.Contains(f.orderSince(n), "jobs") })
	waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) >= 1 })
	// A cancel of the child's job would follow the own job's in the same pass.
	time.Sleep(50 * time.Millisecond)
	if got := f.jobCancelIDs(); !slices.Equal(got, []string{"sh_own"}) {
		t.Errorf("cancelled %v, want the session's own job alone", got)
	}
}

// A mode change reaches a running child too: its session gets the mode's rules, as the parent's does. A change to plan
// sends the child the plan rules and then stops it, and the run its result wakes is stopped like after the owner's stop.
func TestSubagentModeChangeReachesChildren(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRigWith(t, opts{mode: event.PermissionModePlan}, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	r.waitKind(event.KindTurnStarted, 2)
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModeAuto})
	waitFor(t, "the child's rules", func() bool { return len(f.childRuleLists(child)) == 1 })
	if got := f.childRuleLists(child)[0]; !slices.Equal(got, autoRules) {
		t.Errorf("child's rules %+v, want %+v", got, autoRules)
	}
	if got := f.ruleLists(); len(got) != 2 || !slices.Equal(got[1], autoRules) {
		t.Errorf("parent's rules %+v, want the mode's", got)
	}
	n := len(f.requests())
	r.settings("s2", event.SettingsSet{Mode: event.PermissionModePlan})
	waitFor(t, "the child's stop", func() bool { return slices.Equal(f.childInterrupts(), []string{child}) })
	if got := f.childRuleLists(child); len(got) != 2 || !slices.Equal(got[1], childPlanRules) {
		t.Errorf("child's rule lists %+v, want the plan rules last", got)
	}
	var forChild []string
	for _, req := range f.orderSince(n) {
		if strings.HasSuffix(req, " "+child) {
			forChild = append(forChild, req)
		}
	}
	if want := []string{"permissions " + child, "interrupt " + child}; !slices.Equal(forChild, want) {
		t.Errorf("requests for the child %v, want %v", forChild, want)
	}
	childStopped(f, child)
	f.push(childResult(f, child, "msg_res", "cancelled"))
	muteWakeUp(t, f, "msg_res")
}

// The run woken for a cancelled job's result is stopped while a cover turn carries a child that still works: that run's
// end ends the cover turn, and the next one opens at once for the child, not only at the child's next frame.
func TestSubagentCoverTurnAfterMutedRunReopens(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	f.interruptReplyFor = func(int) bool { return true }
	r := subagentRigWith(t, opts{serve: f}, func(f *fakeServe) { subagentStart(f, "call_sub", child, true) })
	r.backgroundStop("i1")
	waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) == 1 })
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
	childText(f, child, "msg_c1", "child at work")
	coverText(t, r, "msg_c1:0")
	interrupts := f.interruptCount()
	f.mu.Lock()
	// The stop of the wake-up stops a run; a later one finds nothing running.
	f.interruptReplyFor = func(n int) bool { return n <= interrupts }
	f.mu.Unlock()
	f.push(jobResult(f, "msg_wake", "sh_1", "cancelled"))
	muteWakeUp(t, f, "msg_wake")
	evs := r.waitKind(event.KindTurnStarted, 3)
	starts, _ := turnStarts(t, evs)
	if starts[2].Origin != event.TurnOriginProvider {
		t.Errorf("turn.started %+v, want the provider's", starts[2])
	}
	if n := count(evs, event.KindTurnEnded); n != 2 {
		t.Errorf("%d turn.ended, want the owner's and the first cover turn's", n)
	}
}

// The child's job row follows its execution: a second call naming a child still reported running starts no second
// row, and a round the child runs without a new call (woken by its own background job) starts the row again, under the
// call of its round, in the turn that carries the round.
func TestSubagentJobRowInStep(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRigWith(t, opts{reportTimeout: 50 * time.Millisecond}, func(f *fakeServe) {
		launch(f, "call_one", child)
		subagentStart(f, "call_two", child, false)
	})
	f := r.f
	r.waitKind(event.KindTurnStarted, 2)
	if started := jobReports(t, r.events(), event.KindTaskStarted); len(started) != 1 {
		t.Errorf("task.started %+v, want one row for the running child", started)
	}
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	r.waitKind(event.KindTurnEnded, 2)
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
	started := r.waitJobReports(event.KindTaskStarted, 2)
	evs := r.waitKind(event.KindTurnStarted, 3)
	_, turns := turnStarts(t, evs)
	if s := started[1]; s.raw["id"] != child || s.ev.ParentTool != "call_two" || s.ev.Turn != turns[2] {
		t.Errorf("second task.started %+v parent %q turn %q, want the child's under call_two in the third turn", s.raw,
			s.ev.ParentTool, s.ev.Turn)
	}
}

// A child the owner stopped ends the calls the stop cut off (error type aborted, or a shell call's tool.execution with
// the interrupt's message) interrupted, as the session's own calls end on a stop; a call that failed otherwise while
// the stop stood failed on its own and stays an error.
func TestSubagentStoppedChildToolsInterrupted(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRig(t, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	for _, call := range []string{"call_a", "call_b", "call_c"} {
		f.push(jsonFrame("session.tool.input.started", map[string]any{"sessionID": child, "id": call, "name": "shell"}))
		f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": child, "id": call,
			"input": map[string]any{"command": "sleep 90"}}))
	}
	childText(f, child, "msg_c", "child at work")
	coverText(t, r, "msg_c:0")
	interrupts := f.interruptCount()
	f.mu.Lock()
	f.interruptReplyFor = func(i int) bool { return i > interrupts }
	f.mu.Unlock()
	r.plainStop("i1")
	waitFor(t, "the child's stop", func() bool { return len(f.childInterrupts()) == 1 })
	f.push(jsonFrame("session.tool.failed", map[string]any{"sessionID": child, "id": "call_a",
		"error": map[string]any{"type": "aborted", "message": "Tool execution aborted"}}))
	f.push(jsonFrame("session.tool.failed", map[string]any{"sessionID": child, "id": "call_b",
		"error": map[string]any{"type": "tool.execution", "message": "killed"}}))
	// The shell call the interrupt killed, as the server sends it.
	f.push(jsonFrame("session.tool.failed", map[string]any{"sessionID": child, "id": "call_c",
		"error": map[string]any{"type": "tool.execution", "message": "[no output; output file: " +
			"/root/.local/share/opencode/shell/sh_01KC.out]\n\nCommand interrupted by the user (shell ID: sh_01KC)."}}))
	childStopped(f, child)
	f.push(childResult(f, child, "msg_res", "cancelled"))
	muteWakeUp(t, f, "msg_res")
	evs := r.waitKind(event.KindTurnEnded, 2)
	got := map[string]event.ToolStatus{}
	for _, e := range evs {
		var tf event.ToolFinished
		if e.Kind == event.KindToolFinished && json.Unmarshal(e.Data, &tf) == nil && e.ParentTool == "call_sub" {
			got[tf.ToolID] = tf.Status
		}
	}
	want := map[string]event.ToolStatus{"call_a": event.ToolStatusInterrupted, "call_b": event.ToolStatusError,
		"call_c": event.ToolStatusInterrupted}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("child's tool ends %v, want %v", got, want)
	}
}

// A mode change reaches a child that is idle too, since a later call may run it again: it gets each mode's rules, the
// plan rules included, and is not stopped, as nothing of it runs.
func TestSubagentModeChangeReachesIdleChild(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRig(t, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	r.waitJobReports(event.KindTaskEnded, 1)
	for i, step := range []struct {
		mode  event.PermissionMode
		rules []opencode.Rule
		// session are the session's own rules where they differ: it alone may propose a plan.
		session []opencode.Rule
	}{
		{event.PermissionModePlan, childPlanRules, planRules},
		// A mode without rules of its own still sends the flow tools' rules, to the session and to the child.
		{event.PermissionModeAuto, autoRules, nil},
	} {
		session := step.session
		if session == nil {
			session = step.rules
		}
		r.settings(fmt.Sprintf("s%d", i), event.SettingsSet{Mode: step.mode})
		waitFor(t, "the child's rules", func() bool { return len(f.childRuleLists(child)) == i+1 })
		if got := f.childRuleLists(child)[i]; !slices.Equal(got, step.rules) {
			t.Errorf("%s: child's rules %+v, want %+v", step.mode, got, step.rules)
		}
		if lists := f.ruleLists(); len(lists) == 0 || !slices.Equal(lists[len(lists)-1], session) {
			t.Errorf("%s: session's rule lists %+v, want %+v last", step.mode, lists, session)
		}
	}
	if got := f.childInterrupts(); len(got) != 0 {
		t.Errorf("children stopped %v, want none: the child was idle", got)
	}
}

// A change to plan reaches a running child no call maps as well: it gets the plan rules and is stopped. A child whose
// stop fails still got the plan rules first, and the owner hears the stop did not take.
func TestSubagentModeChangePlanStopsEveryChild(t *testing.T) {
	t.Parallel()
	const child, stray = "ses_child", "ses_stray"
	f := newFake(t)
	f.childInterruptStatus = map[string]int{child: http.StatusInternalServerError}
	r := subagentRigWith(t, opts{serve: f}, func(f *fakeServe) {
		launch(f, "call_sub", child)
		f.push(jsonFrame("session.created", map[string]any{"sessionID": stray, "parentID": f.sid}))
		f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": stray}))
	})
	r.waitKind(event.KindTurnStarted, 2)
	n := len(f.requests())
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModePlan})
	evs := r.waitNotice("interrupt_failed")
	if got := f.childInterrupts(); !slices.Equal(got, []string{child, stray}) {
		t.Errorf("children stopped %v, want both, the unmapped one too", got)
	}
	for _, id := range []string{child, stray} {
		if got := f.childRuleLists(id); len(got) != 1 || !slices.Equal(got[0], childPlanRules) {
			t.Errorf("%s: rule lists %+v, want the plan rules", id, got)
		}
		var reqs []string
		for _, req := range f.orderSince(n) {
			if strings.HasSuffix(req, " "+id) {
				reqs = append(reqs, req)
			}
		}
		if want := []string{"permissions " + id, "interrupt " + id}; !slices.Equal(reqs, want) {
			t.Errorf("%s: requests %v, want %v", id, reqs, want)
		}
	}
	if nt := findNotice(t, evs, "mode_change_failed"); nt != nil {
		t.Errorf("notice %+v, want the mode change standing", nt)
	}
}

// Two children run under a cover turn and the stream breaks twice while one of them runs on; in the first break the
// other ended and its report run ran and ended. The second catch-up does not take that report again: its step is
// counted once.
func TestSubagentBreakReportTakenOnce(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := subagentRigWith(t, opts{serve: f, reportTimeout: 200 * time.Millisecond}, func(f *fakeServe) {
		launch(f, "call_a", "ses_a")
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": "ses_a", "inboxID": "msg_ap"}))
		launch(f, "call_b", "ses_b")
	})
	r.waitKind(event.KindTurnStarted, 2)
	f.mu.Lock()
	f.active = false
	f.jobs = []map[string]any{{"kind": "subagent", "id": "ses_b", "sessionID": f.sid, "status": "running"}}
	f.messageBySession = map[string][]map[string]any{"ses_a": {
		idleEntry("msg_aidle", "succeeded"),
		{"id": "msg_ap", "type": "user", "time": map[string]any{"created": 1}},
	}}
	f.messageList = []map[string]any{
		idleEntry("msg_ridle", "succeeded"),
		recordStep("msg_rep", "a's report", 10, 1),
		{"id": "msg_ra", "type": "synthetic",
			"metadata": map[string]any{"source": "subagent", "childID": "ses_a", "state": "completed"}},
		idleEntry("msg_lidle", "succeeded"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	f.closeStreams()
	waitFor(t, "the report from the record", func() bool { return blockCount(r.events(), "msg_rep:0") == 1 })
	reads := f.messageCallCount()
	f.closeStreams()
	waitFor(t, "the second catch-up", func() bool { return f.messageCallCount() > reads })
	waitFor(t, "the second reconnect", func() bool { return f.connectedCount() >= 3 })
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": "ses_b"}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 10, OutputTokens: 1}); te.Usage == nil || *te.Usage != want {
		t.Errorf("turn.ended %+v, want the report's step counted once", te)
	}
}

// A turn ends while its execution may still run (its catch-up gave out) and a child works on: the turn that opens for
// the child does not take that execution's tail, whose rows stay out and whose end does not end it; the next run of
// the session, the child's report, goes on in it as usual.
func TestSubagentCoverTurnDropsOldTail(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.messageStatus = http.StatusInternalServerError
	f.onPrompt = func(_ int, prompt string) {
		f.mu.Lock()
		f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running"}}
		f.mu.Unlock()
		f.push(delivered(f, prompt))
		launch(f, "call_sub", child)
		f.closeStreams()
	}
	r := newRig(t, opts{serve: f, resyncTimeout: 500 * time.Millisecond})
	r.send("m1", "use a subagent")
	evs := r.waitKind(event.KindTurnStarted, 2)
	if starts, _ := turnStarts(t, evs); starts[1].Origin != event.TurnOriginProvider {
		t.Fatalf("turn.started %+v, want the provider's", starts[1])
	}
	pushStep(f, "msg_tail", "the old run's tail", 5, 1)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	childText(f, child, "msg_c", "child at work")
	coverText(t, r, "msg_c:0")
	evs = r.events()
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended, want the turn for the child open", n)
	}
	if n := blockCount(evs, "msg_tail:0"); n != 0 {
		t.Errorf("the old run's text logged %d times, want it dropped", n)
	}
	childEnds(f, child, "msg_res")
	reportRun(f, "msg_res", "msg_rep", "the report")
	evs = r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	if got := textsIn(t, evs, turns[1]); !slices.Equal(got, []string{"msg_c:0", "msg_rep:0"}) {
		t.Errorf("texts in the provider's turn %v, want the child's and the report", got)
	}
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 10, OutputTokens: 1}); te.Usage == nil || *te.Usage != want ||
		te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the report's step alone, completed", te)
	}
}

// oldRunCoverRig runs a turn the server started (trigger msg_y) that launches a child and logs msg_old, then ends it
// while its execution runs on (its catch-up gives out), so the turn the child gets opens over that run's tail. A break
// follows while the old run still executes: the record since the last idle entry is that run's, whose trigger is the
// anchor of the turn that ended (stale). Once the reconnect settled (a child frame after it is logged), the cover turn
// is open and the old run may end, which the caller sets up for the next break. o configures the rig; its serve is
// replaced by a fresh fake.
func oldRunCoverRig(t *testing.T, o opts) (*rig, *fakeServe) {
	t.Helper()
	// The bound ends the first catch-up only, which every read refuses; it is far above what a reconnect that can read
	// the record takes, so the later catch-ups finish inside it.
	o.resyncTimeout = time.Second
	const child = "ses_child"
	f := newFake(t)
	o.serve = f
	r := providerRigWith(t, o)
	f.mu.Lock()
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running"}}
	f.messageBySession = map[string][]map[string]any{child: {childPrompt()}}
	f.mu.Unlock()
	startProviderRun(t, r)
	f.push(delivered(f, "msg_y"))
	launch(f, "call_sub", child)
	pushStep(f, "msg_old", "the old run", 5, 1)
	waitFor(t, "the old run's text", func() bool { return blockCount(r.events(), "msg_old:0") == 1 })
	f.mu.Lock()
	f.messageStatus = http.StatusInternalServerError
	f.mu.Unlock()
	f.closeStreams()
	evs := r.waitKind(event.KindTurnStarted, 3)
	if starts, _ := turnStarts(t, evs); starts[2].Origin != event.TurnOriginProvider {
		t.Fatalf("turn.started %+v, want the provider's for the child", starts[2])
	}
	if n := count(evs, event.KindTurnEnded); n != 2 {
		t.Fatalf("%d turn.ended, want the old run's turn ended", n)
	}
	f.mu.Lock()
	f.messageStatus = 0
	f.active = true
	f.messageList = []map[string]any{
		recordStep("msg_old", "the old run", 5, 1),
		recordTrigger("msg_y"),
		idleEntry("msg_lidle", "succeeded"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	breakAndSettle(t, r, "msg_c1")
	return r, f
}

// breakAndSettle breaks the stream and waits until the reconnect is handled: a child text of the message pushed after
// it is logged.
func breakAndSettle(t *testing.T, r *rig, message string) {
	t.Helper()
	f := r.f
	connected := f.connectedCount()
	f.closeStreams()
	waitFor(t, "the reconnect", func() bool { return f.connectedCount() > connected })
	childText(f, "ses_child", message, "child at work")
	waitFor(t, "the child's text after the reconnect", func() bool { return blockCount(r.events(), message+":0") == 1 })
}

// A turn opened for a child over an execution that still runs (its turn ended while it ran) does not take that run on
// a reconnect: the run is still executing then, and ends during the next break while the child works. Its rows are not
// logged again, the turn stays open, and its steps stay out of the turn's sums.
func TestSubagentCoverReconnectSkipsOldRun(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r, f := oldRunCoverRig(t, opts{})
	if n := blockCount(r.events(), "msg_old:0"); n != 1 {
		t.Errorf("the old run's text logged %d times after a reconnect while it runs, want once", n)
	}
	f.mu.Lock()
	f.active = false
	f.messageList = append([]map[string]any{idleEntry("msg_yidle", "succeeded")}, f.messageList...)
	f.mu.Unlock()
	breakAndSettle(t, r, "msg_c2")
	evs := r.events()
	if n := count(evs, event.KindTurnEnded); n != 2 {
		t.Fatalf("%d turn.ended, want the turn for the child open", n)
	}
	if n := blockCount(evs, "msg_old:0"); n != 1 {
		t.Errorf("the old run's text logged %d times, want once", n)
	}
	f.mu.Lock()
	f.jobs = nil
	f.mu.Unlock()
	childEnds(f, child, "msg_res")
	reportRun(f, "msg_res", "msg_rep", "the report")
	evs = r.waitKind(event.KindTurnEnded, 3)
	_, turns := turnStarts(t, evs)
	if got := textsIn(t, evs, turns[2]); !slices.Equal(got, []string{"msg_c1:0", "msg_c2:0", "msg_rep:0"}) {
		t.Errorf("texts in the provider's turn %v, want the child's and the report", got)
	}
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 10, OutputTokens: 1}); te.Usage == nil || *te.Usage != want ||
		te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the report's step alone, completed", te)
	}
}

// As above, but in the second break the child ends and its report run starts and ends too: the report's rows and steps
// are the turn's, the old run's are not, and the turn ends once, at the report's end.
func TestSubagentCoverReconnectReportAfterOldRun(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r, f := oldRunCoverRig(t, opts{})
	f.mu.Lock()
	f.active = false
	f.jobs = nil
	f.messageBySession = map[string][]map[string]any{child: {idleEntry("msg_cidle", "succeeded"), childPrompt()}}
	f.messageList = append([]map[string]any{
		idleEntry("msg_ridle", "succeeded"),
		recordStep("msg_rep", "the report", 10, 1),
		{"id": "msg_res", "type": "synthetic",
			"metadata": map[string]any{"source": "subagent", "childID": child, "state": "completed"}},
		idleEntry("msg_yidle", "succeeded"),
	}, f.messageList...)
	f.mu.Unlock()
	connected := f.connectedCount()
	f.closeStreams()
	waitFor(t, "the reconnect", func() bool { return f.connectedCount() > connected })
	r.waitKind(event.KindTurnEnded, 3)
	// Longer than a turn takes to end from the record: a second end would show by now.
	time.Sleep(200 * time.Millisecond)
	evs := r.events()
	if n := count(evs, event.KindTurnEnded); n != 3 {
		t.Fatalf("%d turn.ended, want the child's turn ended once", n)
	}
	if n := blockCount(evs, "msg_old:0"); n != 1 {
		t.Errorf("the old run's text logged %d times, want once", n)
	}
	_, turns := turnStarts(t, evs)
	if got := textsIn(t, evs, turns[2]); !slices.Equal(got, []string{"msg_c1:0", "msg_rep:0"}) {
		t.Errorf("texts in the provider's turn %v, want the child's and the report", got)
	}
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 10, OutputTokens: 1}); te.Usage == nil || *te.Usage != want ||
		te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the report's step alone, completed", te)
	}
}

// The parent's run seen started under a turn opened for a child ends during a break, and the reconnect finds the parent
// idle while the child works on: its end frame is lost, but nothing of the parent runs any more. When the child then
// ends and no report run follows, the turn ends after the report wait, as it does when the run's end frame was seen.
func TestSubagentCoverReconnectIdleParentReportWait(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r, f := oldRunCoverRig(t, opts{reportTimeout: 50 * time.Millisecond})
	f.mu.Lock()
	f.active = false
	f.messageList = append([]map[string]any{idleEntry("msg_yidle", "succeeded")}, f.messageList...)
	f.mu.Unlock()
	breakAndSettle(t, r, "msg_c2")
	if n := count(r.events(), event.KindTurnEnded); n != 2 {
		t.Fatalf("%d turn.ended, want the turn for the child open", n)
	}
	f.mu.Lock()
	f.jobs = nil
	f.mu.Unlock()
	childEnds(f, child, "msg_res")
	evs := r.waitKind(event.KindTurnEnded, 3)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want completed", te)
	}
}

// A report run that executes at a reconnect of a turn opened for a child over an earlier run's tail is the turn's own:
// its frames after the reconnect are translated though the break took its start frame, and its end ends the turn with
// all its steps.
func TestSubagentCoverReconnectRunningReportLive(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r, f := oldRunCoverRig(t, opts{reportTimeout: 200 * time.Millisecond})
	f.mu.Lock()
	f.jobs = nil
	f.messageBySession = map[string][]map[string]any{child: {idleEntry("msg_cidle", "succeeded"), childPrompt()}}
	f.messageList = append([]map[string]any{
		recordStep("msg_rep1", "the report begins", 10, 1),
		{"id": "msg_res", "type": "synthetic",
			"metadata": map[string]any{"source": "subagent", "childID": child, "state": "completed"}},
		idleEntry("msg_yidle", "succeeded"),
	}, f.messageList...)
	f.mu.Unlock()
	connected := f.connectedCount()
	f.closeStreams()
	waitFor(t, "the report from the record", func() bool {
		return f.connectedCount() > connected && blockCount(r.events(), "msg_rep1:0") == 1
	})
	pushStep(f, "msg_rep2", "the report ends", 20, 2)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	evs := r.waitKind(event.KindTurnEnded, 3)
	_, turns := turnStarts(t, evs)
	if got := textsIn(t, evs, turns[2]); !slices.Equal(got, []string{"msg_c1:0", "msg_rep1:0", "msg_rep2:0"}) {
		t.Errorf("texts in the provider's turn %v, want the child's and the whole report", got)
	}
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 30, OutputTokens: 3}); te.Usage == nil || *te.Usage != want ||
		te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want both report steps, completed", te)
	}
}

// A turn opened for a child over an earlier run's tail ends without an anchor while that run still executes (its
// catch-up gives out too): the earlier run stays the one already shown, so the next turn for the child does not take it
// on a reconnect, and its rows are not logged again.
func TestSubagentCoverEndedUnanchoredKeepsStale(t *testing.T) {
	t.Parallel()
	r, f := oldRunCoverRig(t, opts{})
	f.mu.Lock()
	f.messageStatus = http.StatusInternalServerError
	f.activeStatus = http.StatusInternalServerError
	f.mu.Unlock()
	f.closeStreams()
	evs := r.waitKind(event.KindTurnStarted, 4)
	if n := count(evs, event.KindTurnEnded); n != 3 {
		t.Fatalf("%d turn.ended, want the first turn for the child ended", n)
	}
	f.mu.Lock()
	f.messageStatus, f.activeStatus = 0, 0
	f.mu.Unlock()
	breakAndSettle(t, r, "msg_c2")
	evs = r.events()
	if n := blockCount(evs, "msg_old:0"); n != 1 {
		t.Errorf("the old run's text logged %d times, want once", n)
	}
	if n := count(evs, event.KindTurnEnded); n != 3 {
		t.Errorf("%d turn.ended, want the second turn for the child open", n)
	}
}

// mutedCoverRig opens a turn for a child's work while a cancelled job's result is outstanding, and the run the server
// starts for it is stopped (muteRun); the stream breaks before that run's delivery is seen, so the turn has no anchor.
// The fake then answers as the caller sets it up for the reconnect.
func mutedCoverRig(t *testing.T) (*rig, *fakeServe) {
	t.Helper()
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	f.interruptReplyFor = func(int) bool { return true }
	r := subagentRigWith(t, opts{serve: f}, func(f *fakeServe) { subagentStart(f, "call_sub", child, true) })
	r.backgroundStop("i1")
	waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) == 1 })
	f.mu.Lock()
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running"}}
	f.messageBySession = map[string][]map[string]any{child: {childPrompt()}}
	f.mu.Unlock()
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
	childText(f, child, "msg_c1", "child at work")
	coverText(t, r, "msg_c1:0")
	interrupts := f.interruptCount()
	f.push(jobResult(f, "msg_wake", "sh_1", "cancelled"))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() > interrupts })
	return r, f
}

// The run stopped for a cancelled job's result ends in a break, and at the reconnect a report run executes: that run is
// not the muted one, so its end is translated as the turn's end (here a failure), not taken for the muted run's.
func TestSubagentCoverReconnectRunAfterMutedRun(t *testing.T) {
	t.Parallel()
	r, f := mutedCoverRig(t)
	f.mu.Lock()
	f.messageList = []map[string]any{
		recordStep("msg_rep1", "the report begins", 10, 1),
		recordTrigger("msg_r"),
		idleEntry("msg_widle", "interrupted"),
		{"id": "msg_wake", "type": "synthetic",
			"metadata": map[string]any{"source": "shell", "jobID": "sh_1", "state": "cancelled"}},
		idleEntry("msg_lidle", "succeeded"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	breakAndSettle(t, r, "msg_c2")
	if n := blockCount(r.events(), "msg_rep1:0"); n != 1 {
		t.Fatalf("the report's text from the record logged %d times, want once", n)
	}
	f.push(jsonFrame("session.execution.failed", map[string]any{"sessionID": f.sid,
		"error": map[string]any{"name": "APIError", "message": "boom"}}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeError {
		t.Errorf("turn.ended %+v, want the report run's failure", te)
	}
}

// A cancelled job's result is outstanding when the stream breaks, and its run starts and ends in the break: the
// reconnect finds the session idle, so the item was delivered. A child's report run after it is not stopped as that
// item's wake-up: it runs in the turn and ends it.
func TestSubagentCoverReconnectForgetsMutedItem(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.jobs = []map[string]any{runningJob(f, "sh_1")}
	f.interruptReplyFor = func(int) bool { return true }
	r := subagentRigWith(t, opts{serve: f}, func(f *fakeServe) { subagentStart(f, "call_sub", child, true) })
	r.backgroundStop("i1")
	waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) == 1 })
	f.mu.Lock()
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running"}}
	f.messageBySession = map[string][]map[string]any{child: {childPrompt()}}
	f.mu.Unlock()
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
	childText(f, child, "msg_c1", "child at work")
	coverText(t, r, "msg_c1:0")
	f.push(jobResult(f, "msg_wake", "sh_1", "cancelled"))
	f.mu.Lock()
	f.active = false
	f.messageList = []map[string]any{
		idleEntry("msg_widle", "succeeded"),
		{"id": "msg_wake", "type": "synthetic",
			"metadata": map[string]any{"source": "shell", "jobID": "sh_1", "state": "cancelled"}},
		idleEntry("msg_lidle", "succeeded"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	breakAndSettle(t, r, "msg_c2")
	interrupts := f.interruptCount()
	f.mu.Lock()
	f.jobs = nil
	f.mu.Unlock()
	childEnds(f, child, "msg_res")
	reportRun(f, "msg_res", "msg_rep", "the report")
	evs := r.waitKind(event.KindTurnEnded, 2)
	if n := f.interruptCount(); n != interrupts {
		t.Errorf("%d interrupts after the reconnect, want none", n-interrupts)
	}
	if n := blockCount(evs, "msg_rep:0"); n != 1 {
		t.Errorf("the report's text logged %d times, want once", n)
	}
}

// The run stopped for a cancelled job's result has ended when the reconnect asks, but its end frame comes after the
// reconnect: it is still that run's end, which ends the turn as the stopped run's (completed), not as a stop of the
// owner's.
func TestSubagentCoverReconnectMutedEndAfter(t *testing.T) {
	t.Parallel()
	r, f := mutedCoverRig(t)
	f.mu.Lock()
	f.active = false
	f.messageList = []map[string]any{
		{"id": "msg_wake", "type": "synthetic",
			"metadata": map[string]any{"source": "shell", "jobID": "sh_1", "state": "cancelled"}},
		idleEntry("msg_lidle", "succeeded"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	breakAndSettle(t, r, "msg_c2")
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want the turn for the child completed", te)
	}
}

// A child was woken for a second round during a break: its record shows the first round's end, but the job list still
// holds it, so that end ends the earlier round only. The new round's rows are shown, the child stays running, and the
// turn that carries it does not end.
func TestSubagentBreakChildSecondRound(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	f := newFake(t)
	f.active = false
	f.jobs = []map[string]any{{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running"}}
	f.messageBySession = map[string][]map[string]any{child: {
		recordStep("msg_c2", "second round", 200, 20),
		{"id": "msg_cp2", "type": "synthetic", "time": map[string]any{"created": 4}},
		idleEntry("msg_cidle", "succeeded"),
		recordStep("msg_c1", "child at work", 100, 10),
		childPrompt(),
	}}
	r := breakRig(t, opts{serve: f, reportTimeout: 50 * time.Millisecond})
	f.closeStreams()
	waitFor(t, "the second round from the record", func() bool { return blockCount(r.events(), "msg_c2:0") == 1 })
	// Longer than the report wait: an end taken as the child's would have ended the turn by now.
	time.Sleep(200 * time.Millisecond)
	evs := r.events()
	_, turns := turnStarts(t, evs)
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Fatalf("%d turn.ended, want the turn for the child open", n)
	}
	if parent, turn, _ := parentOf(evs, "msg_c2:0"); parent != "call_sub" || turn != turns[1] {
		t.Errorf("second round's text parent %q turn %q, want the call in the provider's turn", parent, turn)
	}
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 0 {
		t.Errorf("task.ended %+v, want the child's row running", ended)
	}
	childEnds(f, child, "msg_res")
	reportRun(f, "msg_res", "msg_rep", "the report")
	evs = r.waitKind(event.KindTurnEnded, 2)
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 310, OutputTokens: 31}); te.Usage == nil || *te.Usage != want {
		t.Errorf("turn.ended %+v, want both rounds' steps and the report counted once", te)
	}
}

// A child runs with no turn open (the owner's stop of the launching turn did not reach it), and a run woken for a
// cancelled job's result is stopped: once that stop settled, by the run's end or by an answer that nothing ran, the
// child gets its turn at once, not only at its next frame, and its frames go into it.
func TestSubagentMutedRunSettledOpensCoverTurn(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	for _, tc := range []struct {
		name    string
		stopped bool
	}{
		{"the run stopped and ended", true},
		{"nothing ran", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(t)
			f.childInterruptStatus = map[string]int{child: http.StatusInternalServerError}
			// The stop the first send makes before it posts is taken.
			f.interruptReplyFor = func(int) bool { return true }
			f.onPrompt = func(_ int, prompt string) {
				f.push(delivered(f, prompt))
				launch(f, "call_sub", child)
			}
			r := newRig(t, opts{serve: f})
			r.send("m1", "use a subagent")
			waitFor(t, "the child's job row", func() bool {
				return len(jobReports(t, r.events(), event.KindTaskStarted)) == 1
			})
			interrupts := f.interruptCount()
			f.mu.Lock()
			// The owner's stop is taken; the stop of the wake-up answers as the case says.
			f.interruptReplyFor = func(i int) bool { return i <= interrupts || (i == interrupts+1 && tc.stopped) }
			f.mu.Unlock()
			r.plainStop("p1")
			waitFor(t, "the parent's stop", func() bool { return f.interruptCount() == interrupts+1 })
			f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
			r.waitKind(event.KindTurnEnded, 1)
			f.mu.Lock()
			f.jobs = []map[string]any{runningJob(f, "sh_1")}
			f.mu.Unlock()
			r.backgroundStop("i1")
			waitFor(t, "the cancel", func() bool { return len(f.jobCancelIDs()) == 1 })
			f.push(jobResult(f, "msg_wake", "sh_1", "cancelled"))
			f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
			waitFor(t, "the stop of the wake-up", func() bool { return f.interruptCount() == interrupts+2 })
			if tc.stopped {
				f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
			}
			evs := r.waitKind(event.KindTurnStarted, 2)
			if starts, _ := turnStarts(t, evs); starts[1].Origin != event.TurnOriginProvider {
				t.Fatalf("turn.started %+v, want the provider's", starts[1])
			}
			childText(f, child, "msg_c", "child at work")
			coverText(t, r, "msg_c:0")
		})
	}
}

// endCountRig is a rig whose drafts reach the host through the test's own pump, which counts the adapter's turn.ended
// drafts: the host drops one that comes with no turn open, so its log cannot show a turn ended twice.
func endCountRig(t *testing.T, o opts) (*rig, *atomic.Int32) {
	t.Helper()
	r, a := buildRig(t, o)
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	out := make(chan event.EventDraft, 64)
	errc := make(chan error, 1)
	ends := &atomic.Int32{}
	go func() { errc <- a.Run(ctx, out) }()
	go func() {
		for {
			select {
			case d := <-out:
				if d.Kind == event.KindTurnEnded {
					ends.Add(1)
				}
				r.h.Draft(d)
			case err := <-errc:
				r.done <- err
				return
			}
		}
	}()
	t.Cleanup(func() { r.stop() })
	return r, ends
}

// The owner stops a cover turn while its report run runs, and the run's end frame is lost: the grace ends the turn from
// the record, whose subagent call started a child that ended too. That child's end ends the stopped turn on the way;
// the record's own end is then not a second turn.ended.
func TestSubagentRecordChildEndsTurnOnce(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.interruptReplyFor = func(int) bool { return true }
	f.onPrompt = func(_ int, prompt string) {
		f.push(delivered(f, prompt))
		launch(f, "call_a", "ses_a")
		f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	}
	r, ends := endCountRig(t, opts{serve: f, interruptGrace: 100 * time.Millisecond})
	r.send("m1", "use a subagent")
	r.waitKind(event.KindTurnStarted, 2)
	childEnds(f, "ses_a", "msg_res")
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	f.push(delivered(f, "msg_res"))
	pushStep(f, "msg_rep", "the report", 10, 1)
	coverText(t, r, "msg_rep:0")
	f.mu.Lock()
	f.active = false
	f.jobs = []map[string]any{{"kind": "subagent", "id": "ses_b", "sessionID": f.sid, "status": "running"}}
	f.messageBySession = map[string][]map[string]any{"ses_b": {
		idleEntry("msg_bidle", "succeeded"),
		recordStep("msg_b1", "b at work", 5, 1),
		{"id": "msg_bp", "type": "user", "time": map[string]any{"created": 1}},
	}}
	f.messageList = []map[string]any{
		idleEntry("msg_ridle", "interrupted"),
		subagentToolEntry("msg_p2", "call_b"),
		{"id": "msg_res", "type": "synthetic",
			"metadata": map[string]any{"source": "subagent", "childID": "ses_a", "state": "completed"}},
		idleEntry("msg_lidle", "succeeded"),
		{"id": firstPrompt, "type": "user"},
	}
	f.mu.Unlock()
	r.plainStop("i1")
	evs := r.waitKind(event.KindTurnEnded, 2)
	// Long enough for a second end to come.
	time.Sleep(200 * time.Millisecond)
	if n := ends.Load(); n != 2 {
		t.Errorf("%d turn.ended drafts, want the owner's turn's and the cover turn's", n)
	}
	_, turns := turnStarts(t, evs)
	if parent, turn, _ := parentOf(evs, "msg_b1:0"); parent != "call_b" || turn != turns[1] {
		t.Errorf("b's text parent %q turn %q, want the record's call in the cover turn", parent, turn)
	}
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeInterrupted {
		t.Errorf("turn.ended %+v, want interrupted", te)
	}
}

// The server deletes a child session that still runs: the child ends as one whose job is gone (its open call closes,
// its job row ends stopped, the turn that carries it ends after the report wait), and the run forgets it: a later
// frame of that session is dropped, and a mode change sends it no rules.
func TestSubagentDeletedChildForgotten(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRigWith(t, opts{reportTimeout: 50 * time.Millisecond}, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	f.push(jsonFrame("session.tool.input.started", map[string]any{"sessionID": child, "id": "call_c", "name": "shell"}))
	f.push(jsonFrame("session.tool.called", map[string]any{"sessionID": child, "id": "call_c",
		"input": map[string]any{"command": "sleep 90"}}))
	childText(f, child, "msg_c", "child at work")
	coverText(t, r, "msg_c:0")
	f.push(jsonFrame("session.deleted", map[string]any{"sessionID": child}))
	evs := r.waitKind(event.KindTurnEnded, 2)
	_, turns := turnStarts(t, evs)
	if ended := jobReports(t, evs, event.KindTaskEnded); len(ended) != 1 || ended[0].raw["status"] != "stopped" ||
		ended[0].ev.Turn != turns[1] {
		t.Errorf("task.ended %+v, want the child's stopped in the provider's turn", ended)
	}
	var closed bool
	for _, e := range evs {
		var tf event.ToolFinished
		if e.Kind == event.KindToolFinished && json.Unmarshal(e.Data, &tf) == nil && tf.ToolID == "call_c" {
			closed = tf.Status == event.ToolStatusInterrupted && e.ParentTool == "call_sub"
		}
	}
	if !closed {
		t.Error("the child's open call was not closed as interrupted")
	}
	childText(f, child, "msg_late", "after the delete")
	// A prompt of the session's own behind it, refused with no turn open: its refusal says the frame before was read.
	f.push(jsonFrame("permission.asked", map[string]any{"id": "per_p", "sessionID": f.sid, "action": "shell",
		"resources": []string{"ls"}, "save": []string{}}))
	waitFor(t, "the refusal", func() bool { return len(f.permissionPaths()) == 1 })
	r.settings("s1", event.SettingsSet{Mode: event.PermissionModePlan})
	waitFor(t, "the parent's rules", func() bool { return len(f.ruleLists()) == 2 })
	if got := f.childRuleLists(child); len(got) != 0 {
		t.Errorf("child's rule lists %+v, want none for a deleted session", got)
	}
	if _, _, ok := parentOf(r.events(), "msg_late:0"); ok {
		t.Error("a frame of the deleted session was logged, want it dropped")
	}
}

const (
	userShellFixture = "../../../contract/fixtures/opencode/user-shell.sse"
	userShellSID     = "ses_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a62"
	// userShellRun is the runId the fixture's first start frame id was derived from (the call's id, msg_<runId>).
	userShellRun    = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c70"
	userShellExited = "sh_240a8f134002MxUQzLrkJtgQxc"
	userShellKilled = "sh_240ab5014001m3TOh6IH4QTidG"
	// userShellKilledStart is the killed command's start frame id, which a test rewrites to its call's.
	userShellKilledStart = "evt_240ab5018002njNlr7oA70XfYu"
)

// userShellFrames are the fixture's two commands under this rig's session: the one that exits 3 and the killed one,
// each with its result item.
func userShellFrames(t *testing.T) (exited, killed []fixtureFrame) {
	t.Helper()
	for _, fr := range readFrames(t, userShellFixture) {
		if fr.typ == "server.connected" {
			continue
		}
		fr.raw = strings.ReplaceAll(fr.raw, userShellSID, "ses_"+sid)
		if strings.Contains(fr.raw, userShellExited) {
			exited = append(exited, fr)
		} else {
			killed = append(killed, fr)
		}
	}
	return exited, killed
}

func (r *rig) shellRun(run, text string) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, run, event.CmdShellRun, event.ShellRun{RunID: run, Command: text})); err != nil {
		r.t.Fatal(err)
	}
}

// userRows are the logged tool rows, each checked to belong to no turn and to carry the shell.run's id.
func userRows(t *testing.T, evs []event.Event, run string) (starts []event.ToolStarted, ends []event.ToolFinished) {
	t.Helper()
	for _, e := range evs {
		switch e.Kind {
		case event.KindToolStarted:
			var d event.ToolStarted
			_ = json.Unmarshal(e.Data, &d)
			starts = append(starts, d)
		case event.KindToolFinished:
			var d event.ToolFinished
			_ = json.Unmarshal(e.Data, &d)
			ends = append(ends, d)
		default:
			continue
		}
		if e.Turn != "" || e.Cmd != run {
			t.Errorf("%s in turn %q with cmd %q, want no turn and cmd %q", e.Kind, e.Turn, e.Cmd, run)
		}
	}
	return starts, ends
}

// A command the owner runs goes to the server's shell call under an id derived from its runId, and its frames become
// a row of the user's that belongs to no turn: the command's result reaches the model with the next prompt (the
// server's item), so nothing runs and no turn is announced. The session's first post still stops an earlier life's
// execution first, though the shell created the session.
func TestUserShellRun(t *testing.T) {
	t.Parallel()
	exited, _ := userShellFrames(t)
	f := newFake(t)
	f.onShell = func(string, string) {
		for _, fr := range exited {
			f.push(fr.raw)
		}
	}
	r := newRig(t, opts{serve: f})
	const text = "echo hello-out; echo hello-err >&2; exit 3"
	r.shellRun(userShellRun, text)
	evs := r.waitKind(event.KindToolFinished, 1)
	posts, kills := f.shellCalls()
	if len(posts) != 1 || posts[0].id != "msg_"+userShellRun || posts[0].text != text || len(kills) != 0 {
		t.Errorf("shell calls %+v kills %v", posts, kills)
	}
	starts, ends := userRows(t, evs, userShellRun)
	if len(starts) != 1 || starts[0].ToolID != userShellExited || starts[0].Origin != event.ToolOriginUser ||
		starts[0].Kind != event.ToolKindBash || starts[0].Command != text {
		t.Errorf("tool.started %+v", starts)
	}
	if len(ends) != 1 || ends[0].ToolID != userShellExited || ends[0].Status != event.ToolStatusError ||
		ends[0].Result == nil || ends[0].Result.ExitCode != 3 || ends[0].Output != "hello-out\nhello-err\n" {
		t.Errorf("tool.finished %+v", ends)
	}
	if n := count(evs, event.KindTurnStarted); n != 0 {
		t.Errorf("%d turn.started, want none", n)
	}
	if n := count(evs, event.KindProviderPassthrough); n != 0 {
		t.Errorf("%d provider.passthrough, want none: the shell frames and the result item are mapped", n)
	}
	n := len(f.requests())
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if got := f.orderSince(n); !slices.Equal(got, []string{"interrupt", "prompt"}) {
		t.Errorf("requests %v, want the first post after a stop", got)
	}
	evs = r.events()
	if starts, _ := turnStarts(t, evs); len(starts) != 1 || starts[0].MessageID != "m1" {
		t.Errorf("turn.started %+v, want the message's alone", starts)
	}
	// The shell emitted no session.started of its own: the post's goes out inside the turn, where the host logs it.
	var proof []event.Event
	for _, e := range evs {
		var nt event.Notice
		if e.Kind == event.KindNotice && json.Unmarshal(e.Data, &nt) == nil && nt.Code == host.NoticeProviderSession {
			proof = append(proof, e)
		}
	}
	if len(proof) != 1 || proof[0].Turn == "" {
		t.Errorf("provider_session notices %+v, want one inside the turn", proof)
	}
}

// pushStart pushes the killed command's start frame under the id the server derives from the call's id.
func pushStart(f *fakeServe, killed []fixtureFrame, id string) {
	for _, fr := range killed {
		if fr.typ == "session.shell.started" {
			f.push(strings.ReplaceAll(fr.raw, userShellKilledStart, "evt_"+strings.TrimPrefix(id, "msg_")))
		}
	}
}

// pushKilledEnd pushes what the server sends once the killed command was killed, and lets its call return.
func pushKilledEnd(f *fakeServe, killed []fixtureFrame) {
	for _, fr := range killed {
		if fr.typ != "session.shell.started" && fr.typ != "shell.created" {
			f.push(fr.raw)
		}
	}
	close(f.shellHold)
}

// A stop of the owner's commands alone kills them and nothing else: the open turn goes on, uninterrupted.
func TestUserShellInterruptShellsOnly(t *testing.T) {
	t.Parallel()
	_, killed := userShellFrames(t)
	const run = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c72"
	f := newFake(t)
	r := providerRig(t, f)
	turn := startProviderRun(t, r)
	f.mu.Lock()
	f.shellHold = make(chan struct{})
	f.onShell = func(id, _ string) { pushStart(f, killed, id) }
	f.onShellKill = func(string) { pushKilledEnd(f, killed) }
	f.mu.Unlock()
	r.shellRun(run, "sleep 20; echo done")
	r.waitKind(event.KindToolStarted, 1)
	interrupts := f.interruptCount()
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindToolFinished, 1)
	if _, kills := f.shellCalls(); !slices.Equal(kills, []string{userShellKilled}) {
		t.Errorf("kills %v", kills)
	}
	if _, ends := userRows(t, evs, run); len(ends) != 1 || ends[0].Status != event.ToolStatusInterrupted {
		t.Errorf("tool.finished %+v", ends)
	}
	if n := f.interruptCount(); n != interrupts {
		t.Errorf("%d session interrupts, want %d: the turn goes on", n, interrupts)
	}
	if n := count(evs, event.KindTurnEnded); n != 1 {
		t.Errorf("%d turn.ended, want the first turn's alone: provider turn %s goes on", n, turn)
	}
}

// A host that goes away before a command's start frame came waits for it and kills the command once its id is known.
func TestUserShellStartAwaitedOnStop(t *testing.T) {
	_, killed := userShellFrames(t)
	f := newFake(t)
	f.shellHold = make(chan struct{})
	f.onShell = func(id, _ string) {
		go func() {
			time.Sleep(200 * time.Millisecond)
			pushStart(f, killed, id)
		}()
	}
	r := newRig(t, opts{serve: f})
	r.shellRun(userShellRun, "sleep 20; echo done")
	waitFor(t, "the shell call", func() bool { posts, _ := f.shellCalls(); return len(posts) == 1 })
	r.stop()
	if _, kills := f.shellCalls(); !slices.Equal(kills, []string{userShellKilled}) {
		t.Errorf("kills %v", kills)
	}
}

// The wait for a start frame that never comes is bounded.
func TestUserShellStartWaitBounded(t *testing.T) {
	f := newFake(t)
	f.shellHold = make(chan struct{})
	// Above the package's own bound: a stop that takes that one instead of the rig's ends too early, which no load
	// hides or fakes. One that takes the grace takes a minute.
	const shellStopWait = opencode.ShellStopWait + time.Second
	r := newRig(t, opts{serve: f, shellStopWait: shellStopWait, shellKillGrace: time.Minute})
	r.shellRun(userShellRun, "sleep 20; echo done")
	waitFor(t, "the shell call", func() bool { posts, _ := f.shellCalls(); return len(posts) == 1 })
	if took := r.stop(); took < shellStopWait || took > 20*time.Second {
		t.Errorf("stop took %s, want the stop wait of %s", took, shellStopWait)
	}
	if _, kills := f.shellCalls(); len(kills) != 0 {
		t.Errorf("kills %v, want none: no id came", kills)
	}
}

// An end frame of a command this life never saw start (an earlier life's) adds no row: that life may have written its
// start, which the host's resume closed.
func TestUserShellEndWithoutStartDropped(t *testing.T) {
	t.Parallel()
	exited, killed := userShellFrames(t)
	f := newFake(t)
	f.onShell = func(string, string) {
		for _, fr := range exited {
			f.push(fr.raw)
		}
	}
	r := newRig(t, opts{serve: f})
	waitFor(t, "the stream", func() bool { return f.connectedCount() > 0 })
	for _, fr := range killed {
		if fr.typ == "session.shell.ended" {
			f.push(fr.raw)
		}
	}
	// The stream keeps its order: once the command's row is logged, the earlier end was handled.
	r.shellRun(userShellRun, "echo hello-out; echo hello-err >&2; exit 3")
	evs := r.waitKind(event.KindToolFinished, 1)
	starts, ends := userRows(t, evs, userShellRun)
	if len(starts) != 1 || starts[0].ToolID != userShellExited || len(ends) != 1 || ends[0].ToolID != userShellExited {
		t.Errorf("rows %+v %+v, want the command's alone", starts, ends)
	}
}

// A command whose start frame a stream break took still gets its whole row from its end frame, matched by command to
// the shell.run that waits.
func TestUserShellStartLostRecovered(t *testing.T) {
	t.Parallel()
	exited, _ := userShellFrames(t)
	f := newFake(t)
	f.onShell = func(string, string) {
		for _, fr := range exited {
			if fr.typ != "session.shell.started" {
				f.push(fr.raw)
			}
		}
	}
	r := newRig(t, opts{serve: f})
	const text = "echo hello-out; echo hello-err >&2; exit 3"
	r.shellRun(userShellRun, text)
	evs := r.waitKind(event.KindToolFinished, 1)
	starts, ends := userRows(t, evs, userShellRun)
	if len(starts) != 1 || starts[0].ToolID != userShellExited || starts[0].Command != text ||
		starts[0].Origin != event.ToolOriginUser {
		t.Errorf("tool.started %+v", starts)
	}
	if len(ends) != 1 || ends[0].ToolID != userShellExited || ends[0].Result == nil || ends[0].Result.ExitCode != 3 {
		t.Errorf("tool.finished %+v", ends)
	}
}

// A turn's stop leaves the owner's command running (the host also stops a turn to make way for a message); the stop of
// the shells kills it, and the kill's end frame ends its row as interrupted.
func TestUserShellInterruptKills(t *testing.T) {
	t.Parallel()
	_, killed := userShellFrames(t)
	const run = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c71"
	f := newFake(t)
	r := providerRig(t, f)
	startProviderRun(t, r)
	f.mu.Lock()
	f.shellHold = make(chan struct{})
	f.onShell = func(id, _ string) { pushStart(f, killed, id) }
	f.onShellKill = func(string) { pushKilledEnd(f, killed) }
	f.mu.Unlock()
	r.shellRun(run, "sleep 20; echo done")
	r.waitKind(event.KindToolStarted, 1)
	interrupts := f.interruptCount()
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		t.Fatal(err)
	}
	// The turn's stop reached the adapter once it interrupted the session.
	waitFor(t, "the turn's stop", func() bool { return f.interruptCount() > interrupts })
	if _, kills := f.shellCalls(); len(kills) != 0 {
		t.Errorf("kills %v after the turn's stop, want none", kills)
	}
	if _, err := r.h.Command(command(t, "i2", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	evs := r.waitKind(event.KindToolFinished, 1)
	if _, kills := f.shellCalls(); !slices.Equal(kills, []string{userShellKilled}) {
		t.Errorf("kills %v", kills)
	}
	_, ends := userRows(t, evs, run)
	if len(ends) != 1 || ends[0].Status != event.ToolStatusInterrupted ||
		ends[0].Output != "Shell command output is no longer available." {
		t.Errorf("tool.finished %+v", ends)
	}
}

// A shell call the server refuses ends the row it never started as an error, so it does not spin.
func TestUserShellCallFails(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.shellStatus = http.StatusInternalServerError
	r := newRig(t, opts{serve: f})
	r.shellRun(userShellRun, "ls")
	evs := r.waitKind(event.KindToolFinished, 1)
	starts, ends := userRows(t, evs, userShellRun)
	if len(starts) != 1 || starts[0].ToolID != "shell-"+userShellRun || starts[0].Origin != event.ToolOriginUser ||
		starts[0].Command != "ls" {
		t.Errorf("tool.started %+v", starts)
	}
	if len(ends) != 1 || ends[0].ToolID != "shell-"+userShellRun || ends[0].Status != event.ToolStatusError ||
		!strings.Contains(ends[0].Output, "no shell") {
		t.Errorf("tool.finished %+v", ends)
	}
}

// A host that goes away kills the owner's command that runs: nobody would see its end.
func TestUserShellKilledOnStop(t *testing.T) {
	_, killed := userShellFrames(t)
	f := newFake(t)
	f.shellHold = make(chan struct{})
	f.onShell = func(id, _ string) {
		for _, fr := range killed {
			if fr.typ == "session.shell.started" {
				f.push(strings.ReplaceAll(fr.raw, userShellKilledStart, "evt_"+strings.TrimPrefix(id, "msg_")))
			}
		}
	}
	r := newRig(t, opts{serve: f})
	r.shellRun(userShellRun, "sleep 20; echo done")
	r.waitKind(event.KindToolStarted, 1)
	r.stop()
	if _, kills := f.shellCalls(); !slices.Equal(kills, []string{userShellKilled}) {
		t.Errorf("kills %v", kills)
	}
}

// A host that stops while the event stream's connect hangs does not wait for the connect's bound.
func TestStopDuringHangingConnect(t *testing.T) {
	f := newFake(t)
	f.eventHold = make(chan struct{})
	r := newRig(t, opts{serve: f})
	waitFor(t, "the connect", func() bool { return f.eventCount() > 0 })
	// The connect's bound is the client's default call timeout (30 s): a stop that waits it out takes that long,
	// a prompt one far less even under load.
	if took := r.stop(); took > opencode.CallTimeout-5*time.Second {
		t.Errorf("stop took %s, want it prompt", took)
	}
}

// groupSignal is one signal the adapter sent a command's process group.
type groupSignal struct {
	pgid int
	sig  syscall.Signal
}

// signals records the adapter's process group signals; TestMain installs it, so no test signals a real process (the
// fixtures' pids are real numbers). A probe (signal 0) is not recorded: it finds a group alive only while a test
// marks it so (setAlive), else gone (ESRCH). A signal to a group a test marked gone returns ESRCH too.
var signals struct {
	mu     sync.Mutex
	sent   []groupSignal
	alive  map[int]bool
	probes int
}

func TestMain(m *testing.M) {
	opencode.KillGroup = func(pgid int, sig syscall.Signal) error {
		signals.mu.Lock()
		defer signals.mu.Unlock()
		if sig == 0 {
			signals.probes++
			if signals.alive[pgid] {
				return nil
			}
			return syscall.ESRCH
		}
		signals.sent = append(signals.sent, groupSignal{pgid, sig})
		if alive, marked := signals.alive[pgid]; marked && !alive {
			return syscall.ESRCH
		}
		return nil
	}
	os.Exit(m.Run())
}

// setAlive marks a process group alive or gone for the adapter's probes.
func setAlive(t *testing.T, pgid int, alive bool) {
	t.Helper()
	signals.mu.Lock()
	defer signals.mu.Unlock()
	if signals.alive == nil {
		signals.alive = map[int]bool{}
	}
	signals.alive[pgid] = alive
	t.Cleanup(func() {
		signals.mu.Lock()
		delete(signals.alive, pgid)
		signals.mu.Unlock()
	})
}

// probeCount is how many probes the adapter made.
func probeCount() int {
	signals.mu.Lock()
	defer signals.mu.Unlock()
	return signals.probes
}

// sentSignals is what the adapter signalled since the test began (resetSignals).
func sentSignals() []groupSignal {
	signals.mu.Lock()
	defer signals.mu.Unlock()
	return slices.Clone(signals.sent)
}

func resetSignals(t *testing.T) {
	t.Helper()
	signals.mu.Lock()
	signals.sent = nil
	signals.mu.Unlock()
}

// killedEnd is the killed command's end frame as a command a SIGTERM ended reports it on Linux: exited, code 143.
func killedEnd(killed []fixtureFrame) string {
	for _, fr := range killed {
		if fr.typ == "session.shell.ended" {
			raw := strings.Replace(fr.raw, `"status":"killed"`, `"status":"exited"`, 1)
			return strings.Replace(raw, `"pid":74382},"output"`, `"pid":74382,"exit":143},"output"`, 1)
		}
	}
	return ""
}

// shellKillRig runs the killed command and stops it with the shells' stop; onKill is what the fake does after it
// answered the remove with 204.
func shellKillRig(t *testing.T, o opts, onKill func(f *fakeServe)) (*rig, *fakeServe) {
	t.Helper()
	_, killed := userShellFrames(t)
	f := newFake(t)
	f.shellHold = make(chan struct{})
	f.onShell = func(id, _ string) { pushStart(f, killed, id) }
	f.onShellKill = func(string) { onKill(f) }
	resetSignals(t)
	o.serve = f
	r := newRig(t, o)
	r.shellRun(userShellRun, "sleep 20; echo done")
	r.waitKind(event.KindToolStarted, 1)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	return r, f
}

// On Linux the server's remove answers 204 and leaves the command running in its pty daemon: the adapter sends its
// process group SIGTERM, then SIGKILL once the grace is over with no end frame. The end that follows is the stop's:
// the row is interrupted, with the code the command reported.
func TestUserShellKillSignalsGroup(t *testing.T) {
	_, killed := userShellFrames(t)
	r, f := shellKillRig(t, opts{shellKillGrace: 100 * time.Millisecond}, func(*fakeServe) {})
	waitFor(t, "SIGKILL", func() bool { return len(sentSignals()) == 2 })
	want := []groupSignal{{74382, syscall.SIGTERM}, {74382, syscall.SIGKILL}}
	if got := sentSignals(); !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
	if _, kills := f.shellCalls(); !slices.Equal(kills, []string{userShellKilled}) {
		t.Errorf("kills %v, want the server's remove first", kills)
	}
	f.push(killedEnd(killed))
	close(f.shellHold)
	_, ends := userRows(t, r.waitKind(event.KindToolFinished, 1), userShellRun)
	if len(ends) != 1 || ends[0].Status != event.ToolStatusInterrupted || ends[0].Result == nil ||
		ends[0].Result.ExitCode != 143 {
		t.Errorf("tool.finished %+v, want interrupted with code 143", ends)
	}
}

// A command whose end frame comes within the grace gets no SIGKILL: after its end its pid may be another process's.
func TestUserShellEndBeforeGraceNoKill(t *testing.T) {
	_, killed := userShellFrames(t)
	r, _ := shellKillRig(t, opts{shellKillGrace: 500 * time.Millisecond}, func(f *fakeServe) {
		f.push(killedEnd(killed))
		close(f.shellHold)
	})
	r.waitKind(event.KindToolFinished, 1)
	time.Sleep(time.Second) // past the grace
	if got, want := sentSignals(), []groupSignal{{74382, syscall.SIGTERM}}; !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
}

// A stop that comes before the command leads its process group finds none (ESRCH); the grace's SIGKILL goes out all
// the same.
func TestUserShellKillBeforeGroupExists(t *testing.T) {
	setAlive(t, 74382, false)
	r, _ := shellKillRig(t, opts{shellKillGrace: 100 * time.Millisecond}, func(*fakeServe) {})
	waitFor(t, "SIGKILL", func() bool { return len(sentSignals()) == 2 })
	want := []groupSignal{{74382, syscall.SIGTERM}, {74382, syscall.SIGKILL}}
	if got := sentSignals(); !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
	// That SIGKILL found no group either: nothing to warn of.
	waitFor(t, "the debug line", func() bool { return strings.Contains(r.journal.String(), "process group already gone") })
	if strings.Contains(r.journal.String(), "did not end on SIGTERM") {
		t.Error("warned of a group that was gone")
	}
}

// A stopped command that ends on SIGTERM while processes it started live on in its group: they get SIGKILL at its end
// frame, not after a grace, and the row ends as any stopped one.
func TestUserShellKillLeftovers(t *testing.T) {
	setAlive(t, 74382, true)
	_, killed := userShellFrames(t)
	r, _ := shellKillRig(t, opts{shellKillGrace: time.Hour}, func(f *fakeServe) {
		f.push(killedEnd(killed))
		close(f.shellHold)
	})
	_, ends := userRows(t, r.waitKind(event.KindToolFinished, 1), userShellRun)
	if len(ends) != 1 || ends[0].Status != event.ToolStatusInterrupted || ends[0].Detached {
		t.Errorf("tool.finished %+v, want one interrupted", ends)
	}
	want := []groupSignal{{74382, syscall.SIGTERM}, {74382, syscall.SIGKILL}}
	if got := sentSignals(); !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
}

// A command that times out after a stream break ends its row at once, but is followed until its end frame or the end
// of its grace: without the end frame it gets its SIGKILL. Either way it is forgotten then: a stop waits for nothing
// and signals nothing.
func TestUserShellTimedOutUnseen(t *testing.T) {
	for _, c := range []struct {
		name  string
		grace time.Duration
		ends  bool
	}{{"no end frame", 100 * time.Millisecond, false}, {"end frame", time.Hour, true}} {
		t.Run(c.name, func(t *testing.T) {
			_, killed := userShellFrames(t)
			f := newFake(t)
			f.shellHold = make(chan struct{})
			f.onShell = func(id, _ string) { pushStart(f, killed, id) }
			resetSignals(t)
			r := newRig(t, opts{serve: f, shellKillGrace: c.grace, shellTimeout: time.Second})
			r.shellRun(userShellRun, "sleep 20; echo done")
			r.waitKind(event.KindToolStarted, 1)
			n := f.connectedCount()
			f.closeStreams()
			waitFor(t, "the stream again", func() bool { return f.connectedCount() > n })
			_, ends := userRows(t, r.waitKind(event.KindToolFinished, 1), userShellRun)
			if len(ends) != 1 || ends[0].Status != event.ToolStatusError {
				t.Errorf("tool.finished %+v, want one error", ends)
			}
			want := []groupSignal{{74382, syscall.SIGTERM}}
			if c.ends {
				f.push(killedEnd(killed))
			} else {
				want = append(want, groupSignal{74382, syscall.SIGKILL})
				waitFor(t, "SIGKILL", func() bool { return len(sentSignals()) == 2 })
			}
			if took := r.stop(); took > opencode.ShellStopWait/2 {
				t.Errorf("stop took %s", took)
			}
			if got := sentSignals(); !slices.Equal(got, want) {
				t.Errorf("signals %v, want %v", got, want)
			}
			if got := count(r.events(), event.KindToolFinished); got != 1 {
				t.Errorf("%d tool.finished, want 1", got)
			}
		})
	}
}

// A host that goes away sends the commands it stops SIGTERM and, before Run returns, SIGKILL to those whose end did
// not come: no grace timer outlives it.
func TestUserShellSignalledOnStop(t *testing.T) {
	_, killed := userShellFrames(t)
	f := newFake(t)
	f.shellHold = make(chan struct{})
	f.onShell = func(id, _ string) { pushStart(f, killed, id) }
	resetSignals(t)
	// The grace is far above the stop wait: a stop that waits it out takes a minute.
	r := newRig(t, opts{serve: f, shellKillGrace: time.Minute})
	r.shellRun(userShellRun, "sleep 20; echo done")
	r.waitKind(event.KindToolStarted, 1)
	if took := r.stop(); took > 20*time.Second {
		t.Errorf("stop took %s", took)
	}
	want := []groupSignal{{74382, syscall.SIGTERM}, {74382, syscall.SIGKILL}}
	if got := sentSignals(); !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
}

// exitedPID is the pid the exiting command's start frame names: the leader of its process group.
const exitedPID = 53812

// exitedFor is the exiting command's frames as run's, under a shell id and pid of their own.
func exitedFor(t *testing.T, run, shellID string, pid int) []string {
	t.Helper()
	exited, _ := userShellFrames(t)
	var raws []string
	for _, fr := range exited {
		raw := strings.ReplaceAll(fr.raw, userShellRun, run)
		raw = strings.ReplaceAll(raw, userShellExited, shellID)
		raws = append(raws, strings.ReplaceAll(raw, fmt.Sprintf(`"pid":%d`, exitedPID), fmt.Sprintf(`"pid":%d`, pid)))
	}
	return raws
}

// detachedRig runs the exiting command once per run, each under its shell id and pid, with every group alive at its
// end: each row ends detached. The groups are probed every o.shellProbe, 20 ms when zero.
func detachedRig(t *testing.T, o opts, runs, shellIDs []string, pids []int) (*rig, *fakeServe) {
	t.Helper()
	if o.shellProbe == 0 {
		o.shellProbe = 20 * time.Millisecond
	}
	frames := map[string][]string{}
	for i, run := range runs {
		frames["msg_"+run] = exitedFor(t, run, shellIDs[i], pids[i])
		setAlive(t, pids[i], true)
	}
	f := newFake(t)
	f.onShell = func(id, _ string) {
		for _, raw := range frames[id] {
			f.push(raw)
		}
	}
	resetSignals(t)
	o.serve = f
	r := newRig(t, o)
	for i, run := range runs {
		r.shellRun(run, "echo hello-out; echo hello-err >&2; exit 3")
		r.waitKind(event.KindToolFinished, i+1)
	}
	return r, f
}

// finishes are the logged tool.finished of the command run's row.
func finishes(t *testing.T, evs []event.Event, run string) []event.ToolFinished {
	t.Helper()
	var ends []event.ToolFinished
	for _, e := range evs {
		if e.Kind != event.KindToolFinished || e.Cmd != run {
			continue
		}
		var d event.ToolFinished
		_ = json.Unmarshal(e.Data, &d)
		ends = append(ends, d)
	}
	return ends
}

// sameEnd reports whether the final end repeats the first one's output and result.
func sameEnd(first, final event.ToolFinished) bool {
	return first.ToolID == final.ToolID && first.Output == final.Output && first.Result != nil &&
		final.Result != nil && first.Result.ExitCode == final.Result.ExitCode
}

// A command that exits while processes it started still run in its group ends its row detached; once a probe finds
// the group empty, the final end repeats the first without detached. Nothing is signalled.
func TestUserShellDetached(t *testing.T) {
	r, f := detachedRig(t, opts{}, []string{userShellRun}, []string{userShellExited}, []int{exitedPID})
	ends := finishes(t, r.events(), userShellRun)
	if len(ends) != 1 || !ends[0].Detached || ends[0].Status != event.ToolStatusError || ends[0].Result == nil ||
		ends[0].Result.ExitCode != 3 || ends[0].Output != "hello-out\nhello-err\n" {
		t.Fatalf("tool.finished %+v, want one detached error with code 3", ends)
	}
	n := probeCount()
	waitFor(t, "a probe", func() bool { return probeCount() > n+1 })
	if got := finishes(t, r.events(), userShellRun); len(got) != 1 {
		t.Fatalf("tool.finished %+v while the group lives", got)
	}
	setAlive(t, exitedPID, false)
	ends = finishes(t, r.waitKind(event.KindToolFinished, 2), userShellRun)
	if len(ends) != 2 || ends[1].Detached || ends[1].Status != event.ToolStatusError || !sameEnd(ends[0], ends[1]) {
		t.Errorf("tool.finished %+v, want the first again without detached", ends)
	}
	n = probeCount()
	time.Sleep(100 * time.Millisecond)
	if probeCount() != n {
		t.Error("the group is probed after it was found empty")
	}
	if got := sentSignals(); len(got) != 0 {
		t.Errorf("signals %v, want none", got)
	}
	if _, kills := f.shellCalls(); len(kills) != 0 {
		t.Errorf("kills %v, want none", kills)
	}
}

// A command whose group is empty at its end is no detached one: a single end, as before.
func TestUserShellNotDetached(t *testing.T) {
	t.Parallel()
	exited, _ := userShellFrames(t)
	f := newFake(t)
	f.onShell = func(string, string) {
		for _, fr := range exited {
			f.push(fr.raw)
		}
	}
	r := newRig(t, opts{serve: f})
	r.shellRun(userShellRun, "echo hello-out; echo hello-err >&2; exit 3")
	r.waitKind(event.KindToolFinished, 1)
	time.Sleep(100 * time.Millisecond)
	if ends := finishes(t, r.events(), userShellRun); len(ends) != 1 || ends[0].Detached {
		t.Errorf("tool.finished %+v, want one without detached", ends)
	}
}

// The shells' stop kills a detached command's leftovers: SIGTERM to its group, SIGKILL once the grace is over with
// the group still alive, no remove (the server's shell is gone). The final end is interrupted, with the first's
// output and result.
func TestUserShellDetachedKilled(t *testing.T) {
	r, f := detachedRig(t, opts{shellKillGrace: 100 * time.Millisecond}, []string{userShellRun}, []string{userShellExited}, []int{exitedPID})
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "SIGKILL", func() bool { return len(sentSignals()) == 2 })
	want := []groupSignal{{exitedPID, syscall.SIGTERM}, {exitedPID, syscall.SIGKILL}}
	if got := sentSignals(); !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
	setAlive(t, exitedPID, false)
	ends := finishes(t, r.waitKind(event.KindToolFinished, 2), userShellRun)
	if len(ends) != 2 || ends[1].Detached || ends[1].Status != event.ToolStatusInterrupted || !sameEnd(ends[0], ends[1]) {
		t.Errorf("tool.finished %+v, want the first again as interrupted", ends)
	}
	if _, kills := f.shellCalls(); len(kills) != 0 {
		t.Errorf("kills %v, want none", kills)
	}
}

// A detached group a probe finds empty after its SIGTERM gets no SIGKILL: its id may be another process's by then.
func TestUserShellDetachedGoneNoKill(t *testing.T) {
	r, _ := detachedRig(t, opts{shellKillGrace: time.Second}, []string{userShellRun}, []string{userShellExited}, []int{exitedPID})
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "SIGTERM", func() bool { return len(sentSignals()) == 1 })
	setAlive(t, exitedPID, false)
	ends := finishes(t, r.waitKind(event.KindToolFinished, 2), userShellRun)
	if len(ends) != 2 || ends[1].Status != event.ToolStatusInterrupted {
		t.Errorf("tool.finished %+v", ends)
	}
	time.Sleep(2 * time.Second) // past the grace
	if got, want := sentSignals(), []groupSignal{{exitedPID, syscall.SIGTERM}}; !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
}

// A shells stop with a runId kills only that run's leftovers; the other detached run goes on.
func TestUserShellDetachedRunStop(t *testing.T) {
	const (
		other      = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c73"
		otherShell = "sh_240a8f134002OtherShellIdxx"
		otherPID   = 53813
	)
	// The run left alive is killed when the rig stops, within its short stop wait.
	r, _ := detachedRig(t, opts{shellStopWait: 200 * time.Millisecond}, []string{userShellRun, other}, []string{userShellExited, otherShell},
		[]int{exitedPID, otherPID})
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt,
		event.TurnInterrupt{Shells: true, RunID: other})); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "SIGTERM", func() bool { return len(sentSignals()) == 1 })
	setAlive(t, otherPID, false)
	r.waitKind(event.KindToolFinished, 3)
	time.Sleep(100 * time.Millisecond)
	evs := r.events()
	if ends := finishes(t, evs, other); len(ends) != 2 || ends[1].Status != event.ToolStatusInterrupted ||
		ends[1].Detached || ends[1].ToolID != otherShell {
		t.Errorf("stopped run's tool.finished %+v", ends)
	}
	if ends := finishes(t, evs, userShellRun); len(ends) != 1 || !ends[0].Detached {
		t.Errorf("other run's tool.finished %+v, want it still detached", ends)
	}
	if got, want := sentSignals(), []groupSignal{{otherPID, syscall.SIGTERM}}; !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
}

// A host that goes away kills the leftovers of detached commands: SIGTERM, and SIGKILL before Run returns while the
// group lives on. Nothing outlives Run.
func TestUserShellDetachedKilledOnStop(t *testing.T) {
	// The grace is far above the stop wait: a stop that waits it out takes a minute.
	r, f := detachedRig(t, opts{shellStopWait: 200 * time.Millisecond, shellKillGrace: time.Minute},
		[]string{userShellRun}, []string{userShellExited}, []int{exitedPID})
	if took := r.stop(); took > 20*time.Second {
		t.Errorf("stop took %s", took)
	}
	want := []groupSignal{{exitedPID, syscall.SIGTERM}, {exitedPID, syscall.SIGKILL}}
	if got := sentSignals(); !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
	if _, kills := f.shellCalls(); len(kills) != 0 {
		t.Errorf("kills %v, want none", kills)
	}
	n := probeCount()
	time.Sleep(100 * time.Millisecond)
	if probeCount() != n {
		t.Error("probes go on after Run returned")
	}
}

// A shells stop that finds a detached group gone already (it ended since the last probe) killed nothing: the final
// end keeps the first one's status instead of interrupted, and nothing more is signalled.
func TestUserShellDetachedStopAfterEnd(t *testing.T) {
	r, f := detachedRig(t, opts{shellProbe: time.Hour}, []string{userShellRun}, []string{userShellExited}, []int{exitedPID})
	setAlive(t, exitedPID, false)
	if _, err := r.h.Command(command(t, "i1", event.CmdTurnInterrupt, event.TurnInterrupt{Shells: true})); err != nil {
		t.Fatal(err)
	}
	ends := finishes(t, r.waitKind(event.KindToolFinished, 2), userShellRun)
	if len(ends) != 2 || ends[1].Detached || ends[1].Status != event.ToolStatusError || !sameEnd(ends[0], ends[1]) {
		t.Errorf("tool.finished %+v, want the first again with its own status", ends)
	}
	if got, want := sentSignals(), []groupSignal{{exitedPID, syscall.SIGTERM}}; !slices.Equal(got, want) {
		t.Errorf("signals %v, want %v", got, want)
	}
	if _, kills := f.shellCalls(); len(kills) != 0 {
		t.Errorf("kills %v, want none", kills)
	}
}
