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
	"sync/atomic"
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
	flowOrigin = "https://flow.example.com"
)

// fakeStore holds sessions; afterRead, when it holds a func, runs between GetByShortID's read and its answer.
type fakeStore struct {
	m         map[string]sessions.Session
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
}

func (f *fakeSandbox) Warm(context.Context) (flowdproto.API, error) {
	f.calls.Add(1)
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
	}, afterRead: new(func())}
	fake := flowdfake.New()
	sb := &fakeSandbox{api: fake}
	tc := &touches{n: map[string]int{}}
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

func TestListPreviews(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	r.fake.SetPorts([]flowdproto.Listener{
		{Port: 3000, Session: idA, Process: "node"},
		{Port: 4000, Session: idB, Process: "vite"},
		{Port: 5432, Process: "postgres"},
		{Port: 8000, Session: idB, Process: "python"},
	})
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
	}
	if fmt.Sprint(got.Items) != fmt.Sprint(want) {
		t.Errorf("items\n got %+v\nwant %+v", got.Items, want)
	}
	// The other session sees its own and the shared one, never A's.
	w = r.call(api.ListPreviews, "GET", idB, "", "")
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if len(got.Items) != 3 || got.Items[0].Port != 4000 || got.Items[1].Port != 5432 || got.Items[2].Port != 8000 {
		t.Errorf("session B: %+v", got.Items)
	}
}

// A stray listener is flagged in every session that did not open it and never shared; a ticket for it opens it in
// that session alone.
func TestListPreviews_stray(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	r.fake.SetPorts([]flowdproto.Listener{{Port: 8765, Process: "python3", Stray: true}})
	stray := func(id string) bool {
		t.Helper()
		w := r.call(api.ListPreviews, "GET", id, "", "")
		var got apitypes.PreviewList
		if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != http.StatusOK || err != nil || len(got.Items) != 1 ||
			got.Items[0].Shared {
			t.Fatalf("list: %d %s", w.Code, w.Body)
		}
		return got.Items[0].Stray
	}
	if !stray(idA) || !stray(idB) {
		t.Error("an unopened stray is not flagged")
	}
	if w := r.call(api.CreatePreviewTicket, "POST", idA, "8765", ""); w.Code != http.StatusOK {
		t.Fatalf("ticket: %d %s", w.Code, w.Body)
	}
	if stray(idA) || !stray(idB) {
		t.Errorf("after A's ticket: flagged in A %v, in B %v", stray(idA), stray(idB))
	}
}

func TestListPreviews_refusals(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	if w := r.call(api.ListPreviews, "GET", idArchived, "", ""); errCode(t, w) != apitypes.ErrorCodeSessionArchived {
		t.Errorf("archived session: %d %s", w.Code, w.Body)
	}
	r.sb.api, r.sb.err = nil, sandboxes.ErrNotWarm
	if w := r.call(api.ListPreviews, "GET", idA, "", ""); w.Code != http.StatusServiceUnavailable ||
		errCode(t, w) != apitypes.ErrorCodeSandboxUnavailable {
		t.Errorf("not warm: %d %s", w.Code, w.Body)
	}
}

// A ticket needs no step before it: the session's own listener and a stray both take one at once, and the stray's
// port is the session's from then on.
func TestCreatePreviewTicket_ownAndStray(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	r.fake.SetPorts([]flowdproto.Listener{
		{Port: 3000, Session: idA, Process: "node"},
		{Port: 8765, Process: "python3", Stray: true},
	})
	for _, port := range []string{"3000", "8765"} {
		w := r.call(api.CreatePreviewTicket, "POST", idA, port, "")
		var tk apitypes.PreviewTicket
		if err := json.Unmarshal(w.Body.Bytes(), &tk); w.Code != http.StatusOK || err != nil {
			t.Fatalf("port %s: %d %s", port, w.Code, w.Body)
		}
		u, err := url.Parse(tk.URL)
		if host := "preview-0123456789ab-" + port + ".example.com"; err != nil || u.Host != host {
			t.Errorf("port %s: ticket for %q, want host %s", port, tk.URL, host)
		}
	}
	w := r.call(api.ListPreviews, "GET", idA, "", "")
	var got apitypes.PreviewList
	if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != http.StatusOK || err != nil {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if len(got.Items) != 2 || got.Items[1].Port != 8765 || !got.Items[1].Listening || got.Items[1].Stray {
		t.Errorf("after the stray's ticket: %+v", got.Items)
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
}

func TestCreatePreviewTicket(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	if w := r.call(api.CreatePreviewTicket, "POST", idA, "03000", ""); errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
		t.Errorf("bad port: %d", w.Code)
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
	ticket := func(to string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/sessions/"+idA+"/previews/0/ticket?to="+url.QueryEscape(to), nil)
		req.SetPathValue("sessionId", idA)
		req.SetPathValue("port", "0")
		w := httptest.NewRecorder()
		api.CreatePreviewTicket(w, req)
		return w
	}
	const files = "preview-0123456789ab-0.example.com"
	w := ticket("/repo/docs/index.html?v=2")
	var tk apitypes.PreviewTicket
	_ = json.Unmarshal(w.Body.Bytes(), &tk)
	u, err := url.Parse(tk.URL)
	if w.Code != http.StatusOK || err != nil || u.Host != files || u.Path != ticketPath || len(u.Query()) != 1 {
		t.Fatalf("files ticket: %d %s", w.Code, w.Body)
	}
	if to, ok := r.s.tickets.Redeem(u.Query().Get("t"), files); !ok || to != "/repo/docs/index.html?v=2" {
		t.Errorf("redeem: %q, %v", to, ok)
	}
	if w := ticket("//evil.example"); w.Code != http.StatusBadRequest || errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
		t.Errorf("to on another host: %d %s", w.Code, w.Body)
	}
}

// A session found archived loses its opened strays and Touch record; Touch records older than touchKeep go on the
// next touch.
func TestService_prunes(t *testing.T) {
	r := newRig(t)
	api := r.s.API()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	r.s.now = func() time.Time { return now }
	r.fake.SetPorts([]flowdproto.Listener{{Port: 8765, Stray: true}})
	if w := r.call(api.CreatePreviewTicket, "POST", idA, "8765", ""); w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	r.s.mu.Lock()
	recorded := r.s.strays[idA][8765]
	r.s.mu.Unlock()
	if !recorded {
		t.Fatal("the ticket did not open the stray")
	}
	r.s.touch(idA, 0)
	r.s.touch(idB, 0)
	archived := time.Now()
	r.store.m[idA] = sessions.Session{ID: idA, ArchivedAt: &archived}
	r.call(api.ListPreviews, "GET", idA, "", "")
	r.s.mu.Lock()
	_, strays := r.s.strays[idA]
	_, touched := r.s.touched[idA]
	r.s.mu.Unlock()
	if strays || touched {
		t.Errorf("archived session kept: opened strays %v, touched %v", strays, touched)
	}

	now = now.Add(touchKeep)
	r.s.touch("0190a1b2-c3d4-7e5f-8a9b-ffffffffffff", 0)
	r.s.mu.Lock()
	n := len(r.s.touched)
	r.s.mu.Unlock()
	if n != 1 {
		t.Errorf("old touch records kept: %d", n)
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
	r.s.strays[idA] = map[int]bool{8765: true}
	r.s.mu.Unlock()
	r.rec(idA, previewRequest{status: 200})
	archived := time.Now()
	r.store.m[idA] = sessions.Session{ID: idA, ArchivedAt: &archived}
	r.s.Forget(idA)
	r.s.mu.Lock()
	_, strays := r.s.strays[idA]
	r.s.mu.Unlock()
	if strays {
		t.Error("Forget kept the opened strays")
	}
	if logID, _ := r.s.requests(idA, 0, 0, false); logID != "" {
		t.Error("Forget kept the request log")
	}
	if w := r.get(hostA, "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("after Forget: %d", w.Code)
	}
}

// A session found archived by another path than Forget (the list, no archive told) drops its host's cached lookup
// too: the preview host answers as archived at once, not after lookupTTL.
func TestService_foundArchivedDropsTheLookup(t *testing.T) {
	r := newRig(t)
	if w := r.get(hostA, "/", true, nil); w.Code == http.StatusNotFound {
		t.Fatalf("live session: %d", w.Code)
	}
	archived := time.Now()
	r.store.m[idA] = sessions.Session{ID: idA, ArchivedAt: &archived}
	if w := r.call(r.s.API().ListPreviews, "GET", idA, "", ""); errCode(t, w) != apitypes.ErrorCodeSessionArchived {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	if w := r.get(hostA, "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("preview host after the list found it archived: %d", w.Code)
	}
}

// An ended session serves no preview: whatever listens on its port by now is another session's.
func TestPreview_ended(t *testing.T) {
	r := newRig(t)
	ended := time.Now()
	r.store.m[idA] = sessions.Session{ID: idA, EndedAt: &ended}
	api := r.s.API()
	if w := r.call(api.ListPreviews, "GET", idA, "", ""); errCode(t, w) != apitypes.ErrorCodeSessionArchived {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	if w := r.call(api.CreatePreviewTicket, "POST", idA, "9000", ""); errCode(t, w) != apitypes.ErrorCodeSessionArchived {
		t.Errorf("ticket: %d %s", w.Code, w.Body)
	}
	if w := r.get(hostA, "/", true, nil); w.Code != http.StatusNotFound {
		t.Errorf("preview host: %d", w.Code)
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

// The log is read from Flow's memory without asking the sandbox; tail, after and errors cut it.
func TestReadPreviewLog(t *testing.T) {
	r := newRig(t)
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for i := range 10 {
		r.rec(idA, previewRequest{at: at, method: "GET", path: fmt.Sprintf("/m%d.js", i), port: 5173,
			status: 200, dur: 1500 * time.Microsecond})
	}
	r.rec(idA, previewRequest{at: at, method: "GET", path: "/gone", port: 0, status: 404})
	if w := r.readLog(idA, "tail=x"); w.Code != http.StatusBadRequest || errCode(t, w) != apitypes.ErrorCodeInvalidRequest {
		t.Errorf("tail=x: %d %s", w.Code, w.Body)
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
	l := read("tail=2")
	if want := (apitypes.PreviewRequest{Seq: 10, At: at, Method: "GET", Path: "/m9.js", Port: 5173, Status: 200,
		DurationMs: 1.5}); len(l.Items) != 2 || l.Items[0] != want || len(l.Log) != 16 {
		t.Errorf("tail=2: %+v", l)
	}
	if l := read("after=9"); len(l.Items) != 2 || l.Items[0].Seq != 10 {
		t.Errorf("after=9: %+v", l.Items)
	}
	if l := read("errors=true"); len(l.Items) != 1 || l.Items[0].Path != "/gone" {
		t.Errorf("errors: %+v", l.Items)
	}
	if n := r.sb.calls.Load(); n != 0 {
		t.Errorf("Warm asked %d times", n)
	}
}

// A log unwritten for reqIdle goes on the next sweep.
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
		err  error
		want apitypes.ErrorCode
	}{
		{&flowdclient.Error{Status: 500, Body: flowdproto.ErrorBody{Code: "internal"}}, apitypes.ErrorCodeUpstream},
		{&flowdclient.Error{Status: 503, Body: flowdproto.ErrorBody{Code: flowdproto.CodeBusy}},
			apitypes.ErrorCodeSandboxUnavailable},
		{fmt.Errorf("%w: dial tcp: refused", flowdproto.ErrUnavailable), apitypes.ErrorCodeSandboxUnavailable},
	} {
		r.s.dropWarm(r.sb.api) // a new flowd, not the one the list cached
		r.sb.api = scanFails{r.fake, tc.err}
		if w := r.call(api.ListPreviews, "GET", idA, "", ""); errCode(t, w) != tc.want {
			t.Errorf("%v: %d %s, want %s", tc.err, w.Code, w.Body, tc.want)
		}
	}
}
