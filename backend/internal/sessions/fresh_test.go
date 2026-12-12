package sessions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync"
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

func (s *Service) worktreesUnsureLen() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.worktreesUnsure)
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
