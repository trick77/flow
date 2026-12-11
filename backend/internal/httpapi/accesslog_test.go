package httpapi

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRoutineAnswerLogsAtInfo(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	h := New(Options{Guard: passGuard{}, Static: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/routine" {
			Routine(r.Context())
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})})
	for path, want := range map[string]string{"/routine": "level=INFO", "/fault": "level=ERROR"} {
		buf.Reset()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
		line := buf.String()
		if !strings.Contains(line, "http_request") || !strings.Contains(line, "status=503") ||
			!strings.Contains(line, want) {
			t.Errorf("%s: want %s, logged %q", path, want, line)
		}
	}
}

func TestPreviewHostsAreNotAccessLogged(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })

	isPreview := func(host string) bool { return strings.HasSuffix(host, ".flow.example.com") }
	h := New(Options{Static: http.NotFoundHandler(), Guard: passGuard{}, IsPreviewHost: isPreview,
		Preview: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "backend starting", http.StatusBadGateway)
		})})

	req := httptest.NewRequest("GET", "/src/main.tsx", nil)
	req.Host = "preview-0123456789ab-5173.flow.example.com:443"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("preview = %d", rec.Code)
	}
	if strings.Contains(buf.String(), "http_request") {
		t.Errorf("preview request logged: %s", buf.String())
	}

	req = httptest.NewRequest("GET", "/api/version", nil)
	req.Host = "flow.example.com"
	h.ServeHTTP(httptest.NewRecorder(), req)
	if !strings.Contains(buf.String(), "http_request") {
		t.Errorf("API request not logged: %q", buf.String())
	}
}
