package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
)

const previewSession = "0193a8f2-5d1e-7c3a-9b2e-6F1D2A3B4C5D"

// previewServer is a server of previewSession whose preview file holds cfg ("" for none) and whose spec names two
// worktrees, web and api, below a temporary session directory, returned too; the working directory is web.
func previewServer(t *testing.T, cfg string) (*server, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "flaky")
	for _, wt := range []string{"web", "api", "web-other"} {
		if err := os.MkdirAll(filepath.Join(dir, wt, "docs"), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	spec, err := json.Marshal(map[string]any{"dir": dir, "cwd": filepath.Join(dir, "web"),
		"worktrees": []map[string]string{{"path": filepath.Join(dir, "web")}, {"path": filepath.Join(dir, "api")}}})
	if err != nil {
		t.Fatal(err)
	}
	specPath := filepath.Join(root, "spec.json")
	if err := os.WriteFile(specPath, spec, 0o600); err != nil {
		t.Fatal(err)
	}
	s := newServer("/nonexistent", previewSession, "", "", switches{})
	s.previewFile = filepath.Join(root, "preview.json")
	s.specFile = func(id string) string {
		if id != previewSession {
			t.Errorf("spec of %q", id)
		}
		return specPath
	}
	if cfg != "" {
		if err := os.WriteFile(s.previewFile, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return s, dir
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("<html></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func previewCall(args string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"preview","arguments":` + args + `}}`
}

const prodPreview = `{"scheme":"https","domain":"Preview.Example.com","port":0}`

// A port, a worktree file (escaped), a directory's index.html and a file in the session's directory outside every
// worktree each get their address.
func TestPreviewAddresses(t *testing.T) {
	s, dir := previewServer(t, prodPreview)
	writeFile(t, filepath.Join(dir, "web", "docs", "a b#1.html"))
	writeFile(t, filepath.Join(dir, "web", "docs", "index.html"))
	writeFile(t, filepath.Join(dir, "api", "report.html"))
	writeFile(t, filepath.Join(dir, "secret.html"))
	abs := filepath.Join(dir, "api", "report.html")
	const base = "https://preview-6f1d2a3b4c5d-0.preview.example.com/"
	for args, want := range map[string]string{
		`{"port":5173}`: "5173: https://preview-6f1d2a3b4c5d-5173.preview.example.com",
		`{"paths":["./docs/a b#1.html",` + jsonString(abs) + `]}`: "./docs/a b#1.html: " + base +
			"web/docs/a%20b%231.html\n" + abs + ": " + base + "api/report.html",
		`{"paths":["docs"]}`:           "docs: " + base + "web/docs/",
		`{"paths":["../secret.html"]}`: "../secret.html: " + base + "secret.html",
	} {
		res := callWith(t, s, previewCall(args))
		if res.IsError != nil || res.Content[0].Text != want {
			t.Errorf("%s: %+v, want %q", args, res, want)
		}
	}
}

// A file another user owns is refused, in a worktree and in the session's directory: flowd would not serve it.
func TestPreviewOwner(t *testing.T) {
	s, dir := previewServer(t, prodPreview)
	writeFile(t, filepath.Join(dir, "web", "index.html"))
	writeFile(t, filepath.Join(dir, "secret.html"))
	defer func(f func() int) { agentUID = f }(agentUID)
	agentUID = func() int { return os.Geteuid() + 1 }
	res := callWith(t, s, previewCall(`{"paths":["index.html"]}`))
	if res.IsError == nil || !strings.Contains(res.Content[0].Text, "belongs to another user") {
		t.Errorf("worktree file: %+v", res)
	}
	res = callWith(t, s, previewCall(`{"paths":["../secret.html"]}`))
	if res.IsError == nil || res.Content[0].Text != "`"+dir+"` is not a directory of the agent; files in it are not served." {
		t.Errorf("session directory file: %+v", res)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// One refusal per rule: arguments, .git, outside the session, a link out of its worktree, a linked worktree, the
// reserved name.
func TestPreviewErrors(t *testing.T) {
	s, dir := previewServer(t, prodPreview)
	out := filepath.Join(filepath.Dir(dir), "out.html")
	writeFile(t, out)
	web := filepath.Join(dir, "web")
	if err := os.Symlink(out, filepath.Join(web, "link.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(web, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(web, ".git", "config"))
	if err := os.Mkdir(filepath.Join(dir, "__flow"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "__flow", "x.html"))
	api := filepath.Join(dir, "api")
	if err := os.Rename(api, filepath.Join(dir, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("moved", api); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "moved", "x.html"))
	for args, want := range map[string]string{
		`{}`:                             "Give a `port`",
		`{"port":70000}`:                 "1 to 65535",
		`{"paths":[".git/config"]}`:      "files under .git are not served",
		`{"paths":["/etc/hosts"]}`:       "outside the session's directory",
		`{"paths":["link.html"]}`:        "link.html` is a link out of its worktree; give the file it points to.",
		`{"paths":["docs"]}`:             "directory without an index.html",
		`{"paths":["../api/x.html"]}`:    "`" + api + "` is a link, not the worktree; give the file's real path.",
		`{"paths":["../__flow/x.html"]}`: "the name __flow is taken by the preview itself",
	} {
		res := callWith(t, s, previewCall(args))
		if res.IsError == nil || !strings.Contains(res.Content[0].Text, want) {
			t.Errorf("%s: %+v, want %q", args, res, want)
		}
	}
}

// A session that works in another one (a build forked from its spec session) gets addresses of its own for the files
// there, in the worktrees and beside them; its own directory is not served.
func TestPreviewWorkIn(t *testing.T) {
	for name, tc := range map[string]struct {
		cwd    string // below the other session's directory
		shared []string
		want   map[string]string
	}{
		"one worktree": {"web", []string{"web"}, map[string]string{
			"page.html": "web/page.html", "../.scratch/mock/m.html": ".scratch/mock/m.html"}},
		"several": {"", []string{"web", "api"}, map[string]string{
			"api/page.html": "api/page.html", ".scratch/mock/m.html": ".scratch/mock/m.html"}},
		"none": {"", nil, map[string]string{".scratch/mock/m.html": ".scratch/mock/m.html"}},
	} {
		t.Run(name, func(t *testing.T) {
			s, dir := previewServer(t, prodPreview)
			if err := os.MkdirAll(filepath.Join(dir, ".scratch", "mock"), 0o750); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"web/page.html", "api/page.html", ".scratch/mock/m.html"} {
				writeFile(t, filepath.Join(dir, f))
			}
			own := t.TempDir()
			writeFile(t, filepath.Join(own, "own.html"))
			shared := []map[string]string{}
			for _, wt := range tc.shared {
				shared = append(shared, map[string]string{"path": filepath.Join(dir, wt)})
			}
			b, err := json.Marshal(map[string]any{"dir": own, "cwd": filepath.Join(dir, tc.cwd), "worktrees": nil,
				"shared": shared, "session": map[string]string{"workIn": "other"}})
			if err != nil {
				t.Fatal(err)
			}
			spec := filepath.Join(t.TempDir(), "spec.json")
			if err := os.WriteFile(spec, b, 0o600); err != nil {
				t.Fatal(err)
			}
			s.specFile = func(string) string { return spec }
			for p, rel := range tc.want {
				res := callWith(t, s, previewCall(`{"paths":[`+jsonString(p)+`]}`))
				want := p + ": https://preview-6f1d2a3b4c5d-0.preview.example.com/" + rel
				if res.IsError != nil || res.Content[0].Text != want {
					t.Errorf("%s: %+v, want %q", p, res, want)
				}
			}
			res := callWith(t, s, previewCall(`{"paths":[`+jsonString(filepath.Join(own, "own.html"))+`]}`))
			if res.IsError == nil || !strings.Contains(res.Content[0].Text, "outside the session's directory") {
				t.Errorf("own directory: %+v", res)
			}
		})
	}
}

func TestPreviewRequests(t *testing.T) {
	s, _ := previewServer(t, "") // the log needs no preview settings
	at := func(s int) time.Time { return time.Date(2026, 12, 5, 14, 5, s, 0, time.Local) }
	item := func(s int, method, path string, port, status int, ms float64) flowdproto.PreviewLogItem {
		return flowdproto.PreviewLogItem{Seq: int64(s), At: at(s), Method: method, Path: path, Port: port,
			Status: status, Ms: ms}
	}
	b, err := json.Marshal(flowdproto.PreviewLog{Log: "L1", AsOf: at(30),
		Items:  []flowdproto.PreviewLogItem{item(1, "GET", "/", 5173, 200, 12.4), item(2, "GET", "/app.js", 0, 404, 3.2)},
		Errors: []flowdproto.PreviewLogItem{item(2, "GET", "/app.js", 0, 404, 3.2)}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "log.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	oldLog, oldNow := previewLogFile, now
	t.Cleanup(func() { previewLogFile, now = oldLog, oldNow })
	previewLogFile = func(string) string { return path }
	now = func() time.Time { return at(34) }

	res := callWith(t, s, previewCall(`{"requests":200}`))
	want := "Requests as of 14:05:30, 4 s ago (log L1):\n14:05:01 GET / → 200 · port 5173 · 12 ms\n" +
		"14:05:02 GET /app.js → 404 · files · 3 ms"
	if res.IsError != nil || res.Content[0].Text != want {
		t.Errorf("%+v, want %q", res, want)
	}
}
