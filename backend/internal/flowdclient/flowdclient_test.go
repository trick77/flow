package flowdclient

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"iter"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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

// A redirect fails the call: following it would carry the body, here a secret, to wherever the answer points.
func TestCall_refusesRedirects(t *testing.T) {
	var followed atomic.Int32
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		followed.Add(1)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer b.Close()
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, b.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer a.Close()
	err := dial(a).PutSecret(t.Context(), "s1", "db-password", []byte("value"))
	var fe *Error
	if !errors.As(err, &fe) || fe.Status != http.StatusTemporaryRedirect {
		t.Errorf("redirected put: %v", err)
	}
	if n := followed.Load(); n != 0 {
		t.Errorf("the redirect's target saw %d requests", n)
	}
}

// A stream flowd goes silent on ends with ErrUnavailable three heartbeats after its last byte, a comment included, or
// after the request when not even the response's headers come.
func TestStreams_idleBreaks(t *testing.T) {
	events := func(ctx context.Context, c flowdproto.API) (int, error) { return drain(c.Events(ctx, "s", 0)) }
	control := func(ctx context.Context, c flowdproto.API) (int, error) { return drain(c.Control(ctx)) }
	tests := []struct {
		name, frame string // frame "": no headers either
		// read returns the items before the stream's error, and that error.
		read  func(context.Context, flowdproto.API) (int, error)
		items int
		ends  time.Duration
	}{
		{"events", `{"v":1,"seq":1,"kind":"notice"}`, events, 1, 4 * flowdproto.StreamHeartbeat},
		{"control", `{"id":"r1"}`, control, 1, 4 * flowdproto.StreamHeartbeat},
		{"events, no headers", "", events, 0, 3 * flowdproto.StreamHeartbeat},
		{"control, no headers", "", control, 0, 3 * flowdproto.StreamHeartbeat},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
					client, server := net.Pipe()
					go func() {
						defer func() { _ = server.Close() }()
						br := bufio.NewReader(server)
						if _, err := http.ReadRequest(br); err != nil {
							return
						}
						if tt.frame != "" {
							_, _ = io.WriteString(server, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n"+
								"data: "+tt.frame+"\n\n")
							time.Sleep(flowdproto.StreamHeartbeat)
							_, _ = io.WriteString(server, ": keepalive\n\n")
						}
						_, _ = io.Copy(io.Discard, br) // silent until the client hangs up
					}()
					return client, nil
				}}
				c := (&Dialer{HTTP: &http.Client{Transport: tr}}).Dial(flowdproto.Endpoint{Address: "flowd", Token: "t"})
				ctx, cancel := context.WithTimeout(t.Context(), time.Hour) // hang guard, fake time
				defer cancel()
				start := time.Now()
				n, err := tt.read(ctx, c)
				if n != tt.items || !errors.Is(err, flowdproto.ErrUnavailable) || !errors.Is(err, errStreamIdle) {
					t.Errorf("%d items, end %v", n, err)
				}
				if got := time.Since(start); got != tt.ends {
					t.Errorf("ended after %v, want %v", got, tt.ends)
				}
			})
		})
	}
}

// A control reply flowd does not answer fails with ErrUnavailable well within the shortest time flowd holds a caller
// (a chat tool's 30 s), so it can be sent again.
func TestReplyControl_unansweredFailsSoon(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		tr := &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer func() { _ = server.Close() }()
				_, _ = io.Copy(io.Discard, server) // silent until the client hangs up
			}()
			return client, nil
		}}
		c := (&Dialer{HTTP: &http.Client{Transport: tr}}).Dial(flowdproto.Endpoint{Address: "flowd", Token: "t"})
		start := time.Now()
		err := c.ReplyControl(t.Context(), flowdproto.ControlReply{ID: "q1"})
		if got := time.Since(start); !errors.Is(err, flowdproto.ErrUnavailable) || got > 15*time.Second {
			t.Errorf("ended after %v with %v", got, err)
		}
	})
}

// drain counts a stream's items up to its error.
func drain[T any](items iter.Seq2[T, error]) (int, error) {
	n := 0
	for _, err := range items {
		if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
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

// An attachment body of MaxAttachmentAny bytes is read and one beyond it is refused.
func TestAttachment(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/huge/"):
			_, _ = w.Write(bytes.Repeat([]byte{1}, flowdproto.MaxAttachmentAny+1))
		case strings.HasPrefix(r.URL.Path, "/v1/sessions/max/"):
			_, _ = w.Write(bytes.Repeat([]byte{1}, flowdproto.MaxAttachmentAny))
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	c := dial(srv)
	if b, err := c.Attachment(ctx, "max", "a1"); err != nil || len(b) != flowdproto.MaxAttachmentAny {
		t.Errorf("get of a body of MaxAttachmentAny: %d bytes, %v", len(b), err)
	}
	if _, err := c.Attachment(ctx, "huge", "a1"); err == nil {
		t.Error("a body beyond MaxAttachmentAny was taken")
	}
}
