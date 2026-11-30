package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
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

// A second create under the same id is how the session is found again: only the id may be in that body.
func TestEnsureSession_leavesEmptyFieldsOut(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"ses_1"}}`)
	})
	if err := c.EnsureSession(t.Context(), NewSession{ID: "ses_1"}); err != nil {
		t.Fatal(err)
	}
	wantBody(t, got.Body, `{"id":"ses_1"}`)
}

// A create may bring the session's rules along; an empty list is "no rules" and must go out as [].
func TestEnsureSession_permissions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		rules []Rule
		want  string
	}{
		{"none sent", nil, `{"id":"ses_1"}`},
		{"empty list", []Rule{}, `{"id":"ses_1","permissions":[]}`},
		{"rules", []Rule{{Action: "shell", Resource: "*", Effect: "ask"}},
			`{"id":"ses_1","permissions":[{"action":"shell","resource":"*","effect":"ask"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got request
			c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				got = record(t, r)
				_, _ = io.WriteString(w, `{"data":{"id":"ses_1"}}`)
			})
			if err := c.EnsureSession(t.Context(), NewSession{ID: "ses_1", Permissions: tc.rules}); err != nil {
				t.Fatal(err)
			}
			wantBody(t, got.Body, tc.want)
		})
	}
}

// The rules are replaced wholesale through the session PATCH; a nil list still goes out as [].
func TestSetPermissions(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	rules := []Rule{{Action: "shell", Resource: "*", Effect: "ask"},
		{Action: "shell", Resource: "git status*", Effect: "allow"}}
	if err := c.SetPermissions(t.Context(), "ses_1", rules); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPatch || got.URI != "/api/session/ses_1" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"permissions":[{"action":"shell","resource":"*","effect":"ask"},`+
		`{"action":"shell","resource":"git status*","effect":"allow"}]}`)
	if err := c.SetPermissions(t.Context(), "ses_1", nil); err != nil {
		t.Fatal(err)
	}
	wantBody(t, got.Body, `{"permissions":[]}`)
}

func TestSetAgent(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.SetAgent(t.Context(), "ses_1", "plan"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPost || got.URI != "/api/session/ses_1/agent" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"agent":"plan"}`)
}

func TestSetModel(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.SetModel(t.Context(), "ses_1", Model{ID: "deepseek-flash", ProviderID: "deepseek",
		Variant: "high"}); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPost || got.URI != "/api/session/ses_1/model" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"model":{"id":"deepseek-flash","providerID":"deepseek","variant":"high"}}`)
}

func TestSetInstruction(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	value := "The owner is the person.\n\nTalk to the owner in German."
	if err := c.SetInstruction(t.Context(), "ses_1", "flow-owner", value); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPut || got.URI != "/api/experimental/session/ses_1/instructions/entries/flow-owner" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"value":"The owner is the person.\n\nTalk to the owner in German."}`)
}

// An instruction entry the server no longer has is already gone.
func TestRemoveInstruction(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.RemoveInstruction(t.Context(), "ses_1", "flow-owner"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodDelete ||
		got.URI != "/api/experimental/session/ses_1/instructions/entries/flow-owner" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	if len(got.Body) != 0 {
		t.Errorf("body = %s", got.Body)
	}
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"_tag":"NotFound"}`)
	})
	if err := c.RemoveInstruction(t.Context(), "ses_1", "flow-owner"); err != nil {
		t.Errorf("an entry already gone: %v", err)
	}
}

func TestReplyPermission(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.ReplyPermission(t.Context(), "ses_1", "per_9", "reject", "not now"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPost || got.URI != "/api/session/ses_1/permission/per_9/reply" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"decision":"reject","message":"not now"}`)
	if err := c.ReplyPermission(t.Context(), "ses_1", "per_9", "once", ""); err != nil {
		t.Fatal(err)
	}
	// An empty message is left out: the server reads a message as the agent's note.
	wantBody(t, got.Body, `{"decision":"once"}`)
}

func TestReplyForm(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.ReplyForm(t.Context(), "ses_1", "frm_9", map[string]any{"q0": "PASSIVE", "q1": []string{"a", "b"}}); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPost || got.URI != "/api/session/ses_1/form/frm_9/reply" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"answer":{"q0":"PASSIVE","q1":["a","b"]}}`)
}

func TestWithdrawForm(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.WithdrawForm(t.Context(), "ses_1", "frm_9"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodDelete || got.URI != "/api/session/ses_1/form/frm_9" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	if len(got.Body) != 0 {
		t.Errorf("body = %s", got.Body)
	}
	// A form the server no longer has is already gone.
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"_tag":"NotFound"}`)
	})
	if err := c.WithdrawForm(t.Context(), "ses_1", "frm_9"); err != nil {
		t.Errorf("a form already gone: %v", err)
	}
}

func TestPrompt(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"msg_9","sessionID":"ses_1","type":"user",`+
			`"payload":{"text":"hi"},"delivery":"steer"}}`)
	})
	id, err := c.Prompt(t.Context(), "ses_1", "msg_9", "hi")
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
	wantBody(t, got.Body, `{"id":"msg_9","text":"hi"}`)
}

func TestPrompt_withoutMessageID(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"msg_9"}}`)
	})
	if _, err := c.Prompt(t.Context(), "ses_1", "", "hi"); err != nil {
		t.Fatal(err)
	}
	wantBody(t, got.Body, `{"text":"hi"}`)
}

// The id ends up in a path, where a slash would make it a different resource.
func TestSessionIDIsEscapedInThePath(t *testing.T) {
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

// CancelPrompt deletes the queued inbox item; a prompt the server no longer has is already gone.
func TestCancelPrompt(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.CancelPrompt(t.Context(), "ses_1", "msg_9"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodDelete || got.URI != "/api/session/ses_1/inbox/msg_9" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
}

func TestCancelPrompt_notFoundIsGone(t *testing.T) {
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"_tag":"NotFound"}`)
	})
	if err := c.CancelPrompt(t.Context(), "ses_1", "msg_9"); err != nil {
		t.Errorf("a prompt already gone: %v", err)
	}
}

// Three pages, newest first: the entries newer than the prompt come back oldest first, and the walk stops at the
// message it looked for.
func TestMessagesSince(t *testing.T) {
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

// A message the list does not hold comes back not found with no entries, and the walk stops at its bound: a whole
// long session must not be read to look for a prompt that is not there.
func TestMessagesSince_notFound(t *testing.T) {
	pages := 0
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		pages++
		_, _ = io.WriteString(w, `{"data":[{"id":"msg_a","type":"assistant"}],"cursor":{"next":"more"}}`)
	})
	msgs, found, err := c.MessagesSince(t.Context(), "ses_1", "msg_gone")
	if err != nil {
		t.Fatal(err)
	}
	if found || len(msgs) != 0 {
		t.Errorf("found %v with %d entries", found, len(msgs))
	}
	if pages != maxMessagePages {
		t.Errorf("read %d pages, want the bound of %d", pages, maxMessagePages)
	}
	// A list that ends before the message: the same answer after one page.
	pages = 0
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		pages++
		_, _ = io.WriteString(w, `{"data":[{"id":"msg_a","type":"assistant"}],"cursor":{}}`)
	})
	msgs, found, err = c.MessagesSince(t.Context(), "ses_1", "msg_gone")
	if err != nil || found || len(msgs) != 0 || pages != 1 {
		t.Errorf("a list that ended: %d entries, found %v, %d pages, %v", len(msgs), found, pages, err)
	}
}

// Running reads the server's list of sessions that execute now: a session the server left after a restart is not
// in it, and neither is one that sits idle.
func TestRunning(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"ses_1":{"type":"running"},"ses_2":{"type":"running"}}}`)
	})
	running, err := c.Running(t.Context(), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if !running {
		t.Error("ses_1 executes now")
	}
	if got.Method != http.MethodGet || got.URI != "/api/session/active" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	if running, err = c.Running(t.Context(), "ses_9"); err != nil || running {
		t.Errorf("a session that does not run: %v, %v", running, err)
	}
	if running, err = c.Running(t.Context(), ""); err != nil || running {
		t.Errorf("an empty list holds no session: %v, %v", running, err)
	}
}

// A session's pending requests come back as the frames' own data: they are what a catch-up cannot read off the
// message list.
func TestPendingPermissions(t *testing.T) {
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

func TestPendingForms(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":[{"id":"frm_1","sessionID":"ses_1","title":"Questions",`+
			`"metadata":{"kind":"question"},"fields":[{"key":"q0","type":"string","title":"Which?",`+
			`"options":[{"value":"a","label":"A"},{"value":"b","label":"B"}]}]}]}`)
	})
	pending, err := c.PendingForms(t.Context(), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URI != "/api/session/ses_1/form" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	if len(pending) != 1 || !sameJSON(t, pending[0], []byte(`{"id":"frm_1","sessionID":"ses_1",`+
		`"title":"Questions","metadata":{"kind":"question"},"fields":[{"key":"q0","type":"string","title":"Which?",`+
		`"options":[{"value":"a","label":"A"},{"value":"b","label":"B"}]}]}`)) {
		t.Errorf("pending %v", pending)
	}
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	})
	if pending, err = c.PendingForms(t.Context(), "ses_1"); err != nil || len(pending) != 0 {
		t.Errorf("no form pending: %v, %v", pending, err)
	}
}

// A page past the last entry answers with no entries and may still carry a next: the walk stops there instead of
// reading on into a list that holds nothing.
func TestMessagesSince_stopsAtAnEmptyPage(t *testing.T) {
	pages := 0
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		pages++
		if r.URL.Query().Get("cursor") == "" {
			_, _ = io.WriteString(w, `{"data":[{"id":"msg_a","type":"assistant"}],"cursor":{"next":"p2"}}`)
			return
		}
		_, _ = io.WriteString(w, `{"data":[],"cursor":{"next":"p3"}}`)
	})
	msgs, found, err := c.MessagesSince(t.Context(), "ses_1", "msg_gone")
	if err != nil {
		t.Fatal(err)
	}
	if found || len(msgs) != 0 {
		t.Errorf("found %v with %d entries", found, len(msgs))
	}
	if pages != 2 {
		t.Errorf("read %d pages, want the two up to the empty one", pages)
	}
}

func TestInterrupt(t *testing.T) {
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
	_, err := c.Prompt(ctx, "ses_1", "", "hi")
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

// An error message stays valid UTF-8 and within its bound, whatever bytes the server sent: a 0xff byte included, and
// a cut that would land inside a rune.
func TestAPIError_messageValidUTF8(t *testing.T) {
	msg := "\xff" + strings.Repeat("é", maxMessage)
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"_tag":"BrokenError","message":"`+msg+`"}`)
	})
	err := c.EnsureSession(t.Context(), NewSession{ID: "ses_1"})
	var e *APIError
	if !errors.As(err, &e) || e.Tag != "BrokenError" {
		t.Fatalf("err %v", err)
	}
	if !utf8.ValidString(e.Message) || len(e.Message) > maxMessage || e.Message == "" {
		t.Errorf("message %q (%d bytes), want valid UTF-8 within %d bytes", e.Message, len(e.Message), maxMessage)
	}
}

// The password rides in the Authorization header only, so no error text can carry it.
func TestPasswordNeverInAnError(t *testing.T) {
	ctx := t.Context()
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close()
	if err := NewClient(dead.URL, "s3cret").EnsureSession(ctx, NewSession{ID: "ses_1"}); err == nil {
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

// A server that takes the request and never answers must not hold a call past CallTimeout.
func TestCallTimeout(t *testing.T) {
	timeout := CallTimeout
	CallTimeout = 50 * time.Millisecond
	t.Cleanup(func() { CallTimeout = timeout })
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	start := time.Now()
	err := NewClient(srv.URL, "s3cret").EnsureSession(t.Context(), NewSession{ID: "ses_1"})
	if err == nil {
		t.Fatal("a server that never answers ended a call")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("call failed after %s", d)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("call: %v", err)
	}
}
