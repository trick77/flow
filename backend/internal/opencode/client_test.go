package opencode

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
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
	s, err := c.EnsureSession(t.Context(), NewSession{
		ID:        "ses_1",
		Title:     "flow probe",
		Agent:     "build",
		Model:     &Model{ID: "deepseek-flash", ProviderID: "deepseek"},
		Directory: "/home/flow/work",
	})
	if err != nil {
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
	want := Session{
		ID: "ses_1", Agent: "build", Title: "flow probe",
		Model:     Model{ID: "deepseek-flash", ProviderID: "deepseek", Variant: "default"},
		Directory: "/home/flow/work",
	}
	want.Tokens.Input, want.Tokens.Output = 8849, 3
	want.Tokens.Cache.Read = 5120
	if s != want {
		t.Errorf("session = %+v, want %+v", s, want)
	}
}

// A second create under the same id is how the session is found again: only the id may be in that body.
func TestEnsureSession_leavesEmptyFieldsOut(t *testing.T) {
	var got request
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		got = record(t, r)
		_, _ = io.WriteString(w, `{"data":{"id":"ses_1"}}`)
	})
	if _, err := c.EnsureSession(t.Context(), NewSession{ID: "ses_1"}); err != nil {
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
			if _, err := c.EnsureSession(t.Context(), NewSession{ID: "ses_1", Permissions: tc.rules}); err != nil {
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
	_, err = c.EnsureSession(ctx, NewSession{ID: "ses_3"})
	if !errors.As(err, &e) || e.Status != http.StatusInternalServerError || e.Tag != "" ||
		e.Message != http.StatusText(http.StatusInternalServerError) {
		t.Fatalf("a body that is not the error JSON: %v", err)
	}
}

// The password rides in the Authorization header only, so no error text can carry it.
func TestPasswordNeverInAnError(t *testing.T) {
	ctx := t.Context()
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	dead.Close()
	if _, err := NewClient(dead.URL, "s3cret").EnsureSession(ctx, NewSession{ID: "ses_1"}); err == nil {
		t.Fatal("a call to a closed server succeeded")
	} else if strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error carries the password: %v", err)
	}
	c := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"_tag":"UnauthorizedError","message":"poor password"}`)
	})
	_, err := c.EnsureSession(ctx, NewSession{ID: "ses_1"})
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
	_, err := NewClient(srv.URL, "s3cret").EnsureSession(t.Context(), NewSession{ID: "ses_1"})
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
