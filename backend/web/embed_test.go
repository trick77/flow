package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/trick77/ship/kit/spa"
)

func serve(h http.Handler, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestHandler_unbuiltServesPlaceholder(t *testing.T) {
	rec := serve(handler(fstest.MapFS{".gitkeep": {}}), "/")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "built without its UI") {
		t.Errorf("unbuilt / = %d %q, want 503 and the placeholder", rec.Code, rec.Body.String())
	}
}

// The embedded dist is either a real build or only .gitkeep: both must serve /, one way or the other.
func TestSPAHandler_servesTheEmbeddedDist(t *testing.T) {
	rec := serve(SPAHandler(), "/")
	want := http.StatusServiceUnavailable
	if spa.Built(dist()) {
		want = http.StatusOK
	}
	if rec.Code != want {
		t.Errorf("/ = %d, want %d (built: %v)", rec.Code, want, spa.Built(dist()))
	}
}
