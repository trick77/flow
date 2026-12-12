package flowdclient

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
)

// A file request reaches flowd under the session's route with flowd's token, never the browser's.
func TestFiles(t *testing.T) {
	type seen struct{ method, uri, auth string }
	got := make(chan seen, 1)
	flowd := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{r.Method, r.RequestURI, r.Header.Get("Authorization")}
		w.Header().Set(flowdproto.HeaderProtocol, strconv.Itoa(flowdproto.Protocol))
		_, _ = io.WriteString(w, "<p>mock</p>")
	}))
	defer flowd.Close()
	front := httptest.NewServer(dial(flowd).Files("a/b"))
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
	want := seen{http.MethodGet, "/v1/sessions/a%2Fb/files/toolkit/docs/a%20b.html?v=2", "Bearer t"}
	if s := <-got; s != want {
		t.Errorf("flowd saw %+v, want %+v", s, want)
	}
}
