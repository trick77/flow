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
	r, err := c.Start(ctx, srv.URL, testToken, "flow", "flow", "0.2")
	if err != nil || r.ID != "r1" || r.State != StateQueued || r.Ended() || r.Before.ImageID != "sha256:1" {
		t.Errorf("start %+v %v", r, err)
	}
	var body map[string]string
	if _, raw, _ := seen(); json.Unmarshal([]byte(raw), &body) != nil || body["project"] != "flow" ||
		body["service"] != "flow" || body["expect_version"] != "0.2" {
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
