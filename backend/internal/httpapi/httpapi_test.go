package httpapi

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
)

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return resp.StatusCode, string(b)
}

// The server answers its version and kit's probes itself (the test client connects from loopback, the only caller the
// probes answer) and hands the rest to Static.
func TestServer(t *testing.T) {
	static := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, "SPA")
	})
	srv := httptest.NewServer(New(Options{Version: "1.2.3", Static: static}))
	t.Cleanup(srv.Close)
	code, body := get(t, srv.URL+"/api/version")
	var v apitypes.Version
	if err := json.Unmarshal([]byte(body), &v); code != http.StatusOK || err != nil || v.Version != "1.2.3" {
		t.Errorf("/api/version = %d %q", code, body)
	}
	if code, body := get(t, srv.URL+"/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz = %d %q, want 200 ok", code, body)
	}
	if code, body := get(t, srv.URL+"/sessions/42"); code != http.StatusOK || body != "SPA" {
		t.Errorf("/sessions/42 = %d %q, want the SPA", code, body)
	}
}
