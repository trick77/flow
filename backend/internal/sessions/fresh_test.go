package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
)

// recordResumes sets a ProjectReady that answers nil and records each call's resume flag.
func recordResumes(svc *Service) func() []bool {
	var mu sync.Mutex
	var resumes []bool
	svc.ProjectReady = func(_ context.Context, _ flowdproto.API, _ string, resume bool) error {
		mu.Lock()
		defer mu.Unlock()
		resumes = append(resumes, resume)
		return nil
	}
	return func() []bool {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(resumes)
	}
}

func (s *Service) isWorktreesUnsure(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.worktreesUnsure[id]
}

func (s *Service) worktreesUnsureLen() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.worktreesUnsure)
}

// A panicking BeforeHost is logged and the host starts without it: one request, never the server.
func TestBeforeHost_panicIsContained(t *testing.T) {
	r := newRig(t)
	buf := &lockedBuffer{}
	r.svc.Log = slog.New(slog.NewTextHandler(buf, nil))
	r.svc.BeforeHost = func(context.Context, flowdproto.API, string) { panic("config sync exploded") }
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	out := buf.String()
	if !strings.Contains(out, `msg="before host panicked: host starts without it"`) ||
		!strings.Contains(out, "session="+s.Summary.ID) || !strings.Contains(out, "config sync exploded") ||
		!strings.Contains(out, `msg="host started"`) {
		t.Errorf("log:\n%s", out)
	}
}

// deleteFails is a session store whose Delete fails.
type deleteFails struct{ Store }

func (deleteFails) Delete(context.Context, string) error { return errors.New("database locked") }

// A failed create's undo whose row delete fails leaves a row with its recorded bases while the remove took the
// worktrees: its next start is no resume. An undo whose delete worked keeps nothing in memory.
func TestCreateUndo_noResumeWhenTheRowStays(t *testing.T) {
	r := newRig(t)
	resumes := recordResumes(r.svc)
	ctx := t.Context()
	r.svc.Sandboxes = &fakeSandboxesAPI{api: &failingCommand{Fake: r.sb.api}}
	body := `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","message":{"clientId":"c%s","text":"hi"}}`
	if w := create(t, r, strings.Replace(body, "%s", "1", 1)); w.Code == http.StatusCreated {
		t.Fatalf("create with a failing message: %d %s", w.Code, w.Body)
	}
	if n := r.svc.worktreesUnsureLen(); n != 0 {
		t.Fatalf("an undo whose delete worked kept %d entries", n)
	}

	store := r.svc.Store
	r.svc.Store = deleteFails{store}
	if w := create(t, r, strings.Replace(body, "%s", "2", 1)); w.Code == http.StatusCreated {
		t.Fatalf("create with a failing message: %d %s", w.Code, w.Body)
	}
	r.svc.Store = store
	list, err := store.List(ctx, ListFilter{ProjectID: "p1"})
	if err != nil || len(list) != 1 {
		t.Fatalf("sessions left %d, %v; want the one whose delete failed", len(list), err)
	}
	id := list[0].ID
	wts, err := store.Worktrees(ctx, id)
	if err != nil || len(wts) == 0 || wts[0].BaseSHA == "" {
		t.Fatalf("the surviving row has no recorded base: %+v, %v", wts, err)
	}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: r.sb.api}
	if _, err := r.svc.Host(ctx, id); err != nil {
		t.Fatal(err)
	}
	if got := resumes(); !slices.Equal(got, []bool{false, false, false}) {
		t.Errorf("resume flags %v, want [false false false]", got)
	}
	if r.svc.isWorktreesUnsure(id) {
		t.Error("a start that worked kept the session marked")
	}
}

// closeLostTurn's EnsureSession made sure the worktrees exist, as a start does: the mark goes.
func TestCloseLostTurns_clearsWorktreesUnsure(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"cut"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{Status: "working", TurnStarted: true}); err != nil {
		t.Fatal(err)
	}
	se, _ := r.svc.Store.Get(ctx, id)
	r.svc.turnCutOff(ctx, se)
	_ = r.sb.api.StopSession(ctx, id, false)
	r.svc.setWorktreesUnsure(id, true)
	r.svc.CloseLostTurns(ctx, r.sb.api)
	if r.svc.isWorktreesUnsure(id) {
		t.Error("closeLostTurn kept the session marked")
	}
}

// A session without worktrees starts, first and later, without ProjectReady: its project's failed setup does not
// refuse it.
func TestProjectReady_notWithoutWorktrees(t *testing.T) {
	r := newRig(t)
	var calls atomic.Int32
	r.svc.ProjectReady = func(context.Context, flowdproto.API, string, bool) error {
		calls.Add(1)
		return apitypes.Fail(apitypes.ErrorCodeProjectSetupFailed, "setup.sh exited 1")
	}
	ctx := t.Context()
	w := create(t, r, `{"projectId":"p1","repoIds":[],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	if err := r.sb.api.StopSession(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Host(ctx, id); err != nil {
		t.Fatal(err)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("ProjectReady called %d times", n)
	}
	// The project does refuse a session with one of its repositories.
	w = create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code == http.StatusCreated || !strings.Contains(w.Body.String(), string(apitypes.ErrorCodeProjectSetupFailed)) {
		t.Fatalf("create with a repository: %d %s", w.Code, w.Body)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("ProjectReady called %d times for a session with a repository, want 1", n)
	}
}

// Worktrees that cannot be read count as some: ProjectReady is asked, for a first start.
func TestProjectReady_unreadableWorktrees(t *testing.T) {
	r := newRig(t)
	resumes := recordResumes(r.svc)
	r.svc.Store = worktreesFail{r.svc.Store}
	if _, _, err := r.svc.beforeHost(t.Context(), r.sb.api, Session{ID: "s1", ProjectID: "p1"}); err != nil {
		t.Fatal(err)
	}
	if got := resumes(); !slices.Equal(got, []bool{false}) {
		t.Errorf("resume flags %v, want [false]", got)
	}
}

// worktreesFail is a session store whose Worktrees fails.
type worktreesFail struct{ Store }

func (worktreesFail) Worktrees(context.Context, string) ([]Worktree, error) {
	return nil, errors.New("database locked")
}

// A session with worktrees resumes only once each has its base, and not while they may be gone or cannot be read.
func TestResumes_worktrees(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	w := create(t, r, `{"projectId":"p1","repoIds":["r1","r2"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	id := s.Summary.ID
	se := row(t, r, id)
	db := r.svc.Store.(SQL).DB
	for _, tc := range []struct {
		name, r1, r2 string
		want         bool
	}{
		{"no base", "", "", false},
		{"one base", "abc", "", false},
		{"both bases", "abc", "def", true},
	} {
		for repo, sha := range map[string]string{"r1": tc.r1, "r2": tc.r2} {
			if _, err := db.ExecContext(ctx, `UPDATE session_worktrees SET base_sha = ? WHERE session_id = ? AND repo_id = ?`,
				sha, id, repo); err != nil {
				t.Fatal(err)
			}
		}
		if got := r.svc.resumes(ctx, se); got != tc.want {
			t.Errorf("%s: resumes %v, want %v", tc.name, got, tc.want)
		}
	}
	r.svc.setWorktreesUnsure(id, true)
	if r.svc.resumes(ctx, se) {
		t.Error("resumes with worktrees that may be gone")
	}
	r.svc.setWorktreesUnsure(id, false)
	r.svc.Store = worktreesFail{r.svc.Store}
	if r.svc.resumes(ctx, se) {
		t.Error("resumes though the worktrees cannot be read")
	}
}

// An archive frees the session's entry: a project's delete removes only archived sessions' rows, so none of its
// sessions keeps one.
func TestArchive_freesWorktreesUnsure(t *testing.T) {
	r := newRig(t)
	w := create(t, r, `{"projectId":"p1","repoIds":["r1"],"provider":"claude","model":"m","mode":"auto","title":"t"}`)
	var s apitypes.Session
	_ = json.Unmarshal(w.Body.Bytes(), &s)
	r.svc.setWorktreesUnsure(s.Summary.ID, true)
	if err := r.svc.Archive(t.Context(), s.Summary.ID); err != nil {
		t.Fatal(err)
	}
	if n := r.svc.worktreesUnsureLen(); n != 0 {
		t.Errorf("%d entries after the archive", n)
	}
}
