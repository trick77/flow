package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/store"
)

func open(t *testing.T) SQL {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return SQL{DB: db}
}

func TestSQL(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "demo"}, []Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, Project{ID: "p2", Name: "demo"}, nil); err == nil {
		t.Error("duplicate name accepted")
	}
	if err := s.AddRepo(ctx, Repo{ID: "r2", ProjectID: "p1", FullName: "a/c", DefaultBranch: "master"}); err != nil {
		t.Fatal(err)
	}
	repos, err := s.Repos(ctx, "p1")
	if err != nil || len(repos) != 2 || repos[1].Position != 1 || repos[0].CreatedAt.IsZero() {
		t.Fatalf("Repos = %+v, %v", repos, err)
	}
	str := func(v string) *string { return &v }
	if err := s.Update(ctx, "p1", Patch{Name: str("renamed"), DefaultModel: str(apitypes.Orchestrated)}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, "p1"); err != nil || got.Name != "renamed" || got.DefaultModel != apitypes.Orchestrated {
		t.Errorf("Get = %+v, %v", got, err)
	}
	if list, err := s.List(ctx); err != nil || len(list) != 1 {
		t.Errorf("List = %v, %v", list, err)
	}
	if err := s.Update(ctx, "x", Patch{Name: str("y")}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update of a missing row: %v", err)
	}
	if err := s.Delete(ctx, "p1"); err != nil {
		t.Error(err)
	}
	if _, err := s.Get(ctx, "p1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted project: %v", err)
	}
}

// ByRepoFullName names the oldest non-scratch project that holds the repository, with that repo, whatever the case
// the caller writes; a scratch project is skipped and a repository no project holds answers not found.
func TestByRepoFullName(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "one"},
		[]Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, Project{ID: "p2", Name: "two"},
		[]Repo{{ID: "r2", FullName: "a/b", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, Project{ID: "p3", Name: "three", Kind: string(apitypes.ProjectKindScratch)},
		[]Repo{{ID: "r3", FullName: "a/c", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	for id, at := range map[string]string{"p1": "2026-12-01T10:00:00.000Z", "p2": "2026-11-01T10:00:00.000Z",
		"p3": "2026-10-01T10:00:00.000Z"} {
		if _, err := s.DB.ExecContext(ctx, `UPDATE projects SET created_at = ? WHERE id = ?`, at, id); err != nil {
			t.Fatal(err)
		}
	}
	p, r, err := s.ByRepoFullName(ctx, "A/B")
	if err != nil || p.ID != "p2" || r.ID != "r2" || r.ProjectID != "p2" || r.FullName != "a/b" {
		t.Errorf("ByRepoFullName = %+v, %+v, %v", p, r, err)
	}
	if _, _, err := s.ByRepoFullName(ctx, "a/c"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a scratch project's repo: %v", err)
	}
	if _, _, err := s.ByRepoFullName(ctx, "a/d"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown: %v", err)
	}
}

func TestNormalizeRepo(t *testing.T) {
	for in, want := range map[string]string{"trick77/ship": "trick77/ship",
		"https://github.com/trick77/toolkit.git": "trick77/toolkit", " github.com/a/b/ ": "a/b",
		"https://gitlab.com/a/b": "", "a/b/c": "", "../x": ""} {
		got, ok := NormalizeRepo(in)
		if got != want || ok != (want != "") {
			t.Errorf("NormalizeRepo(%q) = %q, %v", in, got, ok)
		}
	}
}

func TestRemoteDefaultBranch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/a/b.git/info/refs" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000" +
			"0100abc HEAD\x00multi_ack symref=HEAD:refs/heads/trunk agent=git/2\n0000"))
	}))
	defer srv.Close()
	f := RemoteDefaultBranch(srv.URL+"/", srv.Client())
	if b, err := f(t.Context(), "a/b"); err != nil || b != "trunk" {
		t.Errorf("branch = %q, %v", b, err)
	}
	// The status of a refusal is readable (a private repository asked anonymously).
	var se *StatusError
	if _, err := f(t.Context(), "a/missing"); !errors.As(err, &se) || se.HTTPStatus() != http.StatusNotFound {
		t.Errorf("missing: %v", err)
	}
}

type fakeSandboxes struct {
	setups, removes []string
}

func (f *fakeSandboxes) SetupProject(id string) { f.setups = append(f.setups, id) }
func (f *fakeSandboxes) RemoveRepo(ctx context.Context, id, repoID string, rows func(context.Context) error) error {
	f.removes = append(f.removes, id+"/"+repoID)
	return rows(ctx)
}
func (f *fakeSandboxes) Delete(ctx context.Context, _ string, rows func(context.Context) error) error {
	return rows(ctx)
}

// addSession puts a session with a worktree of repo into the project, archived or not, as the sessions area does.
func addSession(t *testing.T, s SQL, id, projectID, repoID string, archived bool) {
	t.Helper()
	var at any
	if archived {
		at = "2026-11-27T10:00:00.000Z"
	}
	if _, err := s.DB.ExecContext(t.Context(), `INSERT INTO sessions (id, project_id, name, provider, model, mode, branch,
		archived_at) VALUES (?, ?, ?, 'claude', 'm', 'auto', 'b', ?)`, id, projectID, id, at); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `INSERT INTO session_worktrees (id, session_id, repo_id, branch, path,
		base_ref) VALUES (?, ?, ?, 'b', '/w', 'origin/main')`, id+"-wt", id, repoID); err != nil {
		t.Fatal(err)
	}
}

// A delete takes the project's sessions with it and records its cleanup with its directory and every session id, in
// the delete's transaction: a delete refused for an open session records none. The record counts its attempts and
// goes when done.
func TestSQL_Delete(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "demo", Dir: "demo-aaaaa1"},
		[]Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, Project{ID: "p2", Name: "other", Dir: "other-bbbbb2"},
		[]Repo{{ID: "r2", FullName: "a/c", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	addSession(t, s, "s2", "p1", "r1", true)
	addSession(t, s, "s1", "p1", "r1", true)
	addSession(t, s, "s4", "p2", "r2", false)
	if err := s.Delete(ctx, "p2"); !errors.Is(err, ErrHasSessions) {
		t.Fatalf("Delete with an open session: %v", err)
	}
	if list, err := s.Cleanups(ctx); err != nil || len(list) != 0 {
		t.Fatalf("a refused delete recorded %+v, %v", list, err)
	}
	if err := s.Delete(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, s, `SELECT count(*) FROM session_worktrees`); n != 1 {
		t.Errorf("%d worktrees left, want the other project's", n)
	}
	list, err := s.Cleanups(ctx)
	if err != nil || len(list) != 1 || list[0].Dir != "demo-aaaaa1" || strings.Join(list[0].SessionIDs, ",") != "s1,s2" {
		t.Fatalf("Cleanups = %+v, %v", list, err)
	}
	if n, err := s.CleanupAttempt(ctx, "demo-aaaaa1"); err != nil || n != 1 {
		t.Errorf("attempt = %d, %v", n, err)
	}
	if err := s.CleanupDone(ctx, "demo-aaaaa1"); err != nil {
		t.Fatal(err)
	}
	if list, err := s.Cleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("after done: %+v, %v", list, err)
	}
}

func TestAPI_DeleteProject(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "demo"}, []Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	active := 1
	var events []apitypes.AppEvent
	a := &API{Store: s, Sandboxes: &fakeSandboxes{},
		ActiveSessions: func(context.Context, string) (int, error) { return active, nil },
		Publish:        func(e apitypes.AppEvent) { events = append(events, e) }}
	del := func() *httptest.ResponseRecorder {
		return call(t, a.DeleteProject, "DELETE", "/", "", map[string]string{"projectId": "p1"})
	}
	if w := del(); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "project_has_sessions") {
		t.Errorf("with a session in use: %d %s", w.Code, w.Body)
	}
	active = 0
	if w := del(); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if _, err := s.Get(ctx, "p1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted project: %v", err)
	}
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindProjectRemoved || events[0].ProjectID != "p1" {
		t.Errorf("events %+v", events)
	}
}

// orderedSandboxes records SetupProject in the same log as the published events.
type orderedSandboxes struct {
	fakeSandboxes
	log *[]string
}

func (o *orderedSandboxes) SetupProject(string) {
	*o.log = append(*o.log, "setup")
}

func call(t *testing.T, h http.HandlerFunc, method, target, body string, path map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range path {
		r.SetPathValue(k, v)
	}
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestAPI(t *testing.T) {
	s := open(t)
	sb := &fakeSandboxes{}
	var published []apitypes.AppEvent
	a := &API{Store: s, Sandboxes: sb, DefaultBranch: func(_ context.Context, full string) (string, error) {
		if full == "a/broken" {
			return "", errors.New("down")
		}
		return "master", nil
	}, Publish: func(e apitypes.AppEvent) { published = append(published, e) }}
	w := call(t, a.CreateProject, "POST", "/api/projects", `{"name":"demo","repos":["https://github.com/trick77/toolkit","trick77/ship"]}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var p apitypes.Project
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if len(p.Repos) != 2 || p.Repos[0].FullName != "trick77/toolkit" || len(sb.setups) != 1 {
		t.Errorf("project %+v, setups %v", p, sb.setups)
	}
	if row, err := s.Get(t.Context(), p.ID); err != nil || row.Dir != layout.ProjectDir("demo", p.ID) {
		t.Errorf("dir %q, %v", row.Dir, err)
	}
	if len(published) != 1 || published[0].Kind != apitypes.AppEventKindProjectUpdated || published[0].Project == nil {
		t.Errorf("events %+v", published)
	}
	for body, code := range map[string]int{
		`{"name":"demo","repos":["a/b"]}`:          http.StatusConflict,
		`{"name":"x","repos":["nope"]}`:            http.StatusBadRequest,
		`{"name":"x","repos":["a/tool","b/Tool"]}`: http.StatusBadRequest, // one directory for two repositories
		`{"name":"x","repos":["a/broken"]}`:        http.StatusBadGateway,
	} {
		if w := call(t, a.CreateProject, "POST", "/api/projects", body, nil); w.Code != code {
			t.Errorf("%s: %d, want %d", body, w.Code, code)
		}
	}
	if w := call(t, a.ListProjects, "GET", "/api/projects", "", nil); w.Code != 200 || !strings.Contains(w.Body.String(), p.ID) {
		t.Errorf("list: %d %s", w.Code, w.Body)
	}
	if w := call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": p.ID}); w.Code != 200 {
		t.Errorf("get: %d", w.Code)
	}
	if w := call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": "nope"}); w.Code != 404 {
		t.Errorf("get missing: %d", w.Code)
	}
}

// fakeMCP is the active MCP servers per project; calls counts the reads.
type fakeMCP struct {
	active map[string][]string
	calls  int
}

func (f *fakeMCP) ActiveIDs(context.Context) (map[string][]string, error) {
	f.calls++
	return f.active, nil
}

// Each project carries its active MCP servers, [] without any or without the mcp area; a list reads them once.
func TestAPI_mcpServerIDs(t *testing.T) {
	s := open(t)
	for _, id := range []string{"p1", "p2", "p3"} {
		if err := s.Create(t.Context(), Project{ID: id, Name: id, Dir: id}, nil); err != nil {
			t.Fatal(err)
		}
	}
	mcp := &fakeMCP{active: map[string][]string{"p1": {"m1", "m2"}, "p3": {"m2"}}}
	a := &API{Store: s, Sandboxes: &fakeSandboxes{}, MCP: mcp}
	w := call(t, a.ListProjects, "GET", "/api/projects", "", nil)
	var list apitypes.ProjectList
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != http.StatusOK {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	got := map[string]string{}
	for _, p := range list.Items {
		got[p.ID] = strings.Join(p.MCPServerIds, ",")
	}
	if got["p1"] != "m1,m2" || got["p2"] != "" || got["p3"] != "m2" || mcp.calls != 1 {
		t.Errorf("mcpServerIds %v after %d reads", got, mcp.calls)
	}
	if !strings.Contains(w.Body.String(), `"mcpServerIds":[]`) {
		t.Errorf("a project without servers does not answer []: %s", w.Body)
	}
	a.MCP = nil
	w = call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": "p1"})
	if !strings.Contains(w.Body.String(), `"mcpServerIds":[]`) {
		t.Errorf("without the mcp area: %s", w.Body)
	}
}

// A repository added to a project: stored last, the answer lists both, the event goes out before the one setup.
func TestAPI_AddProjectRepo(t *testing.T) {
	s := open(t)
	if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo"},
		[]Repo{{ID: "r1", ProjectID: "p1", FullName: "a/tool", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	var log []string
	a := &API{Store: s, Sandboxes: &orderedSandboxes{log: &log},
		DefaultBranch: func(context.Context, string) (string, error) { return "trunk", nil },
		Publish:       func(e apitypes.AppEvent) { log = append(log, string(e.Kind)) }}
	add := func(body string) *httptest.ResponseRecorder {
		return call(t, a.AddProjectRepo, "POST", "/", body, map[string]string{"projectId": "p1"})
	}
	if w := add(`{"fullName":"https://github.com/a/tool"}`); w.Code != http.StatusBadRequest || len(log) != 0 {
		t.Errorf("duplicate: %d %s, log %v", w.Code, w.Body, log)
	}
	w := add(`{"fullName":"https://github.com/b/other.git"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	var p apitypes.Project
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if len(p.Repos) != 2 || p.Repos[1].FullName != "b/other" || p.Repos[1].DefaultBranch != "trunk" {
		t.Errorf("project %+v", p)
	}
	if repos, err := s.Repos(t.Context(), "p1"); err != nil || len(repos) != 2 || repos[1].Position != 1 {
		t.Errorf("rows %+v, %v", repos, err)
	}
	if strings.Join(log, ",") != "project.updated,setup" {
		t.Errorf("order %v", log)
	}
}

func TestAPI_UpdateProject(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	for _, p := range []Project{{ID: "p1", Name: "demo"}, {ID: "p2", Name: "other"}} {
		if err := s.Create(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
	}
	var events []apitypes.AppEvent
	a := &API{Store: s, Sandboxes: &fakeSandboxes{}, Publish: func(e apitypes.AppEvent) { events = append(events, e) }}
	patch := func(id, body string) *httptest.ResponseRecorder {
		return call(t, a.UpdateProject, "PATCH", "/", body, map[string]string{"projectId": id})
	}
	for _, c := range []struct {
		body string
		ok   func(Project) bool
	}{
		{`{"name":"  renamed  "}`, func(p Project) bool { return p.Name == "renamed" }},
		{`{"defaultModel":"claude-opus-5-5"}`, func(p Project) bool { return p.DefaultModel == "claude-opus-5-5" }},
		{`{"color":"teal"}`, func(p Project) bool { return p.Color == "teal" }},
	} {
		events = nil
		w := patch("p1", c.body)
		got, _ := s.Get(ctx, "p1")
		if w.Code != http.StatusOK || !c.ok(got) {
			t.Errorf("%s: %d %s, stored %+v", c.body, w.Code, w.Body, got)
		}
		if len(events) != 1 || events[0].Kind != apitypes.AppEventKindProjectUpdated || events[0].Project == nil {
			t.Errorf("%s: events %+v", c.body, events)
		}
	}
	// Refusals change nothing and publish nothing; the kind is no request field.
	events = nil
	for body, code := range map[string]int{
		`{"name":"other"}`:                        http.StatusConflict,
		`{"name":"x","defaultModel":"has space"}`: http.StatusBadRequest,
		`{"color":"red"}`:                         http.StatusBadRequest,
		`{"kind":"scratch"}`:                      http.StatusBadRequest,
	} {
		if w := patch("p1", body); w.Code != code {
			t.Errorf("%s: %d %s, want %d", body, w.Code, w.Body, code)
		}
	}
	if got, _ := s.Get(ctx, "p1"); got.Name != "renamed" || got.Kind != "standard" || len(events) != 0 {
		t.Errorf("after refusals: %+v, events %+v", got, events)
	}
	if w := patch("nope", `{"name":"x"}`); w.Code != http.StatusNotFound {
		t.Errorf("missing project: %d", w.Code)
	}
}

// The kind is set at create: absent is standard, scratch only without repositories.
func TestAPI_CreateProject_kind(t *testing.T) {
	for name, c := range map[string]struct {
		body string
		code int
		kind apitypes.ProjectKind
	}{
		"absent":             {`{"name":"demo","repos":[]}`, http.StatusCreated, apitypes.ProjectKindStandard},
		"scratch":            {`{"name":"scratch","repos":[],"kind":"scratch"}`, http.StatusCreated, apitypes.ProjectKindScratch},
		"scratch with repos": {`{"name":"demo","repos":["a/b"],"kind":"scratch"}`, http.StatusBadRequest, ""},
	} {
		s := open(t)
		a := &API{Store: s, Sandboxes: &fakeSandboxes{},
			DefaultBranch: func(context.Context, string) (string, error) { return "main", nil }}
		w := call(t, a.CreateProject, "POST", "/api/projects", c.body, nil)
		if w.Code != c.code {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		if c.code != http.StatusCreated {
			continue
		}
		var p apitypes.Project
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if got, err := s.Get(t.Context(), p.ID); err != nil || p.Kind != c.kind || got.Kind != string(c.kind) {
			t.Errorf("%s: answered %s, stored %+v, %v", name, w.Body, got, err)
		}
	}
}

// A scratch project becomes standard once it is renamed or gets a repository; another change leaves the kind.
func TestAPI_scratchBecomesStandard(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		add        bool
		want       string
	}{
		{"renamed", `{"name":"kept"}`, false, "standard"},
		{"color", `{"color":"teal"}`, false, "scratch"},
		{"repository added", `{"fullName":"a/b"}`, true, "standard"},
	} {
		s := open(t)
		if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo", Kind: "scratch"}, nil); err != nil {
			t.Fatal(err)
		}
		var events []apitypes.AppEvent
		a := &API{Store: s, Sandboxes: &fakeSandboxes{},
			DefaultBranch: func(context.Context, string) (string, error) { return "main", nil },
			Publish:       func(e apitypes.AppEvent) { events = append(events, e) }}
		h := a.UpdateProject
		if tc.add {
			h = a.AddProjectRepo
		}
		if w := call(t, h, "PATCH", "/", tc.body, map[string]string{"projectId": "p1"}); w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body)
		}
		if got, err := s.Get(t.Context(), "p1"); err != nil || got.Kind != tc.want {
			t.Errorf("%s: stored %+v, %v", tc.name, got, err)
		}
		if len(events) != 1 || events[0].Project == nil || string(events[0].Project.Kind) != tc.want {
			t.Errorf("%s: events %+v", tc.name, events)
		}
	}
}

// removeRepoAPI is an API on a fresh store holding project p1 (a/tool r1, b/other r2).
func removeRepoAPI(t *testing.T) (*API, SQL, *fakeSandboxes, *[]apitypes.AppEvent) {
	t.Helper()
	s := open(t)
	if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo", Dir: "demo-aaaaa1"},
		[]Repo{{ID: "r1", FullName: "a/tool", DefaultBranch: "main"}, {ID: "r2", FullName: "b/other", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	sb := &fakeSandboxes{}
	var events []apitypes.AppEvent
	a := &API{Store: s, Sandboxes: sb, Publish: func(e apitypes.AppEvent) { events = append(events, e) }}
	return a, s, sb, &events
}

func removeRepo(t *testing.T, a *API, projectID, repoID string) *httptest.ResponseRecorder {
	t.Helper()
	return call(t, a.RemoveProjectRepo, "DELETE", "/", "", map[string]string{"projectId": projectID, "repoId": repoID})
}

func countRows(t *testing.T, s SQL, q string) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRowContext(t.Context(), q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A repository with no sessions goes: its row, a cleanup record for its checkout, the project's event.
func TestAPI_RemoveProjectRepo(t *testing.T) {
	a, s, sb, events := removeRepoAPI(t)
	if w := removeRepo(t, a, "p1", "r2"); w.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if repos, err := s.Repos(t.Context(), "p1"); err != nil || len(repos) != 1 || repos[0].ID != "r1" {
		t.Errorf("repos %+v, %v", repos, err)
	}
	list, err := s.RepoCleanups(t.Context())
	if err != nil || len(list) != 1 || list[0].Dir != "demo-aaaaa1" || list[0].Repo != "b/other" {
		t.Fatalf("RepoCleanups = %+v, %v", list, err)
	}
	if len(*events) != 1 || (*events)[0].Kind != apitypes.AppEventKindProjectUpdated || (*events)[0].Project == nil ||
		len((*events)[0].Project.Repos) != 1 {
		t.Errorf("events %+v", *events)
	}
	if strings.Join(sb.removes, ",") != "p1/r2" {
		t.Errorf("removes %v", sb.removes)
	}
	if n, err := s.RepoCleanupAttempt(t.Context(), list[0].ID); err != nil || n != 1 {
		t.Errorf("attempt = %d, %v", n, err)
	}
	if err := s.RepoCleanupDone(t.Context(), list[0].ID); err != nil {
		t.Error(err)
	}
	if list, err := s.RepoCleanups(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("after done: %+v, %v", list, err)
	}
	// A session in use keeps a repository.
	addSession(t, s, "s1", "p1", "r1", false)
	if w := removeRepo(t, a, "p1", "r1"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "repo_in_use") {
		t.Errorf("in use: %d %s", w.Code, w.Body)
	}
}

// Archived sessions with a worktree of the repository go with it, and the archived sessions they started (no worktree
// row of their own); the project's other archived sessions stay. Each gone session is published before the project.
func TestAPI_RemoveProjectRepo_archivedSessions(t *testing.T) {
	a, s, _, events := removeRepoAPI(t)
	addSession(t, s, "s1", "p1", "r2", true)
	addSession(t, s, "s3", "p1", "r1", true)
	addSession(t, s, "child", "p1", "r1", true)
	if _, err := s.DB.ExecContext(t.Context(), `DELETE FROM session_worktrees WHERE session_id = 'child'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE sessions SET parent_id = 's1' WHERE id = 'child'`); err != nil {
		t.Fatal(err)
	}
	w := call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": "p1"})
	var p apitypes.Project
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || len(p.Repos) != 2 || p.Repos[1].ArchivedSessions != 2 {
		t.Fatalf("project %s, %v", w.Body, err)
	}
	if w := removeRepo(t, a, "p1", "r2"); w.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if n := countRows(t, s, `SELECT count(*) FROM sessions WHERE id = 's3'`); n != 1 {
		t.Error("another repository's archived session went")
	}
	list, err := s.RepoCleanups(t.Context())
	if err != nil || len(list) != 1 || strings.Join(list[0].SessionIDs, ",") != "child,s1" {
		t.Errorf("RepoCleanups = %+v, %v", list, err)
	}
	var kinds []string
	for _, e := range *events {
		kinds = append(kinds, string(e.Kind)+" "+e.SessionID)
	}
	if strings.Join(kinds, ",") != "session.removed child,session.removed s1,project.updated " {
		t.Errorf("events %v", kinds)
	}
}

// A build forked from a spec session works in that one's worktree with none of its own: archived, it goes with the
// spec's; live, it keeps the repository in use, so it is never left working in no directory.
func TestAPI_RemoveProjectRepo_fork(t *testing.T) {
	a, s, _, _ := removeRepoAPI(t)
	addSession(t, s, "spec", "p1", "r2", true)
	addSession(t, s, "fork", "p1", "r2", false)
	if _, err := s.DB.ExecContext(t.Context(), `DELETE FROM session_worktrees WHERE session_id = 'fork'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE sessions SET works_in = 'spec', spec_id = 'spec'
		WHERE id = 'fork'`); err != nil {
		t.Fatal(err)
	}
	if w := removeRepo(t, a, "p1", "r2"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "repo_in_use") {
		t.Errorf("live fork: %d %s", w.Code, w.Body)
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE sessions SET archived_at = '2026-11-27T10:00:00.000Z'
		WHERE id = 'fork'`); err != nil {
		t.Fatal(err)
	}
	if w := removeRepo(t, a, "p1", "r2"); w.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if n := countRows(t, s, `SELECT count(*) FROM sessions WHERE id IN ('spec', 'fork')`); n != 0 {
		t.Errorf("%d of spec and fork left", n)
	}
}

// A worker of a build forked from a spec session works two hops away in the spec's worktree with none of its own:
// archived, it goes with the spec's; live, it keeps the repository in use, so it is never left working in no directory.
func TestAPI_RemoveProjectRepo_forkWorker(t *testing.T) {
	a, s, _, events := removeRepoAPI(t)
	addSession(t, s, "spec", "p1", "r2", true)
	addSession(t, s, "fork", "p1", "r2", true)
	addSession(t, s, "worker", "p1", "r2", false)
	addSession(t, s, "child", "p1", "r1", true)
	addSession(t, s, "other", "p1", "r1", true)
	for _, id := range []string{"fork", "worker"} {
		if _, err := s.DB.ExecContext(t.Context(), `DELETE FROM session_worktrees WHERE session_id = ?`, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE sessions SET works_in = 'spec', spec_id = 'spec'
		WHERE id = 'fork'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE sessions SET parent_id = 'fork', works_in = 'fork'
		WHERE id = 'worker'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE sessions SET parent_id = 'fork' WHERE id = 'child'`); err != nil {
		t.Fatal(err)
	}
	if w := removeRepo(t, a, "p1", "r2"); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "repo_in_use") {
		t.Errorf("live worker: %d %s", w.Code, w.Body)
	}
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE sessions SET archived_at = '2026-11-27T10:00:00.000Z'
		WHERE id = 'worker'`); err != nil {
		t.Fatal(err)
	}
	w := call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": "p1"})
	var p apitypes.Project
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || len(p.Repos) != 2 || p.Repos[1].ArchivedSessions != 4 {
		t.Fatalf("project %s, %v", w.Body, err)
	}
	if w := removeRepo(t, a, "p1", "r2"); w.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if n := countRows(t, s, `SELECT count(*) FROM sessions WHERE id IN ('spec', 'fork', 'worker', 'child')`); n != 0 {
		t.Errorf("%d of spec, fork, worker and child left", n)
	}
	if n := countRows(t, s, `SELECT count(*) FROM session_worktrees WHERE id = 'child-wt'`); n != 0 {
		t.Error("the child's worktree row stayed")
	}
	if n := countRows(t, s, `SELECT count(*) FROM sessions WHERE id = 'other'`); n != 1 {
		t.Error("another repository's archived session went")
	}
	list, err := s.RepoCleanups(t.Context())
	if err != nil || len(list) != 1 || strings.Join(list[0].SessionIDs, ",") != "child,fork,spec,worker" {
		t.Errorf("RepoCleanups = %+v, %v", list, err)
	}
	var kinds []string
	for _, e := range *events {
		kinds = append(kinds, string(e.Kind)+" "+e.SessionID)
	}
	if strings.Join(kinds, ",") != "session.removed child,session.removed fork,session.removed spec,session.removed worker,project.updated " {
		t.Errorf("events %v", kinds)
	}
}

// cancelOnUpdate is the SQL store that cancels the request's context once the project's update is written.
type cancelOnUpdate struct {
	SQL
	cancel context.CancelFunc
}

func (c cancelOnUpdate) Update(ctx context.Context, id string, p Patch) error {
	err := c.SQL.Update(ctx, id, p)
	c.cancel()
	return err
}

// A committed write whose client disconnected right after it still publishes its event.
func TestAPI_UpdateProject_eventAfterDisconnect(t *testing.T) {
	s := open(t)
	if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo"}, nil); err != nil {
		t.Fatal(err)
	}
	var events []apitypes.AppEvent
	ctx, cancel := context.WithCancel(t.Context())
	a := &API{Store: cancelOnUpdate{SQL: s, cancel: cancel}, Sandboxes: &fakeSandboxes{},
		Publish: func(e apitypes.AppEvent) { events = append(events, e) }}
	req := httptest.NewRequestWithContext(ctx, "PATCH", "/", strings.NewReader(`{"name":"kept"}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("projectId", "p1")
	w := httptest.NewRecorder()
	a.UpdateProject(w, req)
	if ctx.Err() == nil {
		t.Fatal("request context not cancelled")
	}
	if w.Code != http.StatusOK || len(events) != 1 || events[0].Project == nil || events[0].Project.Name != "kept" {
		t.Errorf("update: %d %s, events %+v", w.Code, w.Body, events)
	}
}

// cancelOnCreate is the SQL store that cancels the request's context once the new project is written.
type cancelOnCreate struct {
	SQL
	cancel context.CancelFunc
}

func (c cancelOnCreate) Create(ctx context.Context, p Project, repos []Repo) error {
	err := c.SQL.Create(ctx, p, repos)
	c.cancel()
	return err
}

// A new project whose client disconnected right after its rows were written still gets its event and its setup.
func TestAPI_CreateProject_afterDisconnect(t *testing.T) {
	s := open(t)
	var events []apitypes.AppEvent
	sb := &fakeSandboxes{}
	ctx, cancel := context.WithCancel(t.Context())
	a := &API{Store: cancelOnCreate{SQL: s, cancel: cancel}, Sandboxes: sb,
		DefaultBranch: func(context.Context, string) (string, error) { return "main", nil },
		Publish:       func(e apitypes.AppEvent) { events = append(events, e) }}
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/projects", strings.NewReader(`{"name":"demo","repos":["a/b"]}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.CreateProject(w, req)
	if ctx.Err() == nil {
		t.Fatal("request context not cancelled")
	}
	if w.Code != http.StatusCreated || len(events) != 1 || events[0].Project == nil || len(sb.setups) != 1 {
		t.Errorf("create: %d %s, events %+v, setups %v", w.Code, w.Body, events, sb.setups)
	}
}

// A repository the lookup refuses is answered on the request's own field: repos for a new project, fullName for one
// more repository.
func TestAPI_lookupErrorField(t *testing.T) {
	s := open(t)
	if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo"}, nil); err != nil {
		t.Fatal(err)
	}
	a := &API{Store: s, Sandboxes: &fakeSandboxes{},
		DefaultBranch: func(_ context.Context, full string) (string, error) {
			return "", &apitypes.Error{Code: apitypes.ErrorCodeGithubNotConnected, Field: "repos", Detail: full}
		}}
	for _, c := range []struct {
		w     *httptest.ResponseRecorder
		field string
	}{
		{call(t, a.CreateProject, "POST", "/", `{"name":"other","repos":["a/b"]}`, nil), "repos"},
		{call(t, a.AddProjectRepo, "POST", "/", `{"fullName":"a/b"}`, map[string]string{"projectId": "p1"}), "fullName"},
	} {
		var body apitypes.Error
		_ = json.Unmarshal(c.w.Body.Bytes(), &body)
		if body.Code != apitypes.ErrorCodeGithubNotConnected || body.Field != c.field {
			t.Errorf("want field %s: %d %s", c.field, c.w.Code, c.w.Body)
		}
	}
}
