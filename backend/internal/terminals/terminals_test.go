package terminals

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/auth"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
	sbx "github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
)

const (
	sid = "0193f1e2-aaaa-7bbb-8ccc-0123456789ab"
	pid = "0193f1e2-bbbb-7bbb-8ccc-0123456789ab"
)

type sessionStore map[string]sessions.Session

func (s sessionStore) Get(_ context.Context, id string) (sessions.Session, error) {
	if se, ok := s[id]; ok {
		return se, nil
	}
	return sessions.Session{}, sessions.ErrNotFound
}

type projectStore map[string]projects.Project

func (s projectStore) Get(_ context.Context, id string) (projects.Project, error) {
	if p, ok := s[id]; ok {
		return p, nil
	}
	return projects.Project{}, projects.ErrNotFound
}

// fakeSandboxes hands out one flowd; warm false makes Warm fail (a stopped sandbox).
type fakeSandboxes struct {
	mu      sync.Mutex
	api     flowdproto.API
	warm    bool
	ensured int
}

func (s *fakeSandboxes) Ensure(context.Context) (flowdproto.API, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensured++
	s.warm = true
	return s.api, nil
}

func (s *fakeSandboxes) Warm(context.Context) (flowdproto.API, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.warm {
		return nil, sbx.ErrNotWarm
	}
	return s.api, nil
}

func (s *fakeSandboxes) Forget() {}

type rig struct {
	t    *testing.T
	fake *flowdfake.Fake
	sb   *fakeSandboxes
	srv  *httptest.Server
}

func newRig(t *testing.T) *rig {
	t.Helper()
	fake := flowdfake.New()
	sb := &fakeSandboxes{api: fake}
	a := &API{
		Sessions: sessionStore{sid: {ID: sid, ProjectID: pid, Name: "flaky-test", Provider: "claude", ClaudeAuth: "api_key"},
			"archived": {ID: "archived", ProjectID: pid, Name: "old", ArchivedAt: &time.Time{}},
			"ended":    {ID: "ended", ProjectID: pid, Name: "over", EndedAt: &time.Time{}}},
		Projects:  projectStore{pid: {ID: pid, Dir: "demo-p1"}},
		Sandboxes: sb,
	}
	// The real handler with the dev-mode guard: the same-origin rule the browser meets.
	srv := httptest.NewServer(httpapi.New(httpapi.Options{Guard: auth.Dev{}, Static: http.NotFoundHandler(),
		Areas: httpapi.Areas{Terminals: a}}))
	t.Cleanup(srv.Close)
	return &rig{t: t, fake: fake, sb: sb, srv: srv}
}

func (r *rig) post(body string) (*http.Response, map[string]any) {
	r.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, r.srv.URL+"/api/terminals", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func (r *rig) dial(id, query string) *websocket.Conn {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waittest.HangGuard)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(r.srv.URL, "http")+"/api/terminals/"+id+"/ws"+query,
		&websocket.DialOptions{HTTPHeader: http.Header{"Origin": {r.srv.URL}}})
	if err != nil {
		r.t.Fatal(err)
	}
	c.SetReadLimit(1 << 20)
	return c
}

func readUntil(t *testing.T, c *websocket.Conn, want string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waittest.HangGuard)
	defer cancel()
	var got string
	for !strings.Contains(got, want) {
		typ, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("read after %q: %v", got, err)
		}
		if typ == websocket.MessageBinary {
			got += string(b)
		}
	}
	return got
}

// closeOf reads until the connection ends and returns its close code and the text messages seen.
func closeOf(t *testing.T, c *websocket.Conn) (websocket.StatusCode, []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waittest.HangGuard)
	defer cancel()
	var texts []string
	for {
		typ, b, err := c.Read(ctx)
		if err != nil {
			return websocket.CloseStatus(err), texts
		}
		if typ == websocket.MessageText {
			texts = append(texts, string(b))
		}
	}
}

func TestCreate(t *testing.T) {
	r := newRig(t)
	body := `{"projectId":"` + pid + `","sessionId":"` + sid + `","cols":100,"rows":30}`
	resp, out := r.post(body)
	if resp.StatusCode != http.StatusCreated || out["id"] != "s-"+sid+"-1" || out["cwd"] != layout.SessionDir("demo-p1", "flaky-test") ||
		out["sessionId"] != sid || out["projectId"] != pid {
		t.Fatalf("create = %d %v", resp.StatusCode, out)
	}
	if r.sb.ensured != 1 {
		t.Fatalf("sandbox ensured %d times, want 1 (a stopped sandbox starts as for a message)", r.sb.ensured)
	}
	if ss := r.fake.SessionStates(); len(ss) != 0 {
		t.Fatalf("the session's agent was started: %+v", ss)
	}
	// Create again: the same terminal (attach), not a second one.
	if resp, out := r.post(body); resp.StatusCode != 201 || out["id"] != "s-"+sid+"-1" || len(r.fake.TerminalStates()) != 1 {
		t.Fatalf("create again = %d %v", resp.StatusCode, out)
	}
	if resp, out := r.post(`{"projectId":"` + pid + `","sessionId":"archived","cols":80,"rows":24}`); out["code"] != "session_archived" {
		t.Errorf("archived session: %d %v", resp.StatusCode, out)
	}
	if resp, out := r.post(`{"projectId":"` + pid + `","sessionId":"ended","cols":80,"rows":24}`); out["code"] != "session_archived" {
		t.Errorf("ended session: %d %v", resp.StatusCode, out)
	}
}

const wsGone = websocket.StatusCode(4404)

func TestAttach(t *testing.T) {
	r := newRig(t)
	id := "s-" + sid + "-1"
	if resp, _ := r.post(`{"projectId":"` + pid + `","sessionId":"` + sid + `","cols":80,"rows":24}`); resp.StatusCode != 201 {
		t.Fatal(resp.Status)
	}
	ctx := context.Background()
	a := r.dial(id, "?cols=100&rows=30")
	if got := r.fake.TerminalSize(id); got != (flowdproto.TerminalSize{Cols: 100, Rows: 30}) {
		t.Fatalf("size on attach = %+v", got)
	}
	if err := a.Write(ctx, websocket.MessageBinary, []byte("echo marker\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, a, "marker")
	if err := a.Write(ctx, websocket.MessageText, []byte(`{"resize":{"cols":120,"rows":40}}`)); err != nil {
		t.Fatal(err)
	}
	// One goroutine handles a's messages in order: the echo of later input proves the resize was handled.
	if err := a.Write(ctx, websocket.MessageBinary, []byte("echo resized\r")); err != nil {
		t.Fatal(err)
	}
	readUntil(t, a, "resized")
	if got := r.fake.TerminalSize(id); got != (flowdproto.TerminalSize{Cols: 120, Rows: 40}) {
		t.Fatalf("size after resize = %+v", got)
	}
	// A second tab gets the scrollback first.
	b := r.dial(id, "")
	readUntil(t, b, "marker")
	// The shell exits: an exit message, then a normal close.
	r.fake.ExitTerminal(id, 3)
	code, texts := closeOf(t, b)
	if code != websocket.StatusNormalClosure || len(texts) != 1 || texts[0] != `{"exit":{"code":3}}` {
		t.Fatalf("exit: %d %v", code, texts)
	}
	_ = a.CloseNow()
	// Restart (create again) and close: a later attach is told the terminal is gone.
	if resp, _ := r.post(`{"projectId":"` + pid + `","sessionId":"` + sid + `","cols":80,"rows":24}`); resp.StatusCode != 201 {
		t.Fatal(resp.Status)
	}
	req, _ := http.NewRequest(http.MethodDelete, r.srv.URL+"/api/terminals/"+id, nil)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusNoContent {
		t.Fatalf("close = %v %v", resp, err)
	}
	if code, _ := closeOf(t, r.dial(id, "")); code != wsGone {
		t.Fatalf("attach closed terminal: %d", code)
	}
}

func TestAttachRefusals(t *testing.T) {
	r := newRig(t)
	// Not warm: the sandbox is not started by an attach; the browser learns it from the close code.
	if code, _ := closeOf(t, r.dial("s-"+sid+"-1", "")); code != 4409 || r.sb.ensured != 0 {
		t.Fatalf("not warm: %d, ensured %d", code, r.sb.ensured)
	}
	r.sb.warm = true
	// An id this package never made: "gone" after the upgrade (a browser cannot read a refused handshake and would
	// retry forever).
	if code, _ := closeOf(t, r.dial("s-nope-1", "")); code != wsGone {
		t.Errorf("unknown id: close %d, want %d", code, wsGone)
	}
}

// Refusals name the field at fault.
func TestFieldNames(t *testing.T) {
	r := newRig(t)
	for body, field := range map[string]string{
		`{"projectId":"` + pid + `","sessionId":"` + sid + `","cols":0,"rows":24}`:   "cols",
		`{"projectId":"` + pid + `","sessionId":"` + sid + `","cols":80,"rows":999}`: "rows",
		`{"projectId":"` + pid + `","sessionId":"Bad.Session","cols":80,"rows":24}`:  "sessionId",
	} {
		if _, out := r.post(body); out["code"] != "invalid_request" || out["field"] != field {
			t.Errorf("%s: %v, want field %s", body, out, field)
		}
	}
}
