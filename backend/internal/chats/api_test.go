package chats

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/sandboxes"
)

// safeRecorder keeps a handler's answer while it writes it: a stream writes from its own goroutine.
type safeRecorder struct {
	mu   sync.Mutex
	h    http.Header
	code int
	body bytes.Buffer
}

func (r *safeRecorder) Header() http.Header {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.h == nil {
		r.h = http.Header{}
	}
	return r.h
}

func (r *safeRecorder) WriteHeader(code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.code == 0 {
		r.code = code
	}
}

func (r *safeRecorder) Write(b []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.code == 0 {
		r.code = http.StatusOK
	}
	return r.body.Write(b)
}

// Flush is the writer's, so ssewire's opens on it.
func (r *safeRecorder) Flush() {}

func (r *safeRecorder) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.body.String()
}

// The file route serves one bare .svg name of the chat's directory as an attachment a browser cannot read as
// anything else; anything else is not_found, and a sandbox that does not run is never started for it.
func TestReadChatFile(t *testing.T) {
	h := newHarness(t)
	h.fake.SetFiles("c1", map[string]string{"diagram.svg": "<svg/>", "notes.svg": "<svg>n</svg>"})
	if err := h.svc.Store.Insert(t.Context(), Chat{ID: "c1", Title: "Why?", CreatedAt: h.clock,
		UpdatedAt: h.clock}); err != nil {
		t.Fatal(err)
	}
	api := &API{Service: h.svc}
	read := func(name string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/chats/c1/files/"+name, nil)
		req.SetPathValue("chatId", "c1")
		req.SetPathValue("name", name)
		w := httptest.NewRecorder()
		api.ReadChatFile(w, req)
		return w
	}
	w := read("diagram.svg")
	if w.Code != http.StatusOK || w.Body.String() != "<svg/>" {
		t.Fatalf("file: %d %q", w.Code, w.Body)
	}
	for k, want := range map[string]string{
		"Content-Type":            "image/svg+xml",
		"Content-Security-Policy": "sandbox; default-src 'none'; style-src 'unsafe-inline'",
		"X-Content-Type-Options":  "nosniff",
		"Content-Disposition":     "attachment",
	} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for _, name := range []string{"x.svg.txt", "sub/x.svg", "..svg", ".hidden.svg", "a/../b.svg", "gone.svg", ""} {
		if w := read(name); w.Code != http.StatusNotFound {
			t.Errorf("name %q: %d", name, w.Code)
		}
	}
	// A sandbox that does not run answers 503, as the log and the attachments read.
	h.sbx.setWarm(sandboxes.ErrNotWarm)
	if w := read("diagram.svg"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("sandbox down: %d", w.Code)
	}
}

// The file route serves a live chat's file and nothing else: flowd holds files for every session id it knows and
// answers the read for those too, but a session's and a removed chat's .svg are not_found on this route.
func TestReadChatFile_onlyLiveChats(t *testing.T) {
	h := newHarness(t)
	h.fake.SetFiles("s1", map[string]string{"diagram.svg": "<svg>session</svg>"})
	h.fake.SetFiles("gone", map[string]string{"diagram.svg": "<svg>removed</svg>"})
	if err := h.svc.Store.Insert(t.Context(), Chat{ID: "gone", Title: "Why?", CreatedAt: h.clock,
		UpdatedAt: h.clock}); err != nil {
		t.Fatal(err)
	}
	if err := h.svc.Store.SetRemoved(t.Context(), "gone", h.clock); err != nil {
		t.Fatal(err)
	}
	api := &API{Service: h.svc}
	for _, id := range []string{"s1", "gone"} {
		req := httptest.NewRequest(http.MethodGet, "/api/chats/"+id+"/files/diagram.svg", nil)
		req.SetPathValue("chatId", id)
		req.SetPathValue("name", "diagram.svg")
		w := httptest.NewRecorder()
		api.ReadChatFile(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("id %q: %d %q, want not_found", id, w.Code, w.Body)
		}
	}
}

// The chat stream relays the log's events as the session stream does: frames carrying their seq as the id, and a
// reader that comes after a seq sees only what follows it. One whose chat is gone ends on its own.
func TestStreamChatEvents(t *testing.T) {
	h := newHarness(t)
	log, last := seededLog(t, "c1", event.TurnOutcomeCompleted)
	h.fake.Seed("c1", log, last)
	if err := h.svc.Store.Insert(t.Context(), Chat{ID: "c1", Title: "Why?", CreatedAt: h.clock,
		UpdatedAt: h.clock, Running: true}); err != nil {
		t.Fatal(err)
	}
	api := &API{Service: h.svc}
	stream := func(after string) (*safeRecorder, chan struct{}) {
		ctx, cancel := context.WithCancel(waittest.Context(t))
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/chats/c1/events?after="+after, nil)
		req.SetPathValue("chatId", "c1")
		w := &safeRecorder{}
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer cancel()
			api.StreamChatEvents(w, req)
		}()
		return w, done
	}
	w, _ := stream("2")
	waittest.For(t, "the events after 2", func() bool { return strings.Contains(w.text(), "id: 5") })
	if got := w.text(); !strings.Contains(got, "event: flow") || strings.Contains(got, "id: 2\n") {
		t.Errorf("stream after 2:\n%s", got)
	}

	// The chat goes away: the stream ends on its own, no request of the browser's.
	gone, gdone := stream("0")
	waittest.For(t, "the caught-up frame", func() bool { return strings.Contains(gone.text(), "stream.caught_up") })
	if err := h.svc.Store.Delete(t.Context(), "c1"); err != nil {
		t.Fatal(err)
	}
	if err := h.fake.StopSession(waittest.Context(t), "c1", true); err != nil {
		t.Fatal(err)
	}
	if err := h.fake.DropSessionLog(waittest.Context(t), "c1", flowdproto.SessionHistory{}); err != nil {
		t.Fatal(err)
	}
	<-gdone

	// A chat flowd does not know is not_found before the stream starts.
	req := httptest.NewRequestWithContext(waittest.Context(t), http.MethodGet, "/api/chats/gone/events", nil)
	req.SetPathValue("chatId", "gone")
	rec := httptest.NewRecorder()
	api.StreamChatEvents(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown chat: %d", rec.Code)
	}
}

// The follower lives on the server's context: net/http cancels the request's when its handler returns, and the chat
// must answer and stop its unit all the same. Handler-level, for both questions (the old bug left the chat running
// for ever).
func TestChatHandlers_followerOutlivesTheRequest(t *testing.T) {
	h := newHarness(t)
	h.fake.Script = askScript(t)
	h.start(t)
	api := &API{Service: h.svc}
	ask := func(body string, path string, id string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if id != "" {
			req.SetPathValue("chatId", id)
		}
		w := httptest.NewRecorder()
		if id == "" {
			api.CreateChat(w, req)
		} else {
			api.AskChat(w, req)
		}
		cancel() // the handler returned: net/http cancels the request's context now
		return w
	}
	reply := func(id, cmd string) {
		t.Helper()
		if _, err := h.fake.Command(t.Context(), command(t, cmd, id, event.CmdPermissionReply,
			event.PermissionReply{RequestID: "p1", Decision: event.ReplyDecisionAllowOnce})); err != nil {
			t.Fatal(err)
		}
	}
	w := ask(`{"text":"Why?"}`, "/api/chats", "")
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var c apitypes.Chat
	if err := json.Unmarshal(w.Body.Bytes(), &c); err != nil {
		t.Fatal(err)
	}
	reply(c.ID, "r1")
	got := h.waitRow(t, c.ID, "the answer", func(c Chat) bool { return !c.Running })
	if got.AnsweredSeq == 0 {
		t.Errorf("row %+v: no answer recorded", got)
	}
	if st, err := h.fake.Session(t.Context(), c.ID); err != nil || st.Unit != flowdproto.UnitInactive {
		t.Errorf("unit after the answer: %+v, %v", st, err)
	}
	// The next question, its request's context cancelled the same way.
	if w := ask(`{"text":"And?"}`, "/api/chats/"+c.ID+"/messages", c.ID); w.Code != http.StatusNoContent {
		t.Fatalf("ask: %d %s", w.Code, w.Body)
	}
	reply(c.ID, "r2")
	got = h.waitRow(t, c.ID, "the second answer", func(c Chat) bool { return !c.Running && c.AnsweredSeq > got.AnsweredSeq })
	if got.Failed {
		t.Errorf("row %+v", got)
	}
}
