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

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// dial is a client on srv.
func dial(srv *httptest.Server) flowdproto.API {
	return NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
}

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
		case "/v1/control/x":
			http.NotFound(w, r) // a flowd without the control routes
		default:
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`garbage`))
		}
	}))
	defer srv.Close()
	c := dial(srv)
	if _, err := c.Hello(ctx); !errors.Is(err, flowdproto.ErrProtocol) {
		t.Errorf("newer flowd: %v", err)
	}
	cmd := event.Command{V: 1, ID: "c", Session: "busy", Kind: event.CmdTurnInterrupt, Data: []byte(`{}`)}
	if _, err := c.Command(ctx, cmd); !errors.Is(err, flowdproto.ErrUnavailable) {
		t.Errorf("busy: %v", err)
	}
	var fe *Error
	if _, err := c.Session(ctx, "x"); !errors.As(err, &fe) || fe.Body.Code != flowdproto.CodeInternal {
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
	c := dial(srv)
	if err := c.PutSecret(ctx, "s1", "db-password", value); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodPut || gotPath != "/v1/sessions/s1/secrets/db-password" ||
		gotType != "application/octet-stream" || !bytes.Equal(gotBody, value) {
		t.Errorf("put: %s %s (%s), %d bytes", gotMethod, gotPath, gotType, len(gotBody))
	}
	if err := c.DropSecret(ctx, "s1", "a/b"); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/v1/sessions/s1/secrets/a%2Fb" || len(gotBody) != 0 {
		t.Errorf("drop: %s %s, %d body bytes", gotMethod, gotPath, len(gotBody))
	}
}

// A preview log goes as JSON to its route, the session id path-escaped.
func TestPreviewLog(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.EscapedPath()
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	item := flowdproto.PreviewLogItem{Seq: 3, Method: "GET", Path: "/x", Port: 5173, Status: 404, Ms: 2.5}
	if err := dial(srv).PutPreviewLog(t.Context(), "s/1",
		flowdproto.PreviewLog{Log: "l1", Items: []flowdproto.PreviewLogItem{item}}); err != nil {
		t.Fatal(err)
	}
	var sent flowdproto.PreviewLog
	if gotMethod != http.MethodPut || gotPath != "/v1/sessions/s%2F1/preview-log" ||
		json.Unmarshal(gotBody, &sent) != nil || sent.Log != "l1" || len(sent.Items) != 1 || sent.Items[0] != item {
		t.Errorf("put: %s %s %s", gotMethod, gotPath, gotBody)
	}
}

// The drop of a session's log is a DELETE of its log route, the history head as its body. flowd's not_found is
// ErrNotFound; a 404 without that code never is: it would count the log as gone.
func TestDropSessionLog(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.EscapedPath()
		gotBody, _ = io.ReadAll(r.Body)
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/plain/"):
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
	c := dial(srv)
	h := flowdproto.SessionHistory{Title: "Fix login", Project: "web", Branch: "flow/fix-login", Recap: "Fixed it."}
	if err := c.DropSessionLog(ctx, "s/1", h); err != nil {
		t.Fatal(err)
	}
	if gotMethod != http.MethodDelete || gotPath != "/v1/sessions/s%2F1/log" ||
		string(gotBody) != `{"title":"Fix login","project":"web","branch":"flow/fix-login","recap":"Fixed it."}` {
		t.Errorf("drop: %s %s, body %s", gotMethod, gotPath, gotBody)
	}
	none := flowdproto.SessionHistory{}
	if err := c.DropSessionLog(ctx, "gone", none); !errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("drop of a log that is not there: %v", err)
	}
	if err := c.DropSessionLog(ctx, "plain", none); err == nil || errors.Is(err, flowdproto.ErrNotFound) {
		t.Errorf("a plain 404: %v", err)
	}
}

// An attachment goes as the raw body to its route and comes back as the raw response body, not JSON; a body of
// MaxAttachmentAny bytes is read and one beyond it is refused.
func TestAttachment(t *testing.T) {
	png := append([]byte("\x89PNG\r\n\x1a\n"), bytes.Repeat([]byte{0}, 32)...)
	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.EscapedPath()
		gotBody, _ = io.ReadAll(r.Body)
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/huge/"):
			_, _ = w.Write(bytes.Repeat([]byte{1}, flowdproto.MaxAttachmentAny+1))
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/max/"):
			_, _ = w.Write(bytes.Repeat([]byte{1}, flowdproto.MaxAttachmentAny))
		case r.Method == http.MethodGet:
			_, _ = w.Write(png)
		default:
			_, _ = w.Write([]byte(`{"mediaType":"image/png","size":40}`))
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	c := dial(srv)
	info, err := c.PutAttachment(ctx, "s1", "a/1", png)
	if err != nil || info != (flowdproto.AttachmentInfo{MediaType: "image/png", Size: 40}) {
		t.Fatalf("put: %+v, %v", info, err)
	}
	if gotPath != "/v1/sessions/s1/attachments/a%2F1" || !bytes.Equal(gotBody, png) {
		t.Errorf("put: %s, %d body bytes", gotPath, len(gotBody))
	}
	if b, err := c.Attachment(ctx, "s1", "a1"); err != nil || !bytes.Equal(b, png) {
		t.Fatalf("get: %d bytes, %v", len(b), err)
	}
	if b, err := c.Attachment(ctx, "max", "a1"); err != nil || len(b) != flowdproto.MaxAttachmentAny {
		t.Errorf("get of a body of MaxAttachmentAny: %d bytes, %v", len(b), err)
	}
	if _, err := c.Attachment(ctx, "huge", "a1"); err == nil {
		t.Error("a body beyond MaxAttachmentAny was taken")
	}
}

func TestControl(t *testing.T) {
	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			_, _ = w.Write([]byte("id: c1\nevent: control\ndata: {\"id\":\"c1\",\"session\":\"s\",\"kind\":\"child.list\"}\n\n" +
				"id: c2\nevent: control\ndata: {\"id\":\"c2\",\"session\":\"s\",\"kind\":\"child.wait\",\"data\":{\"a\":1}}\n\n"))
		default:
			gotPath = r.URL.EscapedPath()
			gotBody, _ = io.ReadAll(r.Body)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	c := dial(srv)
	var got []flowdproto.ControlRequest
	for r, err := range c.Control(ctx) {
		if err != nil {
			break
		}
		got = append(got, r)
	}
	if len(got) != 2 || got[0].Kind != flowdproto.ControlChildList || string(got[1].Data) != `{"a":1}` {
		t.Errorf("requests: %+v", got)
	}
	if err := c.ReplyControl(ctx, flowdproto.ControlReply{ID: "c 1", Data: json.RawMessage(`{"ok":true}`)}); err != nil {
		t.Fatal(err)
	}
	var sent flowdproto.ControlReply
	if gotPath != "/v1/control/c%201" || json.Unmarshal(gotBody, &sent) != nil || string(sent.Data) != `{"ok":true}` {
		t.Errorf("reply: %s %s", gotPath, gotBody)
	}
}
