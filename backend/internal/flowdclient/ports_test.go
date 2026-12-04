package flowdclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
)

func TestPorts(t *testing.T) {
	ctx := context.Background()
	body := `[{"port":3000,"session":"s1","process":"node"},{"port":5173,"loopback":true}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/ports" || r.Header.Get("Authorization") != "Bearer t" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(srv.URL, "http://"), Token: "t"})
	got, err := c.Ports(ctx)
	want := []flowdproto.Listener{{Port: 3000, Session: "s1", Process: "node"}, {Port: 5173, Loopback: true}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Ports = %+v, %v", got, err)
	}
	body = `[]`
	if got, err := c.Ports(ctx); err != nil || got == nil || len(got) != 0 {
		t.Errorf("none: %#v, %v", got, err)
	}

	// A flowd that predates the route answers its mux's plain 404.
	old := httptest.NewServer(http.NotFoundHandler())
	defer old.Close()
	c = NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(old.URL, "http://"), Token: "t"})
	if _, err := c.Ports(ctx); !errors.Is(err, ErrUnsupported) {
		t.Errorf("older flowd: %v", err)
	}
}

func TestFakePorts(t *testing.T) {
	f := flowdfake.New("sb")
	if got, err := f.Ports(context.Background()); err != nil || got == nil || len(got) != 0 {
		t.Errorf("unset: %#v, %v", got, err)
	}
	in := []flowdproto.Listener{{Port: 8080, Session: "s2"}, {Port: 3000, Session: "s1"}}
	f.SetPorts(in)
	in[0].Port = 1
	got, _ := f.Ports(context.Background())
	if want := []flowdproto.Listener{{Port: 3000, Session: "s1"}, {Port: 8080, Session: "s2"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Ports = %+v", got)
	}
	got[0].Session = "changed"
	if again, _ := f.Ports(context.Background()); again[0].Session != "s1" {
		t.Errorf("a caller's change leaked: %+v", again)
	}
}
