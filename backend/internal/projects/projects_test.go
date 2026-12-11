package projects

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
	p := Project{ID: "p1", Name: "demo"}
	if err := s.Create(ctx, p, []Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}}); err != nil {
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
	if r, err := s.Repo(ctx, "r2"); err != nil || r.FullName != "a/c" {
		t.Errorf("Repo = %+v, %v", r, err)
	}
	if _, err := s.Repo(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing repo: %v", err)
	}
	str := func(v string) *string { return &v }
	if err := s.Update(ctx, "p1", Patch{Name: str("renamed")}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, "p1"); err != nil || got.Name != "renamed" || got.DefaultModel != "" {
		t.Errorf("Get = %+v, %v", got, err)
	}
	if err := s.Update(ctx, "p1", Patch{DefaultModel: str(apitypes.Orchestrated)}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, "p1"); err != nil || got.DefaultModel != apitypes.Orchestrated || got.Name != "renamed" {
		t.Errorf("Get after a default-only update = %+v, %v", got, err)
	}
	if list, err := s.List(ctx); err != nil || len(list) != 1 || list[0].DefaultModel != apitypes.Orchestrated {
		t.Errorf("List = %v, %v", list, err)
	}
	if err := s.Update(ctx, "p1", Patch{DefaultModel: str(strings.Repeat("m", 201))}); err == nil {
		t.Error("201-byte default model accepted")
	}
	// One statement: a refused field takes the other one with it.
	if err := s.Update(ctx, "p1", Patch{Name: str("lost"), DefaultModel: str(strings.Repeat("m", 201))}); err == nil {
		t.Error("201-byte default model accepted alongside a name")
	}
	if err := s.Update(ctx, "p1", Patch{Name: str("both"), DefaultModel: str("")}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, "p1"); err != nil || got.Name != "both" || got.DefaultModel != "" {
		t.Errorf("both fields: %+v, %v", got, err)
	}
	if err := s.Update(ctx, "x", Patch{}); err != nil {
		t.Errorf("an empty patch: %v", err)
	}
	if ids, err := s.RemoveRepo(ctx, "p1", "r2"); err != nil || len(ids) != 0 {
		t.Errorf("RemoveRepo = %v, %v", ids, err)
	}
	_, removeErr := s.RemoveRepo(ctx, "p1", "x")
	for _, err := range []error{s.Update(ctx, "x", Patch{Name: str("y")}), s.Update(ctx, "x", Patch{DefaultModel: str("m")}),
		s.Delete(ctx, "x"), removeErr} {
		if !errors.Is(err, ErrNotFound) {
			t.Errorf("on a missing row: %v", err)
		}
	}
	if err := s.Delete(ctx, "p1"); err != nil {
		t.Error(err)
	}
	if _, err := s.Get(ctx, "p1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted project: %v", err)
	}
}

func TestNormalizeRepo(t *testing.T) {
	for in, want := range map[string]string{"trick77/ship": "trick77/ship", "https://github.com/trick77/toolkit": "trick77/toolkit",
		"https://github.com/trick77/toolkit.git": "trick77/toolkit", " github.com/a/b/ ": "a/b",
		"https://gitlab.com/a/b": "", "a": "", "a/b/c": "", "../x": "", "a/b.": ""} {
		got, ok := NormalizeRepo(in)
		if got != want || ok != (want != "") {
			t.Errorf("NormalizeRepo(%q) = %q, %v", in, got, ok)
		}
	}
}

func TestRemoteDefaultBranch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a/b.git/info/refs":
			_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000" +
				"0100abc HEAD\x00multi_ack symref=HEAD:refs/heads/trunk agent=git/2\n0000"))
		case "/a/nohead.git/info/refs":
			_, _ = w.Write([]byte("0000"))
		case "/a/emptyhead.git/info/refs": // the symref names no branch: an error, not a panic
			_, _ = w.Write([]byte("0100abc HEAD\x00symref=HEAD:refs/heads/\x00agent=git/2\n0000"))
		case "/a/bare.git/info/refs":
			_, _ = w.Write([]byte("0100abc HEAD\x00symref=HEAD:refs/heads/\n0000"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	f := RemoteDefaultBranch(srv.URL+"/", srv.Client())
	if b, err := f(t.Context(), "a/b"); err != nil || b != "trunk" {
		t.Errorf("branch = %q, %v", b, err)
	}
	for _, repo := range []string{"a/nohead", "a/emptyhead", "a/bare", "a/missing"} {
		if _, err := f(t.Context(), repo); err == nil {
			t.Errorf("%s: no error", repo)
		}
	}
	if _, err := RemoteDefaultBranch("http://127.0.0.1:1/", srv.Client())(t.Context(), "a/b"); err == nil {
		t.Error("unreachable server: no error")
	}
	// The status of a refusal is readable (a private repository asked anonymously).
	var se *StatusError
	if _, err := f(t.Context(), "a/missing"); !errors.As(err, &se) || se.HTTPStatus() != http.StatusNotFound {
		t.Errorf("missing: %v", err)
	}
}

// The lookup's own API errors reach the owner as they are (github_not_connected for a private repository while
// GitHub is not connected); anything else is upstream.
func TestAPI_CreateProject_lookupErrors(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		code int
		want string
	}{
		"not connected": {&apitypes.Error{Code: apitypes.ErrorCodeGithubNotConnected, Field: "repos"}, 409, "github_not_connected"},
		"other":         {errors.New("boom"), 502, "upstream"},
	} {
		a := &API{Store: open(t), Sandboxes: &fakeSandboxes{},
			DefaultBranch: func(context.Context, string) (string, error) { return "", c.err }}
		w := call(t, a.CreateProject, "POST", "/api/projects", `{"name":"demo","repos":["octo/private"]}`, nil)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

type fakeSandboxes struct {
	setups, deletes, removes []string
	deleteErr, removeErr     error
}

func (f *fakeSandboxes) SetupProject(id string) { f.setups = append(f.setups, id) }
func (f *fakeSandboxes) RemoveRepo(ctx context.Context, id, repoID string, rows func(context.Context) error) error {
	f.removes = append(f.removes, id+"/"+repoID)
	if f.removeErr != nil {
		return f.removeErr
	}
	return rows(ctx)
}
func (f *fakeSandboxes) Delete(ctx context.Context, id string, rows func(context.Context) error) error {
	f.deletes = append(f.deletes, id)
	if f.deleteErr != nil {
		return f.deleteErr
	}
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

// A project whose sessions have worktrees goes with them; other projects keep theirs.
func TestSQL_DeleteWithSessions(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "demo"}, []Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, Project{ID: "p2", Name: "other"}, []Repo{{ID: "r2", FullName: "a/c", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	addSession(t, s, "s1", "p1", "r1", true)
	addSession(t, s, "s2", "p2", "r2", false)
	// The one sandbox is no project's: it stays.
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO sandboxes (id, instance) VALUES ('sb', 'flow-sandbox')`); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "p1"); err != nil {
		t.Fatal(err)
	}
	var n int
	for q, want := range map[string]int{
		`SELECT count(*) FROM sessions`:          1,
		`SELECT count(*) FROM session_worktrees`: 1,
		`SELECT count(*) FROM project_repos`:     1,
		`SELECT count(*) FROM sandboxes`:         1,
	} {
		if err := s.DB.QueryRowContext(ctx, q).Scan(&n); err != nil || n != want {
			t.Errorf("%s = %d, %v; want %d", q, n, err, want)
		}
	}
	_ = s.DB.Close()
	if err := s.Delete(ctx, "p2"); err == nil {
		t.Error("closed database: no error")
	}
}

func TestAPI_DeleteProject(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "demo"}, []Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	addSession(t, s, "s1", "p1", "r1", true)
	sb := &fakeSandboxes{}
	active := 1
	var events []apitypes.AppEvent
	a := &API{Store: s, Sandboxes: sb,
		ActiveSessions: func(_ context.Context, id string) (int, error) {
			if id == "broken" {
				return 0, errors.New("down")
			}
			return active, nil
		},
		Publish: func(e apitypes.AppEvent) { events = append(events, e) }}
	path := map[string]string{"projectId": "p1"}
	del := func() *httptest.ResponseRecorder { return call(t, a.DeleteProject, "DELETE", "/", "", path) }
	if w := call(t, a.DeleteProject, "DELETE", "/", "", map[string]string{"projectId": "nope"}); w.Code != 404 {
		t.Errorf("missing project: %d", w.Code)
	}
	if w := del(); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "project_has_sessions") ||
		len(sb.deletes) != 0 {
		t.Errorf("with a session in use: %d %s, deletes %v", w.Code, w.Body, sb.deletes)
	}
	active = 0
	sb.deleteErr = apitypes.Fail(apitypes.ErrorCodeSandboxBusy, "")
	if w := del(); w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "sandbox_busy") {
		t.Errorf("busy sandbox: %d %s", w.Code, w.Body)
	}
	if _, err := s.Get(ctx, "p1"); err != nil {
		t.Errorf("a refused delete removed the project: %v", err)
	}
	sb.deleteErr = nil
	if w := del(); w.Code != http.StatusNoContent {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if _, err := s.Get(ctx, "p1"); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleted project: %v", err)
	}
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindProjectRemoved || events[0].ProjectID != "p1" {
		t.Errorf("events %+v", events)
	}
	if err := s.Create(ctx, Project{ID: "broken", Name: "b"}, nil); err != nil {
		t.Fatal(err)
	}
	if w := call(t, a.DeleteProject, "DELETE", "/", "", map[string]string{"projectId": "broken"}); w.Code != 500 {
		t.Errorf("counting sessions failed: %d", w.Code)
	}
	_ = s.DB.Close()
	if w := del(); w.Code != 500 {
		t.Errorf("closed database: %d", w.Code)
	}
}

// A session made after the API counted (its row there, not archived) keeps the project and every row: nothing is
// removed without its session.removed.
func TestAPI_DeleteProject_sessionMadeMeanwhile(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "demo"}, []Repo{{ID: "r1", FullName: "a/b", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	addSession(t, s, "s1", "p1", "r1", true)
	addSession(t, s, "s2", "p1", "r1", false)
	if err := s.Delete(ctx, "p1"); !errors.Is(err, ErrHasSessions) {
		t.Errorf("Delete with an open session: %v", err)
	}
	// The count said none (it ran before the session was made).
	a := &API{Store: s, Sandboxes: &fakeSandboxes{},
		ActiveSessions: func(context.Context, string) (int, error) { return 0, nil }}
	w := call(t, a.DeleteProject, "DELETE", "/", "", map[string]string{"projectId": "p1"})
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "project_has_sessions") {
		t.Errorf("delete: %d %s", w.Code, w.Body)
	}
	var n int
	if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&n); err != nil || n != 2 {
		t.Errorf("sessions left %d, %v; want both", n, err)
	}
	if _, err := s.Get(ctx, "p1"); err != nil {
		t.Errorf("project: %v", err)
	}
}

// A delete records the project's cleanup with its directory and every session id, in the delete's transaction: a
// delete refused for an open session records none. The record counts its attempts and goes when done.
func TestSQL_DeleteRecordsCleanup(t *testing.T) {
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
	addSession(t, s, "s3", "p2", "r2", true)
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
	list, err := s.Cleanups(ctx)
	if err != nil || len(list) != 1 || list[0].Dir != "demo-aaaaa1" || strings.Join(list[0].SessionIDs, ",") != "s1,s2" ||
		list[0].Attempt != 0 || list[0].CreatedAt.IsZero() {
		t.Fatalf("Cleanups = %+v, %v", list, err)
	}
	for want := 1; want <= 2; want++ {
		if n, err := s.CleanupAttempt(ctx, "demo-aaaaa1"); err != nil || n != want {
			t.Errorf("attempt = %d, %v; want %d", n, err, want)
		}
	}
	if _, err := s.CleanupAttempt(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("attempt of a missing cleanup: %v", err)
	}
	if err := s.CleanupDone(ctx, "demo-aaaaa1"); err != nil {
		t.Fatal(err)
	}
	if err := s.CleanupDone(ctx, "demo-aaaaa1"); err != nil {
		t.Errorf("done twice: %v", err)
	}
	if list, err := s.Cleanups(ctx); err != nil || len(list) != 0 {
		t.Errorf("after done: %+v, %v", list, err)
	}
	// A project without sessions records an empty list, not null.
	if err := s.Create(ctx, Project{ID: "p3", Name: "third", Dir: "third-ccccc3"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "p3"); err != nil {
		t.Fatal(err)
	}
	var ids string
	if err := s.DB.QueryRowContext(ctx, `SELECT session_ids FROM project_cleanups WHERE project_dir = 'third-ccccc3'`).
		Scan(&ids); err != nil || ids != "[]" {
		t.Errorf("session ids %q, %v", ids, err)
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

// A new project's event goes out before its setup starts, so a setup that fails at once is not followed by the
// project's older state.
func TestAPI_CreateProject_publishesBeforeSetup(t *testing.T) {
	var log []string
	sb := &orderedSandboxes{log: &log}
	a := &API{Store: open(t), Sandboxes: sb,
		DefaultBranch: func(context.Context, string) (string, error) { return "main", nil },
		Publish:       func(e apitypes.AppEvent) { log = append(log, string(e.Kind)) }}
	w := call(t, a.CreateProject, "POST", "/api/projects", `{"name":"demo","repos":["a/b"]}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if strings.Join(log, ",") != "project.updated,setup" {
		t.Errorf("order %v", log)
	}
}

// A project without repositories is made like any other, but starts no setup.
func TestAPI_CreateProject_noRepos(t *testing.T) {
	for _, body := range []string{`{"name":"demo","repos":[]}`, `{"name":"demo"}`, `{"name":"demo","repos":null}`} {
		var log []string
		s := open(t)
		a := &API{Store: s, Sandboxes: &orderedSandboxes{log: &log},
			Publish: func(e apitypes.AppEvent) { log = append(log, string(e.Kind)) }}
		w := call(t, a.CreateProject, "POST", "/api/projects", body, nil)
		if w.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body)
		}
		var p struct {
			ID    string
			Repos json.RawMessage
		}
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || string(p.Repos) != "[]" {
			t.Errorf("%s: answered %s, %v", body, w.Body, err)
		}
		if row, err := s.Get(t.Context(), p.ID); err != nil || row.Name != "demo" {
			t.Errorf("%s: project %+v, %v", body, row, err)
		}
		if n := countRows(t, s, `SELECT count(*) FROM project_repos`); n != 0 {
			t.Errorf("%s: %d repos", body, n)
		}
		if strings.Join(log, ",") != "project.updated" {
			t.Errorf("%s: order %v", body, log)
		}
	}
}

// The name's limit counts characters, as the form does: 64 umlauts (128 bytes) pass, 65 do not.
func TestAPI_CreateProject_nameInCharacters(t *testing.T) {
	a := &API{Store: open(t), Sandboxes: &fakeSandboxes{},
		DefaultBranch: func(context.Context, string) (string, error) { return "main", nil }}
	for n, code := range map[int]int{64: http.StatusCreated, 65: http.StatusBadRequest} {
		body := `{"name":"` + strings.Repeat("ä", n) + `","repos":["a/b"]}`
		if w := call(t, a.CreateProject, "POST", "/api/projects", body, nil); w.Code != code {
			t.Errorf("%d characters: %d %s, want %d", n, w.Code, w.Body, code)
		}
	}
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
	a := &API{Store: s, Sandboxes: sb, DefaultBranch: func(_ context.Context, full string) (string, error) {
		if full == "a/broken" {
			return "", errors.New("down")
		}
		return "master", nil
	}}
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
	var published []apitypes.AppEvent
	a.Publish = func(e apitypes.AppEvent) { published = append(published, e) }
	if w := call(t, a.CreateProject, "POST", "/api/projects", `{"name":"second","repos":["a/b"]}`, nil); w.Code != 201 ||
		len(published) != 1 || published[0].Kind != apitypes.AppEventKindProjectUpdated || published[0].Project == nil {
		t.Errorf("create with an event stream: %d, events %+v", w.Code, published)
	}
	for body, code := range map[string]int{
		`{"name":"demo","repos":["a/b"]}`:                               http.StatusConflict,
		`{"name":"","repos":["a/b"]}`:                                   http.StatusBadRequest,
		`{"name":"x","repos":["nope"]}`:                                 http.StatusBadRequest,
		`{"name":"x","repos":["a/b","A/B"]}`:                            http.StatusBadRequest,
		`{"name":"x","repos":["a/tool","b/Tool"]}`:                      http.StatusBadRequest, // one directory for two repositories
		`{"name":"x","repos":["a/.github"]}`:                            http.StatusBadRequest, // valid on GitHub, not as a directory
		`{"name":"x","repos":["a/_x"]}`:                                 http.StatusBadRequest,
		`{"name":"long","repos":["a/` + strings.Repeat("x", 63) + `"]}`: http.StatusCreated,    // setup job ids are short whatever the name
		`{"name":"x","repos":["a/` + strings.Repeat("x", 64) + `"]}`:    http.StatusBadRequest, // no directory name
		`{"name":"x","repos":["a/broken"]}`:                             http.StatusBadGateway,
		`{"name":"x","repos":["a/b"],"extra":true}`:                     http.StatusBadRequest,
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
	_ = s.DB.Close()
	for _, h := range []http.HandlerFunc{a.ListProjects, a.GetProject} {
		if w := call(t, h, "GET", "/", "", map[string]string{"projectId": p.ID}); w.Code != 500 {
			t.Errorf("closed database: %d", w.Code)
		}
	}
}

// addRepoAPI is an API on a fresh store holding project p1 with the repository a/tool.
func addRepoAPI(t *testing.T) (*API, SQL, *[]string) {
	t.Helper()
	s := open(t)
	if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo"},
		[]Repo{{ID: "r1", ProjectID: "p1", FullName: "a/tool", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	var log []string
	a := &API{Store: s, Sandboxes: &orderedSandboxes{log: &log},
		DefaultBranch: func(context.Context, string) (string, error) { return "trunk", nil },
		Publish:       func(e apitypes.AppEvent) { log = append(log, string(e.Kind)) }}
	return a, s, &log
}

func addRepo(t *testing.T, a *API, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	return call(t, a.AddProjectRepo, "POST", "/", body, map[string]string{"projectId": id})
}

// A repository added to a project: stored last, the answer lists both, the event goes out before the one setup.
func TestAPI_AddProjectRepo(t *testing.T) {
	a, s, log := addRepoAPI(t)
	w := addRepo(t, a, "p1", `{"fullName":"https://github.com/b/other.git"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	var p apitypes.Project
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if p.ID != "p1" || len(p.Repos) != 2 || p.Repos[0].FullName != "a/tool" || p.Repos[1].FullName != "b/other" ||
		p.Repos[1].DefaultBranch != "trunk" {
		t.Errorf("project %+v", p)
	}
	repos, err := s.Repos(t.Context(), "p1")
	if err != nil || len(repos) != 2 || repos[1].FullName != "b/other" || repos[1].Position != 1 ||
		repos[1].SetupStatus != SetupNone || repos[1].SetupHash != "" {
		t.Errorf("rows %+v, %v", repos, err)
	}
	if strings.Join(*log, ",") != "project.updated,setup" {
		t.Errorf("order %v", *log)
	}
}

// Refusals leave the project as it is: no row, no event, no setup.
func TestAPI_AddProjectRepo_refused(t *testing.T) {
	for name, c := range map[string]struct {
		id, body string
		code     int
		want     string
	}{
		"missing project": {"nope", `{"fullName":"b/other"}`, http.StatusNotFound, "not_found"},
		"duplicate":       {"p1", `{"fullName":"a/tool"}`, http.StatusBadRequest, `"fullName"`},
		"duplicate as url": {"p1", `{"fullName":"https://github.com/a/tool"}`, http.StatusBadRequest,
			`"fullName"`},
		"directory clash": {"p1", `{"fullName":"B/Tool"}`, http.StatusBadRequest, `"fullName"`},
		"bad name":        {"p1", `{"fullName":"nope"}`, http.StatusBadRequest, `"fullName"`},
		"no directory":    {"p1", `{"fullName":"a/.github"}`, http.StatusBadRequest, `"fullName"`},
		"empty":           {"p1", `{"fullName":""}`, http.StatusBadRequest, `"fullName"`},
		"extra field":     {"p1", `{"fullName":"b/other","extra":true}`, http.StatusBadRequest, "extra"},
	} {
		a, s, log := addRepoAPI(t)
		w := addRepo(t, a, c.id, c.body)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if repos, err := s.Repos(t.Context(), "p1"); err != nil || len(repos) != 1 || len(*log) != 0 {
			t.Errorf("%s: rows %+v, %v, log %v", name, repos, err, *log)
		}
	}
}

// The lookup's own API errors reach the owner as they are, with their field; anything else is upstream.
func TestAPI_AddProjectRepo_lookupErrors(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		code int
		want string
	}{
		"not connected": {&apitypes.Error{Code: apitypes.ErrorCodeGithubNotConnected, Field: "repos"}, 409, "github_not_connected"},
		"other":         {errors.New("boom"), 502, "upstream"},
	} {
		a, s, log := addRepoAPI(t)
		a.DefaultBranch = func(context.Context, string) (string, error) { return "", c.err }
		w := addRepo(t, a, "p1", `{"fullName":"octo/private"}`)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if repos, err := s.Repos(t.Context(), "p1"); err != nil || len(repos) != 1 || len(*log) != 0 {
			t.Errorf("%s: rows %+v, %v, log %v", name, repos, err, *log)
		}
	}
}

// staleRepos is the SQL store whose Repos misses the rows: the repository was added after the handler looked.
type staleRepos struct{ SQL }

func (staleRepos) Repos(context.Context, string) ([]Repo, error) { return nil, nil }

// A repository another add stored meanwhile is refused by the row's uniqueness, as the same invalid_request.
func TestAPI_AddProjectRepo_race(t *testing.T) {
	a, s, log := addRepoAPI(t)
	a.Store = staleRepos{s}
	w := addRepo(t, a, "p1", `{"fullName":"a/tool"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_request") ||
		!strings.Contains(w.Body.String(), `"fullName"`) || len(*log) != 0 {
		t.Errorf("race: %d %s, log %v", w.Code, w.Body, *log)
	}
	a.Store = s
	_ = s.DB.Close()
	if w := addRepo(t, a, "p1", `{"fullName":"b/other"}`); w.Code != 500 {
		t.Errorf("closed database: %d", w.Code)
	}
}

// failingUpdate is the SQL store whose Update fails.
type failingUpdate struct{ SQL }

func (failingUpdate) Update(context.Context, string, Patch) error { return errors.New("disk full") }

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
	w := patch("p1", `{"name":"  renamed  "}`)
	var p apitypes.Project
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if w.Code != http.StatusOK || p.Name != "renamed" {
		t.Errorf("rename: %d %s", w.Code, w.Body)
	}
	if len(events) != 1 || events[0].Kind != apitypes.AppEventKindProjectUpdated || events[0].Project == nil ||
		events[0].Project.Name != "renamed" {
		t.Errorf("events %+v", events)
	}
	if got, _ := s.Get(ctx, "p1"); got.Name != "renamed" {
		t.Errorf("stored name %q", got.Name)
	}
	events = nil
	if w := patch("p1", `{}`); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"renamed"`) || len(events) != 0 {
		t.Errorf("absent name: %d %s, events %+v", w.Code, w.Body, events)
	}
	for body, code := range map[string]int{
		`{"name":""}`:    http.StatusBadRequest,
		`{"name":"   "}`: http.StatusBadRequest,
		`{"name":"` + strings.Repeat("ä", 65) + `"}`: http.StatusBadRequest,
		`{"name":"other"}`:                           http.StatusConflict,
		`{"name":"x","extra":true}`:                  http.StatusBadRequest,
		`{"name":"` + strings.Repeat("ä", 64) + `"}`: http.StatusOK,
	} {
		w := patch("p1", body)
		if w.Code != code {
			t.Errorf("%s: %d %s, want %d", body, w.Code, w.Body, code)
		}
		if code != http.StatusOK && !strings.Contains(w.Body.String(), "extra") && !strings.Contains(w.Body.String(), `"name"`) {
			t.Errorf("%s: no field name in %s", body, w.Body)
		}
	}
	for _, body := range []string{`{"name":"x"}`, `{"name":""}`} {
		if w := patch("nope", body); w.Code != http.StatusNotFound {
			t.Errorf("%s on a missing project: %d %s", body, w.Code, w.Body)
		}
	}

	// The default model: set, cleared, refused; a default-only change publishes the project too.
	for _, m := range []string{apitypes.Orchestrated, "claude-opus-5-5", ""} {
		events = nil
		w := patch("p1", `{"defaultModel":"`+m+`"}`)
		var p apitypes.Project
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if w.Code != http.StatusOK || p.DefaultModel != m {
			t.Errorf("defaultModel %q: %d %s", m, w.Code, w.Body)
		}
		if got, _ := s.Get(ctx, "p1"); got.DefaultModel != m {
			t.Errorf("stored defaultModel %q, want %q", got.DefaultModel, m)
		}
		if len(events) != 1 || events[0].Kind != apitypes.AppEventKindProjectUpdated || events[0].Project == nil ||
			events[0].Project.DefaultModel != m {
			t.Errorf("defaultModel %q: events %+v", m, events)
		}
	}
	for _, body := range []string{`{"defaultModel":"has space"}`, `{"defaultModel":"` + strings.Repeat("m", 201) + `"}`,
		`{"name":"fine","defaultModel":"a\tb"}`} {
		events = nil
		w := patch("p1", body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_request") ||
			!strings.Contains(w.Body.String(), `"defaultModel"`) || len(events) != 0 {
			t.Errorf("%s: %d %s, events %+v", body, w.Code, w.Body, events)
		}
	}
	if got, _ := s.Get(ctx, "p1"); got.Name == "fine" {
		t.Error("name written despite an invalid default model")
	}
	events = nil
	w = patch("p1", `{"name":"both","defaultModel":"claude-sonnet-5-5"}`)
	if got, _ := s.Get(ctx, "p1"); w.Code != http.StatusOK || got.Name != "both" || got.DefaultModel != "claude-sonnet-5-5" ||
		len(events) != 1 {
		t.Errorf("both fields: %d %s, stored %+v, events %+v", w.Code, w.Body, got, events)
	}
	if w := patch("nope", `{"defaultModel":"x"}`); w.Code != http.StatusNotFound {
		t.Errorf("default of a missing project: %d", w.Code)
	}
	// A failed write: 500, neither field changed, no event.
	a.Store = failingUpdate{s}
	events = nil
	if w := patch("p1", `{"name":"never","defaultModel":"claude-haiku-5-5"}`); w.Code != 500 {
		t.Errorf("failed update: %d %s", w.Code, w.Body)
	}
	if got, _ := s.Get(ctx, "p1"); got.Name != "both" || got.DefaultModel != "claude-sonnet-5-5" || len(events) != 0 {
		t.Errorf("after a failed update: stored %+v, events %+v", got, events)
	}
	a.Store = s
	_ = s.DB.Close()
	if w := patch("p1", `{"name":"x"}`); w.Code != 500 {
		t.Errorf("closed database: %d", w.Code)
	}
}

// The badge colour: auto until the owner picks one; a pick publishes the project, an unknown colour is refused.
func TestAPI_UpdateProject_color(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "demo"}, nil); err != nil {
		t.Fatal(err)
	}
	var events []apitypes.AppEvent
	a := &API{Store: s, Sandboxes: &fakeSandboxes{}, Publish: func(e apitypes.AppEvent) { events = append(events, e) }}
	patch := func(body string) *httptest.ResponseRecorder {
		return call(t, a.UpdateProject, "PATCH", "/", body, map[string]string{"projectId": "p1"})
	}
	w := call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": "p1"})
	var p apitypes.Project
	_ = json.Unmarshal(w.Body.Bytes(), &p)
	if got, _ := s.Get(ctx, "p1"); w.Code != http.StatusOK || p.Color != apitypes.ProjectColorAuto || got.Color != "auto" {
		t.Errorf("new project: %d %s, stored %q", w.Code, w.Body, got.Color)
	}
	for _, c := range []apitypes.ProjectColor{apitypes.ProjectColorTeal, apitypes.ProjectColorRose, apitypes.ProjectColorAuto} {
		events = nil
		w := patch(`{"color":"` + string(c) + `"}`)
		p = apitypes.Project{}
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if got, _ := s.Get(ctx, "p1"); w.Code != http.StatusOK || p.Color != c || got.Color != string(c) {
			t.Errorf("color %s: %d %s, stored %q", c, w.Code, w.Body, got.Color)
		}
		if len(events) != 1 || events[0].Kind != apitypes.AppEventKindProjectUpdated || events[0].Project == nil ||
			events[0].Project.Color != c {
			t.Errorf("color %s: events %+v", c, events)
		}
	}
	for _, body := range []string{`{"color":"red"}`, `{"color":""}`, `{"color":"Teal"}`, `{"name":"x","color":"pink"}`} {
		events = nil
		w := patch(body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"color"`) || len(events) != 0 {
			t.Errorf("%s: %d %s, events %+v", body, w.Code, w.Body, events)
		}
	}
	if got, _ := s.Get(ctx, "p1"); got.Color != "auto" || got.Name != "demo" {
		t.Errorf("after refusals: %+v", got)
	}
}

// The merge guard: on for a new project, off and on again by the owner, each change published.
func TestAPI_UpdateProject_mergeGuard(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "demo"}, nil); err != nil {
		t.Fatal(err)
	}
	var events []apitypes.AppEvent
	a := &API{Store: s, Sandboxes: &fakeSandboxes{}, Publish: func(e apitypes.AppEvent) { events = append(events, e) }}
	w := call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": "p1"})
	if got, _ := s.Get(ctx, "p1"); !got.MergeGuard || !strings.Contains(w.Body.String(), `"mergeGuard":true`) {
		t.Fatalf("new project: %s, stored %v", w.Body, got.MergeGuard)
	}
	for _, on := range []bool{false, true} {
		events = nil
		body := `{"mergeGuard":` + strconv.FormatBool(on) + `}`
		w := call(t, a.UpdateProject, "PATCH", "/", body, map[string]string{"projectId": "p1"})
		got, _ := s.Get(ctx, "p1")
		if w.Code != http.StatusOK || got.MergeGuard != on || !strings.Contains(w.Body.String(), `"mergeGuard":`+strconv.FormatBool(on)) {
			t.Errorf("%s: %d %s, stored %v", body, w.Code, w.Body, got.MergeGuard)
		}
		if len(events) != 1 || events[0].Project == nil || events[0].Project.MergeGuard != on {
			t.Errorf("%s: events %+v", body, events)
		}
	}
}

// The kind is set at create: absent is standard, scratch only without repositories; refusals come before any
// repository lookup and leave nothing behind.
func TestAPI_CreateProject_kind(t *testing.T) {
	for name, c := range map[string]struct {
		body  string
		code  int
		kind  apitypes.ProjectKind
		field string
	}{
		"absent":             {`{"name":"demo","repos":[]}`, http.StatusCreated, apitypes.ProjectKindStandard, ""},
		"standard":           {`{"name":"demo","repos":["a/b"],"kind":"standard"}`, http.StatusCreated, apitypes.ProjectKindStandard, ""},
		"scratch":            {`{"name":"scratch","repos":[],"kind":"scratch"}`, http.StatusCreated, apitypes.ProjectKindScratch, ""},
		"unknown":            {`{"name":"demo","repos":[],"kind":"temp"}`, http.StatusBadRequest, "", "kind"},
		"scratch with repos": {`{"name":"demo","repos":["a/b"],"kind":"scratch"}`, http.StatusBadRequest, "", "repos"},
	} {
		s := open(t)
		var events []apitypes.AppEvent
		lookups := 0
		a := &API{Store: s, Sandboxes: &fakeSandboxes{},
			DefaultBranch: func(context.Context, string) (string, error) { lookups++; return "main", nil },
			Publish:       func(e apitypes.AppEvent) { events = append(events, e) }}
		w := call(t, a.CreateProject, "POST", "/api/projects", c.body, nil)
		if w.Code != c.code {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		if c.code != http.StatusCreated {
			var e apitypes.Error
			_ = json.Unmarshal(w.Body.Bytes(), &e)
			if e.Field != c.field || len(events) != 0 || lookups != 0 {
				t.Errorf("%s: %s, events %+v, %d lookups", name, w.Body, events, lookups)
			}
			if n := countRows(t, s, `SELECT count(*) FROM projects`); n != 0 {
				t.Errorf("%s: %d projects", name, n)
			}
			continue
		}
		var p apitypes.Project
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if p.Kind != c.kind {
			t.Errorf("%s: answered %s", name, w.Body)
		}
		if got, err := s.Get(t.Context(), p.ID); err != nil || got.Kind != string(c.kind) {
			t.Errorf("%s: stored %+v, %v", name, got, err)
		}
		if len(events) != 1 || events[0].Project == nil || events[0].Project.Kind != c.kind {
			t.Errorf("%s: events %+v", name, events)
		}
	}
}

// The kind is not changed by an update: the key is refused and the stored kind stays.
func TestAPI_UpdateProject_kindRefused(t *testing.T) {
	s := open(t)
	if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo"}, nil); err != nil {
		t.Fatal(err)
	}
	var events []apitypes.AppEvent
	a := &API{Store: s, Sandboxes: &fakeSandboxes{}, Publish: func(e apitypes.AppEvent) { events = append(events, e) }}
	w := call(t, a.UpdateProject, "PATCH", "/", `{"kind":"scratch"}`, map[string]string{"projectId": "p1"})
	if w.Code != http.StatusBadRequest || len(events) != 0 {
		t.Errorf("update: %d %s, events %+v", w.Code, w.Body, events)
	}
	if got, err := s.Get(t.Context(), "p1"); err != nil || got.Kind != "standard" {
		t.Errorf("stored %+v, %v", got, err)
	}
}

// A scratch project whose name changes becomes standard, in the row, the answer and the event; its current name, the
// other fields or a refused rename leave the kind, and a standard project stays standard.
func TestAPI_UpdateProject_renameKind(t *testing.T) {
	for _, tc := range []struct {
		name, kind, body string
		code             int
		want             string
	}{
		{"scratch renamed", "scratch", `{"name":"kept"}`, http.StatusOK, "standard"},
		{"scratch same name", "scratch", `{"name":"demo"}`, http.StatusOK, "scratch"},
		{"scratch color", "scratch", `{"color":"teal"}`, http.StatusOK, "scratch"},
		{"scratch default model", "scratch", `{"defaultModel":"claude-sonnet-5-5"}`, http.StatusOK, "scratch"},
		{"standard renamed", "standard", `{"name":"kept"}`, http.StatusOK, "standard"},
		{"scratch name taken", "scratch", `{"name":"other"}`, http.StatusConflict, "scratch"},
	} {
		s := open(t)
		if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo", Kind: tc.kind}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.Create(t.Context(), Project{ID: "p2", Name: "other"}, nil); err != nil {
			t.Fatal(err)
		}
		var events []apitypes.AppEvent
		a := &API{Store: s, Sandboxes: &fakeSandboxes{}, Publish: func(e apitypes.AppEvent) { events = append(events, e) }}
		w := call(t, a.UpdateProject, "PATCH", "/", tc.body, map[string]string{"projectId": "p1"})
		if w.Code != tc.code {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body)
		}
		if got, err := s.Get(t.Context(), "p1"); err != nil || got.Kind != tc.want {
			t.Errorf("%s: stored %+v, %v", tc.name, got, err)
		}
		if tc.code != http.StatusOK {
			if len(events) != 0 {
				t.Errorf("%s: events %+v", tc.name, events)
			}
			continue
		}
		var p apitypes.Project
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || string(p.Kind) != tc.want {
			t.Errorf("%s: answered %s, %v", tc.name, w.Body, err)
		}
		if len(events) != 1 || events[0].Project == nil || string(events[0].Project.Kind) != tc.want {
			t.Errorf("%s: events %+v", tc.name, events)
		}
	}
}

// A repository added to a scratch project makes it standard, in the row, the answer and the event; a standard project
// stays standard. The flip moves updated_at; a standard project's row keeps its own.
func TestAPI_AddProjectRepo_kind(t *testing.T) {
	later := time.Date(2099, 1, 2, 3, 4, 5, 6e6, time.UTC)
	defer func(f func() time.Time) { nowFunc = f }(nowFunc)
	nowFunc = func() time.Time { return later }
	for _, kind := range []string{"scratch", "standard"} {
		s := open(t)
		if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo", Kind: kind}, nil); err != nil {
			t.Fatal(err)
		}
		before, err := s.Get(t.Context(), "p1")
		if err != nil {
			t.Fatal(err)
		}
		var events []apitypes.AppEvent
		a := &API{Store: s, Sandboxes: &fakeSandboxes{},
			DefaultBranch: func(context.Context, string) (string, error) { return "main", nil },
			Publish:       func(e apitypes.AppEvent) { events = append(events, e) }}
		w := addRepo(t, a, "p1", `{"fullName":"a/b"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", kind, w.Code, w.Body)
		}
		var p apitypes.Project
		_ = json.Unmarshal(w.Body.Bytes(), &p)
		if p.Kind != apitypes.ProjectKindStandard {
			t.Errorf("%s: answered %s", kind, w.Body)
		}
		got, err := s.Get(t.Context(), "p1")
		if err != nil || got.Kind != "standard" {
			t.Errorf("%s: stored %+v, %v", kind, got, err)
		}
		want := before.UpdatedAt
		if kind == "scratch" {
			want = later
		}
		if !got.UpdatedAt.Equal(want) {
			t.Errorf("%s: updated_at %v, want %v", kind, got.UpdatedAt, want)
		}
		if len(events) != 1 || events[0].Project == nil || events[0].Project.Kind != apitypes.ProjectKindStandard {
			t.Errorf("%s: events %+v", kind, events)
		}
	}
}

// A project from before 0020 gets its directory at Flow's start; one that has a directory keeps it.
func TestSQL_FillDirs(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	const old, kept = "0193a8f2-5d1e-7c3a-9b2e-6f1d2a3b4c5d", "0193a8f2-5d1e-7c3a-9b2e-000000abcdef"
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO projects (id, name) VALUES (?, ?)`, old, "Old One"); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, Project{ID: kept, Name: "Kept", Dir: "kept-mine"}, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 { // a second run changes nothing
		if err := s.FillDirs(ctx); err != nil {
			t.Fatal(err)
		}
		if p, err := s.Get(ctx, old); err != nil || p.Dir != "old-one-3b4c5d" {
			t.Errorf("old: %q, %v", p.Dir, err)
		}
		if p, err := s.Get(ctx, kept); err != nil || p.Dir != "kept-mine" {
			t.Errorf("kept: %q, %v", p.Dir, err)
		}
	}
	// Two projects never share a directory.
	if err := s.Create(ctx, Project{ID: "x", Name: "x", Dir: "kept-mine"}, nil); err == nil {
		t.Error("a second project took a directory")
	}
}

// heldUpdate is a store whose Update says it began and waits for release before it writes.
type heldUpdate struct {
	SQL
	began, release chan struct{}
}

func (h heldUpdate) Update(ctx context.Context, id string, p Patch) error {
	close(h.began)
	<-h.release
	return h.SQL.Update(ctx, id, p)
}

// A delete that comes while an update of the same project writes waits for the update's event: project.updated
// never follows project.removed, which would show the deleted project again.
func TestAPI_updateAndDeleteInOrder(t *testing.T) {
	s := open(t)
	ctx := t.Context()
	if err := s.Create(ctx, Project{ID: "p1", Name: "demo"}, nil); err != nil {
		t.Fatal(err)
	}
	h := heldUpdate{SQL: s, began: make(chan struct{}), release: make(chan struct{})}
	events := make(chan apitypes.AppEventKind, 4)
	a := &API{Store: h, Sandboxes: &fakeSandboxes{},
		Publish: func(e apitypes.AppEvent) { events <- e.Kind }}
	path := map[string]string{"projectId": "p1"}
	updated := make(chan int, 1)
	go func() {
		updated <- call(t, a.UpdateProject, "PATCH", "/", `{"name":"renamed"}`, path).Code
	}()
	<-h.began
	deleted := make(chan int, 1)
	go func() { deleted <- call(t, a.DeleteProject, "DELETE", "/", "", path).Code }()
	select {
	case code := <-deleted:
		t.Fatalf("delete answered %d while the update wrote", code)
	case <-time.After(50 * time.Millisecond):
	}
	close(h.release)
	if code := <-updated; code != http.StatusOK {
		t.Errorf("update: %d", code)
	}
	if code := <-deleted; code != http.StatusNoContent {
		t.Errorf("delete: %d", code)
	}
	if first, second := <-events, <-events; first != apitypes.AppEventKindProjectUpdated ||
		second != apitypes.AppEventKindProjectRemoved {
		t.Errorf("events %s, %s", first, second)
	}
	if len(a.writing) != 0 {
		t.Errorf("locks left: %v", a.writing)
	}
}

// removeRepoAPI is an API on a fresh store holding project p1 (a/tool r1, b/other r2) and p2 (c/x r3).
func removeRepoAPI(t *testing.T) (*API, SQL, *fakeSandboxes, *[]apitypes.AppEvent) {
	t.Helper()
	s := open(t)
	if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo", Dir: "demo-aaaaa1"},
		[]Repo{{ID: "r1", FullName: "a/tool", DefaultBranch: "main"}, {ID: "r2", FullName: "b/other", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(t.Context(), Project{ID: "p2", Name: "other", Dir: "other-bbbbb2"},
		[]Repo{{ID: "r3", FullName: "c/x", DefaultBranch: "main"}}); err != nil {
		t.Fatal(err)
	}
	sb := &fakeSandboxes{}
	var events []apitypes.AppEvent
	a := &API{Store: s, Sandboxes: sb,
		DefaultBranch: func(context.Context, string) (string, error) { return "main", nil },
		Publish:       func(e apitypes.AppEvent) { events = append(events, e) }}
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
	if err != nil || len(list) != 1 || list[0].Dir != "demo-aaaaa1" || list[0].Repo != "b/other" ||
		len(list[0].SessionIDs) != 0 || list[0].SessionIDs == nil || list[0].ID == "" || list[0].CreatedAt.IsZero() {
		t.Errorf("RepoCleanups = %+v, %v", list, err)
	}
	if len(*events) != 1 || (*events)[0].Kind != apitypes.AppEventKindProjectUpdated || (*events)[0].Project == nil ||
		len((*events)[0].Project.Repos) != 1 {
		t.Errorf("events %+v", *events)
	}
	if strings.Join(sb.removes, ",") != "p1/r2" {
		t.Errorf("removes %v", sb.removes)
	}
	for want := 1; want <= 2; want++ {
		if n, err := s.RepoCleanupAttempt(t.Context(), list[0].ID); err != nil || n != want {
			t.Errorf("attempt = %d, %v; want %d", n, err, want)
		}
	}
	if _, err := s.RepoCleanupAttempt(t.Context(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("attempt of a missing cleanup: %v", err)
	}
	for range 2 {
		if err := s.RepoCleanupDone(t.Context(), list[0].ID); err != nil {
			t.Error(err)
		}
	}
	if list, err := s.RepoCleanups(t.Context()); err != nil || len(list) != 0 {
		t.Errorf("after done: %+v, %v", list, err)
	}
}

// A project's only repository goes like any other; the project stays without one.
func TestAPI_RemoveProjectRepo_only(t *testing.T) {
	a, s, sb, events := removeRepoAPI(t)
	if w := removeRepo(t, a, "p2", "r3"); w.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if _, err := s.Get(t.Context(), "p2"); err != nil {
		t.Errorf("project: %v", err)
	}
	if repos, err := s.Repos(t.Context(), "p2"); err != nil || len(repos) != 0 {
		t.Errorf("repos %+v, %v", repos, err)
	}
	list, err := s.RepoCleanups(t.Context())
	if err != nil || len(list) != 1 || list[0].Dir != "other-bbbbb2" || list[0].Repo != "c/x" {
		t.Errorf("RepoCleanups = %+v, %v", list, err)
	}
	if len(*events) != 1 || (*events)[0].Kind != apitypes.AppEventKindProjectUpdated || (*events)[0].Project == nil ||
		(*events)[0].Project.Repos == nil || len((*events)[0].Project.Repos) != 0 {
		t.Errorf("events %+v", *events)
	}
	if strings.Join(sb.removes, ",") != "p2/r3" {
		t.Errorf("removes %v", sb.removes)
	}
}

// The archived sessions a deleted one started go along, without a worktree row too, and are counted before; a live one
// and one of a session that stays do not.
func TestSQL_RemoveRepo_started(t *testing.T) {
	_, s, _, _ := removeRepoAPI(t)
	ctx := t.Context()
	addSession(t, s, "main", "p1", "r2", true)
	addSession(t, s, "stays", "p1", "r1", true)
	for id, c := range map[string]struct {
		parent   string
		archived any
	}{"child": {"main", "2026-11-27T10:00:00.000Z"}, "live": {"main", nil},
		"other": {"stays", "2026-11-27T10:00:00.000Z"}} {
		addSession(t, s, id, "p1", "r1", false)
		if _, err := s.DB.ExecContext(ctx, `DELETE FROM session_worktrees WHERE session_id = ?`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.DB.ExecContext(ctx, `UPDATE sessions SET parent_id = ?, archived_at = ? WHERE id = ?`, c.parent,
			c.archived, id); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.ArchivedSessions(ctx, "p1"); err != nil || n["r2"] != 2 || n["r1"] != 2 {
		t.Errorf("ArchivedSessions = %v, %v", n, err)
	}
	if ids, err := s.RemoveRepo(ctx, "p1", "r2"); err != nil || strings.Join(ids, ",") != "child,main" {
		t.Fatalf("RemoveRepo = %v, %v", ids, err)
	}
	if list, err := s.RepoCleanups(ctx); err != nil || len(list) != 1 ||
		strings.Join(list[0].SessionIDs, ",") != "child,main" {
		t.Errorf("RepoCleanups = %+v, %v", list, err)
	}
	var left string
	if err := s.DB.QueryRowContext(ctx, `SELECT group_concat(id, ',') FROM (SELECT id FROM sessions ORDER BY id)`).Scan(
		&left); err != nil || left != "live,other,stays" {
		t.Errorf("left %s, %v", left, err)
	}
}

// The store removes a project's only repository with its archived sessions, refuses it while a session uses it, and
// takes a repository into the emptied project again.
func TestSQL_RemoveRepo_only(t *testing.T) {
	_, s, _, _ := removeRepoAPI(t)
	ctx := t.Context()
	addSession(t, s, "s1", "p2", "r3", false)
	if _, err := s.RemoveRepo(ctx, "p2", "r3"); !errors.Is(err, ErrRepoInUse) {
		t.Errorf("with a session in use: %v", err)
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE sessions SET archived_at = '2026-11-27T10:00:00.000Z'`); err != nil {
		t.Fatal(err)
	}
	if ids, err := s.RemoveRepo(ctx, "p2", "r3"); err != nil || strings.Join(ids, ",") != "s1" {
		t.Fatalf("RemoveRepo = %v, %v", ids, err)
	}
	if repos, err := s.Repos(ctx, "p2"); err != nil || len(repos) != 0 {
		t.Errorf("repos %+v, %v", repos, err)
	}
	list, err := s.RepoCleanups(ctx)
	if err != nil || len(list) != 1 || list[0].Dir != "other-bbbbb2" || list[0].Repo != "c/x" ||
		strings.Join(list[0].SessionIDs, ",") != "s1" {
		t.Errorf("RepoCleanups = %+v, %v", list, err)
	}
	if err := s.AddRepo(ctx, Repo{ID: "r4", ProjectID: "p2", FullName: "c/y", DefaultBranch: "main"}); err != nil {
		t.Fatal(err)
	}
	if repos, err := s.Repos(ctx, "p2"); err != nil || len(repos) != 1 || repos[0].Position != 0 {
		t.Errorf("after adding one: %+v, %v", repos, err)
	}
}

// Refusals change nothing: no row goes, no record, no event.
func TestAPI_RemoveProjectRepo_refused(t *testing.T) {
	for name, c := range map[string]struct {
		project, repo string
		active        bool
		sbErr         error
		code          int
		want          string
	}{
		"active session":  {"p1", "r2", true, nil, http.StatusConflict, "repo_in_use"},
		"other project":   {"p1", "r3", false, nil, http.StatusNotFound, "not_found"},
		"missing repo":    {"p1", "nope", false, nil, http.StatusNotFound, "not_found"},
		"missing project": {"nope", "r2", false, nil, http.StatusNotFound, "not_found"},
		"busy": {"p1", "r2", false, apitypes.Fail(apitypes.ErrorCodeSandboxBusy, ""), http.StatusConflict,
			"sandbox_busy"},
	} {
		a, s, sb, events := removeRepoAPI(t)
		addSession(t, s, "s1", "p1", "r2", !c.active)
		sb.removeErr = c.sbErr
		w := removeRepo(t, a, c.project, c.repo)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if n := countRows(t, s, `SELECT count(*) FROM project_repos`); n != 3 {
			t.Errorf("%s: %d repos", name, n)
		}
		if n := countRows(t, s, `SELECT count(*) FROM sessions`); n != 1 {
			t.Errorf("%s: %d sessions", name, n)
		}
		if n := countRows(t, s, `SELECT count(*) FROM repo_cleanups`); n != 0 || len(*events) != 0 {
			t.Errorf("%s: %d cleanups, events %+v", name, n, *events)
		}
	}
}

// Archived sessions with a worktree of the repository go with it, their ids in the record; the project's other
// archived sessions stay. The answer counted them before.
func TestAPI_RemoveProjectRepo_archivedSessions(t *testing.T) {
	a, s, _, events := removeRepoAPI(t)
	addSession(t, s, "s2", "p1", "r2", true)
	addSession(t, s, "s1", "p1", "r2", true)
	addSession(t, s, "s3", "p1", "r1", true)
	// A session with worktrees in both counts once for each repository.
	addSession(t, s, "s4", "p1", "r1", true)
	if _, err := s.DB.ExecContext(t.Context(), `INSERT INTO session_worktrees (id, session_id, repo_id, branch, path,
		base_ref) VALUES ('s4-wt2', 's4', 'r2', 'b', '/w2', 'origin/main')`); err != nil {
		t.Fatal(err)
	}
	w := call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": "p1"})
	var p apitypes.Project
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || len(p.Repos) != 2 || p.Repos[0].ArchivedSessions != 2 ||
		p.Repos[1].ArchivedSessions != 3 {
		t.Fatalf("project %s, %v", w.Body, err)
	}
	if w := removeRepo(t, a, "p1", "r2"); w.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if n := countRows(t, s, `SELECT count(*) FROM sessions WHERE id = 's3'`); n != 1 {
		t.Error("another repository's archived session went")
	}
	if n := countRows(t, s, `SELECT count(*) FROM sessions`); n != 1 {
		t.Errorf("%d sessions left", n)
	}
	list, err := s.RepoCleanups(t.Context())
	if err != nil || len(list) != 1 || strings.Join(list[0].SessionIDs, ",") != "s1,s2,s4" {
		t.Errorf("RepoCleanups = %+v, %v", list, err)
	}
	// session.removed for each deleted session, after the commit and before the project's event.
	var kinds []string
	for _, e := range *events {
		kinds = append(kinds, string(e.Kind)+" "+e.SessionID)
	}
	if strings.Join(kinds, ",") != "session.removed s1,session.removed s2,session.removed s4,project.updated " ||
		(*events)[3].Project.Repos[0].ArchivedSessions != 1 {
		t.Errorf("events %v", kinds)
	}
	// None archived: the field is absent.
	w = call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": "p2"})
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "archivedSessions") {
		t.Errorf("project without archived sessions: %d %s", w.Code, w.Body)
	}
}

// A repository whose setup failed blocks the project; removing it unblocks it.
func TestAPI_RemoveProjectRepo_failedSetup(t *testing.T) {
	a, s, _, events := removeRepoAPI(t)
	if err := s.SetRepoSetup(t.Context(), "r2", "", 0, SetupFailed); err != nil {
		t.Fatal(err)
	}
	w := call(t, a.GetProject, "GET", "/", "", map[string]string{"projectId": "p1"})
	if !strings.Contains(w.Body.String(), `"state":"failed"`) {
		t.Fatalf("before: %s", w.Body)
	}
	if w := removeRepo(t, a, "p1", "r2"); w.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	if len(*events) != 1 || (*events)[0].Project.Setup.State != apitypes.SetupStateNone {
		t.Errorf("events %+v", *events)
	}
}

// A removed repository is added again at once, its cleanup still pending: the setup finishes the cleanup before it
// clones (the sandboxes area).
func TestAPI_AddProjectRepo_cleanupPending(t *testing.T) {
	a, s, sb, _ := removeRepoAPI(t)
	if w := removeRepo(t, a, "p1", "r2"); w.Code != http.StatusNoContent {
		t.Fatalf("remove: %d %s", w.Code, w.Body)
	}
	w := call(t, a.AddProjectRepo, "POST", "/", `{"fullName":"b/other"}`, map[string]string{"projectId": "p1"})
	if w.Code != http.StatusOK {
		t.Errorf("add again: %d %s", w.Code, w.Body)
	}
	if list, err := s.RepoCleanups(t.Context()); err != nil || len(list) != 1 {
		t.Errorf("RepoCleanups = %+v, %v", list, err)
	}
	if strings.Join(sb.setups, ",") != "p1" {
		t.Errorf("setups %v", sb.setups)
	}
}

// A removal's own checks come before the sandbox is asked: a held project lock (the sandbox answering sandbox_busy)
// does not hide not_found, and an unknown project id never reaches the sandbox (whose lock table would get an entry
// for it).
func TestAPI_RemoveProjectRepo_checksBeforeLock(t *testing.T) {
	a, _, sb, _ := removeRepoAPI(t)
	sb.removeErr = apitypes.Fail(apitypes.ErrorCodeSandboxBusy, "")
	for name, c := range map[string]struct {
		project, repo string
		code          int
		want          string
	}{
		"missing repo":    {"p1", "nope", http.StatusNotFound, "not_found"},
		"other project":   {"p1", "r3", http.StatusNotFound, "not_found"},
		"missing project": {"nope", "r2", http.StatusNotFound, "not_found"},
		"busy":            {"p1", "r2", http.StatusConflict, "sandbox_busy"},
	} {
		w := removeRepo(t, a, c.project, c.repo)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if strings.Join(sb.removes, ",") != "p1/r2" {
		t.Errorf("sandbox asked for %v", sb.removes)
	}
}

// cancelOnRows cancels the request's context once the rows ran: the client went away during the removal.
type cancelOnRows struct {
	fakeSandboxes
	cancel context.CancelFunc
}

func (c *cancelOnRows) RemoveRepo(ctx context.Context, _, _ string, rows func(context.Context) error) error {
	err := rows(context.WithoutCancel(ctx))
	c.cancel()
	return err
}

// cancelOnAdd is the SQL store that cancels the request's context once the repository's row is written.
type cancelOnAdd struct {
	SQL
	cancel context.CancelFunc
}

func (c cancelOnAdd) AddRepo(ctx context.Context, r Repo) error {
	err := c.SQL.AddRepo(ctx, r)
	c.cancel()
	return err
}

// The event of a committed write goes out even when the client disconnected right after it.
func TestAPI_repoEventsAfterDisconnect(t *testing.T) {
	a, s, sb, events := removeRepoAPI(t)
	ctx, cancel := context.WithCancel(t.Context())
	a.Sandboxes = &cancelOnRows{cancel: cancel}
	req := httptest.NewRequestWithContext(ctx, "DELETE", "/", nil)
	req.SetPathValue("projectId", "p1")
	req.SetPathValue("repoId", "r2")
	w := httptest.NewRecorder()
	a.RemoveProjectRepo(w, req)
	if w.Code != http.StatusNoContent || len(*events) != 1 || len((*events)[0].Project.Repos) != 1 {
		t.Errorf("remove: %d %s, events %+v", w.Code, w.Body, *events)
	}

	a.Sandboxes = sb
	ctx, cancel = context.WithCancel(t.Context())
	a.Store = cancelOnAdd{SQL: s, cancel: cancel}
	req = httptest.NewRequestWithContext(ctx, "POST", "/", strings.NewReader(`{"fullName":"d/new"}`))
	req.Header.Set("Content-Type", "application/json")
	req.SetPathValue("projectId", "p1")
	w = httptest.NewRecorder()
	a.AddProjectRepo(w, req)
	if w.Code != http.StatusOK || len(*events) != 2 || len((*events)[1].Project.Repos) != 2 ||
		strings.Join(sb.setups, ",") != "p1" {
		t.Errorf("add: %d %s, events %+v, setups %v", w.Code, w.Body, *events, sb.setups)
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

// A rename whose client disconnected right after the write still publishes its event, with the new name and kind.
func TestAPI_UpdateProject_eventAfterDisconnect(t *testing.T) {
	s := open(t)
	if err := s.Create(t.Context(), Project{ID: "p1", Name: "demo", Kind: "scratch"}, nil); err != nil {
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
	if w.Code != http.StatusOK || len(events) != 1 || events[0].Project == nil || events[0].Project.Name != "kept" ||
		events[0].Project.Kind != apitypes.ProjectKindStandard {
		t.Errorf("update: %d %s, events %+v", w.Code, w.Body, events)
	}
	if got, err := s.Get(t.Context(), "p1"); err != nil || got.Name != "kept" || got.Kind != "standard" {
		t.Errorf("stored %+v, %v", got, err)
	}
}

// A worktree made after the count (a session started meanwhile) fails the repository's foreign key: repo_in_use, and
// the archived sessions and the record roll back with it.
func TestSQL_RemoveRepo_sessionMadeMeanwhile(t *testing.T) {
	_, s, _, _ := removeRepoAPI(t)
	addSession(t, s, "s1", "p1", "r2", true)
	// The trigger stands in for a session made between the count and the repository's delete.
	if _, err := s.DB.ExecContext(t.Context(), `CREATE TRIGGER late BEFORE DELETE ON project_repos BEGIN
		INSERT INTO sessions (id, project_id, name, provider, model, mode, branch) VALUES ('s9', 'p1', 's9', 'claude', 'm', 'auto', 'b');
		INSERT INTO session_worktrees (id, session_id, repo_id, branch, path, base_ref) VALUES ('s9-wt', 's9', OLD.id, 'b', '/w', 'origin/main');
		END`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RemoveRepo(t.Context(), "p1", "r2"); !errors.Is(err, ErrRepoInUse) {
		t.Fatalf("RemoveRepo: %v", err)
	}
	if n := countRows(t, s, `SELECT count(*) FROM sessions`); n != 1 {
		t.Errorf("%d sessions", n)
	}
	if n := countRows(t, s, `SELECT count(*) FROM repo_cleanups`); n != 0 {
		t.Errorf("%d cleanups", n)
	}
}
