package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
)

const (
	idA        = "0190a1b2-c3d4-7e5f-8a9b-0123456789ab" // hostA's session
	idB        = "0190a1b2-c3d4-7e5f-8a9b-bbbbbbbbbbbb" // hostB's session
	idArchived = "0190a1b2-c3d4-7e5f-8a9b-cccccccccccc"
	domain     = "example.com"
	flowOrigin = "https://flow.example.com"
)

// fakeStore holds sessions; calls counts GetByShortID (nil: not counted); afterRead, when it holds a func, runs
// between GetByShortID's read and its answer.
type fakeStore struct {
	m         map[string]sessions.Session
	calls     *int
	afterRead *func()
}

func (f fakeStore) Get(_ context.Context, id string) (sessions.Session, error) {
	se, ok := f.m[id]
	if !ok {
		return sessions.Session{}, fmt.Errorf("%w: session %s", sessions.ErrNotFound, id)
	}
	return se, nil
}

func (f fakeStore) GetByShortID(_ context.Context, short string) ([]sessions.Session, error) {
	if f.calls != nil {
		*f.calls++
	}
	var out []sessions.Session
	for id, se := range f.m {
		if strings.HasSuffix(id, "-"+short) {
			out = append(out, se)
		}
	}
	if f.afterRead != nil && *f.afterRead != nil {
		(*f.afterRead)()
	}
	return out, nil
}

type fakeSandbox struct {
	api   flowdproto.API
	err   error
	calls atomic.Int32
	// onWarm, when set, runs once at the next Warm: after the request's session lookup, before it records anything.
	onWarm func()
}

func (f *fakeSandbox) Warm(context.Context) (flowdproto.API, error) {
	f.calls.Add(1)
	if h := f.onWarm; h != nil {
		f.onWarm = nil
		h()
	}
	return f.api, f.err
}

type touches struct {
	mu sync.Mutex
	n  map[string]int
}

func (t *touches) Touch(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.n[id]++
}

func (t *touches) count(id string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n[id]
}

type rig struct {
	s       *Service
	store   fakeStore
	fake    *flowdfake.Fake
	sb      *fakeSandbox
	touches *touches
}

func newRig(t *testing.T) *rig {
	t.Helper()
	archived := time.Now()
	store := fakeStore{m: map[string]sessions.Session{
		idA:        {ID: idA},
		idB:        {ID: idB},
		idArchived: {ID: idArchived, ArchivedAt: &archived},
	}}
	fake := flowdfake.New()
	sb := &fakeSandbox{api: fake}
	tc := &touches{n: map[string]int{}}
	store.calls, store.afterRead = new(int), new(func())
	s, err := New(Options{Domain: domain, Scheme: "https", FlowOrigins: []string{flowOrigin},
		DropCookies: []string{"authelia_session"},
		Secret:      strings.Repeat("s", 32), Sessions: store, Sandbox: sb, Activity: tc,
		Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{s: s, store: store, fake: fake, sb: sb, touches: tc}
}

// call runs one API handler with the path values set.
func (r *rig) call(h func(http.ResponseWriter, *http.Request), method, id, port, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/sessions/"+id+"/previews", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("sessionId", id)
	if port != "" {
		req.SetPathValue("port", port)
	}
	w := httptest.NewRecorder()
	h(w, req)
	return w
}

func errCode(t *testing.T, w *httptest.ResponseRecorder) apitypes.ErrorCode {
	t.Helper()
	var e apitypes.Error
	_ = json.Unmarshal(w.Body.Bytes(), &e)
	return e.Code
}

func TestListPreviews_merges(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	r.fake.SetPorts([]flowdproto.Listener{
		{Port: 3000, Session: idA, Process: "node"},
		{Port: 4000, Session: idB, Process: "vite"},
		{Port: 5432, Process: "postgres"},
		{Port: 8000, Session: idB, Process: "python"},
	})
	if w := r.call(api.OpenPreview, "POST", idA, "", `{"port":9000}`); w.Code != http.StatusCreated {
		t.Fatalf("open 9000: %d %s", w.Code, w.Body)
	}
	// Opened by hand while another session's listener holds it: listed, listening, not shared.
	if w := r.call(api.OpenPreview, "POST", idA, "", `{"port":8000}`); w.Code != http.StatusCreated {
		t.Fatalf("open 8000: %d %s", w.Code, w.Body)
	}
	w := r.call(api.ListPreviews, "GET", idA, "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	var got apitypes.PreviewList
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	u := func(port int) string { return fmt.Sprintf("https://preview-0123456789ab-%d.example.com", port) }
	want := []apitypes.Preview{
		{Port: 3000, URL: u(3000), Listening: true, Process: "node"},
		{Port: 5432, URL: u(5432), Listening: true, Shared: true, Process: "postgres"},
		{Port: 8000, URL: u(8000), Listening: true, Process: "python"},
		{Port: 9000, URL: u(9000)},
	}
	if fmt.Sprint(got.Items) != fmt.Sprint(want) {
		t.Errorf("items\n got %+v\nwant %+v", got.Items, want)
	}
	// The other session sees its own and the shared one, never A's opened ports.
	w = r.call(api.ListPreviews, "GET", idB, "", "")
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if len(got.Items) != 3 || got.Items[0].Port != 4000 || got.Items[1].Port != 5432 || got.Items[2].Port != 8000 {
		t.Errorf("session B: %+v", got.Items)
	}
}

// A stray listener is flagged in every session that did not open it, by a ticket or by hand, and never shared; a
// ticket opens it only while it lives, and one for any other port lists nothing.
func TestListPreviews_stray(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	r.fake.SetPorts([]flowdproto.Listener{
		{Port: 3000, Session: idA, Process: "node"},
		{Port: 5432, Process: "postgres"},
		{Port: 8765, Process: "python3", Stray: true},
	})
	check := func(when, id string, want ...apitypes.Preview) {
		t.Helper()
		w := r.call(api.ListPreviews, "GET", id, "", "")
		var got apitypes.PreviewList
		if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != http.StatusOK || err != nil {
			t.Fatalf("%s: list: %d %s", when, w.Code, w.Body)
		}
		for i := range want {
			want[i].URL = r.s.item(id, want[i].Port).URL
		}
		if fmt.Sprint(got.Items) != fmt.Sprint(want) {
			t.Errorf("%s, session %s:\n got %+v\nwant %+v", when, id, got.Items, want)
		}
	}
	ticket := func(id, port string) {
		t.Helper()
		if w := r.call(api.CreatePreviewTicket, "POST", id, port, ""); w.Code != http.StatusOK {
			t.Fatalf("ticket for %s: %d %s", port, w.Code, w.Body)
		}
	}
	node := apitypes.Preview{Port: 3000, Listening: true, Process: "node"}
	postgres := apitypes.Preview{Port: 5432, Listening: true, Shared: true, Process: "postgres"}
	python := apitypes.Preview{Port: 8765, Listening: true, Process: "python3"}

	flagged := python
	flagged.Stray = true

	check("unopened", idA, node, postgres, flagged)
	check("unopened", idB, postgres, flagged)

	ticket(idA, "9000")
	ticket(idB, "5432")
	check("after tickets for other ports", idA, node, postgres, flagged)
	check("after tickets for other ports", idB, postgres, flagged)

	ticket(idA, "8765")
	check("after A's ticket", idA, node, postgres, python)
	check("after A's ticket", idB, postgres, flagged)
	r.s.mu.Lock()
	n := len(r.s.opened)
	r.s.mu.Unlock()
	if n != 0 {
		t.Errorf("tickets opened ports by hand in %d sessions", n)
	}

	// A failed scan, or a flowd without one, says nothing about the stray: it stays opened.
	for _, broken := range []flowdproto.API{scanFails{r.fake, flowdproto.ErrUnavailable}, noScan{r.fake}} {
		r.s.dropWarm(r.fake)
		r.sb.api = broken
		_ = r.call(api.ListPreviews, "GET", idA, "", "")
		r.s.dropWarm(broken)
	}
	r.sb.api = r.fake
	check("after failed scans", idA, node, postgres, python)

	// It exits: A lists nothing for its port, nor another session's listener that takes it; the next stray on it
	// starts unopened.
	r.fake.SetPorts(nil)
	check("exited", idA)
	r.s.mu.Lock()
	_, kept := r.s.strays[idA]
	r.s.mu.Unlock()
	if kept {
		t.Error("an exited stray is kept")
	}
	r.fake.SetPorts([]flowdproto.Listener{{Port: 8765, Session: idB, Process: "node"}})
	check("taken by B", idA)
	r.fake.SetPorts([]flowdproto.Listener{{Port: 8765, Process: "python3", Stray: true}})
	check("a new stray", idA, flagged)

	// A session's listener takes the port without a list in between.
	r.s.openStray(idA, 8765, 0)
	check("opened again", idA, python)
	r.fake.SetPorts([]flowdproto.Listener{{Port: 8765, Session: idB, Process: "node"}})
	check("taken by B while opened", idA)
	r.fake.SetPorts([]flowdproto.Listener{{Port: 8765, Process: "python3", Stray: true}})

	if w := r.call(api.OpenPreview, "POST", idB, "", `{"port":8765}`); w.Code != http.StatusCreated {
		t.Fatalf("open: %d %s", w.Code, w.Body)
	}
	check("opened by hand", idB, python)
}

// A stray's ticket racing the session's archive opens nothing.
func TestCreatePreviewTicket_strayForgotten(t *testing.T) {
	r := newRig(t)
	r.fake.SetPorts([]flowdproto.Listener{{Port: 8765, Stray: true}})
	r.sb.onWarm = func() { r.s.Forget(idA) }
	w := r.call(r.s.API().CreatePreviewTicket, "POST", idA, "8765", "")
	if errCode(t, w) != apitypes.ErrorCodeSessionArchived {
		t.Errorf("ticket racing the archive: %d %s", w.Code, w.Body)
	}
	r.s.mu.Lock()
	opened, left := len(r.s.strays), len(r.s.forgotten)
	r.s.mu.Unlock()
	if opened != 0 || left != 0 {
		t.Errorf("%d sessions with opened strays,%d forgotten entries left", opened, left)
	}
}

type noScan struct{ flowdproto.API }

func (noScan) Ports(context.Context) ([]flowdproto.Listener, error) {
	return nil, fmt.Errorf("%w: old flowd", flowdclient.ErrUnsupported)
}

func TestListPreviews_refusals(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	if w := r.call(api.ListPreviews, "GET", "0190a1b2-c3d4-7e5f-8a9b-dddddddddddd", "", ""); w.Code != http.StatusNotFound {
		t.Errorf("unknown session: %d", w.Code)
	}
	if w := r.call(api.ListPreviews, "GET", idArchived, "", ""); errCode(t, w) != apitypes.ErrorCodeSessionArchived {
		t.Errorf("archived session: %d %s", w.Code, w.Body)
	}

	r.sb.api, r.sb.err = nil, sandboxes.ErrNotWarm
	for name, h := range map[string]func(http.ResponseWriter, *http.Request){
		"list": api.ListPreviews, "open": api.OpenPreview, "ticket": api.CreatePreviewTicket} {
		w := r.call(h, "POST", idA, "3000", `{"port":3000}`)
		if w.Code != http.StatusServiceUnavailable || errCode(t, w) != apitypes.ErrorCodeSandboxUnavailable {
			t.Errorf("%s, not warm: %d %s", name, w.Code, w.Body)
		}
	}

	// A flowd without the port scan lists nothing but the opened ports.
	r.sb.api, r.sb.err = noScan{r.fake}, nil
	w := r.call(api.ListPreviews, "GET", idA, "", "")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"items":[]}` {
		t.Errorf("no scan: %d %s", w.Code, w.Body)
	}
}

func TestOpenPreview_port(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	for _, body := range []string{`{"port":0}`, `{"port":65536}`, `{"port":-1}`, `{}`} {
		if w := r.call(api.OpenPreview, "POST", idA, "", body); errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
	w := r.call(api.OpenPreview, "POST", idA, "", `{"port":65535}`)
	var p apitypes.Preview
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if w.Code != http.StatusCreated || p.Port != 65535 || p.Listening || p.URL != "https://preview-0123456789ab-65535.example.com" {
		t.Errorf("open: %d %+v", w.Code, p)
	}
	// Nothing listens on it: the answer says so, not by leaving the field out.
	if !strings.Contains(w.Body.String(), `"listening":false`) {
		t.Errorf("open, not listening: %s", w.Body)
	}
}

// A ticket for a port another session's listener holds is refused like an unknown preview; this session's, a shared
// one and one nobody listens on are not.
func TestCreatePreviewTicket_otherSession(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	r.fake.SetPorts([]flowdproto.Listener{
		{Port: 3000, Session: idA},
		{Port: 4000, Session: idB},
		{Port: 5432},
	})
	if w := r.call(api.CreatePreviewTicket, "POST", idA, "4000", ""); w.Code != http.StatusNotFound ||
		errCode(t, w) != apitypes.ErrorCodeNotFound {
		t.Errorf("another session's port: %d %s", w.Code, w.Body)
	}
	for _, port := range []string{"3000", "5432", "9000"} {
		if w := r.call(api.CreatePreviewTicket, "POST", idA, port, ""); w.Code != http.StatusOK {
			t.Errorf("port %s: %d %s", port, w.Code, w.Body)
		}
	}
	if w := r.call(api.CreatePreviewTicket, "POST", idB, "4000", ""); w.Code != http.StatusOK {
		t.Errorf("own port of session B: %d %s", w.Code, w.Body)
	}
}

func TestCreatePreviewTicket(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	for _, port := range []string{"00", "65536", "03000", "-1", "x"} {
		if w := r.call(api.CreatePreviewTicket, "POST", idA, port, ""); errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("port %q: %d", port, w.Code)
		}
	}
	if w := r.call(api.CreatePreviewTicket, "POST", idArchived, "3000", ""); errCode(t, w) != apitypes.ErrorCodeSessionArchived {
		t.Errorf("archived: %d", w.Code)
	}
	w := r.call(api.CreatePreviewTicket, "POST", idA, "3000", "")
	var tk apitypes.PreviewTicket
	_ = json.Unmarshal(w.Body.Bytes(), &tk)
	u, err := url.Parse(tk.URL)
	if w.Code != http.StatusOK || err != nil || u.Scheme != "https" || u.Host != hostA || u.Path != ticketPath ||
		u.Query().Get("t") == "" || time.Until(tk.ExpiresAt) > TicketTTL {
		t.Fatalf("ticket: %d %+v", w.Code, tk)
	}
	if to, ok := r.s.tickets.Redeem(u.Query().Get("t"), hostA); !ok || to != "/" {
		t.Errorf("the ticket does not redeem on its host: %q, %v", to, ok)
	}
}

// Port 0 (the session's files) takes a ticket, never checked against the port scan; to is where the redeem lands,
// and only a path on the preview host is accepted.
func TestCreatePreviewTicket_files(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	r.fake.SetPorts([]flowdproto.Listener{{Port: 0, Session: idB}})
	ticket := func(port, to string, set bool) *httptest.ResponseRecorder {
		target := "/api/sessions/" + idA + "/previews/" + port + "/ticket"
		if set {
			target += "?to=" + url.QueryEscape(to)
		}
		req := httptest.NewRequest("POST", target, nil)
		req.SetPathValue("sessionId", idA)
		req.SetPathValue("port", port)
		w := httptest.NewRecorder()
		api.CreatePreviewTicket(w, req)
		return w
	}
	const files = "preview-0123456789ab-0.example.com"
	w := ticket("0", "/repo/docs/index.html?v=2", true)
	var tk apitypes.PreviewTicket
	_ = json.Unmarshal(w.Body.Bytes(), &tk)
	u, err := url.Parse(tk.URL)
	if w.Code != http.StatusOK || err != nil || u.Host != files || u.Path != ticketPath || len(u.Query()) != 1 {
		t.Fatalf("files ticket: %d %s", w.Code, w.Body)
	}
	if to, ok := r.s.tickets.Redeem(u.Query().Get("t"), files); !ok || to != "/repo/docs/index.html?v=2" {
		t.Errorf("redeem: %q, %v", to, ok)
	}
	if w := ticket("3000", "/a", true); w.Code != http.StatusOK {
		t.Errorf("a port with to: %d %s", w.Code, w.Body)
	}
	for _, to := range []string{"", "a", "//evil.example", "https://evil.example/", `/\evil.example`, "/a\r\nb",
		"/a\x00", "/" + strings.Repeat("a", maxTo)} {
		if w := ticket("0", to, true); w.Code != http.StatusBadRequest || errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("to %q: %d %s", to, w.Code, w.Body)
		}
	}
}

func TestDevURLs(t *testing.T) {
	s, err := New(Options{Domain: "localhost", Scheme: "http", Port: "8080", Sessions: fakeStore{},
		Sandbox: &fakeSandbox{}})
	if err != nil {
		t.Fatal(err)
	}
	if p := s.item(idA, 5173); p.URL != "http://preview-0123456789ab-5173.localhost:8080" {
		t.Errorf("dev URL %q", p.URL)
	}
	if s.cookies.Name() != DevCookieName {
		t.Errorf("dev cookie %q", s.cookies.Name())
	}
}

type scanFails struct {
	flowdproto.API
	err error
}

func (f scanFails) Ports(context.Context) ([]flowdproto.Listener, error) { return nil, f.err }

// flowd's own error answer on a warm sandbox is upstream; one that cannot be reached (or is busy) is
// sandbox_unavailable, the answer that offers to start the sandbox.
func TestListPreviews_scanErrors(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	for _, tc := range []struct {
		name string
		err  error
		want apitypes.ErrorCode
	}{
		{"flowd error answer", &flowdclient.Error{Status: 500, Body: flowdproto.ErrorBody{Code: "internal"}},
			apitypes.ErrorCodeUpstream},
		{"flowd busy", &flowdclient.Error{Status: 503, Body: flowdproto.ErrorBody{Code: flowdproto.CodeBusy}},
			apitypes.ErrorCodeSandboxUnavailable},
		{"transport", fmt.Errorf("%w: dial tcp: refused", flowdproto.ErrUnavailable), apitypes.ErrorCodeSandboxUnavailable},
	} {
		r.s.dropWarm(r.sb.api) // a new flowd, not the one the list cached
		r.sb.api = scanFails{r.fake, tc.err}
		if w := r.call(api.ListPreviews, "GET", idA, "", ""); errCode(t, w) != tc.want {
			t.Errorf("%s: %d %s, want %s", tc.name, w.Code, w.Body, tc.want)
		}
	}
}

// The poll meeting a sandbox that stops or comes up is routine, its access line at info (no log dot); a flowd that
// answers an error, or a Warm that fails otherwise, stays at error.
func TestListPreviews_routineAccessLevel(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	r := newRig(t)
	api := r.s.API()
	h := httpapi.New(httpapi.Options{Static: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		req.SetPathValue("sessionId", idA)
		api.ListPreviews(w, req)
	})})
	for _, tc := range []struct {
		name     string
		api      flowdproto.API
		warmErr  error
		gone     bool
		level    string
		wantCode int
	}{
		{"not warm", nil, sandboxes.ErrNotWarm, false, "INFO", http.StatusServiceUnavailable},
		{"being brought up", nil, fmt.Errorf("%w (being brought up)", sandboxes.ErrMayRun), false, "INFO",
			http.StatusServiceUnavailable},
		{"client left", nil, context.Canceled, true, "INFO", http.StatusServiceUnavailable},
		{"no sandbox", nil, sandboxes.ErrNotFound, false, "ERROR", http.StatusServiceUnavailable},
		{"warm fails", nil, errors.New("incus: refused"), false, "ERROR", http.StatusServiceUnavailable},
		{"flowd gone", scanFails{r.fake, fmt.Errorf("%w: dial tcp: refused", flowdproto.ErrUnavailable)}, nil, false,
			"INFO", http.StatusServiceUnavailable},
		{"flowd garbled answer", scanFails{r.fake, errors.New("decode ports: unexpected EOF")}, nil, false, "ERROR",
			http.StatusServiceUnavailable},
		{"flowd error answer", scanFails{r.fake, &flowdclient.Error{Status: 500,
			Body: flowdproto.ErrorBody{Code: "internal"}}}, nil, false, "ERROR", http.StatusBadGateway},
	} {
		r.s.dropWarm(r.sb.api)
		r.sb.api, r.sb.err = tc.api, tc.warmErr
		buf.Reset()
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/previews", nil)
		if tc.gone {
			ctx, cancel := context.WithCancel(req.Context())
			cancel()
			req = req.WithContext(ctx)
		}
		h.ServeHTTP(w, req)
		if w.Code != tc.wantCode || !strings.Contains(buf.String(), "level="+tc.level+" msg=http_request") {
			t.Errorf("%s: %d, logged %q, want %s", tc.name, w.Code, buf.String(), tc.level)
		}
	}
}

// The polled list asks Warm once per warmTTL; a flowd it cannot reach is dropped, so the next list asks again.
func TestListPreviews_warmCached(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	for range 2 {
		if w := r.call(api.ListPreviews, "GET", idA, "", ""); w.Code != http.StatusOK {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}
	}
	if n := r.sb.calls.Load(); n != 1 {
		t.Errorf("two lists within warmTTL: %d Warm calls, want 1", n)
	}
	r.s.dropWarm(r.sb.api)
	r.sb.api = scanFails{r.fake, fmt.Errorf("%w: dial tcp: refused", flowdproto.ErrUnavailable)}
	for range 2 {
		_ = r.call(api.ListPreviews, "GET", idA, "", "")
	}
	if n := r.sb.calls.Load(); n != 3 {
		t.Errorf("unreachable flowd: %d Warm calls, want 3", n)
	}
	// Opening a port asks Warm uncached.
	r.sb.api = r.fake
	_ = r.call(api.ListPreviews, "GET", idA, "", "")
	before := r.sb.calls.Load()
	if w := r.call(api.OpenPreview, "POST", idA, "", `{"port":3000}`); w.Code != http.StatusCreated {
		t.Fatalf("open: %d %s", w.Code, w.Body)
	}
	if n := r.sb.calls.Load(); n != before+1 {
		t.Errorf("open: %d Warm calls, want %d", n, before+1)
	}
}

// A session found archived or gone loses its opened ports and Touch record; Touch records older than touchKeep go
// on the next touch.
func TestService_prunes(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	if w := r.call(api.OpenPreview, "POST", idA, "", `{"port":9000}`); w.Code != http.StatusCreated {
		t.Fatal(w.Code)
	}
	r.s.touch(idA, 0)
	r.s.touch(idB, 0)
	archived := time.Now()
	r.store.m[idA] = sessions.Session{ID: idA, ArchivedAt: &archived}
	r.call(api.ListPreviews, "GET", idA, "", "")
	r.s.mu.Lock()
	_, opened := r.s.opened[idA]
	_, touched := r.s.touched[idA]
	r.s.mu.Unlock()
	if opened || touched {
		t.Errorf("archived session kept: opened %v, touched %v", opened, touched)
	}

	gone := "0190a1b2-c3d4-7e5f-8a9b-eeeeeeeeeeee"
	r.s.mu.Lock()
	r.s.opened[gone] = map[int]bool{3000: true}
	r.s.mu.Unlock()
	r.call(api.ListPreviews, "GET", gone, "", "")
	r.s.mu.Lock()
	_, opened = r.s.opened[gone]
	r.s.mu.Unlock()
	if opened {
		t.Error("missing session's opened ports kept")
	}

	now = now.Add(touchKeep)
	r.s.touch("0190a1b2-c3d4-7e5f-8a9b-ffffffffffff", 0)
	r.s.mu.Lock()
	_, touched = r.s.touched[idB]
	n := len(r.s.touched)
	r.s.mu.Unlock()
	if touched || n != 1 {
		t.Errorf("old touch records kept: %d", n)
	}

	// The preview host's lookup of an archived session drops its state too.
	r.store.m[idB] = sessions.Session{ID: idB, ArchivedAt: &archived}
	r.s.mu.Lock()
	r.s.opened[idB] = map[int]bool{3000: true}
	r.s.mu.Unlock()
	if w := r.get(hostB, "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("archived host: %d", w.Code)
	}
	r.s.mu.Lock()
	_, opened = r.s.opened[idB]
	r.s.mu.Unlock()
	if opened {
		t.Error("archived session's opened ports kept after a host lookup")
	}
}

// An archive tells the service at once: the preview host's cached lookup goes with the session's state, so the next
// request answers as for an archived session instead of passing through until lookupTTL ends.
func TestService_Forget(t *testing.T) {
	r := newRig(t)
	if w := r.get(hostA, "/", true, nil); w.Code == http.StatusNotFound {
		t.Fatalf("live session: %d", w.Code)
	}
	r.s.mu.Lock()
	r.s.opened[idA] = map[int]bool{3000: true}
	r.s.strays[idA] = map[int]bool{8765: true}
	r.s.strays[idB] = map[int]bool{8765: true}
	r.s.mu.Unlock()
	archived := time.Now()
	r.store.m[idA] = sessions.Session{ID: idA, ArchivedAt: &archived}
	if w := r.get(hostA, "/", true, nil); w.Code == http.StatusNotFound {
		t.Fatalf("cached lookup expected before Forget: %d", w.Code)
	}
	r.s.Forget(idA)
	r.s.mu.Lock()
	_, opened := r.s.opened[idA]
	_, strays := r.s.strays[idA]
	_, others := r.s.strays[idB]
	r.s.mu.Unlock()
	if opened || strays {
		t.Errorf("kept: opened ports %v, opened strays %v", opened, strays)
	}
	if !others {
		t.Error("another session's opened strays dropped")
	}
	r.s.forget(idB) // the lookups' archived path
	r.s.mu.Lock()
	_, others = r.s.strays[idB]
	r.s.mu.Unlock()
	if others {
		t.Error("forget kept the opened strays")
	}
	if w := r.get(hostA, "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("after Forget: %d", w.Code)
	}
}

// A lookup whose store read predates the archive, with Forget landing before it caches, neither caches the stale
// live entry nor serves it: the archive wins.
func TestService_ForgetDuringLookup(t *testing.T) {
	r := newRig(t)
	archived := time.Now()
	*r.store.afterRead = func() {
		*r.store.afterRead = nil
		r.store.m[idA] = sessions.Session{ID: idA, ArchivedAt: &archived}
		r.s.Forget(idA)
	}
	if w := r.get(hostA, "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("request racing the archive: %d", w.Code)
	}
	r.s.mu.Lock()
	cached, left := len(r.s.shorts), len(r.s.forgotten)
	r.s.mu.Unlock()
	if cached != 0 || left != 0 {
		t.Errorf("cached %d lookups, %d forgotten entries left", cached, left)
	}
	if w := r.get(hostA, "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("next request: %d", w.Code)
	}
	// A Forget with no read in flight records nothing.
	r.s.Forget(idB)
	r.s.mu.Lock()
	left = len(r.s.forgotten)
	r.s.mu.Unlock()
	if left != 0 {
		t.Errorf("%d forgotten entries without a read in flight", left)
	}
}

// A request whose lookup passed before the archive's Forget records nothing for the session afterwards: no touch,
// no opened port, and Forget leaves nothing behind once it ended.
func TestService_ForgetBeforeTouchAndOpen(t *testing.T) {
	r := newRig(t)
	archive := func() {
		archived := time.Now()
		r.store.m[idA] = sessions.Session{ID: idA, ArchivedAt: &archived}
		r.s.Forget(idA)
	}
	r.sb.onWarm = archive
	r.get(hostA, "/", true, nil)
	r.s.mu.Lock()
	_, touched := r.s.touched[idA]
	left := len(r.s.forgotten)
	r.s.mu.Unlock()
	if touched || r.touches.count(idA) != 0 {
		t.Errorf("archived session touched: kept %v, activity %d", touched, r.touches.count(idA))
	}
	if left != 0 {
		t.Errorf("%d forgotten entries left", left)
	}

	r = newRig(t)
	r.sb.onWarm = archive
	w := r.call(r.s.API().OpenPreview, "POST", idA, "", `{"port":9000}`)
	if w.Code == http.StatusCreated || errCode(t, w) != apitypes.ErrorCodeSessionArchived {
		t.Errorf("open racing the archive: %d %s", w.Code, w.Body)
	}
	r.s.mu.Lock()
	_, opened := r.s.opened[idA]
	left = len(r.s.forgotten)
	r.s.mu.Unlock()
	if opened || left != 0 {
		t.Errorf("opened %v, %d forgotten entries left", opened, left)
	}
}

// rec records a request for id as serve does: the log taken inside a begin window, the request added after it.
func (r *rig) rec(id string, e previewRequest) {
	gen, end := r.s.begin()
	l := r.s.logFor(id, gen)
	end()
	r.s.record(id, l, e)
}

// readLog calls ReadPreviewLog with a query.
func (r *rig) readLog(id, query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/api/sessions/"+id+"/preview-log?"+query, nil)
	req.SetPathValue("sessionId", id)
	w := httptest.NewRecorder()
	r.s.API().ReadPreviewLog(w, req)
	return w
}

// The log is read from Flow's memory without asking the sandbox; after and tail are checked like the setup log's;
// a gone or archived session's log is dropped.
func TestReadPreviewLog(t *testing.T) {
	r := newRig(t)
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for i := range 300 {
		r.rec(idA, previewRequest{at: at, method: "GET", path: fmt.Sprintf("/m%d.js", i), port: 5173,
			status: 200, dur: 1500 * time.Microsecond})
	}
	for _, q := range []string{"after=x", "after=-1", "tail=0", "tail=1001", "tail=x", "after=1&tail=5", "errors=maybe"} {
		if w := r.readLog(idA, q); w.Code != http.StatusBadRequest || errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
	read := func(q string) apitypes.PreviewLog {
		t.Helper()
		w := r.readLog(idA, q)
		var l apitypes.PreviewLog
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &l) != nil {
			t.Fatalf("%s: %d %s", q, w.Code, w.Body)
		}
		return l
	}
	if l := read(""); len(l.Items) != 200 || l.Items[0].Seq != 101 {
		t.Errorf("default: %d items, first %+v", len(l.Items), l.Items[0])
	}
	l := read("tail=1")
	if want := (apitypes.PreviewRequest{Seq: 300, At: at, Method: "GET", Path: "/m299.js", Port: 5173, Status: 200,
		DurationMs: 1.5}); len(l.Items) != 1 || l.Items[0] != want {
		t.Errorf("tail=1: %+v", l.Items)
	}
	if l := read("after=298"); len(l.Items) != 2 || l.Items[0].Seq != 299 {
		t.Errorf("after=298: %+v", l.Items)
	}
	if l := read("after=300"); l.Items == nil || len(l.Items) != 0 {
		t.Errorf("after the last: %+v", l.Items)
	}
	// An empty or zero after is none: tail goes with it.
	for _, q := range []string{"after=&tail=5", "after=0&tail=5"} {
		if l := read(q); len(l.Items) != 5 || l.Items[0].Seq != 296 {
			t.Errorf("%s: %+v", q, l.Items)
		}
	}
	// The log is named, the same name on every read.
	if a, b := read("tail=1").Log, read("").Log; len(a) != 16 || a != b {
		t.Errorf("log %q then %q", a, b)
	}

	// errors=true reads the errors ring alone, after and tail on it; seq is shared.
	r.rec(idA, previewRequest{at: at, method: "POST", path: "/api/" + strings.Repeat("x", maxPath), port: 5173,
		status: 502})
	r.rec(idA, previewRequest{at: at, method: "GET", path: "/ok", port: 5173, status: 200})
	r.rec(idA, previewRequest{at: at, method: "GET", path: "/gone", port: 0, status: 404})
	if l := read("errors=true"); len(l.Items) != 2 || l.Items[0].Seq != 301 || l.Items[1].Seq != 303 {
		t.Errorf("errors: %+v", l.Items)
	} else if p := l.Items[0].Path; len(p) != maxPath+len("…") || !strings.HasSuffix(p, "…") {
		t.Errorf("long path stored as %d bytes", len(p))
	}
	if l := read("errors=true&tail=1"); len(l.Items) != 1 || l.Items[0].Seq != 303 {
		t.Errorf("errors tail=1: %+v", l.Items)
	}
	if l := read("errors=true&after=301"); len(l.Items) != 1 || l.Items[0].Path != "/gone" {
		t.Errorf("errors after=301: %+v", l.Items)
	}
	if l := read("errors=false&tail=1"); len(l.Items) != 1 || l.Items[0].Seq != 303 || l.Items[0].Path != "/gone" {
		t.Errorf("errors=false: %+v", l.Items)
	}
	if n := r.sb.calls.Load(); n != 0 {
		t.Errorf("Warm asked %d times", n)
	}

	if w := r.readLog("0190a1b2-c3d4-7e5f-8a9b-eeeeeeeeeeee", ""); w.Code != http.StatusNotFound {
		t.Errorf("unknown session: %d", w.Code)
	}
	archived := time.Now()
	r.store.m[idA] = sessions.Session{ID: idA, ArchivedAt: &archived}
	if w := r.readLog(idA, ""); w.Code != http.StatusOK ||
		strings.TrimSpace(w.Body.String()) != `{"log":"","items":[]}` {
		t.Errorf("archived: %d %s", w.Code, w.Body)
	}
	r.s.mu.Lock()
	_, kept := r.s.reqs[idA]
	r.s.mu.Unlock()
	if kept {
		t.Error("archived session's log kept")
	}
}

// Forget (the sessions area's Archived) drops a session's log. A request that began before it never makes the log
// again: one whose begin window saw the Forget gets no log, one that took the log before adds nothing once the
// session lost it. A request that begins after the Forget (the session is back, a later lookup passed) starts a new
// log under another name.
func TestForget_requestLog(t *testing.T) {
	r := newRig(t)
	r.rec(idB, previewRequest{status: 200})
	first, _ := r.s.requests(idB, 0, 0, false)

	gen, end := r.s.begin() // a request in flight: its lookup passed before the archive
	took := r.s.logFor(idB, gen)
	gen2, end2 := r.s.begin() // another, whose log is taken only after the archive
	r.s.Forget(idB)
	if logID, es := r.s.requests(idB, 0, 0, false); logID != "" || len(es) != 0 {
		t.Fatalf("Forget kept %q %d", logID, len(es))
	}
	if l := r.s.logFor(idB, gen2); l != nil {
		t.Error("a log made for a session forgotten since begin")
	}
	end2()
	end()
	r.s.record(idB, took, previewRequest{status: 200}) // the first request ends after the archive
	if logID, _ := r.s.requests(idB, 0, 0, false); logID != "" {
		t.Error("a request that outlived the archive made the log again")
	}

	r.rec(idB, previewRequest{status: 200})
	again, es := r.s.requests(idB, 0, 0, false)
	if again == "" || again == first || len(es) != 1 || es[0].seq != 1 {
		t.Errorf("a later request: log %q (was %q), %d entries", again, first, len(es))
	}
	// The lookups' archived path (forget) drops it too.
	r.s.forget(idB)
	if logID, _ := r.s.requests(idB, 0, 0, false); logID != "" {
		t.Error("forget kept the log")
	}
}

// A log unwritten for reqIdle goes on the next sweep, at most once per sweepEvery, from a record or a read.
func TestRequestLog_idleSweep(t *testing.T) {
	r := newRig(t)
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	r.rec(idA, previewRequest{status: 200})
	r.rec(idB, previewRequest{status: 200})
	now = now.Add(reqIdle - time.Minute)
	r.rec(idB, previewRequest{status: 200}) // B written since
	now = now.Add(time.Minute + time.Second)
	if logID, _ := r.s.requests(idB, 0, 0, false); logID == "" {
		t.Error("a log written within reqIdle dropped")
	}
	if logID, _ := r.s.requests(idA, 0, 0, false); logID != "" {
		t.Error("an idle log kept")
	}
	// Within sweepEvery of the last sweep nothing is looked at.
	now = now.Add(reqIdle + time.Hour)
	r.s.mu.Lock()
	r.s.sweptAt = now.Add(-sweepEvery + time.Second)
	r.s.mu.Unlock()
	if logID, _ := r.s.requests(idB, 0, 0, false); logID == "" {
		t.Error("swept within sweepEvery")
	}
	now = now.Add(time.Second)
	if logID, _ := r.s.requests(idB, 0, 0, false); logID != "" {
		t.Error("an idle log kept after sweepEvery")
	}
}
