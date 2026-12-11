package flowdclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

func TestUnsupportedAndErrors(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/hello":
			_, _ = w.Write([]byte(`{"protocol":9,"minProtocol":9}`))
		case "/v1/sessions/busy/commands":
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"code":"busy"}`))
		case "/v1/sessions/s/events":
			_, _ = w.Write([]byte("data: not json\n\nid: 1\ndata: {\"v\":1,\"seq\":1,\"kind\":\"notice\"}\n\n"))
		case "/v1/control", "/v1/control/x":
			http.NotFound(w, r) // a flowd without the control routes
		default:
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`garbage`))
		}
	}))
	defer srv.Close()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	if _, err := c.Hello(ctx); !errors.Is(err, flowdproto.ErrProtocol) {
		t.Errorf("newer flowd: %v", err)
	}
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"protocol":1,"minProtocol":1}`))
	}))
	defer old.Close()
	e := flowdproto.Endpoint{Address: strings.TrimPrefix(old.URL, "http://"), Token: "t"}
	if _, err := NewDialer().Dial(e).Hello(ctx); !errors.Is(err, flowdproto.ErrProtocol) {
		t.Errorf("protocol-1 flowd: %v", err)
	}
	if _, err := c.Command(ctx, flowdEventCommand("busy")); !errors.Is(err, flowdproto.ErrUnavailable) {
		t.Errorf("busy: %v", err)
	}
	var fe *Error
	if _, err := c.Session(ctx, "x"); !errors.As(err, &fe) || fe.Body.Code != flowdproto.CodeInternal || fe.Error() == "" {
		t.Errorf("garbage error body: %v", err)
	}
	var got []int64
	var last error
	for e, err := range c.Events(ctx, "s", 0) {
		if err != nil {
			last = err
			break
		}
		got = append(got, e.Seq)
	}
	if len(got) != 1 || !errors.Is(last, flowdproto.ErrUnavailable) {
		t.Errorf("events %v, end %v", got, last)
	}
	for range c.Events(ctx, "s", 0) {
		break // a consumer that stops early ends the stream quietly
	}
	for _, err := range c.Events(ctx, "x", 0) {
		if err == nil {
			t.Error("a 500 stream yielded an event")
		}
	}
	dead := NewDialer().Dial(flowdproto.Endpoint{Address: "127.0.0.1:1", Token: "t"})
	if _, err := dead.Hello(ctx); !errors.Is(err, flowdproto.ErrUnavailable) {
		t.Errorf("unreachable: %v", err)
	}
	for _, err := range dead.Events(ctx, "s", 0) {
		if !errors.Is(err, flowdproto.ErrUnavailable) {
			t.Errorf("unreachable stream: %v", err)
		}
	}
	// A flowd without the control routes (a plain 404) is ErrUnsupported.
	unsupported := []error{
		c.ReplyControl(ctx, flowdproto.ControlReply{ID: "x"}),
	}
	for _, err := range c.Control(ctx) {
		unsupported = append(unsupported, err)
	}
	for i, err := range unsupported {
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("call %d: %v", i, err)
		}
	}
	if !errors.Is(&Error{Body: flowdproto.ErrorBody{Code: flowdproto.CodeInvalid}}, flowdproto.ErrInvalid) ||
		!errors.Is(&Error{Body: flowdproto.ErrorBody{Code: flowdproto.CodeRepoBroken}}, flowdproto.ErrRepoBroken) ||
		!errors.Is(&Error{Body: flowdproto.ErrorBody{Code: flowdproto.CodeNotImplemented}}, flowdproto.ErrNotImplemented) ||
		!errors.Is(&Error{Body: flowdproto.ErrorBody{Code: flowdproto.CodeProviderUnavailable}}, flowdproto.ErrProviderUnavailable) ||
		!errors.Is(&Error{Body: flowdproto.ErrorBody{Code: flowdproto.CodeCleanupIncomplete}}, flowdproto.ErrCleanupIncomplete) {
		t.Error("invalid, repo_broken, not_implemented, provider_unavailable or cleanup_incomplete not mapped")
	}
	if (&Error{Body: flowdproto.ErrorBody{Code: "other"}}).Is(flowdproto.ErrNotFound) {
		t.Error("unknown code matched")
	}
}

// A flowd of the same protocol that still sends the fields this build dropped (Hello's sandbox, arch, bootId,
// sessions, terminals; a session's hostVersion and hostProtocol) is understood: the kept fields arrive.
func TestDroppedFieldsDecode(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/hello":
			_, _ = w.Write([]byte(`{"protocol":2,"minProtocol":2,"version":"0.9.0","release":"0.9.0-ab12",
				"sandbox":"flow","arch":"amd64","bootId":"b-1","envRevision":4,"claudeSignedIn":true,
				"harnesses":{"claude":"2.1.0"},
				"sessions":[{"id":"s1","unit":"active","hostVersion":"0.9.0","hostProtocol":1,"lastSeq":3,
				"status":"idle","dir":"/srv/s1","worktrees":[]}],
				"terminals":[{"id":"t1","unit":"active"}]}`))
		case "/v1/sessions/s1":
			_, _ = w.Write([]byte(`{"id":"s1","unit":"active","hostVersion":"0.9.0","hostProtocol":1,"lastSeq":3,
				"status":"idle","dir":"/srv/s1","worktrees":[{"repo":"dev/loom"}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	h, err := c.Hello(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if h.Protocol != 2 || h.MinProtocol != 2 || h.Version != "0.9.0" || h.Release != "0.9.0-ab12" ||
		h.EnvRevision != 4 || !h.ClaudeSignedIn || h.Harnesses["claude"] != "2.1.0" {
		t.Errorf("hello = %+v", h)
	}
	st, err := c.Session(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if st.ID != "s1" || st.Unit != "active" || st.LastSeq != 3 || st.Status != event.SessionStatusIdle ||
		st.Dir != "/srv/s1" || len(st.Worktrees) != 1 || st.Worktrees[0].Repo != "dev/loom" {
		t.Errorf("session = %+v", st)
	}
}

// The calls that clone or fetch run under the bring-up's deadline, not the short one of every other call: a clone
// longer than the short one would be cut off and start from zero on every try.
func TestCloneCallsOutliveTheCallTimeout(t *testing.T) {
	short, long := callTimeout, cloneTimeout
	callTimeout, cloneTimeout = 50*time.Millisecond, 10*time.Second
	t.Cleanup(func() { callTimeout, cloneTimeout = short, long })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(300 * time.Millisecond): // a slow clone
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	ctx := t.Context()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	if _, err := c.EnsureRepo(ctx, flowdproto.RepoSpec{Repo: "o/r"}); err != nil {
		t.Errorf("EnsureRepo: %v", err)
	}
	if _, err := c.EnsureSession(ctx, flowdproto.SessionSpec{ID: "s"}); err != nil {
		t.Errorf("EnsureSession: %v", err)
	}
	if _, err := c.Session(ctx, "s"); !errors.Is(err, flowdproto.ErrUnavailable) {
		t.Errorf("a short call outlived its timeout: %v", err)
	}
}

func flowdEventCommand(session string) event.Command {
	return event.Command{V: 1, ID: "c", Session: session, Kind: event.CmdTurnInterrupt, Data: []byte(`{}`)}
}

// A secret goes as the raw body (octet-stream, no JSON) to its route, its names path-escaped; the drop is a DELETE
// without a body.
func TestSecrets(t *testing.T) {
	value := []byte("multi\nline \"value\"\x00")
	var gotMethod, gotPath, gotType string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotType = r.Method, r.URL.EscapedPath(), r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	ctx := t.Context()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	if err := c.PutSecret(ctx, "s1", "db-password", value); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotPath != "/v1/sessions/s1/secrets/db-password" ||
		gotType != "application/octet-stream" {
		t.Errorf("put: %s %s (%s)", gotMethod, gotPath, gotType)
	}
	if !bytes.Equal(gotBody, value) {
		t.Errorf("put body: %d bytes, want the %d sent", len(gotBody), len(value))
	}
	if err := c.DropSecret(ctx, "s1", "a/b"); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/v1/sessions/s1/secrets/a%2Fb" || len(gotBody) != 0 {
		t.Errorf("drop: %s %s, %d body bytes", gotMethod, gotPath, len(gotBody))
	}
}

// A preview log goes as JSON to its route, the session id path-escaped; the drop is a DELETE without a body. A 404
// without flowd's not_found (a flowd predating the route) is ErrUnsupported; not_found stays ErrNotFound.
func TestPreviewLog(t *testing.T) {
	var gotMethod, gotPath, gotType string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotType = r.Method, r.URL.EscapedPath(), r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/old/"):
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/gone/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	at := time.Date(2026, 12, 5, 14, 5, 0, 0, time.UTC)
	item := flowdproto.PreviewLogItem{Seq: 3, At: at, Method: "GET", Path: "/x", Port: 5173, Status: 404, Ms: 2.5}
	log := flowdproto.PreviewLog{Log: "l1", AsOf: at, Items: []flowdproto.PreviewLogItem{item},
		Errors: []flowdproto.PreviewLogItem{item}}
	if err := c.PutPreviewLog(ctx, "s/1", log); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotPath != "/v1/sessions/s%2F1/preview-log" ||
		!strings.HasPrefix(gotType, "application/json") {
		t.Errorf("put: %s %s (%s)", gotMethod, gotPath, gotType)
	}
	var sent flowdproto.PreviewLog
	if err := json.Unmarshal(gotBody, &sent); err != nil || sent.Log != "l1" || !sent.AsOf.Equal(at) ||
		len(sent.Items) != 1 || sent.Items[0] != item || len(sent.Errors) != 1 {
		t.Errorf("put body %s: %v", gotBody, err)
	}
	if err := c.DropPreviewLog(ctx, "s1"); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/v1/sessions/s1/preview-log" || len(gotBody) != 0 {
		t.Errorf("drop: %s %s, %d body bytes", gotMethod, gotPath, len(gotBody))
	}
	if err := c.PutPreviewLog(ctx, "old", log); !errors.Is(err, ErrUnsupported) {
		t.Errorf("put to a flowd without the route: %v", err)
	}
	if err := c.DropPreviewLog(ctx, "old"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("drop to a flowd without the route: %v", err)
	}
	if err := c.PutPreviewLog(ctx, "gone", log); !errors.Is(err, flowdproto.ErrNotFound) || errors.Is(err, ErrUnsupported) {
		t.Errorf("put for an unknown session: %v", err)
	}
}

// The drop of a session's log is a DELETE of its log route, the history head as its body. flowd's cleanup_incomplete is
// ErrCleanupIncomplete, its not_found ErrNotFound; a 404 without that code (a flowd predating the route) is
// ErrUnsupported, never ErrNotFound.
func TestDropSessionLog(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.EscapedPath()
		gotBody, _ = io.ReadAll(r.Body)
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/old/"):
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/gone/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found"}`))
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/busy/"):
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":"cleanup_incomplete"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	h := flowdproto.SessionHistory{Title: "Fix login", Project: "web", Branch: "flow/fix-login", Recap: "Fixed it."}
	if err := c.DropSessionLog(ctx, "s/1", h); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/v1/sessions/s%2F1/log" ||
		string(gotBody) != `{"title":"Fix login","project":"web","branch":"flow/fix-login","recap":"Fixed it."}` {
		t.Errorf("drop: %s %s, body %s", gotMethod, gotPath, gotBody)
	}
	none := flowdproto.SessionHistory{}
	if err := c.DropSessionLog(ctx, "busy", none); !errors.Is(err, flowdproto.ErrCleanupIncomplete) {
		t.Errorf("drop refused: %v", err)
	}
	if err := c.DropSessionLog(ctx, "gone", none); !errors.Is(err, flowdproto.ErrNotFound) ||
		errors.Is(err, ErrUnsupported) {
		t.Errorf("drop of a log that is not there: %v", err)
	}
	if err := c.DropSessionLog(ctx, "old", none); !errors.Is(err, ErrUnsupported) ||
		errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("drop to a flowd without the route: %v", err)
	}
}

// An attachment goes as the raw body to its route and comes back as the raw response body, not JSON. A 404 without
// flowd's not_found (a flowd predating the routes) is ErrUnsupported; not_found stays ErrNotFound.
func TestAttachment(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 32)...)
	var gotMethod, gotPath, gotType string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotType = r.Method, r.URL.EscapedPath(), r.Header.Get("Content-Type")
		gotBody, _ = io.ReadAll(r.Body)
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/old/"):
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/gone/"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found"}`))
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/huge/"):
			_, _ = w.Write(bytes.Repeat([]byte{1}, flowdproto.MaxAttachment+1))
		case r.Method == http.MethodGet:
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(png)
		default:
			_, _ = w.Write([]byte(`{"mediaType":"image/png","size":40}`))
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	info, err := c.PutAttachment(ctx, "s1", "a/1", png)
	if err != nil || info != (flowdproto.AttachmentInfo{MediaType: "image/png", Size: 40}) {
		t.Fatalf("put: %+v, %v", info, err)
	}
	if gotMethod != http.MethodPut || gotPath != "/v1/sessions/s1/attachments/a%2F1" ||
		gotType != "application/octet-stream" || !bytes.Equal(gotBody, png) {
		t.Errorf("put: %s %s (%s), %d body bytes", gotMethod, gotPath, gotType, len(gotBody))
	}
	b, err := c.Attachment(ctx, "s1", "a1")
	if err != nil || !bytes.Equal(b, png) {
		t.Fatalf("get: %d bytes, %v", len(b), err)
	}
	if gotMethod != http.MethodGet || gotPath != "/v1/sessions/s1/attachments/a1" {
		t.Errorf("get: %s %s", gotMethod, gotPath)
	}
	if _, err := c.Attachment(ctx, "huge", "a1"); err == nil {
		t.Error("a body beyond MaxAttachment was taken")
	}
	if _, err := c.PutAttachment(ctx, "old", "a1", png); !errors.Is(err, ErrUnsupported) {
		t.Errorf("put to a flowd without the route: %v", err)
	}
	if _, err := c.Attachment(ctx, "old", "a1"); !errors.Is(err, ErrUnsupported) {
		t.Errorf("get from a flowd without the route: %v", err)
	}
	if _, err := c.PutAttachment(ctx, "gone", "a1", png); !errors.Is(err, flowdproto.ErrNotFound) ||
		errors.Is(err, ErrUnsupported) {
		t.Errorf("put for an unknown session: %v", err)
	}
	if _, err := c.Attachment(ctx, "gone", "a1"); !errors.Is(err, flowdproto.ErrNotFound) ||
		errors.Is(err, ErrUnsupported) {
		t.Errorf("get of an unknown attachment: %v", err)
	}
}

func TestControl(t *testing.T) {
	var gotPath, gotAccept string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/control":
			gotAccept = r.Header.Get("Accept")
			_, _ = w.Write([]byte("id: c1\nevent: control\ndata: {\"id\":\"c1\",\"session\":\"s\",\"kind\":\"child.list\"}\n\n" +
				"event: control\ndata: not json\n\n" +
				"id: c2\nevent: control\ndata: {\"id\":\"c2\",\"session\":\"s\",\"kind\":\"child.wait\",\"data\":{\"a\":1}}\n\n"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/control/gone":
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"code":"not_pending"}`))
		case r.Method == http.MethodPost:
			gotPath = r.URL.EscapedPath()
			gotBody, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{}`))
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	var got []flowdproto.ControlRequest
	var last error
	for r, err := range c.Control(ctx) {
		if err != nil {
			last = err
			break
		}
		got = append(got, r)
	}
	if len(got) != 2 || got[0].ID != "c1" || got[0].Kind != flowdproto.ControlChildList || got[1].ID != "c2" ||
		string(got[1].Data) != `{"a":1}` {
		t.Errorf("requests: %+v", got)
	}
	if !errors.Is(last, flowdproto.ErrUnavailable) {
		t.Errorf("stream end: %v", last)
	}
	if gotAccept != "text/event-stream" {
		t.Errorf("accept: %q", gotAccept)
	}
	r := flowdproto.ControlReply{ID: "c 1", Data: json.RawMessage(`{"ok":true}`)}
	if err := c.ReplyControl(ctx, r); err != nil {
		t.Fatal(err)
	}
	var sent flowdproto.ControlReply
	if gotPath != "/v1/control/c%201" || json.Unmarshal(gotBody, &sent) != nil || sent.ID != "c 1" ||
		string(sent.Data) != `{"ok":true}` {
		t.Errorf("reply: %s %s", gotPath, gotBody)
	}
	if err := c.ReplyControl(ctx, flowdproto.ControlReply{ID: "gone"}); !errors.Is(err, flowdproto.ErrNotPending) {
		t.Errorf("not pending: %v", err)
	}
}
