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
	if err := syscall.Mkfifo(filepath.Join(wt, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	writeIn(sessDir, "Notes.html", "notes")
	writeIn(sessDir, "sub/index.html", "sub")
	writeIn(filepath.Join(r.root, layout.SessionScratch(testPD, "demo")), "mock/index.html", "scratch")
	writeIn(sessDir, ".git/config", "secret")
	if err := os.Symlink(outside, filepath.Join(sessDir, "out.txt")); err != nil {
		t.Fatal(err)
	}
	// Links to a .git, all inside their root. sub/.git is a directory.
	writeIn(sessDir, "linkedindex/keep.txt", "x")
	for link, target := range map[string]string{
		filepath.Join(sessDir, "g"):                      ".git",
		filepath.Join(sessDir, "linkedindex/index.html"): "../.git/config",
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
		"/toolkit/":               {"text/html; charset=utf-8", "<p>mock</p>"},
		"/toolkit/site/style.css": {"text/css; charset=utf-8", "p{}"},
		"/toolkit/README":         {"", "trick77/toolkit"},
		"/toolkit/in.css":         {"text/css; charset=utf-8", "p{}"},
		"/Notes.html":             {"text/html; charset=utf-8", "notes"},
		"/sub/":                   {"text/html; charset=utf-8", "sub"},
		"/.scratch/mock/":         {"text/html; charset=utf-8", "scratch"},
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
		"/", "/toolkit/.git", "/toolkit/sub/.git/config", "/toolkit/out.txt", "/toolkit/empty/", "/toolkit/pipe",
		"/toolkit/..%2F..%2F..%2Foutside.txt", "/.git/config", "/out.txt", "/..%2Fdemo%2FNotes.html",
		"/g/config", "/linkedindex/", "/toolkit/gsub/config",
	} {
		if resp, body := do(http.MethodGet, p); resp.StatusCode != http.StatusNotFound || strings.Contains(body, "outside") {
			t.Errorf("%s: %d %q", p, resp.StatusCode, body)
		}
	}

	// A directory without its slash is sent to it, relative to wherever the route is mounted; "./" keeps a colon in
	// the name from reading as a scheme.
	if resp, _ := do(http.MethodGet, "/toolkit/report:2026"); resp.StatusCode != http.StatusFound ||
		resp.Header.Get("Location") != "./report:2026/" {
		t.Errorf("redirect %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp, _ := do(http.MethodPut, "/toolkit/new.txt"); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("PUT: %d", resp.StatusCode)
	}

	// The spec is the agent's to rewrite: a worktree path it forges is never opened, the layout's path is.
	forged := filepath.Join(t.TempDir(), "elsewhere")
	writeIn(forged, "toolkit/secret.txt", "outside")
	writeIn(forged, "evil/secret.txt", "outside")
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
	b, err := json.Marshal(sp)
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
}

// A session that works in another one serves that one's directory and worktrees under its own id: a build forked from
// its spec session, and a worker of that build two hops away. Nothing once the directory is another session's.
func TestFiles_workIn(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	fork := workIn("s2", "build", "s1")
	fork.ForkOf, fork.SpecID, fork.FromSpec = "s1", "s1", true
	worker := workIn("s3", "impl", "s2")
	worker.ParentID = "s2"
	ensure(t, r, sessionSpec("s1", "lead", "trick77/toolkit"), fork, worker)
	mock := filepath.Join(r.root, layout.SessionScratch(testPD, "lead"), "mock")
	if err := os.MkdirAll(mock, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(mock, "m.html"), "mock")
	writeFile(t, filepath.Join(r.root, layout.Worktree(testPD, "lead", "toolkit"), "page.html"), "page")
	get := func(id, p string) (int, string) {
		t.Helper()
		front := httptest.NewServer(r.api.Files(id))
		defer front.Close()
		resp, err := http.Get(front.URL + p) //nolint:noctx // the test's own server, closed below
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, id := range []string{"s2", "s3"} {
		for p, want := range map[string]string{"/.scratch/mock/m.html": "mock", "/toolkit/page.html": "page"} {
			if code, body := get(id, p); code != http.StatusOK || body != want {
				t.Errorf("%s %s: %d %q, want %q", id, p, code, body, want)
			}
		}
		if code, _ := get(id, "/toolkit/.git"); code != http.StatusNotFound {
			t.Errorf("%s .git: %d", id, code)
		}
	}
	claim := filepath.Join(r.root, layout.SessionClaim(testPD, "lead"))
	if err := os.WriteFile(claim, []byte("s9"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _ := get("s2", "/.scratch/mock/m.html"); code != http.StatusNotFound {
		t.Errorf("directory claimed by another session: %d", code)
	}
}

// The files route serves a chat's own directory (layout.ChatDir of its id): a file of a session-shaped directory
// under its name is never the chat's.
func TestFiles_chatDir(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := context.Background()
	if _, err := r.api.EnsureSession(ctx, chatSpec("c1")); err != nil {
		t.Fatal(err)
	}
	write := func(dir, name, content string) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(r.root, layout.ChatDir("c1")), "diagram.svg", "<svg/>")
	write(filepath.Join(r.root, layout.SessionDir("", "c1")), "imposter.svg", "not the chat's")
	front := httptest.NewServer(r.api.Files("c1"))
	defer front.Close()
	do := func(p string) (int, string) {
		t.Helper()
		resp, err := http.Get(front.URL + p) //nolint:noctx // the test's own server, closed below
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := do("/diagram.svg"); code != http.StatusOK || body != "<svg/>" {
		t.Errorf("chat's file: %d %q", code, body)
	}
	if code, body := do("/imposter.svg"); code != http.StatusNotFound || body == "not the chat's" {
		t.Errorf("session-shaped directory under the chat's name: %d %q", code, body)
	}
}
