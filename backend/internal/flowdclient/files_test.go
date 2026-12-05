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

func TestFiles(t *testing.T) {
	type seen struct{ method, uri, auth, proto string }
	got := make(chan seen, 4)
	flowd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{r.Method, r.RequestURI, r.Header.Get("Authorization"), r.Header.Get(flowdproto.HeaderProtocol)}
		w.Header().Set(flowdproto.HeaderProtocol, strconv.Itoa(flowdproto.Protocol))
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<p>mock</p>")
	}))
	defer flowd.Close()
	c := NewDialer().Dial(flowdproto.Endpoint{Address: strings.TrimPrefix(flowd.URL, "http://"), Token: "t"})
	front := httptest.NewServer(c.Files("s1"))
	defer front.Close()

	req, _ := http.NewRequest(http.MethodGet, front.URL+"/toolkit/docs/a%20b.html?v=2", nil)
	req.Header.Set("Authorization", "Bearer browser")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "<p>mock</p>" || resp.Header.Get(flowdproto.HeaderProtocol) != "" {
		t.Errorf("answer %d %q %v", resp.StatusCode, b, resp.Header)
	}
	want := seen{http.MethodGet, "/v1/sessions/s1/files/toolkit/docs/a%20b.html?v=2", "Bearer t", strconv.Itoa(flowdproto.Protocol)}
	if s := <-got; s != want {
		t.Errorf("flowd saw %+v, want %+v", s, want)
	}

	req, _ = http.NewRequest(http.MethodHead, front.URL+"/toolkit/", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("HEAD: %d", resp.StatusCode)
	}
	if s := <-got; s.method != http.MethodHead || s.uri != "/v1/sessions/s1/files/toolkit/" {
		t.Errorf("HEAD: flowd saw %+v", s)
	}

	// An id that needs escaping stays one segment.
	odd := httptest.NewServer(c.Files("a/b"))
	defer odd.Close()
	resp, err = http.Get(odd.URL + "/x")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if s := <-got; s.uri != "/v1/sessions/a%2Fb/files/x" {
		t.Errorf("escaped id: flowd saw %+v", s)
	}
}
