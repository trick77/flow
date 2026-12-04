package flowdclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
)

func TestPort(t *testing.T) {
	type seen struct{ method, uri, auth, proto, body string }
	got := make(chan seen, 4)
	flowd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.RequestURI, r.Header.Get("Authorization"), r.Header.Get(flowdproto.HeaderProtocol), string(b)}
		w.Header().Set(flowdproto.HeaderProtocol, strconv.Itoa(flowdproto.Protocol)) // as flowd sets on every answer
		w.Header().Set("X-App", "yes")
		if strings.HasPrefix(r.URL.Path, "/v1/ports/4000/") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"code":"not_found","detail":"port 4000 is not reachable"}`)
			return
		}
		_, _ = io.WriteString(w, "app")
	}))
	defer flowd.Close()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(flowd.URL, "http://"), Token: "t"})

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
	if resp.StatusCode != http.StatusOK || string(b) != "app" {
		t.Errorf("answer %d %q", resp.StatusCode, b)
	}
	if v := resp.Header.Get(flowdproto.HeaderProtocol); v != "" || resp.Header.Get("X-App") != "yes" {
		t.Errorf("response headers: %s %q, X-App %q", flowdproto.HeaderProtocol, v, resp.Header.Get("X-App"))
	}
	want := seen{http.MethodPut, "/v1/ports/5173/x?y=1", "Bearer t", strconv.Itoa(flowdproto.Protocol), "body"}
	if s := <-got; s != want {
		t.Errorf("flowd saw %+v, want %+v", s, want)
	}

	// flowd's refusal passes through as it is.
	down := httptest.NewServer(c.Port(4000))
	defer down.Close()
	resp, err = http.Get(down.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(b), `"not_found"`) {
		t.Errorf("refusal: %d %q", resp.StatusCode, b)
	}
	if v := resp.Header.Get(flowdproto.HeaderProtocol); v != "" {
		t.Errorf("refusal carries %s %q", flowdproto.HeaderProtocol, v)
	}
	if s := <-got; s.uri != "/v1/ports/4000/" {
		t.Errorf("root: %+v", s)
	}

	for _, p := range []int{0, -1, 65536} {
		rec := httptest.NewRecorder()
		c.Port(p).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("Port(%d): %d", p, rec.Code)
		}
	}
	select {
	case s := <-got:
		t.Errorf("a bad port reached flowd: %+v", s)
	default:
	}
}

func TestFakePort(t *testing.T) {
	f := flowdfake.New("sb")
	h := f.Port(3000)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Body.String() != "preview of port 3000" {
		t.Errorf("default page: %q", rec.Body.String())
	}
	f.SetPortHandler(3000, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "custom "+r.URL.Path)
	}))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/a", nil))
	if rec.Body.String() != "custom /a" {
		t.Errorf("set handler: %q", rec.Body.String())
	}
	f.SetPortHandler(3000, nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Body.String() != "preview of port 3000" {
		t.Errorf("reset: %q", rec.Body.String())
	}
}
