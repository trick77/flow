package flowdclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

func TestPort(t *testing.T) {
	type seen struct{ method, uri, auth, proto, body string }
	got := make(chan seen, 4)
	flowd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.RequestURI, r.Header.Get("Authorization"), r.Header.Get(flowdproto.HeaderProtocol), string(b)}
		w.Header().Set(flowdproto.HeaderProtocol, strconv.Itoa(flowdproto.Protocol)) // as flowd sets on every answer
		w.Header().Set("X-App", "yes")
		_, _ = io.WriteString(w, "app")
	}))
	defer flowd.Close()
	c := dial(flowd)

	front := httptest.NewServer(c.Port(5173))
	defer front.Close()
	req, _ := http.NewRequest(http.MethodPut, front.URL+"/x?y=1", strings.NewReader("body"))
	req.Header.Set("Authorization", "Bearer browser")
	req.Header.Set(flowdproto.HeaderProtocol, "0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "app" || resp.Header.Get("X-App") != "yes" ||
		resp.Header.Get(flowdproto.HeaderProtocol) != "" {
		t.Errorf("answer %d %q %v", resp.StatusCode, b, resp.Header)
	}
	want := seen{http.MethodPut, "/v1/ports/5173/x?y=1", "Bearer t", strconv.Itoa(flowdproto.Protocol), "body"}
	if s := <-got; s != want {
		t.Errorf("flowd saw %+v, want %+v", s, want)
	}
}
