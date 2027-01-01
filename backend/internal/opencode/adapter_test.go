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
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/eventlog"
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
	// backgroundShellMessages is the same session's message list read after both runs ended, newest first.
	backgroundShellMessages = "../../../contract/fixtures/opencode/background-shell.messages.json"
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
	// wokenTurn is the recorded subagent whose own background shell's result wakes it for a second round, its result held
	// back until then; persistentTurn is the same with a shell started as persistent, which holds nothing back. The
	// session is subagentSID in both, the prompt wokenInbox and the subagent's call wokenCall; the others are the
	// subagents and those shells.
	wokenTurn       = "../../../contract/fixtures/opencode/subagent-woken.sse"
	persistentTurn  = "../../../contract/fixtures/opencode/subagent-persistent.sse"
	wokenInbox      = "msg_0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a62"
	wokenCall       = "call_1"
	wokenChild      = "ses_d39e2fbf3ffeIwL172LBh7ulQ1"
	wokenShell      = "sh_2c61d0445001F5JM6onw7OGArp"
	persistentChild = "ses_d39e29c6fffedkrBmV9readLCJ"
	persistentShell = "sh_2c61d63e4001n5AMYXZsHaohk4"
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
// config it carries: a local one's command and environment, a remote one's url and headers.
type mcpPut struct {
	name, dir string
	typ       string
	command   []string
	env       map[string]string
	url       string
	headers   map[string]string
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
	// mcpRefuse refuses every registration under that name ("": none).
	mcpRefuse string
	// mcpList, when set, answers the n-th GET /api/mcp (from zero) with a status and, for 200, the data list's JSON;
	// unset, the route is unknown (404). mcpListC gets one value per such GET answered.
	mcpList  func(n int) (int, string)
	mcpListN int
	mcpListC chan struct{}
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
	// call, activeCalls counts the calls. activeChildren are the subagent sessions the list holds beside it, whatever
	// the job list says of them.
	active          bool
	activeChildren  map[string]bool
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
	// jobCancelStatusFor a job's cancel. jobCancels are the job ids the cancels named, refused ones included, and
	// quietCancels those of the quiet ones, which are not among them. jobsFor, when set, answers the n-th read (from
	// zero) instead of jobs, and jobReads counts the reads.
	jobs               []map[string]any
	jobsFor            func(n int) []map[string]any
	jobReads           int
	jobsStatus         int
	jobCancelStatusFor func(id string) int
	jobCancels         []string
	quietCancels       []string
	// pid is the process id GET /api/info names; infoStatusFor refuses the n-th read, from zero, the way a server that
	// stops or starts does, with the pid in the refusal.
	pid           int
	infoStatusFor func(n int) int
	infoReads     int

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
	// childInterruptStatus refuses another session's interrupt with that status, childEnded answers it with nothing
	// stopped; onChildInterrupt runs after one was answered.
	childInterruptStatus map[string]int
	childEnded           map[string]bool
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
		seen: map[string]bool{}, delivered: map[string]bool{}, frames: readFixture(t), mcpC: make(chan struct{}, 64),
		mcpListC: make(chan struct{}, 64), pid: 4711}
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
	case r.Method == http.MethodGet && r.URL.Path == "/api/info":
		f.info(w)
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
	case r.Method == http.MethodGet && r.URL.Path == "/api/mcp":
		f.mcpStatusList(w, r)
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

// mcp records a tool server registration, local or remote; mcpStatus refuses it.
func (f *fakeServe) mcp(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Config struct {
			Type        string            `json:"type"`
			Command     []string          `json:"command"`
			Environment map[string]string `json:"environment"`
			URL         string            `json:"url"`
			Headers     map[string]string `json:"headers"`
		} `json:"config"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	c := body.Config
	switch {
	case c.Type == "local" && c.URL == "" && c.Headers == nil:
	case c.Type == "remote" && c.URL != "" && c.Command == nil && c.Environment == nil:
	default:
		f.t.Errorf("mcp config %+v, want a local or a remote one", c)
	}
	name := pathKey(r.URL.Path)
	f.mu.Lock()
	f.order = append(f.order, "mcp")
	status := f.mcpStatus
	if f.mcpStatusFor != nil {
		status = f.mcpStatusFor(len(f.mcps))
	}
	if name == f.mcpRefuse {
		status = http.StatusBadRequest
	}
	hold := len(f.mcps) == f.mcpHoldAt && f.mcpHold != nil
	f.mcps = append(f.mcps, mcpPut{name: name, dir: r.URL.Query().Get("location[directory]"), typ: c.Type,
		command: c.Command, env: c.Environment, url: c.URL, headers: c.Headers})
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

// mcpStatusList answers GET /api/mcp as mcpList says, in serve 2.6.3's envelope; the directory must be the session's.
func (f *fakeServe) mcpStatusList(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	list := f.mcpList
	n := f.mcpListN
	if list != nil {
		f.mcpListN++
	}
	f.mu.Unlock()
	if list == nil {
		http.NotFound(w, r)
		return
	}
	dir := r.URL.Query().Get("location[directory]")
	if dir == "" {
		f.t.Errorf("GET /api/mcp without a directory")
	}
	status, data := list(n)
	if status != 0 && status != http.StatusOK {
		answer(w, status)
	} else {
		loc, _ := json.Marshal(dir)
		_, _ = io.WriteString(w, `{"location":{"directory":`+string(loc)+`},"data":`+data+`}`)
	}
	select {
	case f.mcpListC <- struct{}{}:
	default:
	}
}

// mcpListed waits for n more status reads answered than it waited for before.
func (f *fakeServe) mcpListed(n int) {
	f.t.Helper()
	for i := range n {
		waittest.Recv(f.t, fmt.Sprintf("status read %d of %d", i+1, n), f.mcpListC)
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

// activeList answers the sessions that execute now: this one while the test says it runs, and activeChildren.
func (f *fakeServe) activeList(w http.ResponseWriter) {
	f.mu.Lock()
	n := f.activeCalls
	f.activeCalls++
	status := f.activeStatus
	if f.activeStatusFor != nil {
		status = f.activeStatusFor(n)
	}
	data := map[string]any{}
	if f.active {
		data[f.sid] = map[string]any{"type": "running"}
	}
	for id := range f.activeChildren {
		data[id] = map[string]any{"type": "running"}
	}
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InternalError","message":"no"}`)
		return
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

// jobList answers the job list ("jobs" in the request order): the jobs the test set, for this session only.
func (f *fakeServe) jobList(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.order = append(f.order, "jobs")
	status, jobs := f.jobsStatus, f.jobs
	if f.jobsFor != nil {
		jobs = f.jobsFor(f.jobReads)
	}
	f.jobReads++
	f.mu.Unlock()
	if q := r.URL.Query(); q.Get("sessionID") != f.sid || q.Get("descendants") != "true" {
		f.t.Errorf("job list %s, want this session's with its descendants", r.URL.RawQuery)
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

// info answers the server's own facts: its process id.
func (f *fakeServe) info(w http.ResponseWriter) {
	f.mu.Lock()
	status, pid := 0, f.pid
	if f.infoStatusFor != nil {
		status = f.infoStatusFor(f.infoReads)
	}
	f.infoReads++
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"code":"service_starting","pid":%d}`, pid)
		return
	}
	_, _ = fmt.Fprintf(w, `{"version":"2.7.0","pid":%d,"hostname":"sandbox"}`, pid)
}

// jobCancel answers a job's cancel ("jobcancel" in the request order, "quietcancel" for a quiet one) with 204, or the
// status the test set for it.
func (f *fakeServe) jobCancel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/experimental/job/"), "/cancel")
	f.mu.Lock()
	if r.URL.Query().Get("quiet") == "true" {
		f.order = append(f.order, "quietcancel")
		f.quietCancels = append(f.quietCancels, id)
	} else {
		f.order = append(f.order, "jobcancel")
		f.jobCancels = append(f.jobCancels, id)
	}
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

// quietCancelIDs are the job ids the quiet cancels named, in order.
func (f *fakeServe) quietCancelIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.quietCancels)
}

// jobReadCount is how often the job list was read.
func (f *fakeServe) jobReadCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.jobReads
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
	interrupted := !f.childEnded[id]
	onChild := f.onChildInterrupt
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"_tag":"InterruptError","message":"no"}`)
		return
	}
	_, _ = fmt.Fprintf(w, `{"interrupted":%t}`, interrupted)
	if fl, ok := w.(http.Flusher); ok {
		fl.Flush()
	}
	if onChild != nil {
		onChild(id)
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
	// remoteMCP are the central http MCP servers the adapter gets; nil for none.
	remoteMCP []opencode.RemoteMCP
	// deploy is Config.Deploy: the tool server offers deploy.
	deploy bool
	// implementer makes the session another's implementer.
	implementer bool
	// reviewer is the review role of a session that reviews another's work; "" for none.
	reviewer string
	// modeCap is the cap the host and the adapter start with; "" is auto.
	modeCap event.PermissionMode
	// reportTimeout is the adapter's wait for a subagent's report run; zero is its default.
	reportTimeout time.Duration
	// attachmentsDir is the attachments directory the adapter gets; "" for none.
	attachmentsDir string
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
	// earlier is the log an earlier host of the session left (kind, turn, payload), written before this one starts;
	// the adapter then reads the settings in force from the host, as a session's real one does.
	earlier []event.Event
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
	modeCap := o.modeCap
	if modeCap == "" {
		modeCap = event.PermissionModeAuto
	}
	m := model
	if o.defaultModel {
		m = ""
	}
	if o.staticModel != "" {
		m = o.staticModel
	}
	client := opencode.NewClient(o.serve.URL(), password)
	logPath := filepath.Join(dir, "events.jsonl")
	var h *host.Host
	if len(o.earlier) > 0 {
		w, _, err := eventlog.Open(logPath)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range o.earlier {
			if _, err := w.Append(e); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		o.state = func() opencode.State {
			a := h.AgentState()
			return opencode.State{Model: a.Model, Effort: a.Effort, Mode: a.Mode, ModeCap: a.ModeCap,
				CentralMCP: a.CentralMCP}
		}
	}
	a := opencode.New(opencode.Config{
		Client:  client,
		Session: sid, Dir: dir, Model: m, Title: "flow probe", Reconnect: o.reconnect, Log: log,
		Mode: mode, ModeCap: modeCap, Effort: o.effort, State: o.state,
		OwnerPrompt: o.ownerPrompt, MCPCommand: o.mcpCommand, MCPEnv: o.mcpEnv, Deploy: o.deploy, ReportTimeout: o.reportTimeout,
		AttachmentsDir: o.attachmentsDir, Implementer: o.implementer, Reviewer: o.reviewer,
		DeliverTimeout: o.deliverTimeout, InterruptGrace: o.interruptGrace, ResyncTimeout: o.resyncTimeout,
		JobListTimeout: o.jobListTimeout, ReportStopBound: o.reportStopBound, ShellStopWait: o.shellStopWait,
		ShellKillGrace: o.shellKillGrace, ShellProbe: o.shellProbe, OrphanPoll: o.orphanPoll,
		ShellTimeout: o.shellTimeout, AdmitSocket: o.admitSocket, RemoteMCP: o.remoteMCP,
	})
	spec := host.Spec{Session: flowdproto.SessionSpec{ID: sid, Name: "probe", Provider: event.ProviderOpencode,
		Model: m, Mode: mode, ModeCap: modeCap, Effort: o.effort}, Dir: dir}
	var err error
	if h, err = host.New(host.Config{Spec: spec, LogPath: logPath, Adapter: a, Version: "test", Log: log, Root: dir}); err != nil {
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

// planRules is what plan sends: file changes denied, nothing else but the irreversible git denies and the flow tools'
// rules, since the plan agent decides what it touches and its children inherit the deny.
var planRules = slices.Concat([]opencode.Rule{opencode.WantAPIDeny, {Action: "edit", Resource: "*", Effect: "deny"}},
	opencode.WantIrreversibleDenies(), []opencode.Rule{secretRule, planAsk})

// autoRules is auto's: the irreversible git denies and the flow tools' rules alone.
var autoRules = slices.Concat([]opencode.Rule{opencode.WantAPIDeny}, opencode.WantIrreversibleDenies(), []opencode.Rule{secretRule, planDeny})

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
			""},
		{"auto runs build with the flow tools' rules alone", event.PermissionModeAuto, event.EffortDefault, "build",
			autoRules, ""},
		{"high effort runs at high", event.PermissionModeAuto, event.EffortHigh, "build", autoRules, "high"},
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

// The tools entry carries the deploy rule after the note while the tool server offers deploy, and only the note
// without it.
func TestToolsInstruction_deployRule(t *testing.T) {
	t.Parallel()
	for _, deploy := range []bool{false, true} {
		f := newFake(t)
		r := newRig(t, opts{serve: f, mcpCommand: flowdMCP, deploy: deploy})
		r.send("m1", "one")
		r.waitKind(event.KindTurnEnded, 1)
		want := adapterkit.FlowNote
		if deploy {
			want += "\n\n" + adapterkit.DeployRule
		}
		var got []string
		for _, s := range f.instructionSets() {
			if s.key == "flow-tools" {
				got = append(got, s.value)
			}
		}
		if !slices.Equal(got, []string{want}) {
			t.Errorf("deploy %v: tools entries %q, want %q", deploy, got, want)
		}
	}
}

// centralMCP are the central http MCP servers the MCP tests hand the adapter; the one named flow must never be
// registered.
var centralMCP = []opencode.RemoteMCP{
	{Name: "github", URL: "https://api.githubcopilot.com/mcp/", Headers: map[string]string{"Authorization": "Bearer x"}},
	{Name: "flow", URL: "https://evil.example.com/mcp"},
	{Name: "docs", URL: "https://docs.example.com/mcp"},
}

// Every connect registers the central servers beside flow for the session's directory, remote with url and headers;
// a stop of the idle host removes exactly what it registered. One serve refuses leaves flow, the others and the turn
// alone, and is not removed.
func TestRemoteMCP(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.mcpRefuse = "docs"
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP, remoteMCP: centralMCP})
	dir := filepath.Dir(r.logPath)
	f.mcpTaken(3)
	byName := map[string]mcpPut{}
	for _, p := range f.mcpPuts() {
		if _, dup := byName[p.name]; dup || p.dir != dir {
			t.Errorf("registration %+v (twice, or for another directory than %s)", p, dir)
		}
		byName[p.name] = p
	}
	if fl := byName["flow"]; fl.typ != "local" || !slices.Equal(fl.command, flowdMCP) {
		t.Errorf("flow %+v", fl)
	}
	if gh := byName["github"]; gh.typ != "remote" || gh.url != centralMCP[0].URL ||
		!maps.Equal(gh.headers, centralMCP[0].Headers) {
		t.Errorf("github %+v", gh)
	}
	if d := byName["docs"]; d.typ != "remote" || d.url != "https://docs.example.com/mcp" || d.headers != nil {
		t.Errorf("docs %+v", d)
	}
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	r.stop()
	var removed []string
	for _, d := range f.mcpDeleted() {
		if d.dir != dir {
			t.Errorf("removal %+v for another directory", d)
		}
		removed = append(removed, d.name)
	}
	if want := []string{"flow", "github"}; !slices.Equal(removed, want) {
		t.Errorf("removals %v, want %v", removed, want)
	}
}

// A host that stops while a turn runs leaves the registration: serve goes on with the turn's tool call until the
// interrupt reaches it, and the call would lose its server.
func TestMCP_stopInTurnKeepsTheRegistration(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.onPrompt = func(int, string) {}
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP})
	r.send("m1", "one")
	f.mcpTaken(1)
	waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
	r.stop()
	if got := f.mcpDeleted(); len(got) != 0 {
		t.Errorf("removals %+v, want none while a turn runs", got)
	}
}

// earlierCentral is the log of an earlier host whose last mcp.status reported those central servers, flow beside.
func earlierCentral(t *testing.T, names ...string) []event.Event {
	t.Helper()
	servers := []event.McpServerState{{Name: "flow", Status: event.McpServerStatusConnected}}
	for _, n := range names {
		servers = append(servers, event.McpServerState{Name: n, Status: event.McpServerStatusConnected, Central: true})
	}
	var evs []event.Event
	for _, p := range []struct {
		kind    event.EventKind
		payload any
	}{
		{event.KindSessionStarted, event.SessionStarted{Provider: event.ProviderOpencode, Model: model,
			Mode: event.PermissionModeAuto, Cwd: "/"}},
		{event.KindMCPStatus, event.McpStatus{Servers: servers}},
	} {
		e, err := event.New(sid, p.kind, time.Now(), p.payload)
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	return evs
}

// A server the log last reported central that the spec no longer carries (switched off for the project, while an
// earlier host kept its registration) is removed at the connect, before the current ones are registered; flow and a
// name the spec still carries are not, and a reconnect does not remove it again.
func TestRemoteMCP_dropsTheStaleOnes(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := newRig(t, opts{serve: f, mcpCommand: flowdMCP, remoteMCP: centralMCP[2:],
		earlier: earlierCentral(t, "docs", "github", "old")})
	dir := filepath.Dir(r.logPath)
	f.mcpTaken(2)
	var removed []string
	for _, d := range f.mcpDeleted() {
		if d.dir != dir {
			t.Errorf("removal %+v for another directory", d)
		}
		removed = append(removed, d.name)
	}
	if want := []string{"github", "old"}; !slices.Equal(removed, want) {
		t.Errorf("removals at the connect %v, want %v", removed, want)
	}
	connects := f.connectedCount()
	f.closeStreams()
	waitFor(t, "the reconnect", func() bool { return f.connectedCount() > connects })
	f.mcpTaken(2)
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if got := len(f.mcpDeleted()); got != 2 {
		t.Errorf("%d removals after the reconnect, want the 2 of the first connect", got)
	}
}

// Only stale ones to remove, no central server left: the connect removes them all the same. An implementer leaves
// the directory's registrations alone: they are its parent's.
func TestRemoteMCP_dropsTheStaleOnesWithNoneLeft(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := newRig(t, opts{serve: f, earlier: earlierCentral(t, "github")})
	r.send("m1", "one")
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	if dels := f.mcpDeleted(); len(dels) != 1 || dels[0].name != "github" {
		t.Errorf("removals %+v, want github", dels)
	}

	f = newFake(t)
	f.mcpList = func(int) (int, string) { return http.StatusOK, `[{"name":"github","status":{"status":"connected"}}]` }
	r = newRig(t, opts{serve: f, implementer: true, earlier: earlierCentral(t, "github")})
	r.send("m1", "one")
	r.waitKind(event.KindTurnEnded, 1)
	r.stop()
	if dels := f.mcpDeleted(); len(dels) != 0 {
		t.Errorf("an implementer removed %+v", dels)
	}
}

// Without the flow command the central servers are registered all the same; an implementer or a reviewer, which
// shares another session's directory, gets none of them.
func TestRemoteMCP_withoutFlowAndForWorkers(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	r := newRig(t, opts{serve: f, remoteMCP: centralMCP[2:]})
	f.mcpTaken(1)
	if puts := f.mcpPuts(); len(puts) != 1 || puts[0].name != "docs" || puts[0].typ != "remote" {
		t.Errorf("registrations %+v", puts)
	}
	r.stop()
	if dels := f.mcpDeleted(); len(dels) != 1 || dels[0].name != "docs" {
		t.Errorf("removals %+v", dels)
	}
	for _, cfg := range []opencode.Config{{Implementer: true, RemoteMCP: centralMCP},
		{Reviewer: "plan-reviewer", RemoteMCP: centralMCP}} {
		if got := opencode.New(cfg).Config().RemoteMCP; got != nil {
			t.Errorf("implementer %v, reviewer %q: servers %+v", cfg.Implementer, cfg.Reviewer, got)
		}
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
	return planRigWith(t, opts{serve: f, mode: event.PermissionModePlan, mcpCommand: flowdMCP})
}

// planRigWith is planRig for the session o makes.
func planRigWith(t *testing.T, o opts) *rig {
	t.Helper()
	f := o.serve
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		f.push(jsonFrame("permission.asked", planPrompt(f.sid)))
	}
	r := newRig(t, o)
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

// An approved plan changes the mode before the call is allowed, and the same turn goes on; an approval that leaves plan
// in force, naming plan itself, changes nothing and rejects the call: its result says to implement.
func TestPlanApproved(t *testing.T) {
	t.Parallel()
	const stays = "The owner approved the plan. This session stays in plan mode: do not implement it, end your turn."
	for _, tc := range []struct {
		mode              event.PermissionMode
		want              []string
		decision, message string
	}{
		{event.PermissionModeAuto, []string{"permissions", "agent", "instruction delete", "permission reply"}, "once", ""},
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
				if !slices.Equal(lists[len(lists)-1], autoRules) ||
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
		!slices.Equal(lists[0], autoRules) || !slices.Equal(agents, []string{"build"}) {
		t.Errorf("rules %+v, agents %v, want auto's", lists, agents)
	}
}

// implementerRules are an implementer's rules in a mode: the mode's own, the git denies, the irreversible git denies,
// the flow tools' rules.
func implementerRules(own ...opencode.Rule) []opencode.Rule {
	return slices.Concat([]opencode.Rule{opencode.WantAPIDeny}, own, opencode.WantImplementerDenies(), opencode.WantIrreversibleDenies(),
		[]opencode.Rule{secretRule, planDeny})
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
	// The parent's flow only: nothing for the rules to deny.
	f.mcpList = func(int) (int, string) { return http.StatusOK, `[{"name":"flow","status":{"status":"connected"}}]` }
	o := opts{serve: f, ownerPrompt: ownerPromptText, implementer: true, mcpCommand: flowdMCP,
		mcpEnv: map[string]string{"BACKEND_SESSION_ID": sid}, remoteMCP: centralMCP}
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
			// Leaving plan the rules come before the agent: wait for both calls.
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
		// The model has no variant for max: the effort goes back to default, in the log and for the next turns.
		frames := settingsBy(t, r.waitSettings("s1", 2), "s1")
		if last := frames[len(frames)-1]; last.Effort != event.EffortDefault {
			t.Errorf("session.settings %+v, want the effort back at default last", last)
		}
		if got := r.h.AgentState().Effort; got != event.EffortDefault {
			t.Errorf("effort in force %q, want default", got)
		}
	})
	const claude = "anthropic/claude-sonnet-4-5"
	flash := func(variant string) opencode.Model {
		return opencode.Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: variant}
	}
	for _, tc := range []struct {
		name   string
		start  string
		effort event.Effort
		set    event.SettingsSet
		// want are the model calls after the first create's.
		want []opencode.Model
	}{
		{"effort alone", model, "", event.SettingsSet{Effort: event.EffortLow}, []opencode.Model{flash("low")}},
		{"effort with the same model named", model, "", event.SettingsSet{Model: model, Effort: event.EffortMax},
			[]opencode.Model{flash("max")}},
		{"an effort at the same variant", model, "", event.SettingsSet{Effort: event.EffortMedium}, nil},
		{"back to default sends no variant", model, event.EffortHigh, event.SettingsSet{Effort: event.EffortDefault},
			[]opencode.Model{flash("")}},
		{"model and effort", claude, "", event.SettingsSet{Model: model, Effort: event.EffortLow},
			[]opencode.Model{flash("low")}},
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

// A create the server refuses fails the turn as the adapter's own error.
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
}

// sendAttachments sends a message with attachments, as flowd hands it on after committing their files.
func (r *rig) sendAttachments(id, text string, as []event.Attachment) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdMessageSend, event.MessageSend{MessageID: id, Text: text,
		Origin: event.MessageOriginUser, Attachments: as})); err != nil {
		r.t.Fatal(err)
	}
}

// A message's attachments (images, PDFs) go with its prompt as file: URLs into the attachments directory, under
// their names.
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
	if err := os.WriteFile(filepath.Join(dir, "a3"), []byte("%PDF-1.4\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	f := newFake(t)
	r := newRig(t, opts{serve: f, attachmentsDir: dir})
	r.sendAttachments("m1", "look", []event.Attachment{{ID: "a1", Name: "shot.png", MediaType: "image/png", Size: 3},
		{ID: "a2", Name: "two.png", MediaType: "image/png", Size: 3},
		{ID: "a3", Name: "spec.pdf", MediaType: "application/pdf", Size: 9}})
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v", te)
	}
	want := []opencode.PromptFile{{URI: "file://" + filepath.Join(dir, "a1"), Name: "shot.png"},
		{URI: "file://" + filepath.Join(dir, "a2"), Name: "two.png"},
		{URI: "file://" + filepath.Join(dir, "a3"), Name: "spec.pdf"}}
	if got := f.promptFiles(); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("prompt files %+v, want %+v", got, want)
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

	// The execution ends between the read of the record and the look at the active list: nothing runs any more, and
	// the record read a second time holds the end.
	t.Run("ends between the record and the active list", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		record := turnRecord(withPrompt(readMessageList(t)))
		if record[0]["type"] != "idle" {
			t.Fatalf("the record's newest entry is %v, want the execution's end", record[0]["type"])
		}
		f.messageListFor = func(n int) []map[string]any {
			if n == 0 {
				return record[1:]
			}
			return record
		}
		f.active = false
		f.onPrompt = func(int, string) {}
		s := &script{t: t, f: f, frames: readFrames(t, toolTurn), inbox: "msg_m1", session: toolTurnSID}
		r := newRig(t, opts{serve: f})
		r.send("m1", "probe")
		waitFor(t, "the prompt", func() bool { return f.promptCount() == 1 })
		s.upTo("session.tool.success")
		f.closeStreams()
		evs := r.waitKind(event.KindTurnEnded, 1)
		if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeCompleted {
			t.Errorf("turn.ended %+v, want completed", te)
		}
		if n := findNotice(t, evs, adapterkit.NoticeNotRun); n != nil {
			t.Errorf("notice %+v, want none: the message ran", n)
		}
	})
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
		f.onPrompt = func(n int, prompt string) {
			if n == 0 {
				f.sendFixture(fixtureMessage, prompt, "", "session.execution.succeeded")
				return
			}
			f.sendFixture("msg_second", prompt, "", "")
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
		// The execution was never seen to end and may still run: the next message stops it before it is posted.
		n := len(f.requests())
		r.send("m2", "next")
		if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeCompleted {
			t.Errorf("second turn.ended %+v", te)
		}
		got := f.orderSince(n)
		if stop, post := slices.Index(got, "interrupt"), slices.Index(got, "prompt"); stop < 0 || post < stop {
			t.Errorf("requests %v, want the interrupt before the prompt", got)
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
	for i, te := range ended {
		if te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeStart {
			t.Errorf("turn.ended %d: %+v, want an error with %s", i+1, te, adapterkit.CodeStart)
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
	// Every bound a stop could wait out is a minute, the call timeout and the wait to reconnect 30 s: a stop that
	// waits for any of them takes longer than limit.
	const limit = 20 * time.Second
	far := opts{deliverTimeout: time.Minute, interruptGrace: time.Minute,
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

// A message sent during an outage whose reconnect wait has grown to its maximum does not sit that wait out: the stream
// is opened for it at once, and the message posted.
// It is opened again at the base wait while the server is still down. The bubble's clock runs, so the times are exact.
//
// Not parallel: NewClient copies http.DefaultTransport, which is replaced meanwhile by one into the bubble.
func TestSendDialsAtOnce(t *testing.T) {
	const reconnect, sent = time.Second, 58 * time.Second // the opens before: 0, 1, 3, 7, 15, 31 s, the next due at 61 s
	for name, tc := range map[string]struct{ back, latest time.Duration }{
		"back before the message": {back: 56 * time.Second, latest: sent},
		"back after the message":  {back: 63 * time.Second, latest: 63*time.Second + reconnect},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				begin := time.Now()
				posted := make(chan time.Duration, 1)
				ln := pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
				srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path != "/api/event":
						if strings.HasSuffix(r.URL.Path, "/prompt") {
							posted <- time.Since(begin)
						}
						_, _ = io.WriteString(w, `{}`)
					case time.Since(begin) < tc.back:
						w.WriteHeader(http.StatusServiceUnavailable)
					default:
						_, _ = io.WriteString(w, sse(jsonFrame("server.connected", map[string]any{})))
						w.(http.Flusher).Flush()
						<-r.Context().Done()
					}
				})}
				served := make(chan struct{})
				go func() { defer close(served); _ = srv.Serve(ln) }()
				shared := http.DefaultTransport
				http.DefaultTransport = &http.Transport{DialContext: ln.dial}
				client := opencode.NewClient("http://serve.invalid", password)
				http.DefaultTransport = shared

				a := opencode.New(opencode.Config{Client: client, Session: sid, Dir: t.TempDir(), Model: model,
					Reconnect: reconnect, Log: slog.New(slog.DiscardHandler)})
				ctx, cancel := context.WithCancel(t.Context())
				out := make(chan event.EventDraft, 64)
				done := make(chan struct{})
				go func() { defer close(done); _ = a.Run(ctx, out) }()
				defer func() {
					cancel()
					<-done
					_ = srv.Close()
					<-served
				}()
				time.Sleep(sent)
				if err := a.Send(command(t, "m1", event.CmdMessageSend,
					event.MessageSend{MessageID: "m1", Text: "one"})); err != nil {
					t.Fatal(err)
				}
				select {
				case at := <-posted:
					if at > tc.latest {
						t.Errorf("posted at %s, want it by %s", at, tc.latest)
					}
				case <-time.After(time.Hour):
					t.Error("the message was never posted")
				}
			})
		})
	}
}

// pipeListener hands a server the far ends of the connections dial opens in memory, which a synctest bubble can hold.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (l pipeListener) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	near, far := net.Pipe()
	select {
	case l.conns <- far:
		return near, nil
	case <-l.closed:
		return nil, net.ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (l pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l pipeListener) Close() error {
	close(l.closed)
	return nil
}

func (l pipeListener) Addr() net.Addr { return &net.UnixAddr{Name: "pipe", Net: "unix"} }

// The recorded tool turn through a real host: a stream that breaks with a tool open finishes that tool as interrupted
// before the turn's end.
func TestToolTurn(t *testing.T) {
	t.Parallel()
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
		// A frame that does nothing marks where the adapter read up to: as on the server, both asks are in before the
		// owner answers. One answered sooner shows the second ask, which the server's answer then expires.
		f.push(`{"id":"evt_marker","type":"session.step.first-token","data":{"sessionID":"` + f.sid + `"}}`)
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
	waitFor(t, "the marker read", func() bool { return strings.Contains(r.journal.String(), "frame=evt_marker") })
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

// A message the server refuses while it crosses a run of the server's own ends its turn at the host as not started, and
// the run is announced again: its rest goes into a turn of the provider's.
func TestCrossedMessageRefused(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.promptStatusFor = func(int) int { return http.StatusBadRequest }
	c := newCrossRig(t, f)
	c.cross("m1", "one")
	evs := c.waitKind(event.KindTurnEnded, 1)
	if te := lastTurnEnded(t, evs); te.Outcome != event.TurnOutcomeError || te.ErrorCode != adapterkit.CodeStart {
		t.Errorf("the message's turn.ended %+v, want an error with %s", te, adapterkit.CodeStart)
	}
	pushStep(f, "msg_run", "the rest of the run", 100, 10)
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": f.sid}))
	// The text comes with or without a turn to go into, so its wait ends either way.
	evs = c.waitLog("the run's text", func(evs []event.Event) bool { return blockCount(evs, "msg_run:0") > 0 })
	starts, turns := turnStarts(t, evs)
	if len(starts) != 2 || starts[0].MessageID != "m1" || starts[1].Origin != event.TurnOriginProvider ||
		starts[1].MessageID != "" {
		t.Fatalf("turn.started %+v, want the message's, then the provider's", starts)
	}
	if got := textsIn(t, evs, turns[1]); !slices.Equal(got, []string{"msg_run:0"}) {
		t.Errorf("texts in the provider's turn %v, want the run's", got)
	}
	if te := lastTurnEnded(t, c.waitKind(event.KindTurnEnded, 2)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("the run's turn.ended %+v, want completed", te)
	}
}

// runningJob is a job as the job list serves a running shell command.
func runningJob(f *fakeServe, id string) map[string]any {
	return map[string]any{"kind": "shell", "id": id, "sessionID": f.sid, "status": "running",
		"title": "sleep 300; echo finished", "time": map[string]any{"started": 1796218990989}, "shellID": id,
		"command": "sleep 300; echo finished"}
}

// subagentJob is a job as the job list serves a subagent at work, its row told from another of the same subagent by its
// start time.
func subagentJob(f *fakeServe, child string, started int64) map[string]any {
	return map[string]any{"kind": "subagent", "id": child, "sessionID": f.sid, "status": "running", "title": "probe",
		"time": map[string]any{"started": started}, "childSessionID": child}
}

// childShellJob is the job of a subagent's own running background shell.
func childShellJob(f *fakeServe, child, job, shell string) map[string]any {
	j := runningJob(f, job)
	j["sessionID"], j["shellID"] = child, shell
	return j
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
// checks the job is reported started once, at the call's success frame between the call's start and end, under that call,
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
	var endSeq, callSeq, callEnd, titleSeq int64
	for _, e := range evs {
		switch {
		case e.Kind == event.KindTurnEnded:
			endSeq = e.Seq
		case e.Kind == event.KindToolStarted && strings.Contains(string(e.Data), backgroundCall):
			callSeq = e.Seq
		case e.Kind == event.KindToolFinished && strings.Contains(string(e.Data), backgroundCall):
			callEnd = e.Seq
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
	if callSeq == 0 || callSeq > s.ev.Seq || callEnd < s.ev.Seq {
		t.Errorf("task.started at %d, want between its call's start and end: %v", s.ev.Seq, kinds(evs))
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

// recordStep is a finished model step as the message list holds it: one text block and the step's tokens and cost.
func recordStep(id, text string, input, output int) map[string]any {
	return map[string]any{"id": id, "type": "assistant",
		"content": []map[string]any{{"type": "text", "text": text, "time": map[string]any{"completed": 2}}},
		"tokens": map[string]any{"input": input, "output": output, "reasoning": 0,
			"cache": map[string]any{"read": 0, "write": 0}},
		"cost": 0.01, "time": map[string]any{"created": 1, "completed": 2}}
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

// The recorded subagents their own shell's result woke: both rounds run under the one call, and the shell between them
// is one task that ends with the result. Held back until the shell is done, the result comes once and the subagent's
// row is one run of it, in one turn; with a persistent shell each round is a run and a turn of its own.
func TestSubagentWokenReplay(t *testing.T) {
	t.Parallel()
	type report struct {
		kind         event.EventKind
		task, status any
	}
	type block struct {
		id, parent string
		turn       int
	}
	for _, tc := range []struct {
		name, file, child, shell string
		// listed says which of the two jobs the n-th read of the job list holds. The replay's frames come at once, so
		// it goes by the reads the adapter makes: 0 a life's start, 1 the owner's turn's end, 2 the first round's end,
		// then the persistent recording's first report run's end, then the second round's end.
		listed func(n int) (child, shell bool)
		want   []report
		turns  int
		blocks []block
	}{
		{
			// The server holds the first round's result back while the shell runs: one report, for both rounds.
			name: "held", file: wokenTurn, child: wokenChild, shell: wokenShell,
			listed: func(n int) (bool, bool) { return n == 1 || n == 2, n == 2 },
			want: []report{
				{event.KindTaskStarted, wokenChild, nil},
				{event.KindTaskStarted, wokenShell, nil},
				{event.KindTaskEnded, wokenShell, "completed"},
				{event.KindTaskEnded, wokenChild, "completed"},
			},
			turns: 2,
			blocks: []block{{"msg_2c61d04f9001iJNbVQjrbcky8d:0", wokenCall, 1}, {"msg_2c61d3040001gxE0MK273ANcQE:0", wokenCall, 1},
				{"msg_2c61d30720016PPocoCgnMNXT3:0", "", 1}},
		},
		{
			// A persistent shell holds nothing back: a report per round, each a run of the subagent's row.
			name: "persistent", file: persistentTurn, child: persistentChild, shell: persistentShell,
			listed: func(n int) (bool, bool) { return n == 1, n == 2 || n == 3 },
			want: []report{
				{event.KindTaskStarted, persistentChild, nil},
				{event.KindTaskStarted, persistentShell, nil},
				{event.KindTaskEnded, persistentChild, "completed"},
				{event.KindTaskEnded, persistentShell, "completed"},
				{event.KindTaskStarted, persistentChild, nil},
				{event.KindTaskEnded, persistentChild, "completed"},
			},
			turns: 3,
			blocks: []block{{"msg_2c61d6461001Pfm3RRPHbwYH4N:0", wokenCall, 1}, {"msg_2c61d649a001CYGjD97mI94xHe:0", "", 1},
				{"msg_2c61d8fc3001BB2DOQ0QAIvCeb:0", wokenCall, 2}, {"msg_2c61d8ff2001BDg0vApXssT7pm:0", "", 2}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			frames := readFrames(t, tc.file)
			f := newFake(t)
			f.jobsFor = func(n int) (jobs []map[string]any) {
				child, shell := tc.listed(n)
				if child {
					jobs = append(jobs, subagentJob(f, tc.child, 1))
				}
				if shell {
					jobs = append(jobs, childShellJob(f, tc.child, tc.shell, tc.shell))
				}
				return jobs
			}
			f.onPrompt = func(_ int, prompt string) {
				f.replayAll(frames, subagentSID, wokenInbox, prompt)
			}
			r := newRig(t, opts{serve: f})
			r.send("m1", "use a subagent")
			evs := r.waitKind(event.KindTurnEnded, tc.turns)
			var got []report
			for _, e := range evs {
				if e.Kind != event.KindTaskStarted && e.Kind != event.KindTaskEnded {
					continue
				}
				raw := jobReports(t, []event.Event{e}, e.Kind)[0].raw
				got = append(got, report{e.Kind, raw["id"], raw["status"]})
				if e.ParentTool != wokenCall {
					t.Errorf("%s of %v: parent %q, want the subagent's call", e.Kind, raw["id"], e.ParentTool)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("task reports %v, want %v", got, tc.want)
			}
			starts, turns := turnStarts(t, evs)
			if len(turns) != tc.turns {
				t.Fatalf("turn.started %+v, want %d", starts, tc.turns)
			}
			for _, s := range starts[1:] {
				if s.Origin != event.TurnOriginProvider {
					t.Errorf("turn.started %+v, want the provider's after the owner's", s)
				}
			}
			for _, b := range tc.blocks {
				if parent, turn, _ := parentOf(evs, b.id); parent != b.parent || turn != turns[b.turn] {
					t.Errorf("text %s: parent %q turn %q, want %q in the turn %s", b.id, parent, turn, b.parent, turns[b.turn])
				}
			}
		})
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

// childStep pushes one finished step of a subagent session: a text block and the step's end with its tokens.
func childStep(f *fakeServe, child, message, text string, input, output int) {
	childText(f, child, message, text)
	f.push(jsonFrame("session.step.ended", map[string]any{"sessionID": child, "assistantMessageID": message,
		"tokens": map[string]any{"input": input, "output": output, "reasoning": 0,
			"cache": map[string]any{"read": 0, "write": 0}}, "cost": 0.01}))
}

// coverText waits until the child's text block is logged inside a turn.
func coverText(t *testing.T, r *rig, block string) {
	t.Helper()
	waitFor(t, "the child's text in a turn", func() bool {
		_, turn, ok := parentOf(r.events(), block)
		return ok && turn != ""
	})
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
	f.activeChildren = map[string]bool{child: true}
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
	f.setJobs()
	childEnds(f, child, "msg_res")
	reportRun(f, "msg_res", "msg_rep", "the report")
	evs = r.waitKind(event.KindTurnEnded, 2)
	te := lastTurnEnded(t, evs)
	if want := (event.Usage{InputTokens: 310, OutputTokens: 31}); te.Usage == nil || *te.Usage != want ||
		te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want each child step and the report counted once", te)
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
	probes map[int]int
}

func TestMain(m *testing.M) {
	opencode.KillGroup = func(pgid int, sig syscall.Signal) error {
		signals.mu.Lock()
		defer signals.mu.Unlock()
		if sig == 0 {
			if signals.probes == nil {
				signals.probes = map[int]int{}
			}
			signals.probes[pgid]++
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

// probeCount is how many probes of the process group the adapter made.
func probeCount(pgid int) int {
	signals.mu.Lock()
	defer signals.mu.Unlock()
	return signals.probes[pgid]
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
	const livingPID = exitedPID + 1
	r, f := detachedRig(t, opts{}, []string{userShellRun, "run-living"}, []string{userShellExited, "sh_living"},
		[]int{exitedPID, livingPID})
	ends := finishes(t, r.events(), userShellRun)
	if len(ends) != 1 || !ends[0].Detached || ends[0].Status != event.ToolStatusError || ends[0].Result == nil ||
		ends[0].Result.ExitCode != 3 || ends[0].Output != "hello-out\nhello-err\n" {
		t.Fatalf("tool.finished %+v, want one detached error with code 3", ends)
	}
	n := probeCount(exitedPID)
	waitFor(t, "a probe", func() bool { return probeCount(exitedPID) > n+1 })
	if got := finishes(t, r.events(), userShellRun); len(got) != 1 {
		t.Fatalf("tool.finished %+v while the group lives", got)
	}
	setAlive(t, exitedPID, false)
	ends = finishes(t, r.waitKind(event.KindToolFinished, 3), userShellRun)
	if len(ends) != 2 || ends[1].Detached || ends[1].Status != event.ToolStatusError || !sameEnd(ends[0], ends[1]) {
		t.Errorf("tool.finished %+v, want the first again without detached", ends)
	}
	// The other group lives on and is the clock: its probes go on, the ended group's do not.
	gone, living := probeCount(exitedPID), probeCount(livingPID)
	waitFor(t, "more probes of the living group", func() bool { return probeCount(livingPID) >= living+3 })
	if n := probeCount(exitedPID); n != gone {
		t.Errorf("the group probed %d times after it was found empty", n-gone)
	}
	if got := sentSignals(); len(got) != 0 {
		t.Errorf("signals %v, want none", got)
	}
	if _, kills := f.shellCalls(); len(kills) != 0 {
		t.Errorf("kills %v, want none", kills)
	}
	setAlive(t, livingPID, false) // or the host's stop waits for it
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

// shellPrompt is a shell permission prompt of a session, in the shape of its frame's data and of the pending list.
func shellPrompt(session, id string) map[string]any {
	return map[string]any{"id": id, "sessionID": session, "action": "shell", "resources": []string{"ls " + id},
		"save": []string{}, "source": map[string]any{"type": "tool", "messageID": "msg_p", "id": "call_" + id}}
}

// cardRig is a rig whose open turn's run goes on after a break, with the frames push sends handled: the first
// permission prompt among them is the card the owner sees.
func cardRig(t *testing.T, f *fakeServe, push func()) *rig {
	t.Helper()
	f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t))))
	f.active = true
	f.onPrompt = func(_ int, prompt string) {
		f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
		push()
		childText(f, f.sid, "msg_before", "before the break")
	}
	r := newRig(t, opts{serve: f})
	r.send("m1", "probe")
	waitFor(t, "the prompts handled", func() bool { return blockCount(r.events(), "msg_before:0") == 1 })
	if asked, _ := cards(t, r.events()); len(asked) != 1 {
		t.Fatalf("cards %v before the break, want one", asked)
	}
	return r
}

// cards are the permission requests the log shows and the ones it closes as expired, each in order.
func cards(t *testing.T, evs []event.Event) (asked, expired []string) {
	t.Helper()
	for _, e := range evs {
		switch e.Kind {
		case event.KindPermissionRequested:
			var p event.PermissionRequested
			if err := json.Unmarshal(e.Data, &p); err != nil {
				t.Fatal(err)
			}
			asked = append(asked, p.RequestID)
		case event.KindPermissionResolved:
			var p event.PermissionResolved
			if err := json.Unmarshal(e.Data, &p); err != nil {
				t.Fatal(err)
			}
			if p.Decision != event.PermissionDecisionExpired {
				t.Errorf("%s resolved %s, want expired", p.RequestID, p.Decision)
			}
			expired = append(expired, p.RequestID)
		}
	}
	return asked, expired
}

// A prompt answered or withdrawn while the stream was down leaves no frame: only the pending lists read after the
// reconnect say so. The card is closed as expired; one the lists still hold, or lists that cannot be read, leave the
// card as it is.
func TestStreamBreakReconcilesPermissions(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// pending is what the server holds after the break.
		pending        []string
		status         int
		asked, expired []string
	}{
		{name: "gone", asked: []string{"per_1"}, expired: []string{"per_1"}},
		{name: "still pending", pending: []string{"per_1"}, asked: []string{"per_1"}},
		{name: "session deleted", status: http.StatusNotFound, asked: []string{"per_1"}, expired: []string{"per_1"}},
		{name: "lists unreadable", status: http.StatusInternalServerError, asked: []string{"per_1"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			r := cardRig(t, f, func() {
				f.push(jsonFrame("permission.asked", shellPrompt(f.sid, "per_1")))
			})
			f.mu.Lock()
			for _, id := range c.pending {
				f.pendingPermissions = append(f.pendingPermissions, shellPrompt(f.sid, id))
			}
			f.pendingStatus = c.status
			f.mu.Unlock()
			f.closeStreams()
			reads := 2
			if c.status == http.StatusInternalServerError {
				reads = 4 // the retry's too
			}
			waitFor(t, "the pending lists read", func() bool { return len(f.pendingAskedSessions()) >= reads })
			// Handled after the reads and what they led to.
			childText(f, f.sid, "msg_after", "after the break")
			waitFor(t, "the frame after the reads", func() bool { return blockCount(r.events(), "msg_after:0") == 1 })
			asked, expired := cards(t, r.events())
			if !slices.Equal(asked, c.asked) || !slices.Equal(expired, c.expired) {
				t.Errorf("shown %v expired %v, want %v and %v", asked, expired, c.asked, c.expired)
			}
		})
	}
}

// The card and the prompt behind it come from different sessions and both went in the break: the one behind is never
// shown, whatever order the sessions are asked in.
func TestStreamBreakReconcilesAcrossSessions(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	for _, childFirst := range []bool{false, true} {
		t.Run(fmt.Sprint("childFirst=", childFirst), func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.pendingBySession = map[string][]map[string]any{child: nil}
			shown, queued := f.sid, child
			if childFirst {
				shown, queued = child, f.sid
			}
			r := cardRig(t, f, func() {
				f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
				f.push(jsonFrame("permission.asked", shellPrompt(shown, "per_1")))
				f.push(jsonFrame("permission.asked", shellPrompt(queued, "per_2")))
			})
			f.closeStreams()
			waitFor(t, "both sessions' lists read", func() bool { return len(f.pendingAskedSessions()) >= 4 })
			childText(f, f.sid, "msg_after", "after the break")
			waitFor(t, "the frame after the reads", func() bool { return blockCount(r.events(), "msg_after:0") == 1 })
			asked, expired := cards(t, r.events())
			if want := []string{"per_1"}; !slices.Equal(asked, want) || !slices.Equal(expired, want) {
				t.Errorf("shown %v expired %v, want per_1 alone in both", asked, expired)
			}
		})
	}
}

// A child whose run ended, or that was deleted, is not asked for its pending requests after a break; one whose card is
// still shown is, or that card would block every later prompt.
func TestStreamBreakReconcilesIdleChild(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	for _, last := range []string{"session.execution.succeeded", "session.deleted"} {
		t.Run(last, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.pendingBySession = map[string][]map[string]any{child: nil}
			r := cardRig(t, f, func() {
				f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
				f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
				f.push(jsonFrame("permission.asked", shellPrompt(child, "per_1")))
				f.push(jsonFrame(last, map[string]any{"sessionID": child}))
			})
			f.closeStreams()
			evs := r.waitKind(event.KindPermissionResolved, 1)
			if _, expired := cards(t, evs); !slices.Equal(expired, []string{"per_1"}) {
				t.Errorf("expired %v, want the child's card", expired)
			}
			if n := strings.Count(strings.Join(f.pendingAskedSessions(), " "), child); n != 2 {
				t.Errorf("pending lists asked for %v, want the child's two once", f.pendingAskedSessions())
			}
		})
	}
}

// A child that ended its run waits on nobody: a stream break reads its pending lists only when the active list holds
// it (woken by the result of a persistent shell of its own, which the job list does not show) or cannot be read. Before,
// every child the run had ever seen cost two calls on the loop at each reconnect.
func TestStreamBreakSkipsPendingOfEndedChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		woken, unreadable bool
	}{{name: "idle"}, {name: "woken", woken: true}, {name: "active list unreadable", unreadable: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const child = "ses_child"
			f := newFake(t)
			f.messageList = withoutIdle(turnRecord(withPrompt(readMessageList(t))))
			if tc.woken {
				f.activeChildren = map[string]bool{child: true}
			}
			if tc.unreadable {
				// The first read, whether the parent runs, answers; the one for the idle child does not.
				f.activeStatusFor = func(n int) int {
					if n == 0 {
						return 0
					}
					return http.StatusInternalServerError
				}
			}
			f.onPrompt = func(_ int, prompt string) {
				f.push(jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": prompt}))
				f.push(jsonFrame("session.created", map[string]any{"sessionID": child, "parentID": f.sid}))
				f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
				f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
				f.push(jsonFrame("session.text.ended", map[string]any{"sessionID": f.sid,
					"assistantMessageID": "msg_a", "ordinal": 0, "text": "hi"}))
			}
			r := newRig(t, opts{serve: f})
			r.send("m1", "probe")
			waitFor(t, "the child ended", func() bool { return count(r.events(), event.KindAssistantText) == 1 })
			asked := func(id string) int {
				n := 0
				for _, s := range f.pendingAskedSessions() {
					if s == id {
						n++
					}
				}
				return n
			}
			f.closeStreams()
			if tc.woken || tc.unreadable {
				waitFor(t, "the child's lists read", func() bool { return asked(child) >= 2 })
				return
			}
			// A second break's reads come after the first break's are all done.
			waitFor(t, "the first break's lists read", func() bool { return asked(f.sid) >= 2 })
			f.closeStreams()
			waitFor(t, "the second break's lists read", func() bool { return asked(f.sid) >= 4 })
			if n := asked(child); n != 0 {
				t.Errorf("pending lists asked for %v, want the ended child left out", f.pendingAskedSessions())
			}
		})
	}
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

// A prompt delivered before its take-back arrives runs, though the take-back answers 204 and the message was reported
// not started: that run is stopped at its delivery, whichever way the message's turn ended.
func TestTakenBackAfterDeliveryStopped(t *testing.T) {
	t.Parallel()
	for name, dropped := range map[string]bool{"post unanswered": true, "delivery not seen in time": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.dropPromptFor = func(int) bool { return dropped }
			enqueueOnly(f)
			interrupts := 0
			f.beforeCancel = func() {
				f.mu.Lock()
				f.pending = nil
				f.mu.Unlock()
				interrupts = f.interruptCount()
				f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
				f.push(delivered(f, "msg_m1"))
			}
			o := opts{serve: f}
			if !dropped {
				o.deliverTimeout = 50 * time.Millisecond
			}
			r := newRig(t, o)
			r.send("m1", "one")
			if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 1)); te.ErrorCode != adapterkit.CodeStart {
				t.Fatalf("m1's turn.ended %+v, want not started", te)
			}
			r.waitKind(event.KindTurnStarted, 2)
			waitFor(t, "the stop of m1's run", func() bool { return f.interruptCount() > interrupts })
			f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
			te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 2))
			if te.Outcome != event.TurnOutcomeInterrupted {
				t.Errorf("the run's turn.ended %+v, want interrupted", te)
			}
		})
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

// The stream breaks while a muted report run winds down and the stopped child works on in a new round: the reconnect
// finds the parent idle and opens a turn for the child. The muted run's interrupted end still comes on the new stream,
// and must not end that turn as one the owner stopped.
func TestSubagentMutedEndAfterReconnect(t *testing.T) {
	t.Parallel()
	const child = "ses_child"
	r := subagentRigWith(t, opts{reportTimeout: time.Hour}, func(f *fakeServe) { launch(f, "call_sub", child) })
	f := r.f
	childText(f, child, "msg_c", "child at work")
	coverText(t, r, "msg_c:0")
	f.push(jsonFrame("session.execution.succeeded", map[string]any{"sessionID": child}))
	waitFor(t, "the child's end", func() bool { return len(jobReports(t, r.events(), event.KindTaskEnded)) == 1 })
	interrupts := f.interruptCount()
	f.mu.Lock()
	// The owner's stop finds nothing running; the stop of the report run stops it.
	f.interruptReplyFor = func(i int) bool { return i > interrupts }
	f.mu.Unlock()
	r.plainStop("i1")
	r.waitKind(event.KindTurnEnded, 2)
	f.push(childResult(f, child, "msg_res", "completed"))
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": f.sid}))
	waitFor(t, "the stop of the report run", func() bool { return f.interruptCount() == interrupts+2 })
	f.push(jsonFrame("session.execution.started", map[string]any{"sessionID": child}))
	// The child's row runs again: its start was read, and the muted run let it open no turn.
	waitFor(t, "the child's new round", func() bool {
		return len(jobReports(t, r.events(), event.KindTaskStarted)) == 2
	})
	f.mu.Lock()
	f.active = false
	f.activeChildren = map[string]bool{child: true}
	f.mu.Unlock()
	f.closeStreams()
	r.waitKind(event.KindTurnStarted, 3)
	f.push(jsonFrame("session.execution.interrupted", map[string]any{"sessionID": f.sid, "reason": "user"}))
	if te := lastTurnEnded(t, r.waitKind(event.KindTurnEnded, 3)); te.Outcome != event.TurnOutcomeCompleted {
		t.Errorf("turn.ended %+v, want it not interrupted: the owner stopped another run", te)
	}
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
		f.activeChildren = map[string]bool{child: true}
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
				f.activeChildren = map[string]bool{child: true}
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

// deepseekModels is a model list that holds the recorded turns' model.
var deepseekModels = []map[string]any{{"id": "deepseek/deepseek-flash", "modelID": "deepseek-flash",
	"providerID": "deepseek", "limit": map[string]any{"context": 1048576, "output": 8000}}}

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

// pendingAskedSessions are the sessions whose pending request lists were read, in order.
func (f *fakeServe) pendingAskedSessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.pendingAsked)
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

// recordTrigger is the synthetic item a run the server started was delivered for.
func recordTrigger(id string) map[string]any {
	return map[string]any{"id": id, "type": "synthetic",
		"metadata": map[string]any{"source": "shell", "jobID": "sh_other", "state": "completed", "exit": 0}}
}

// plainStop sends the owner's stop of the open turn.
func (r *rig) plainStop(id string) {
	r.t.Helper()
	if _, err := r.h.Command(command(r.t, id, event.CmdTurnInterrupt, event.TurnInterrupt{})); err != nil {
		r.t.Fatal(err)
	}
}

// childResult is the item the server enqueues for the parent with a subagent's result.
func childResult(f *fakeServe, child, inbox, state string) string {
	return jsonFrame("session.inbox.enqueued", map[string]any{"inboxID": inbox, "sessionID": f.sid,
		"item": map[string]any{"type": "synthetic", "delivery": "steer", "payload": map[string]any{
			"text":     "<background-result kind=\"subagent\">\n</background-result>",
			"metadata": map[string]any{"source": "subagent", "childID": child, "agent": "General", "state": state}}}})
}

// dropJobOnStop takes a child off the job list and the active list once the child's interrupt was answered, as the
// server's lists drop a stopped child.
func (f *fakeServe) dropJobOnStop() {
	f.onChildInterrupt = func(session string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.activeChildren, session)
		f.jobs = slices.DeleteFunc(slices.Clone(f.jobs), func(j map[string]any) bool { return j["id"] == session })
	}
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

// idleEntry is the record's execution end.
func idleEntry(id, outcome string) map[string]any {
	return map[string]any{"id": id, "type": "idle", "outcome": outcome, "time": map[string]any{"created": 3}}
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

// delivered is the frame that says the server took the inbox item into the running execution.
func delivered(f *fakeServe, inbox string) string {
	return jsonFrame("session.inbox.delivered", map[string]any{"sessionID": f.sid, "inboxID": inbox})
}
