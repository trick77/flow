package mcp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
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
	s := newServer("/nonexistent", previewSession, "", "")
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

func TestPreviewListed(t *testing.T) {
	r := one(t, "/nonexistent", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	var res struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
			InputSchema struct {
				Type       string                    `json:"type"`
				Properties map[string]map[string]any `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatal(err)
	}
	tl := res.Tools[2]
	if tl.Name != "preview" || !tl.Annotations.ReadOnlyHint || tl.InputSchema.Type != "object" ||
		tl.InputSchema.Properties["port"]["type"] != "integer" || tl.InputSchema.Properties["paths"]["type"] != "array" ||
		tl.InputSchema.Properties["requests"]["type"] != "integer" ||
		tl.InputSchema.Properties["errors"]["type"] != "boolean" {
		t.Errorf("tool %s", r.Result)
	}
	if !strings.Contains(tl.Description, "never a localhost or 127.0.0.1 one") {
		t.Errorf("description %q", tl.Description)
	}
}

func TestPreviewPort(t *testing.T) {
	s, _ := previewServer(t, prodPreview)
	res := callWith(t, s, previewCall(`{"port":5173}`))
	if res.IsError != nil || res.Content[0].Text != "5173: https://flow-6f1d2a3b4c5d-5173.preview.example.com" {
		t.Errorf("%+v", res)
	}
}

func TestPreviewDevPort(t *testing.T) {
	s, dir := previewServer(t, `{"scheme":"http","domain":"localhost","port":8080}`)
	writeFile(t, filepath.Join(dir, "web", "index.html"))
	res := callWith(t, s, previewCall(`{"port":3000,"paths":["index.html"]}`))
	want := "3000: http://flow-6f1d2a3b4c5d-3000.localhost:8080\n" +
		"index.html: http://flow-6f1d2a3b4c5d-0.localhost:8080/web/index.html"
	if res.IsError != nil || res.Content[0].Text != want {
		t.Errorf("%+v", res)
	}
}

func TestPreviewPaths(t *testing.T) {
	s, dir := previewServer(t, prodPreview)
	writeFile(t, filepath.Join(dir, "web", "docs", "a b#1.html"))
	writeFile(t, filepath.Join(dir, "api", "report.html"))
	abs := filepath.Join(dir, "api", "report.html")
	res := callWith(t, s, previewCall(`{"paths":["./docs/a b#1.html",`+jsonString(abs)+`]}`))
	want := "./docs/a b#1.html: https://flow-6f1d2a3b4c5d-0.preview.example.com/web/docs/a%20b%231.html\n" +
		abs + ": https://flow-6f1d2a3b4c5d-0.preview.example.com/api/report.html"
	if res.IsError != nil || res.Content[0].Text != want {
		t.Errorf("%+v", res)
	}
}

// A directory with an index.html (the worktree itself too) is an address ending in a slash; a file, or a
// directory's index.html, another user owns is refused: flowd would not serve it.
func TestPreviewDirsAndOwner(t *testing.T) {
	s, dir := previewServer(t, prodPreview)
	writeFile(t, filepath.Join(dir, "web", "index.html"))
	writeFile(t, filepath.Join(dir, "web", "docs", "index.html"))
	res := callWith(t, s, previewCall(`{"paths":[".","docs"]}`))
	want := ".: https://flow-6f1d2a3b4c5d-0.preview.example.com/web/\n" +
		"docs: https://flow-6f1d2a3b4c5d-0.preview.example.com/web/docs/"
	if res.IsError != nil || res.Content[0].Text != want {
		t.Errorf("%+v", res)
	}

	defer func(f func() int) { agentUID = f }(agentUID)
	agentUID = func() int { return os.Geteuid() + 1 }
	for _, p := range []string{"index.html", "docs"} {
		res := callWith(t, s, previewCall(`{"paths":["`+p+`"]}`))
		if res.IsError == nil || !strings.Contains(res.Content[0].Text, "belongs to another user") ||
			!strings.Contains(res.Content[0].Text, "owned by the agent") {
			t.Errorf("%s: %+v", p, res)
		}
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestPreviewErrors(t *testing.T) {
	s, dir := previewServer(t, prodPreview)
	writeFile(t, filepath.Join(dir, "web-other", "x.html"))
	writeFile(t, filepath.Join(dir, "secret.html"))
	if err := os.Symlink(filepath.Join(dir, "secret.html"), filepath.Join(dir, "web", "link.html")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "web", ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "web", ".git", "config"))
	if err := os.Symlink(filepath.Join(dir, "web", ".git"), filepath.Join(dir, "web", "gitlink")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "web", "fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	for args, want := range map[string]string{
		`{}`:                                "Give a `port`",
		`{"paths":[]}`:                      "Give a `port`",
		`{"port":"x"}`:                      "`port` is an integer, `paths` an array of strings",
		`{"paths":"index.html"}`:            "`port` is an integer, `paths` an array of strings",
		`{"paths":[".git/config"]}`:         "files under .git are not served",
		`{"paths":["gitlink/config"]}`:      "files under .git are not served",
		`{"port":0}`:                        "1 to 65535",
		`{"port":70000}`:                    "1 to 65535",
		`{"port":80.5}`:                     "1 to 65535",
		`{"paths":["../secret.html"]}`:      "outside the session's worktrees",
		`{"paths":["../web-other/x.html"]}`: "outside the session's worktrees",
		`{"paths":["/etc/hosts"]}`:          "outside the session's worktrees",
		`{"paths":["link.html"]}`:           "outside the session's worktrees",
		`{"paths":["."]}`:                   "directory without an index.html",
		`{"paths":["missing.html"]}`:        "is not a file",
		`{"paths":["docs"]}`:                "directory without an index.html",
		`{"paths":["fifo"]}`:                "is not a file",
	} {
		res := callWith(t, s, previewCall(args))
		if res.IsError == nil || !strings.Contains(res.Content[0].Text, want) {
			t.Errorf("%s: %+v, want %q", args, res, want)
		}
	}
}

func TestPreviewSetup(t *testing.T) {
	s, _ := previewServer(t, "")
	if res := callWith(t, s, previewCall(`{"port":5173}`)); res.IsError == nil ||
		!strings.Contains(res.Content[0].Text, "not set up") {
		t.Errorf("no preview file: %+v", res)
	}
	for _, cfg := range []string{`{`, `{"scheme":"https"}`, `{"scheme":"https","domain":"d","port":-1}`} {
		s, _ := previewServer(t, cfg)
		if res := callWith(t, s, previewCall(`{"port":5173}`)); res.IsError == nil ||
			res.Content[0].Text != previewUnreadable {
			t.Errorf("%s: %+v", cfg, res)
		}
	}
	s, _ = previewServer(t, prodPreview)
	if err := os.Chmod(s.previewFile, 0); err == nil && os.Geteuid() != 0 {
		if res := callWith(t, s, previewCall(`{"port":5173}`)); res.Content[0].Text != previewUnreadable {
			t.Errorf("unreadable: %+v", res)
		}
	}
}

func TestPreviewSession(t *testing.T) {
	s, _ := previewServer(t, prodPreview)
	s.sessionID = "not-a-uuid"
	if res := callWith(t, s, previewCall(`{"port":5173}`)); res.Content[0].Text != previewNoSession {
		t.Errorf("bad session id: %+v", res)
	}
	s, _ = previewServer(t, prodPreview)
	s.specFile = func(string) string { return "/nonexistent" }
	if res := callWith(t, s, previewCall(`{"paths":["a.html"]}`)); res.Content[0].Text != previewNoSession {
		t.Errorf("no spec: %+v", res)
	}
	s, _ = previewServer(t, prodPreview)
	bad := filepath.Join(t.TempDir(), "spec.json")
	writeFile(t, bad)
	s.specFile = func(string) string { return bad }
	if res := callWith(t, s, previewCall(`{"paths":["a.html"]}`)); res.Content[0].Text != previewNoSession {
		t.Errorf("bad spec: %+v", res)
	}
	empty := filepath.Join(t.TempDir(), "spec.json")
	if err := os.WriteFile(empty, []byte(`{"worktrees":[{"path":""}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s.specFile = func(string) string { return empty }
	if res := callWith(t, s, previewCall(`{"paths":["a.html"]}`)); !strings.Contains(res.Content[0].Text,
		"as an absolute path") {
		t.Errorf("no working directory: %+v", res)
	}
	if res := callWith(t, s, previewCall(`{"paths":["/a.html"]}`)); !strings.Contains(res.Content[0].Text,
		"outside") {
		t.Errorf("no worktree: %+v", res)
	}
}

func TestShortID(t *testing.T) {
	for in, want := range map[string]string{previewSession: "6f1d2a3b4c5d", "abc": "", "xyz-6f1d2a3b4c5g": ""} {
		if got := shortID(in); got != want {
			t.Errorf("shortID(%q) = %q, want %q", in, got, want)
		}
	}
}

// previewLogAt points the preview request log at a temporary file holding body ("" for none) for the test's span.
func previewLogAt(t *testing.T, body string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "log.json")
	if body != "" {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := previewLogFile
	t.Cleanup(func() { previewLogFile = old })
	previewLogFile = func(id string) string {
		if id != previewSession {
			t.Errorf("log of %q", id)
		}
		return path
	}
}

func previewLogBody(t *testing.T) string {
	t.Helper()
	at := func(s int) time.Time { return time.Date(2026, 12, 5, 14, 5, s, 0, time.Local) }
	item := func(s int, method, path string, port, status int, ms float64) flowdproto.PreviewLogItem {
		return flowdproto.PreviewLogItem{Seq: int64(s), At: at(s), Method: method, Path: path, Port: port,
			Status: status, Ms: ms}
	}
	b, err := json.Marshal(flowdproto.PreviewLog{Log: "L1", AsOf: at(30),
		Items: []flowdproto.PreviewLogItem{item(1, "GET", "/", 5173, 200, 12.4), item(2, "GET", "/app.js", 0, 404, 3.2),
			item(3, "POST", "/api", 5173, 500, 0.4)},
		Errors: []flowdproto.PreviewLogItem{item(2, "GET", "/app.js", 0, 404, 3.2),
			item(3, "POST", "/api", 5173, 500, 0.4)}})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// nowAt sets the clock the log's age is measured with to at for the test's span.
func nowAt(t *testing.T, at time.Time) {
	t.Helper()
	old := now
	t.Cleanup(func() { now = old })
	now = func() time.Time { return at }
}

func TestAge(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-5 * time.Second: "0 s", 0: "0 s", 1400 * time.Millisecond: "1 s", 59 * time.Second: "59 s",
		59600 * time.Millisecond: "1 min", 90 * time.Second: "2 min", 59 * time.Minute: "59 min",
		59*time.Minute + 40*time.Second: "1 h", 150 * time.Minute: "3 h", 30 * time.Hour: "30 h",
	} {
		if got := age(d); got != want {
			t.Errorf("age(%v) = %q, want %q", d, got, want)
		}
	}
}

func TestPreviewRequests(t *testing.T) {
	s, _ := previewServer(t, "") // the log needs no preview settings
	previewLogAt(t, previewLogBody(t))
	nowAt(t, time.Date(2026, 12, 5, 14, 5, 34, 0, time.Local))
	header := "Requests as of 14:05:30, 4 s ago (log L1):\n"
	for args, want := range map[string]string{
		`{"requests":200}`: header + "14:05:01 GET / → 200 · port 5173 · 12 ms\n" +
			"14:05:02 GET /app.js → 404 · files · 3 ms\n14:05:03 POST /api → 500 · port 5173 · <1 ms",
		`{"requests":2}`: header + "14:05:02 GET /app.js → 404 · files · 3 ms\n" +
			"14:05:03 POST /api → 500 · port 5173 · <1 ms",
		`{"requests":1,"errors":true}`:  header + "14:05:03 POST /api → 500 · port 5173 · <1 ms",
		`{"requests":1,"errors":false}`: header + "14:05:03 POST /api → 500 · port 5173 · <1 ms",
	} {
		res := callWith(t, s, previewCall(args))
		if res.IsError != nil || res.Content[0].Text != want {
			t.Errorf("%s: %+v, want %q", args, res, want)
		}
	}

	s, _ = previewServer(t, prodPreview)
	res := callWith(t, s, previewCall(`{"port":5173,"requests":1,"errors":true}`))
	want := "5173: https://flow-6f1d2a3b4c5d-5173.preview.example.com\n\n" + header +
		"14:05:03 POST /api → 500 · port 5173 · <1 ms"
	if res.IsError != nil || res.Content[0].Text != want {
		t.Errorf("port and requests: %+v", res)
	}
}

func TestPreviewRequestsLog(t *testing.T) {
	s, _ := previewServer(t, "")
	previewLogAt(t, "")
	if res := callWith(t, s, previewCall(`{"requests":5}`)); res.IsError != nil ||
		res.Content[0].Text != previewNoLog {
		t.Errorf("no log: %+v", res)
	}
	previewLogAt(t, `{"log":"L2","asOf":"2026-12-05T14:05:30Z","items":[{"status":200}]}`)
	nowAt(t, time.Date(2026, 12, 5, 15, 5, 30, 0, time.UTC)) // Flow stopped replacing it an hour ago
	want := "Requests as of " + time.Date(2026, 12, 5, 14, 5, 30, 0, time.UTC).Local().Format(time.TimeOnly) +
		", 1 h ago (log L2):\nnone"
	if res := callWith(t, s, previewCall(`{"requests":5,"errors":true}`)); res.IsError != nil ||
		res.Content[0].Text != want {
		t.Errorf("no errors: %+v", res)
	}
	previewLogAt(t, `{`)
	if res := callWith(t, s, previewCall(`{"requests":5}`)); res.IsError == nil ||
		res.Content[0].Text != previewLogBad {
		t.Errorf("bad log: %+v", res)
	}
	s.sessionID = "not-a-uuid"
	if res := callWith(t, s, previewCall(`{"requests":5}`)); res.IsError == nil ||
		res.Content[0].Text != previewNoSession {
		t.Errorf("bad session id: %+v", res)
	}
}

func TestPreviewRequestsArgs(t *testing.T) {
	s, _ := previewServer(t, prodPreview)
	previewLogAt(t, "")
	for args, want := range map[string]string{
		`{"requests":0}`:                previewBadRequests,
		`{"requests":201}`:              previewBadRequests,
		`{"requests":1.5}`:              previewBadRequests,
		`{"requests":"x"}`:              previewBadArgs,
		`{"requests":1,"errors":"yes"}`: previewBadArgs,
		`{"errors":true}`:               previewErrorsAlone,
		`{"port":5173,"errors":true}`:   previewErrorsAlone,
		`{"paths":[],"errors":false}`:   previewErrorsAlone,
	} {
		res := callWith(t, s, previewCall(args))
		if res.IsError == nil || res.Content[0].Text != want {
			t.Errorf("%s: %+v, want %q", args, res, want)
		}
	}
}
