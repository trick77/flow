package deploy

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testToken = "tok-0123456789abcdef0123456789abcdef"

func newAgentServer(t *testing.T, h http.HandlerFunc) (*httptest.Server, Client) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	return srv, Client{HTTP: srv.Client()}
}

func TestClient_inventoryAndRuns(t *testing.T) {
	var mu sync.Mutex
	var gotAuth, gotBody, gotPath string
	seen := func() (string, string, string) {
		mu.Lock()
		defer mu.Unlock()
		return gotAuth, gotBody, gotPath
	}
	srv, c := newAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotAuth, gotPath, gotBody = r.Header.Get("Authorization"), r.URL.EscapedPath(), string(b)
		mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/inventory":
			_, _ = io.WriteString(w, `{"version":"1.2.3","host":"box1","targets":[{"project":"flow","service":"flow",
				"container":"flow-flow-1","replicas":1,"image":"ghcr.io/trick77/flow:latest","image_id":"sha256:1",
				"state":"running","started_at":"2026-12-12T10:00:00Z","deployable":true,
				"last_deploy":{"id":"r0","state":"done","ended_at":"2026-12-12T09:00:00Z"}}]}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/deploys":
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"id":"r1","project":"flow","service":"flow","expect_version":"0.2",
				"state":"queued","before":{"image_id":"sha256:1"},"queued_at":"2026-12-12T10:00:00Z"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/deploys/r1":
			_, _ = io.WriteString(w, `{"id":"r1","state":"done","after":{"image_id":"sha256:2","version":"0.2"},
				"queued_at":"2026-12-12T10:00:00Z","ended_at":"2026-12-12T10:01:00Z"}`)
		default:
			http.NotFound(w, r)
		}
	})
	ctx := t.Context()
	inv, err := c.Inventory(ctx, srv.URL+"/", testToken)
	if err != nil {
		t.Fatal(err)
	}
	if auth, _, path := seen(); auth != "Bearer "+testToken || path != "/v1/inventory" {
		t.Errorf("auth %q path %q", auth, path)
	}
	if inv.Host != "box1" || len(inv.Targets) != 1 || inv.Targets[0].LastDeploy == nil ||
		inv.Targets[0].LastDeploy.EndedAt == nil || inv.Targets[0].StartedAt.IsZero() || !inv.Targets[0].Deployable {
		t.Errorf("inventory %+v", inv)
	}
	r, replayed, err := c.Start(ctx, srv.URL, testToken, "flow", "flow", "0.2", "q-1")
	if err != nil || replayed || r.ID != "r1" || r.State != StateQueued || r.Ended() || r.Before.ImageID != "sha256:1" {
		t.Errorf("start %+v %v", r, err)
	}
	var body map[string]string
	if _, raw, _ := seen(); json.Unmarshal([]byte(raw), &body) != nil || body["project"] != "flow" ||
		body["service"] != "flow" || body["expect_version"] != "0.2" || body["request_id"] != "q-1" {
		t.Errorf("start body %q", raw)
	}
	r, err = c.Status(ctx, srv.URL, testToken, "r1")
	if err != nil || !r.Ended() || r.EndedAt == nil || r.After.Version != "0.2" {
		t.Errorf("status %+v %v", r, err)
	}
	if _, err := c.Status(ctx, srv.URL, testToken, "a/b"); !errors.Is(err, ErrNotFound) {
		t.Errorf("id with a slash: %v", err)
	}
	_, err = c.Status(ctx, srv.URL, testToken, "x y")
	if _, _, path := seen(); !errors.Is(err, ErrNotFound) || path != "/v1/deploys/x%20y" {
		t.Errorf("escaped id: %v %q", err, path)
	}
}

func TestClient_pathSegments(t *testing.T) {
	var mu sync.Mutex
	var gotURI, gotPath string
	var hits atomic.Int32
	srv, c := newAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		mu.Lock()
		gotURI, gotPath = r.RequestURI, r.URL.Path
		mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	})
	ctx := t.Context()
	for _, tc := range []struct{ base, seg, uri, path string }{
		{srv.URL, "flow", "/v1/x/flow", "/v1/x/flow"},
		{srv.URL + "/agent/", "flow", "/agent/v1/x/flow", "/agent/v1/x/flow"},
		{srv.URL, "a/b", "/v1/x/a%2Fb", "/v1/x/a/b"},
		{srv.URL, "../../admin", "/v1/x/..%2F..%2Fadmin", "/v1/x/../../admin"},
		{srv.URL, "x y", "/v1/x/x%20y", "/v1/x/x y"},
		{srv.URL, "50%", "/v1/x/50%25", "/v1/x/50%"},
		{srv.URL, "a?b#c", "/v1/x/a%3Fb%23c", "/v1/x/a?b#c"},
	} {
		var out struct{}
		if _, err := c.do(ctx, http.MethodGet, tc.base, testToken, nil, &out, "v1", "x", tc.seg); err != nil {
			t.Errorf("%q: %v", tc.seg, err)
			continue
		}
		mu.Lock()
		uri, path := gotURI, gotPath
		mu.Unlock()
		if uri != tc.uri || path != tc.path {
			t.Errorf("%q: request URI %q path %q, want %q %q", tc.seg, uri, path, tc.uri, tc.path)
		}
	}
	before := hits.Load()
	for _, seg := range []string{"", ".", ".."} {
		var out struct{}
		if _, err := c.do(ctx, http.MethodGet, srv.URL, testToken, nil, &out, "v1", "x", seg); err == nil {
			t.Errorf("segment %q accepted", seg)
		}
	}
	if n := hits.Load(); n != before {
		t.Errorf("refused segments sent %d requests", n-before)
	}
}

func TestClient_errors(t *testing.T) {
	long := strings.Repeat("é", 150)
	for _, c := range []struct {
		code  int
		body  string
		check func(error) bool
	}{
		{401, `{"error":"unauthorized"}`, func(err error) bool { return errors.Is(err, ErrUnauthorized) }},
		{404, `{"error":"no such service"}`, func(err error) bool { return errors.Is(err, ErrNotFound) }},
		{409, `{"error":"busy"}`, func(err error) bool { return errors.Is(err, ErrBusy) }},
		{422, `{"error":"not deployable","reason":"self"}`, func(err error) bool {
			var nd *NotDeployableError
			return errors.As(err, &nd) && nd.Reason == "self" && strings.Contains(err.Error(), "self")
		}},
		{500, `{"error":"boom ` + testToken + `"}`, func(err error) bool {
			var se *StatusError
			return errors.As(err, &se) && se.Code == 500 && strings.HasPrefix(se.Message, "boom ")
		}},
		{502, `not json`, func(err error) bool {
			var se *StatusError
			return errors.As(err, &se) && se.Code == 502 && se.Message == "" && strings.Contains(err.Error(), "502")
		}},
		{503, `{"error":"` + long + `"}`, func(err error) bool {
			var se *StatusError
			return errors.As(err, &se) && len(se.Message) <= maxMessage && len(se.Message) >= maxMessage-1 &&
				strings.HasPrefix(long, se.Message)
		}},
		{302, ``, func(err error) bool {
			var se *StatusError
			return errors.As(err, &se) && se.Code == 302
		}},
		{200, `{"targets":`, func(err error) bool { return err != nil && strings.Contains(err.Error(), "unreadable") }},
	} {
		var hits atomic.Int32
		srv, cl := newAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			if c.code == 302 {
				http.Redirect(w, r, "/elsewhere", http.StatusFound)
				return
			}
			w.WriteHeader(c.code)
			_, _ = io.WriteString(w, c.body)
		})
		_, err := cl.Inventory(t.Context(), srv.URL, testToken)
		if !c.check(err) {
			t.Errorf("%d: %v", c.code, err)
		}
		if err != nil && strings.Contains(err.Error(), testToken) {
			t.Errorf("%d: token in error %q", c.code, err)
		}
		if n := hits.Load(); n != 1 {
			t.Errorf("%d: %d requests, want 1 (no redirect followed)", c.code, n)
		}
	}
}

// An agent that echoes its token in a 2xx answer, a partly unreadable one included, gets it into nothing the client
// returns; the text around it stays.
func TestClient_answerWithoutToken(t *testing.T) {
	const echo = `"at Bearer ` + testToken + ` end"`
	const snap = `{"image_id":` + echo + `,"digest":` + echo + `,"version":` + echo + `}`
	const run = `{"id":` + echo + `,"project":` + echo + `,"service":` + echo + `,"state":` + echo + `,"error":` + echo +
		`,"before":` + snap + `,"after":` + snap + `,"log":` + echo
	const inventory = `{"version":` + echo + `,"host":` + echo + `,"targets":[{"project":` + echo + `,"service":` + echo +
		`,"container":` + echo + `,"image":` + echo + `,"image_id":` + echo + `,"digest":` + echo + `,"version":` + echo +
		`,"revision":` + echo + `,"state":` + echo + `,"health":` + echo + `,"reason":` + echo +
		`,"last_deploy":{"id":` + echo + `,"state":` + echo + `}}]`
	for _, tc := range []struct {
		name, tail string
		unreadable bool
	}{
		{"readable", `}`, false},
		{"wrong type", `,"ended_at":5,"targets":5}`, true},
	} {
		srv, c := newAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
			body := run
			if r.URL.Path == "/v1/inventory" {
				body = inventory
			}
			_, _ = io.WriteString(w, body+tc.tail)
		})
		inv, invErr := c.Inventory(t.Context(), srv.URL, testToken)
		started, _, startErr := c.Start(t.Context(), srv.URL, testToken, "app", "web", "1", "q-1")
		status, statusErr := c.Status(t.Context(), srv.URL, testToken, "r1")
		for _, got := range []struct {
			call  string
			value any
			err   error
			echos int
		}{
			{"inventory", inv, invErr, 15},
			{"start", started, startErr, 12},
			{"status", status, statusErr, 12},
		} {
			if (got.err != nil) != tc.unreadable {
				t.Errorf("%s, %s: error %v", tc.name, got.call, got.err)
			}
			b, err := json.Marshal(got.value)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(b), testToken) {
				t.Errorf("%s, %s: token in %s", tc.name, got.call, b)
			}
			if n := strings.Count(string(b), "at Bearer … end"); !tc.unreadable && n != got.echos {
				t.Errorf("%s, %s: %d blanked texts, want %d: %s", tc.name, got.call, n, got.echos, b)
			}
		}
	}
}

// A start with a request id is idempotent at the agent: a repeat answers 200 with the run the first started (replayed),
// a new run 202; the id used for another target is its own 409.
func TestClient_startRequestID(t *testing.T) {
	var mu sync.Mutex
	runs := map[string]string{} // request id → target
	srv, c := newAgentServer(t, func(w http.ResponseWriter, r *http.Request) {
		var b struct {
			Project   string `json:"project"`
			Service   string `json:"service"`
			RequestID string `json:"request_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		defer mu.Unlock()
		target, seen := runs[b.RequestID]
		switch {
		case seen && target != b.Project+"/"+b.Service:
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"error":"request_id was used for another target"}`)
		case seen:
			_, _ = io.WriteString(w, `{"id":"r-`+b.RequestID+`","state":"pulling"}`)
		default:
			runs[b.RequestID] = b.Project + "/" + b.Service
			w.WriteHeader(http.StatusAccepted)
			_, _ = io.WriteString(w, `{"id":"r-`+b.RequestID+`","state":"queued"}`)
		}
	})
	ctx := t.Context()
	for i, want := range []string{StateQueued, StatePulling} {
		r, replayed, err := c.Start(ctx, srv.URL, testToken, "app", "web", "1", "q-1")
		if err != nil || r.ID != "r-q-1" || r.State != want || replayed != (i == 1) {
			t.Errorf("start: %+v replayed %v %v, want state %s replayed %v", r, replayed, err, want, i == 1)
		}
	}
	if _, replayed, err := c.Start(ctx, srv.URL, testToken, "app", "worker", "1", "q-1"); !errors.Is(err,
		ErrRequestIDTaken) || replayed {
		t.Errorf("reused id: %v, replayed %v", err, replayed)
	}
	for _, id := range []string{"a b", strings.Repeat("x", 129), "é", "a\x01"} {
		if _, _, err := c.Start(ctx, srv.URL, testToken, "app", "web", "1", id); err == nil {
			t.Errorf("request id %q taken", id)
		}
	}
	if _, _, err := c.Start(ctx, srv.URL, testToken, "app", "web", "1", strings.Repeat("x", 128)); err != nil {
		t.Errorf("128 bytes: %v", err)
	}
}

// A run is over with an end time or a state outside queued, pulling and starting.
func TestRun_ended(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		r    Run
		want bool
	}{
		{Run{State: StateQueued}, false},
		{Run{State: StatePulling}, false},
		{Run{State: StateStarting}, false},
		{Run{State: StateDone}, true},
		{Run{State: StateFailed}, true},
		{Run{State: "cancelled"}, true},
		{Run{State: ""}, true},
		{Run{State: StatePulling, EndedAt: &now}, true},
	} {
		if got := c.r.Ended(); got != c.want {
			t.Errorf("%+v: Ended %v", c.r, got)
		}
	}
}

func TestClient_bodyLimit(t *testing.T) {
	srv, c := newAgentServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"host":"`+strings.Repeat("x", maxBody)+`"}`)
	})
	if _, err := c.Inventory(t.Context(), srv.URL, testToken); err == nil || !strings.Contains(err.Error(), "over") {
		t.Errorf("oversized answer: %v", err)
	}
}

func TestClient_badURLAndDefault(t *testing.T) {
	if _, err := (Client{}).Inventory(t.Context(), "::", testToken); err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("bad url: %v", err)
	}
	if h := (Client{}).http(); h.Timeout != defaultHTTP.Timeout || h.CheckRedirect == nil {
		t.Errorf("default client %+v", h)
	}
	if defaultHTTP.CheckRedirect != nil {
		t.Error("the shared default must stay untouched")
	}
}
