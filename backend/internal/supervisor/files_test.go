package supervisor

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// The files route serves a worktree's files read-only and nothing outside it: no .git, no escape by .. or a link,
// no directory listing, no FIFO.
func TestFiles(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	write := func(name, content string) {
		t.Helper()
		p := filepath.Join(wt, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", "<p>mock</p>")
	write("site/style.css", "p{}")
	write("site/page/index.html", "page")
	write("empty/keep.txt", "x")
	write("sub/.git/config", "secret")
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(wt, "out.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("site/style.css", filepath.Join(wt, "in.css")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(wt, "site/style.css"), filepath.Join(wt, "linked.css")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(wt, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}

	front := httptest.NewServer(r.api.Files("s1"))
	defer front.Close()
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	do := func(method, p string, hdr ...string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(method, front.URL+p, nil)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := noFollow.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}

	for p, want := range map[string]struct{ ctype, body string }{
		"/toolkit/":               {"text/html; charset=utf-8", "<p>mock</p>"},
		"/toolkit/index.html":     {"text/html; charset=utf-8", "<p>mock</p>"},
		"/toolkit/site/style.css": {"text/css; charset=utf-8", "p{}"},
		"/toolkit/site/page/":     {"text/html; charset=utf-8", "page"},
		"/toolkit/README":         {"", "trick77/toolkit"},
		"/toolkit/in.css":         {"text/css; charset=utf-8", "p{}"},
		"/toolkit/linked.css":     {"text/css; charset=utf-8", "p{}"},
	} {
		resp, body := do(http.MethodGet, p)
		if resp.StatusCode != http.StatusOK || body != want.body ||
			want.ctype != "" && resp.Header.Get("Content-Type") != want.ctype {
			t.Errorf("%s: %d %q %q", p, resp.StatusCode, resp.Header.Get("Content-Type"), body)
			continue
		}
		if resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: headers %v", p, resp.Header)
		}
	}

	for _, p := range []string{
		"/", "/ship/README", "/toolkit/missing.html", "/toolkit/.git", "/toolkit/sub/.git/config",
		"/toolkit/out.txt", "/toolkit/empty/", "/toolkit/pipe", "/toolkit/..%2F..%2F..%2Foutside.txt",
	} {
		if resp, body := do(http.MethodGet, p); resp.StatusCode != http.StatusNotFound || strings.Contains(body, "outside") {
			t.Errorf("%s: %d %q", p, resp.StatusCode, body)
		}
	}

	// A directory without its slash is sent to it, relative to wherever the route is mounted.
	if resp, _ := do(http.MethodGet, "/toolkit/site/page?x=1"); resp.StatusCode != http.StatusFound ||
		resp.Header.Get("Location") != "page/?x=1" {
		t.Errorf("directory redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := do(http.MethodGet, "/toolkit"); resp.Header.Get("Location") != "toolkit/" {
		t.Errorf("worktree redirect: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	if resp, body := do(http.MethodGet, "/toolkit/index.html", "Range", "bytes=3-6"); resp.StatusCode != http.StatusPartialContent ||
		body != "mock" {
		t.Errorf("range: %d %q", resp.StatusCode, body)
	}
	if resp, body := do(http.MethodHead, "/toolkit/index.html"); resp.StatusCode != http.StatusOK || body != "" ||
		resp.ContentLength != int64(len("<p>mock</p>")) {
		t.Errorf("HEAD: %d %d %q", resp.StatusCode, resp.ContentLength, body)
	}
	if resp, _ := do(http.MethodPost, "/toolkit/index.html"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", resp.StatusCode)
	}
	if resp, _ := do(http.MethodPut, "/toolkit/new.txt"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(wt, "new.txt")); err == nil {
		t.Error("PUT created a file")
	}

	// An unknown session answers as the diff route does.
	unknown := httptest.NewServer(r.api.Files("s9"))
	defer unknown.Close()
	resp, err := http.Get(unknown.URL + "/toolkit/index.html")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(b), `"code":"`+flowdproto.CodeNotFound+`"`) {
		t.Errorf("unknown session: %d %s", resp.StatusCode, b)
	}
	if _, err := r.api.Diff(ctx, "s9", "trick77/toolkit"); err == nil || !strings.Contains(err.Error(), "session s9") {
		t.Errorf("diff of unknown session: %v", err)
	}

	// A worktree the spec names but that is gone serves nothing.
	if err := os.RemoveAll(wt); err != nil {
		t.Fatal(err)
	}
	if resp, _ := do(http.MethodGet, "/toolkit/index.html"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("removed worktree: %d", resp.StatusCode)
	}
}
