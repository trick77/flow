package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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

// A second create under the same id is how the session is found again: only the id may be in that body.
func TestEnsureSession_leavesEmptyFieldsOut(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	value := "# Preferences\n\nAnswer in German."
	if err := c.SetInstruction(t.Context(), "ses_1", "flow-preferences", value); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPut || got.URI != "/api/experimental/session/ses_1/instructions/entries/flow-preferences" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
	wantBody(t, got.Body, `{"value":"# Preferences\n\nAnswer in German."}`)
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

// An instruction entry the server no longer has is already gone.
func TestRemoveInstruction(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.RemoveInstruction(t.Context(), "ses_1", "flow-preferences"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodDelete ||
		got.URI != "/api/experimental/session/ses_1/instructions/entries/flow-preferences" {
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
	if err := c.RemoveInstruction(t.Context(), "ses_1", "flow-preferences"); err != nil {
		t.Errorf("an entry already gone: %v", err)
	}
}

// The removal names its directory in the query; a server already gone is no error, any other refusal is.
func TestUnregisterMCP(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		if r.URL.RawQuery != "" {
			got.URI += "?" + r.URL.RawQuery
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.UnregisterMCP(t.Context(), "/home/flow/work dir", "flow"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodDelete ||
		got.URI != "/api/experimental/mcp/flow?location%5Bdirectory%5D=%2Fhome%2Fflow%2Fwork+dir" {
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
	if err := c.UnregisterMCP(t.Context(), "/home/flow/work", "flow"); err != nil {
		t.Errorf("a server already gone: %v", err)
	}
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	if err := c.UnregisterMCP(t.Context(), "/home/flow/work", "flow"); err == nil {
		t.Error("a refused removal passed")
	}
}

func TestReplyPermission(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

// A queued prompt names its delivery too; none leaves it to the server.
func TestPrompt_delivery(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"msg_9"}}`)
	})
	if _, err := c.Prompt(t.Context(), "ses_1", "msg_9", "hi", nil, DeliveryQueue); err != nil {
		t.Fatal(err)
	}
	wantBody(t, got.Body, `{"id":"msg_9","text":"hi","delivery":"queue"}`)
	if _, err := c.Prompt(t.Context(), "ses_1", "msg_9", "hi", nil, ""); err != nil {
		t.Fatal(err)
	}
	wantBody(t, got.Body, `{"id":"msg_9","text":"hi"}`)
}

// A steered message goes as steer, marked so a later life can tell it from an ordinary post.
func TestSteer(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"msg_9"}}`)
	})
	id, err := c.Steer(t.Context(), "ses_1", "msg_9", "also")
	if err != nil || id != "msg_9" {
		t.Fatalf("id %q, %v", id, err)
	}
	if got.Method != http.MethodPost || got.URI != "/api/session/ses_1/prompt" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	wantBody(t, got.Body, `{"id":"msg_9","text":"also","delivery":"steer","metadata":{"flow":"steer"}}`)
}

// The inbox list as opencode serve 2.5.1 answers it: each pending item's id, type, delivery and payload.
func TestInbox(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":[`+
			`{"id":"msg_a","sessionID":"ses_1","time":{"created":1796218990989},"type":"user",`+
			`"payload":{"text":"also","metadata":{"flow":"steer"}},"delivery":"steer"},`+
			`{"id":"msg_b","sessionID":"ses_1","time":{"created":1796218990990},"type":"user",`+
			`"payload":{"text":"plain"},"delivery":"steer"},`+
			`{"id":"msg_c","sessionID":"ses_1","time":{"created":1796218990991},"type":"synthetic",`+
			`"payload":{"text":"done","metadata":{"source":"shell"}},"delivery":"steer"},`+
			`{"id":"msg_d","sessionID":"ses_1","time":{"created":1796218990992},"type":"user",`+
			`"payload":{"text":"later"},"delivery":"queue"}]}`)
	})
	items, err := c.Inbox(t.Context(), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URI != "/api/session/ses_1/inbox" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	want := []InboxItem{{ID: "msg_a", Type: "user", Delivery: DeliverySteer, Steered: true},
		{ID: "msg_b", Type: "user", Delivery: DeliverySteer}, {ID: "msg_c", Type: "synthetic", Delivery: DeliverySteer},
		{ID: "msg_d", Type: "user", Delivery: DeliveryQueue}}
	if !slices.Equal(items, want) {
		t.Errorf("items %+v, want %+v", items, want)
	}
}

// Files go as uri and name only: the server refuses any other key on a file.
func TestPrompt_withFiles(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"msg_9"}}`)
	})
	files := []PromptFile{{URI: "file:///srv/a/att1", Name: "shot.png"}, {URI: "file:///srv/a/att2"}}
	if _, err := c.Prompt(t.Context(), "ses_1", "msg_9", "look", files, DeliverySteer); err != nil {
		t.Fatal(err)
	}
	wantBody(t, got.Body, `{"id":"msg_9","text":"look","files":[{"uri":"file:///srv/a/att1","name":"shot.png"},`+
		`{"uri":"file:///srv/a/att2"}],"delivery":"steer"}`)
}

func TestPrompt_withoutMessageID(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"msg_9"}}`)
	})
	if _, err := c.Prompt(t.Context(), "ses_1", "", "hi", nil, DeliverySteer); err != nil {
		t.Fatal(err)
	}
	wantBody(t, got.Body, `{"text":"hi","delivery":"steer"}`)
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

// CancelPrompt deletes the queued inbox item; a prompt the server no longer has is already gone.
func TestCancelPrompt(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"_tag":"NotFound"}`)
	})
	if err := c.CancelPrompt(t.Context(), "ses_1", "msg_9"); err != nil {
		t.Errorf("a prompt already gone: %v", err)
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
		{Kind: "subagent", ID: "sub_2", SessionID: "ses_child", Status: "completed", Title: "look around",
			ChildSessionID: "ses_child"},
	}
	if !slices.Equal(jobs, want) {
		t.Errorf("jobs %+v, want %+v", jobs, want)
	}
}

func TestJobs_empty(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[]}`)
	})
	jobs, err := c.Jobs(t.Context(), "ses_1")
	if err != nil || len(jobs) != 0 {
		t.Errorf("jobs %+v, %v", jobs, err)
	}
}

func TestJobs_refused(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	if _, err := c.Jobs(t.Context(), "ses_1"); err == nil {
		t.Error("a refused list read as no jobs")
	}
}

func TestCancelJob(t *testing.T) {
	t.Parallel()
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.CancelJob(t.Context(), "sh_1"); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodPost || got.URI != "/api/experimental/job/sh_1/cancel" {
		t.Errorf("%s %s", got.Method, got.URI)
	}
	if got.User != "opencode" || got.Password != "s3cret" {
		t.Errorf("auth %q/%q", got.User, got.Password)
	}
}

func TestCancelJob_notFoundIsGone(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"_tag":"NotFound"}`)
	})
	if err := c.CancelJob(t.Context(), "sh_1"); err != nil {
		t.Errorf("a job already ended: %v", err)
	}
}

func TestCancelJob_refused(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	if err := c.CancelJob(t.Context(), "sh_1"); err == nil {
		t.Error("a refused cancel read as done")
	}
}

// A synthetic entry carries the metadata of the background result it holds.
func TestMessageMetadata(t *testing.T) {
	t.Parallel()
	var m Message
	if err := json.Unmarshal([]byte(`{"id":"msg_1","type":"synthetic","metadata":{"source":"shell",`+
		`"shellID":"sh_1","jobID":"sh_1","state":"cancelled"},"time":{"created":1796219023912}}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.Metadata != (ItemMetadata{Source: "shell", JobID: "sh_1", ShellID: "sh_1", State: "cancelled"}) {
		t.Errorf("metadata %+v", m.Metadata)
	}
}

// A subagent's result names the child session it came from.
func TestMessageMetadataSubagent(t *testing.T) {
	t.Parallel()
	var m Message
	if err := json.Unmarshal([]byte(`{"id":"msg_1","type":"synthetic","metadata":{"source":"subagent",`+
		`"childID":"ses_child","agent":"general","state":"completed"},"time":{"created":1796235679052}}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.Metadata != (ItemMetadata{Source: "subagent", ChildID: "ses_child", State: "completed"}) {
		t.Errorf("metadata %+v", m.Metadata)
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

// A message the list does not hold comes back not found with no entries, and the walk stops at its bound: a whole
// long session must not be read to look for a prompt that is not there.
func TestMessagesSince_notFound(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

func TestPendingForms(t *testing.T) {
	t.Parallel()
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

// backgroundShellMessages is a recorded message list, newest first: an owner's turn, then a run the server started for
// a synthetic item (a background shell result), whose entry carries the inbox id the run was delivered for.
const backgroundShellMessages = "../../../contract/fixtures/opencode/background-shell.messages.json"

// serveRecorded answers every message list call with the recorded list as one page.
func serveRecorded(t *testing.T, edit func(page map[string]any)) *Client {
	t.Helper()
	b, err := os.ReadFile(backgroundShellMessages)
	if err != nil {
		t.Fatal(err)
	}
	var page map[string]any
	if err := json.Unmarshal(b, &page); err != nil {
		t.Fatal(err)
	}
	page["cursor"] = map[string]any{}
	if edit != nil {
		edit(page)
	}
	return testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(page)
	})
}

// entryIDs are the entries' ids, in order.
func entryIDs(msgs []Message) []string {
	var out []string
	for _, m := range msgs {
		out = append(out, m.ID)
	}
	return out
}

// A run the server started is found by its synthetic trigger: the entries above it are the run's, its end included.
func TestMessagesSince_syntheticAnchor(t *testing.T) {
	t.Parallel()
	c := serveRecorded(t, nil)
	msgs, found, err := c.MessagesSince(t.Context(), "ses_1", "msg_236f59690001BBIMdE9fP6WHC7")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the synthetic entry is in the list")
	}
	if got := entryIDs(msgs); !slices.Equal(got, []string{"msg_236f61f6c001N2S7CSfdZbqoRM", "msg_236f659d7001DBAFzCKJE2umnK"}) {
		t.Errorf("entries %v, want the run's step, then its end", got)
	}
	if msgs[1].Type != "idle" || msgs[1].Outcome != "succeeded" {
		t.Errorf("end %+v", msgs[1])
	}
}

// MessagesSinceIdle stops at the newest idle entry: above it are the entries of the execution running now, its trigger
// the oldest of them; an idle entry on top is an execution that ended, with nothing running above it.
func TestMessagesSinceIdle(t *testing.T) {
	t.Parallel()
	c := serveRecorded(t, nil)
	msgs, found, err := c.MessagesSinceIdle(t.Context(), "ses_1")
	if err != nil || !found || len(msgs) != 0 {
		t.Errorf("an ended execution on top: %v, found %v, %v", entryIDs(msgs), found, err)
	}
	c = serveRecorded(t, func(page map[string]any) {
		// The run still going: no idle entry above its entries yet.
		page["data"] = page["data"].([]any)[1:]
	})
	msgs, found, err = c.MessagesSinceIdle(t.Context(), "ses_1")
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("the owner's turn ended with an idle entry")
	}
	if got := entryIDs(msgs); !slices.Equal(got, []string{"msg_236f59690001BBIMdE9fP6WHC7", "msg_236f61f6c001N2S7CSfdZbqoRM"}) {
		t.Errorf("entries %v, want the trigger, then the run's step", got)
	}
	if msgs[0].Type != "synthetic" {
		t.Errorf("trigger %+v, want the synthetic entry", msgs[0])
	}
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

// MessagesOfLastExecution gives the newest execution's entries, oldest first: up to an idle entry on top, which is its
// own end, and back to the idle entry before it, across pages; a list with no earlier execution is given whole.
func TestMessagesOfLastExecution(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("cursor") {
		case "":
			_, _ = io.WriteString(w, `{"data":[{"id":"msg_end","type":"idle"},{"id":"msg_b","type":"assistant"}],`+
				`"cursor":{"next":"p2"}}`)
		case "p2":
			_, _ = io.WriteString(w, `{"data":[{"id":"msg_a","type":"user"},{"id":"msg_old","type":"idle"},`+
				`{"id":"msg_older","type":"assistant"}],"cursor":{"next":"p3"}}`)
		}
	})
	msgs, err := c.MessagesOfLastExecution(t.Context(), "ses_1")
	if err != nil || !slices.Equal(entryIDs(msgs), []string{"msg_a", "msg_b", "msg_end"}) {
		t.Errorf("an ended execution: %v, %v", entryIDs(msgs), err)
	}
	c = testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":[{"id":"msg_b","type":"assistant"},{"id":"msg_a","type":"user"}],"cursor":{}}`)
	})
	msgs, err = c.MessagesOfLastExecution(t.Context(), "ses_1")
	if err != nil || !slices.Equal(entryIDs(msgs), []string{"msg_a", "msg_b"}) {
		t.Errorf("a first execution still running: %v, %v", entryIDs(msgs), err)
	}
}

// A page past the last entry answers with no entries and may still carry a next: the walk stops there instead of
// reading on into a list that holds nothing.
func TestMessagesSince_stopsAtAnEmptyPage(t *testing.T) {
	t.Parallel()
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

// An error message stays valid UTF-8 and within its bound, whatever bytes the server sent: a 0xff byte included, and
// a cut that would land inside a rune.
func TestAPIError_messageValidUTF8(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// A server that takes the request and never answers must not hold a call past the client's call timeout.
func TestCallTimeout(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	start := time.Now()
	err := NewClient(srv.URL, "s3cret").WithCallTimeout(50*time.Millisecond).
		EnsureSession(t.Context(), NewSession{ID: "ses_1"})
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

// Without a directory the request carries no location.
func TestModelLimits_noDirectory(t *testing.T) {
	t.Parallel()
	var uri string
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		uri = r.URL.RequestURI()
		_, _ = io.WriteString(w, `{"data":[]}`)
	})
	if _, err := c.ModelLimits(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if uri != "/api/model" {
		t.Errorf("request %s", uri)
	}
}

// A list that is there and readable but yields no limit is no models with a limit, not an error.
func TestModelLimits_noLimits(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"empty data":           `{"data":[],"location":{}}`,
		"empty page":           `{"data":{"items":[],"cursor":"c"}}`,
		"models without limit": `{"data":[{"id":"m","modelID":"m","providerID":"p","limits":{"context":7777}}]}`,
		"the provider list":    `{"data":[{"activation":"a","id":"p","integrationID":"x","name":"P","package":"p"}]}`,
	} {
		limits, err := modelLimitsOf(t, body)
		if err != nil || limits == nil || len(limits) != 0 {
			t.Errorf("%s: limits %v, %v; want an empty map", name, limits, err)
		}
	}
}

// A body that holds no list is not a list of no models, and a refused call is an error too.
func TestModelLimits_unknownBody(t *testing.T) {
	t.Parallel()
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"data":{"providers":[]}}`)
	})
	if limits, err := c.ModelLimits(t.Context(), ""); err == nil {
		t.Errorf("an unknown body read as %v", limits)
	}
	refused := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	})
	if _, err := refused.ModelLimits(t.Context(), ""); err == nil {
		t.Error("a refused list read as no limits")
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

// Every place the model list may sit, and every form a model's limit may take.
func TestModelLimits_shapes(t *testing.T) {
	t.Parallel()
	const arr = `[{"modelID":"m","providerID":"p","limit":{"context":1000}}]`
	want := map[string]int64{"p/m": 1000}
	for name, body := range map[string]string{
		"top array":            arr,
		"data array":           `{"data":` + arr + `,"location":{}}`,
		"items":                `{"items":` + arr + `}`,
		"all":                  `{"all":` + arr + `}`,
		"models":               `{"models":` + arr + `}`,
		"data.items":           `{"data":{"items":` + arr + `,"cursor":{"next":""}}}`,
		"data.all":             `{"data":{"all":` + arr + `}}`,
		"data.models":          `{"data":{"models":` + arr + `}}`,
		"empty all, full data": `{"all":[],"data":` + arr + `}`,
		"flat contextLimit":    `[{"modelID":"m","providerID":"p","contextLimit":1000,"context":5}]`,
		"flat context":         `[{"modelID":"m","providerID":"p","context":1000}]`,
		"input over context":   `[{"modelID":"m","providerID":"p","limit":{"context":5000,"input":1000}}]`,
		"zero input":           `[{"modelID":"m","providerID":"p","limit":{"context":1000,"input":0}}]`,
	} {
		limits, err := modelLimitsOf(t, body)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !reflect.DeepEqual(limits, want) {
			t.Errorf("%s: limits %v, want %v", name, limits, want)
		}
	}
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
