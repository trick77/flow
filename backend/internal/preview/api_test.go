package preview

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/sessions"
)

const (
	idA        = "0190a1b2-c3d4-7e5f-8a9b-0123456789ab" // hostA's session
	idB        = "0190a1b2-c3d4-7e5f-8a9b-bbbbbbbbbbbb" // hostB's session
	idArchived = "0190a1b2-c3d4-7e5f-8a9b-cccccccccccc"
	domain     = "example.com"
)

type fakeStore struct{ m map[string]sessions.Session }

func (f fakeStore) Get(_ context.Context, id string) (sessions.Session, error) {
	se, ok := f.m[id]
	if !ok {
		return sessions.Session{}, fmt.Errorf("%w: session %s", sessions.ErrNotFound, id)
	}
	return se, nil
}

func (f fakeStore) GetByShortID(_ context.Context, short string) ([]sessions.Session, error) {
	var out []sessions.Session
	for id, se := range f.m {
		if strings.HasSuffix(id, "-"+short) {
			out = append(out, se)
		}
	}
	return out, nil
}

type fakeSandbox struct {
	api flowdproto.API
	err error
}

func (f *fakeSandbox) Warm(context.Context) (flowdproto.API, error) { return f.api, f.err }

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
	fake := flowdfake.New("sb")
	sb := &fakeSandbox{api: fake}
	tc := &touches{n: map[string]int{}}
	s, err := New(Options{Domain: domain, Scheme: "https", Secret: strings.Repeat("s", 32), Sessions: store,
		Sandbox: sb, Activity: tc, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{s: s, fake: fake, sb: sb, touches: tc}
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
	u := func(port int) string { return fmt.Sprintf("https://flow-0123456789ab-%d.example.com", port) }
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
	if w.Code != http.StatusCreated || p.Port != 65535 || p.Listening || p.URL != "https://flow-0123456789ab-65535.example.com" {
		t.Errorf("open: %d %+v", w.Code, p)
	}
}

func TestCreatePreviewTicket(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	for _, port := range []string{"0", "65536", "03000", "x"} {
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
	if !r.s.tickets.Redeem(u.Query().Get("t"), hostA) {
		t.Error("the ticket does not redeem on its host")
	}
}

func TestDevURLs(t *testing.T) {
	s, err := New(Options{Domain: "localhost", Scheme: "http", Port: "8080", Sessions: fakeStore{},
		Sandbox: &fakeSandbox{}})
	if err != nil {
		t.Fatal(err)
	}
	if p := s.item(idA, 5173); p.URL != "http://flow-0123456789ab-5173.localhost:8080" {
		t.Errorf("dev URL %q", p.URL)
	}
	if s.cookies.Name() != DevCookieName {
		t.Errorf("dev cookie %q", s.cookies.Name())
	}
}
