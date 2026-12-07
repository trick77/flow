package supervisor

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host"
	"github.com/trick77/flow/internal/layout"
)

// The files route serves the files of a session's worktrees and of its directory read-only and nothing outside: no
// .git, no escape by .. or a link, no directory listing, no FIFO.
func TestFiles(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s1", "demo", "trick77/toolkit")); err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(r.root, layout.Worktree(testPD, "demo", "toolkit"))
	sessDir := filepath.Join(r.root, layout.SessionDir(testPD, "demo"))
	writeIn := func(dir, name, content string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, content string) {
		t.Helper()
		writeIn(wt, name, content)
	}
	write("index.html", "<p>mock</p>")
	write("site/style.css", "p{}")
	write("site/page/index.html", "page")
	write("empty/keep.txt", "x")
	write("sub/.git/config", "secret")
	write("report:2026/index.html", "report")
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
	writeIn(sessDir, "index.html", "session index")
	writeIn(sessDir, "Notes.html", "notes")
	writeIn(sessDir, ".cache/x.html", "cached")
	writeIn(sessDir, "a b.html", "spaced")
	writeIn(sessDir, "sub/index.html", "sub")
	writeIn(sessDir, ".git/config", "secret")
	writeIn(sessDir, "sub/.git/config", "secret")
	if err := os.Symlink(outside, filepath.Join(sessDir, "out.txt")); err != nil {
		t.Fatal(err)
	}
	// Links to a .git, all inside their root. The worktree's own .git is a file, sub/.git a directory.
	writeIn(sessDir, "linkedindex/keep.txt", "x")
	for link, target := range map[string]string{
		filepath.Join(sessDir, "g"):                      ".git",
		filepath.Join(sessDir, "a"):                      "b",
		filepath.Join(sessDir, "b"):                      ".git",
		filepath.Join(sessDir, "linkedindex/index.html"): "../.git/config",
		filepath.Join(wt, "g"):                           ".git",
		filepath.Join(wt, "gsub"):                        "sub/.git",
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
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
		"/toolkit/":                {"text/html; charset=utf-8", "<p>mock</p>"},
		"/toolkit/index.html":      {"text/html; charset=utf-8", "<p>mock</p>"},
		"/toolkit/site/style.css":  {"text/css; charset=utf-8", "p{}"},
		"/toolkit/site/page/":      {"text/html; charset=utf-8", "page"},
		"/toolkit/README":          {"", "trick77/toolkit"},
		"/.%2Ftoolkit/README":      {"", "trick77/toolkit"},
		"/x%2F..%2Ftoolkit/README": {"", "trick77/toolkit"},
		"/toolkit/in.css":          {"text/css; charset=utf-8", "p{}"},
		"/toolkit/linked.css":      {"text/css; charset=utf-8", "p{}"},
		"/Notes.html":              {"text/html; charset=utf-8", "notes"},
		"/.cache/x.html":           {"text/html; charset=utf-8", "cached"},
		"/a%20b.html":              {"text/html; charset=utf-8", "spaced"},
		"/sub/":                    {"text/html; charset=utf-8", "sub"},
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
		"/Notes.html/", "/toolkit/index.html/",
		"/missing.html", "/.git/config", "/sub/.git/config", "/out.txt", "/sub%2F..%2F", "/..%2Fdemo%2FNotes.html",
		"/g", "/g/config", "/a/config", "/linkedindex/", "/toolkit/g", "/toolkit/g/config", "/toolkit/gsub/config",
	} {
		if resp, body := do(http.MethodGet, p); resp.StatusCode != http.StatusNotFound || strings.Contains(body, "outside") {
			t.Errorf("%s: %d %q", p, resp.StatusCode, body)
		}
	}

	// A directory without its slash is sent to it, relative to wherever the route is mounted; "./" keeps a colon in
	// the name from reading as a scheme.
	for p, want := range map[string]string{
		"/toolkit/site/page?x=1": "./page/?x=1", "/toolkit": "./toolkit/", "/toolkit/report:2026": "./report:2026/",
		"/sub": "./sub/",
	} {
		if resp, _ := do(http.MethodGet, p); resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != want {
			t.Errorf("%s: redirect %d %q, want %q", p, resp.StatusCode, resp.Header.Get("Location"), want)
		}
	}
	if resp, body := do(http.MethodGet, "/toolkit/report:2026/"); resp.StatusCode != http.StatusOK || body != "report" {
		t.Errorf("colon directory: %d %q", resp.StatusCode, body)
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

	// The spec is the agent's to rewrite: a worktree path it forges is never opened, the layout's path is.
	forged := filepath.Join(t.TempDir(), "elsewhere")
	for _, d := range []string{"toolkit", "evil"} {
		if err := os.MkdirAll(filepath.Join(forged, d), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(forged, d, "secret.txt"), []byte("outside"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	specPath := filepath.Join(r.root, layout.SessionSpecFile("s1"))
	orig, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatal(err)
	}
	var sp host.Spec
	if err := json.Unmarshal(orig, &sp); err != nil {
		t.Fatal(err)
	}
	sp.Worktrees[0].Path = filepath.Join(forged, "toolkit")
	sp.Worktrees = append(sp.Worktrees, flowdproto.WorktreeState{Repo: "x/evil", Path: filepath.Join(forged, "evil")})
	b, err = json.Marshal(sp)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(specPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/toolkit/secret.txt", "/evil/secret.txt"} {
		if resp, body := do(http.MethodGet, p); resp.StatusCode != http.StatusNotFound || body == "outside" {
			t.Errorf("forged spec %s: %d %q", p, resp.StatusCode, body)
		}
	}
	if resp, body := do(http.MethodGet, "/toolkit/index.html"); resp.StatusCode != http.StatusOK || body != "<p>mock</p>" {
		t.Errorf("forged spec, layout's worktree: %d %q", resp.StatusCode, body)
	}
	if err := os.WriteFile(specPath, orig, 0o600); err != nil {
		t.Fatal(err)
	}

	// A link in place of the worktree directory is not followed, even to a directory the agent owns.
	if err := os.Rename(wt, wt+".bak"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(wt+".bak", wt); err != nil {
		t.Fatal(err)
	}
	if resp, _ := do(http.MethodGet, "/toolkit/index.html"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("linked worktree: %d", resp.StatusCode)
	}

	// A worktree the spec names but that is gone serves nothing.
	if err := os.Remove(wt); err != nil {
		t.Fatal(err)
	}
	if resp, _ := do(http.MethodGet, "/toolkit/index.html"); resp.StatusCode != http.StatusNotFound {
		t.Errorf("removed worktree: %d", resp.StatusCode)
	}

	// Nor does it fall back to the session directory, where a link that stays inside it would lead to the file.
	if err := os.Symlink("toolkit.bak", wt); err != nil {
		t.Fatal(err)
	}
	if resp, body := do(http.MethodGet, "/toolkit.bak/README"); resp.StatusCode != http.StatusOK || body != "trick77/toolkit" {
		t.Errorf("renamed worktree in the session directory: %d %q", resp.StatusCode, body)
	}
	gone := []string{"/toolkit/README", "/.%2Ftoolkit/README", "/x%2F..%2Ftoolkit/README"}
	for _, p := range gone {
		if resp, _ := do(http.MethodGet, p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("removed worktree, fall back %s: %d", p, resp.StatusCode)
		}
	}
	if err := os.Remove(wt); err != nil {
		t.Fatal(err)
	}
	for _, p := range gone {
		if resp, _ := do(http.MethodGet, p); resp.StatusCode != http.StatusNotFound {
			t.Errorf("removed worktree, nothing in its place %s: %d", p, resp.StatusCode)
		}
	}

	// A session without a repository serves its directory.
	if _, err := r.api.EnsureSession(ctx, sessionSpec("s2", "bare")); err != nil {
		t.Fatal(err)
	}
	writeIn(filepath.Join(r.root, layout.SessionDir(testPD, "bare")), "page.html", "bare page")
	bare := httptest.NewServer(r.api.Files("s2"))
	defer bare.Close()
	resp, err = http.Get(bare.URL + "/page.html")
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(b) != "bare page" {
		t.Errorf("session without a repository: %d %q", resp.StatusCode, b)
	}
}
