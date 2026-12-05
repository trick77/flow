package review

import (
	"errors"
	"net/http"
	"slices"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/sessions"
)

// API implements httpapi.Review: the per-repository diff (pull requests answer not_implemented).
type API struct {
	httpapi.NotImplemented
	Sessions *sessions.Service
}

// GetSessionDiff implements httpapi.Review: computed by flowd in the worktree (bounded there), so a sandbox that does
// not run answers sandbox_unavailable; it is never started for a diff.
func (a *API) GetSessionDiff(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	wts, err := a.Sessions.Store.Worktrees(ctx, se.ID)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	repoID := r.PathValue("repoId")
	if !slices.ContainsFunc(wts, func(wt sessions.Worktree) bool { return wt.RepoID == repoID }) {
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeNotFound, "no worktree of this repository"))
		return
	}
	repo, err := a.Sessions.Projects.Repo(ctx, repoID)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	api, err := a.Sessions.Sandboxes.Warm(ctx)
	if err != nil {
		// Whatever keeps the sandbox from answering (its own failure codes too) is sandbox_unavailable: the diff
		// offers the start only for that.
		httpapi.WriteError(w, apitypes.Fail(apitypes.ErrorCodeSandboxUnavailable, err.Error()))
		return
	}
	d, err := api.Diff(ctx, se.ID, repo.FullName)
	if errors.Is(err, flowdproto.ErrNotFound) {
		err = apitypes.Fail(apitypes.ErrorCodeNotFound, err.Error())
	}
	if err != nil {
		httpapi.WriteError(w, apitypes.OrSandboxUnavailable(err))
		return
	}
	if d.Files == nil { // a sandbox on an older flowd answers null for a clean worktree; the contract has an array
		d.Files = []apitypes.DiffFile{}
	}
	httpapi.WriteJSON(w, http.StatusOK, d)
}
