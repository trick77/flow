package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// request is what one call sent, as the test server saw it.
type request struct {
	Method, URI, User, Password string
	Body                        []byte
}

func testClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return NewClient(srv.URL, "s3cret")
}

// deadURL is a serve that answers nothing: every connection is closed at once. The port stays held for the test, so a
// parallel test's server cannot take it over and receive these calls, as it could after a server's Close.
func deadURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return "http://" + l.Addr().String()
}

func record(t *testing.T, r *http.Request) request {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		t.Errorf("read body: %v", err)
	}
	user, password, _ := r.BasicAuth()
	return request{Method: r.Method, URI: r.URL.EscapedPath(), User: user, Password: password, Body: body}
}

// wantBody compares JSON bodies, so a field left out of the body shows as a difference.
func wantBody(t *testing.T, got []byte, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		t.Fatalf("body %s: %v", got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("want %s: %v", want, err)
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestEnsureSession(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"ses_1","projectID":"p1","agent":"build",`+
			`"model":{"id":"deepseek-flash","providerID":"deepseek","variant":"default"},"cost":0,`+
			`"tokens":{"input":8849,"output":3,"reasoning":0,"cache":{"read":5120,"write":0}},`+
			`"time":{"created":1795956228973},"title":"flow probe","location":{"directory":"/home/flow/work"}}}`)
	})
	if err := c.EnsureSession(t.Context(), NewSession{
		ID:        "ses_1",
		Title:     "flow probe",
		Agent:     "build",
		Model:     &Model{ID: "deepseek-flash", ProviderID: "deepseek"},
		Directory: "/home/flow/work",
	}); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPost || got.URI != "/api/session" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"id":"ses_1","title":"flow probe","agent":"build",`+
		`"model":{"id":"deepseek-flash","providerID":"deepseek"},"location":{"directory":"/home/flow/work"}}`)
}

// The registration names its directory in the query; without one the query is left out. The environment goes into
// the config, left out when empty.
func TestRegisterMCP(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		if r.URL.RawQuery != "" {
			got.URI += "?" + r.URL.RawQuery
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.RegisterMCP(t.Context(), "/home/flow/work dir", "flow",
		[]string{"/opt/flow/bin/flowd", "mcp"}, nil); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPut ||
		got.URI != "/api/experimental/mcp/flow?location%5Bdirectory%5D=%2Fhome%2Fflow%2Fwork+dir" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"config":{"type":"local","command":["/opt/flow/bin/flowd","mcp"]}}`)
	if err := c.RegisterMCP(t.Context(), "", "flow", []string{"flowd", "mcp"},
		map[string]string{"BACKEND_SESSION_ID": "s1", "BACKEND_PROJECT_ID": "p1"}); err != nil {
		t.Fatal(err)
	}
	if got.URI != "/api/experimental/mcp/flow" {
		t.Errorf("without a directory: %s", got.URI)
	}
	wantBody(t, got.Body, `{"config":{"type":"local","command":["flowd","mcp"],`+
		`"environment":{"BACKEND_PROJECT_ID":"p1","BACKEND_SESSION_ID":"s1"}}}`)
}

// The body is the one opencode serve 2.6.3 took (measured: 204, then connected, headers sent as given).
func TestRegisterRemoteMCP(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		if r.URL.RawQuery != "" {
			got.URI += "?" + r.URL.RawQuery
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.RegisterRemoteMCP(t.Context(), "/w/s", "github", "https://api.githubcopilot.com/mcp/",
		map[string]string{"Authorization": "Bearer x"}); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPut || got.URI != "/api/experimental/mcp/github?location%5Bdirectory%5D=%2Fw%2Fs" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	wantBody(t, got.Body, `{"config":{"type":"remote","url":"https://api.githubcopilot.com/mcp/",`+
		`"headers":{"Authorization":"Bearer x"}}}`)
	if err := c.RegisterRemoteMCP(t.Context(), "/w/s", "docs", "https://docs.example.com/mcp", nil); err != nil {
		t.Fatal(err)
	}
	wantBody(t, got.Body, `{"config":{"type":"remote","url":"https://docs.example.com/mcp"}}`)
}

// The answer is serve 2.6.3's, as measured.
func TestMCPStatus(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		if r.URL.RawQuery != "" {
			got.URI += "?" + r.URL.RawQuery
		}
		_, _ = io.WriteString(w, `{"location":{"directory":"/w/s"},"data":[`+
			`{"name":"bad","status":{"status":"needs_auth","error":"Unauthorized"},"integrationID":"mcp_1"},`+
			`{"name":"probe","status":{"status":"connected"},"integrationID":"mcp_2"}]}`)
	})
	states, err := c.MCPStatus(t.Context(), "/w/s")
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URI != "/api/mcp?location%5Bdirectory%5D=%2Fw%2Fs" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	want := []MCPState{{Name: "bad", Status: "needs_auth", Error: "Unauthorized"}, {Name: "probe", Status: "connected"}}
	if !reflect.DeepEqual(states, want) {
		t.Errorf("states = %+v", states)
	}
}

func TestPrompt(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"msg_9","sessionID":"ses_1","type":"user",`+
			`"payload":{"text":"hi"},"delivery":"steer"}}`)
	})
	id, err := c.Prompt(t.Context(), "ses_1", "msg_9", "hi", nil, DeliverySteer)
	if err != nil {
		t.Fatal(err)
	}
	if id != "msg_9" {
		t.Errorf("message id = %q", id)
	}
	if got.Method != http.MethodPost || got.URI != "/api/session/ses_1/prompt" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"id":"msg_9","text":"hi","delivery":"steer"}`)
}

// The id ends up in a path, where a slash would make it a different resource.
func TestSessionIDIsEscapedInThePath(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"interrupted":false}`)
	})
	if _, err := c.Interrupt(t.Context(), "ses_1/../x"); err != nil {
		t.Fatal(err)
	}
	if got.URI != "/api/session/ses_1%2F..%2Fx/interrupt" {
		t.Errorf("uri = %s", got.URI)
	}
}

// The active list holds every session that executes, in the shape opencode serve 2.6.7 answers it; a refused read says
// nothing about any session.
func TestActive(t *testing.T) {
	t.Parallel()
	var got request
	status := http.StatusOK
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, `{"data":{"ses_1":{"type":"running"},"ses_child":{"type":"running"}}}`)
	})
	active, err := c.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URI != "/api/session/active" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if want := map[string]bool{"ses_1": true, "ses_child": true}; !maps.Equal(active, want) {
		t.Errorf("active %v, want %v", active, want)
	}
	for id, want := range map[string]bool{"ses_child": true, "ses_idle": false} {
		if runs, err := c.Running(t.Context(), id); err != nil || runs != want {
			t.Errorf("Running(%s) = %t, %v, want %t", id, runs, err, want)
		}
	}
	status = http.StatusInternalServerError
	if active, err := c.Active(t.Context()); err == nil {
		t.Errorf("active %v from a refused read, want an error", active)
	}
	if _, err := c.Running(t.Context(), "ses_1"); err == nil {
		t.Error("Running from a refused read, want an error")
	}
}

// The job list as opencode serve 2.4.2 answered it: the session's jobs, its subagents' included.
func TestJobs(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		got.URI = r.URL.RequestURI()
		_, _ = io.WriteString(w, `{"data":[{"kind":"shell","id":"sh_1","sessionID":"ses_1","status":"running",`+
			`"title":"sleep 300; echo finished","time":{"started":1796218990989},"shellID":"sh_1",`+
			`"command":"sleep 300; echo finished"},{"kind":"subagent","id":"sub_2","sessionID":"ses_child",`+
			`"status":"completed","title":"look around","childSessionID":"ses_child"}]}`)
	})
	jobs, err := c.Jobs(t.Context(), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URI != "/api/experimental/job?descendants=true&sessionID=ses_1" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	want := []Job{
		{Kind: "shell", ID: "sh_1", SessionID: "ses_1", Status: "running", Title: "sleep 300; echo finished",
			ShellID: "sh_1"},
		{Kind: "subagent", ID: "sub_2", SessionID: "ses_child", Status: "completed", Title: "look around"},
	}
	if !slices.Equal(jobs, want) {
		t.Errorf("jobs %+v, want %+v", jobs, want)
	}
}

// Three pages, newest first: the entries newer than the prompt come back oldest first, and the walk stops at the
// message it looked for.
func TestMessagesSince(t *testing.T) {
	t.Parallel()
	var got []request
	var queries []url.Values
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, record(t, r))
		queries = append(queries, r.URL.Query())
		switch r.URL.Query().Get("cursor") {
		case "":
			_, _ = io.WriteString(w, `{"data":[{"id":"msg_a","type":"assistant",`+
				`"model":{"id":"deepseek-flash","providerID":"deepseek","variant":"default"},`+
				`"content":[{"type":"text","text":"an answer"},{"type":"tool","id":"call_1","name":"shell",`+
				`"state":{"status":"completed","input":{"command":"true"},`+
				`"content":[{"type":"text","text":"ok"}],"metadata":{"exit":0}},`+
				`"time":{"created":10,"ran":11,"completed":19}}],`+
				`"time":{"created":5,"completed":30},`+
				`"cost":0.5,"tokens":{"input":1,"output":2,"reasoning":3,"cache":{"read":4,"write":5}}}],`+
				`"cursor":{"next":"p2"}}`)
		case "p2":
			_, _ = io.WriteString(w, `{"data":[{"id":"msg_b","type":"assistant"},`+
				`{"id":"msg_c","type":"assistant"}],"cursor":{"next":"p3"}}`)
		case "p3":
			_, _ = io.WriteString(w, `{"data":[{"id":"msg_d","type":"assistant"},`+
				`{"id":"msg_prompt","type":"user","text":"go"}],"cursor":{"next":"p4"}}`)
		}
	})
	msgs, found, err := c.MessagesSince(t.Context(), "ses_1", "msg_prompt")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the prompt is in the list")
	}
	var ids []string
	for _, m := range msgs {
		ids = append(ids, m.ID)
	}
	if !slices.Equal(ids, []string{"msg_d", "msg_c", "msg_b", "msg_a"}) {
		t.Errorf("entries %v, want them oldest first", ids)
	}
	a := msgs[3]
	if a.Model != (Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: "default"}) ||
		a.Cost == nil || *a.Cost != 0.5 || a.Tokens == nil || a.Tokens.Input != 1 || a.Tokens.Output != 2 ||
		a.Tokens.Reasoning != 3 || a.Tokens.Cache.Read != 4 || a.Tokens.Cache.Write != 5 {
		t.Errorf("entry %+v", a)
	}
	// Only the times the entry and the part carry make an entry and a block finished.
	if !a.Done {
		t.Error("the entry carries time.completed")
	}
	if len(a.Parts) != 2 || a.Parts[0].Type != "text" || a.Parts[0].Text != "an answer" {
		t.Fatalf("parts %+v", a.Parts)
	}
	if a.Parts[0].Done {
		t.Error("a text part without time.completed is still streaming")
	}
	call := a.Parts[1]
	if call.ID != "call_1" || call.Name != "shell" || call.CreatedMs != 10 || call.CompletedMs != 19 ||
		!call.Ran || !call.Done ||
		call.State == nil || call.State.Status != "completed" || call.State.Exit == nil || *call.State.Exit != 0 ||
		!sameJSON(t, call.State.Input, []byte(`{"command":"true"}`)) ||
		!sameJSON(t, call.State.Content, []byte(`[{"type":"text","text":"ok"}]`)) {
		t.Errorf("call %+v state %+v", call, call.State)
	}
	if len(got) != 3 {
		t.Fatalf("%d requests, want three pages: %v", len(got), got)
	}
	if got[0].Method != http.MethodGet || got[0].URI != "/api/session/ses_1/message" {
		t.Errorf("%s %s", got[0].Method, got[0].URI)
	}
	if queries[0].Get("order") != "desc" || queries[0].Get("limit") != "50" || queries[0].Get("cursor") != "" {
		t.Errorf("first page query %v", queries[0])
	}
	// The cursor carries the order; only the first page asks for one.
	if queries[1].Get("cursor") != "p2" || queries[1].Get("order") != "" {
		t.Errorf("second page query %v", queries[1])
	}
	if queries[2].Get("cursor") != "p3" || queries[2].Get("order") != "" {
		t.Errorf("third page query %v", queries[2])
	}
}

// A part's time.ran and an entry's error are read; an error of another shape than expected leaves the entry, and the
// page with it, readable.
func TestMessage_ranAndError(t *testing.T) {
	t.Parallel()
	decode := func(errJSON string) Message {
		var page []Message
		if err := json.Unmarshal([]byte(`[{"id":"msg_1","type":"assistant","content":[{"type":"tool","id":"call_1",`+
			`"time":{"created":10,"ran":11,"completed":19}},{"type":"tool","id":"call_2","time":{"created":20}}]`+
			errJSON+`}]`), &page); err != nil {
			t.Fatalf("%s: %v", errJSON, err)
		}
		if len(page) != 1 || page[0].ID != "msg_1" || len(page[0].Parts) != 2 {
			t.Fatalf("%s: page %+v", errJSON, page)
		}
		return page[0]
	}
	m := decode(`,"error":{"type":"aborted","message":"Step interrupted"}`)
	if m.Error == nil || *m.Error != (frameError{Type: "aborted", Message: "Step interrupted"}) {
		t.Errorf("error %+v", m.Error)
	}
	if ran, waits := m.Parts[0], m.Parts[1]; ran.RanMs != 11 || !ran.Ran || waits.RanMs != 0 || waits.Ran {
		t.Errorf("parts %+v, want time.ran 11 and none", m.Parts)
	}
	for _, none := range []string{``, `,"error":null`} {
		if m := decode(none); m.Error != nil {
			t.Errorf("%q: error %+v, want none", none, m.Error)
		}
	}
	for odd, want := range oddErrors {
		if odd == "null" {
			continue // no error, see above
		}
		if m := decode(`,"error":` + odd); m.Error == nil || m.Error.Message != want {
			t.Errorf("%s: error %+v, want the message %q", odd, m.Error, want)
		}
	}
}

// A session's pending requests come back as the frames' own data: they are what a catch-up cannot read off the
// message list.
func TestPendingPermissions(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":[{"id":"per_1","sessionID":"ses_1","action":"shell",`+
			`"resources":["make test"],"save":false,`+
			`"source":{"type":"tool","messageID":"msg_1","id":"call_1"}}]}`)
	})
	pending, err := c.PendingPermissions(t.Context(), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URI != "/api/session/ses_1/permission" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	if len(pending) != 1 || !sameJSON(t, pending[0], []byte(`{"id":"per_1","sessionID":"ses_1",`+
		`"action":"shell","resources":["make test"],"save":false,`+
		`"source":{"type":"tool","messageID":"msg_1","id":"call_1"}}`)) {
		t.Errorf("pending %v", pending)
	}
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	})
	if pending, err = c.PendingPermissions(t.Context(), "ses_1"); err != nil || len(pending) != 0 {
		t.Errorf("no request pending: %v, %v", pending, err)
	}
}

// entryIDs are the entries' ids, in order.
func entryIDs(msgs []Message) []string {
	var out []string
	for _, m := range msgs {
		out = append(out, m.ID)
	}
	return out
}

// The walk to the newest idle entry crosses pages, and it has MessagesSince's bounds: a list with no idle entry is read
// up to the page bound or its end, and gives nothing.
func TestMessagesSinceIdle_pages(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("cursor") {
		case "":
			_, _ = io.WriteString(w, `{"data":[{"id":"msg_b","type":"assistant"}],"cursor":{"next":"p2"}}`)
		case "p2":
			_, _ = io.WriteString(w, `{"data":[{"id":"msg_a","type":"synthetic"},{"id":"msg_end","type":"idle"},`+
				`{"id":"msg_old","type":"assistant"}],"cursor":{"next":"p3"}}`)
		}
	})
	msgs, found, err := c.MessagesSinceIdle(t.Context(), "ses_1")
	if err != nil || !found || !slices.Equal(entryIDs(msgs), []string{"msg_a", "msg_b"}) {
		t.Errorf("across pages: %v, found %v, %v", entryIDs(msgs), found, err)
	}
	pages := 0
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		pages++
		_, _ = io.WriteString(w, `{"data":[{"id":"msg_a","type":"assistant"}],"cursor":{"next":"more"}}`)
	})
	msgs, found, err = c.MessagesSinceIdle(t.Context(), "ses_1")
	if err != nil || found || len(msgs) != 0 || pages != maxMessagePages {
		t.Errorf("no idle entry: %d entries, found %v, %d pages, %v", len(msgs), found, pages, err)
	}
	pages = 0
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		pages++
		_, _ = io.WriteString(w, `{"data":[{"id":"msg_a","type":"assistant"}],"cursor":{}}`)
	})
	msgs, found, err = c.MessagesSinceIdle(t.Context(), "ses_1")
	if err != nil || found || len(msgs) != 0 || pages != 1 {
		t.Errorf("a list that ended: %d entries, found %v, %d pages, %v", len(msgs), found, pages, err)
	}
}

// A job's result is the newest synthetic entry that names the job, by its job id or its shell's, on whatever page.
func TestJobResult(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("cursor") {
		case "":
			_, _ = io.WriteString(w, `{"data":[{"id":"msg_5","type":"assistant"},`+
				`{"id":"msg_4","type":"synthetic","metadata":{"jobID":"job_1","shellID":"sh_1","state":"completed","exit":3}},`+
				`{"id":"msg_x","type":"assistant","metadata":{"jobID":"job_2"}}],"cursor":{"next":"p2"}}`)
		case "p2":
			_, _ = io.WriteString(w, `{"data":[`+
				`{"id":"msg_3","type":"synthetic","metadata":{"jobID":"job_2","shellID":"sh_2","state":"cancelled"}},`+
				`{"id":"msg_2","type":"synthetic","metadata":{"jobID":"job_1","shellID":"sh_1","state":"completed","exit":0}},`+
				`{"id":"msg_1","type":"synthetic"}],"cursor":{}}`)
		}
	})
	for job, want := range map[string]string{"job_1": "msg_4", "sh_1": "msg_4", "job_2": "msg_3", "sh_2": "msg_3",
		"sh_none": "", "": ""} {
		m, found, err := c.JobResult(t.Context(), "ses_1", job)
		if err != nil || found != (want != "") || m.ID != want {
			t.Errorf("job %q: entry %q, found %v, %v, want %q", job, m.ID, found, err, want)
		}
		if want == "msg_4" && (m.Metadata.State != "completed" || m.Metadata.Exit == nil || *m.Metadata.Exit != 3) {
			t.Errorf("job %q: metadata %+v, want the newest result's", job, m.Metadata)
		}
	}
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	if _, found, err := c.JobResult(t.Context(), "ses_1", "job_1"); err == nil || found {
		t.Errorf("refused list: found %v, %v, want an error", found, err)
	}
}

func TestInterrupt(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"interrupted":true}`)
	})
	interrupted, err := c.Interrupt(t.Context(), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if !interrupted {
		t.Error("interrupted = false")
	}
	if got.Method != http.MethodPost || got.URI != "/api/session/ses_1/interrupt" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	if len(got.Body) != 0 {
		t.Errorf("body = %s", got.Body)
	}
}

func TestAPIError(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/session/ses_1/prompt":
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"_tag":"SessionNotFoundError","sessionID":"ses_1","message":"no such session"}`)
		case "/api/session/ses_2/interrupt":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"_tag":"SessionBusyError","message":"a turn runs"}`)
		default:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, "<html>boom</html>")
		}
	})
	ctx := t.Context()
	_, err := c.Prompt(ctx, "ses_1", "", "hi", nil, DeliverySteer)
	var e *APIError
	if !errors.As(err, &e) || e.Status != http.StatusNotFound || e.Tag != "SessionNotFoundError" ||
		e.Message != "no such session" {
		t.Fatalf("404: %v", err)
	}
	if !IsNotFound(err) || !strings.Contains(err.Error(), "SessionNotFoundError") ||
		err.Error() != "opencode: 404 SessionNotFoundError: no such session" {
		t.Errorf("404 text: %v", err)
	}
	if _, err := c.Interrupt(ctx, "ses_2"); err == nil || IsNotFound(err) {
		t.Errorf("409: %v", err)
	}
	err = c.EnsureSession(ctx, NewSession{ID: "ses_3"})
	if !errors.As(err, &e) || e.Status != http.StatusInternalServerError || e.Tag != "" ||
		e.Message != http.StatusText(http.StatusInternalServerError) {
		t.Fatalf("a body that is not the error JSON: %v", err)
	}
}

// The password rides in the Authorization header only, so no error text can carry it.
func TestPasswordNeverInAnError(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if err := NewClient(deadURL(t), "s3cret").EnsureSession(ctx, NewSession{ID: "ses_1"}); err == nil {
		t.Fatal("a call to a closed server succeeded")
	} else if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error carries the password: %v", err)
	}
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"_tag":"UnauthorizedError","message":"poor password"}`)
	})
	err := c.EnsureSession(ctx, NewSession{ID: "ses_1"})
	var e *APIError
	if !errors.As(err, &e) || e.Status != http.StatusUnauthorized {
		t.Fatalf("401: %v", err)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error carries the password: %v", err)
	}
}

// A server that takes the request and never answers must not hold a call past the client's call timeout.
func TestCallTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := NewClient("http://serve.invalid", "s3cret")
		// A server that takes the request and never answers: the call waits on its own context alone.
		c.http.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		start := time.Now()
		err := c.EnsureSession(t.Context(), NewSession{ID: "ses_1"})
		if err == nil {
			t.Fatal("a server that never answers ended a call")
		}
		if d := time.Since(start); d != CallTimeout {
			t.Errorf("call failed after %s, want %s", d, CallTimeout)
		}
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("call: %v", err)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The model list as 2.4.4 serves it, a data array of flat models: their limits by "<providerID>/<modelID>", the input
// limit over the context window, the modelID joined to the provider even when it starts with the provider's name, the
// id when there is no modelID (taken as it is when it already carries the provider), and the entries without a
// provider or a positive limit left out. The request is scoped to the session's directory.
func TestModelLimits(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		got.URI = r.URL.RequestURI()
		_, _ = io.WriteString(w, `{"data":[`+
			`{"id":"deepseek/deepseek-flash","modelID":"deepseek-flash","providerID":"deepseek","name":"Flash",`+
			`"limit":{"context":128000,"input":100000,"output":8000},"cost":{"input":0.1}},`+
			`{"id":"openrouter/openrouter/auto","modelID":"openrouter/auto","providerID":"openrouter",`+
			`"limit":{"context":4000}},`+
			`{"id":"deepseek-pro","providerID":"deepseek","limit":{"context":64000,"output":8000}},`+
			`{"id":"other/m","providerID":"other","limit":{"context":2000}},`+
			`{"id":"no-provider","modelID":"x","limit":{"context":1000}},`+
			`{"modelID":"no-limit","providerID":"p","name":"none"},`+
			`{"modelID":"zero","providerID":"p","limit":{"context":0}},`+
			`"not an object"],"location":{"directory":"/home/flow"}}`)
	})
	limits, err := c.ModelLimits(t.Context(), "/home/flow/work/a b")
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URI != "/api/model?location%5Bdirectory%5D=%2Fhome%2Fflow%2Fwork%2Fa+b" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	want := map[string]int64{"deepseek/deepseek-flash": 100000, "openrouter/openrouter/auto": 4000,
		"deepseek/deepseek-pro": 64000, "other/m": 2000}
	if !reflect.DeepEqual(limits, want) {
		t.Errorf("limits %v, want %v", limits, want)
	}
}

// modelLimitsOf runs ModelLimits against a server that answers body.
func modelLimitsOf(t *testing.T, body string) (map[string]int64, error) {
	t.Helper()
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, body)
	})
	return c.ModelLimits(t.Context(), "")
}

// A body with no model list is an error naming its key names, sorted and capped, and none of its values.
func TestModelLimits_diagnostic(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, body, want string
	}{
		{"wrapped object without a list", `{"data":{"cursor":"secret-cursor","providers":[]},"location":"/secret"}`,
			"opencode: model list not understood: top {data, location}, data {cursor, providers}"},
		{"no data", `{"result":{"secret-model":{"context":7777}}}`,
			"opencode: model list not understood: top {result}"},
		{"scalar", `"secret-string"`, "opencode: model list not understood: top string"},
		{"null", `null`, "opencode: model list not understood: top null"},
	} {
		_, err := modelLimitsOf(t, c.body)
		if err == nil {
			t.Errorf("%s: no error", c.name)
			continue
		}
		if err.Error() != c.want {
			t.Errorf("%s: %q\nwant %q", c.name, err, c.want)
		}
		for _, secret := range []string{"secret", "Secret", "7777"} {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("%s: the error carries a value: %q", c.name, err)
			}
		}
	}
	// More than 20 keys: the first 20 sorted names, then the mark.
	var keys []string
	for i := range 25 {
		keys = append(keys, fmt.Sprintf(`"k%02d":1`, i))
	}
	_, err := modelLimitsOf(t, "{"+strings.Join(keys, ",")+"}")
	if err == nil || !strings.Contains(err.Error(), "k19, …}") || strings.Contains(err.Error(), "k20") {
		t.Errorf("capped keys: %v", err)
	}
}
