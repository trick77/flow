package flowdfake

import (
	"context"
	"fmt"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
)

// RenameBranch implements flowdproto.API: every worktree on r.From moves to r.To (a running host logs worktree.added
// with it); RenameErr, when set, fails it instead, and KeepBranches leaves the named repositories (owner/name) on
// their branch, as flowd does for one with an upstream. Each call is recorded (Renames).
func (f *Fake) RenameBranch(_ context.Context, sessionID string, r flowdproto.BranchRename) (flowdproto.BranchRenamed,
	error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renames = append(f.renames, r)
	if f.RenameErr != nil {
		return flowdproto.BranchRenamed{}, f.RenameErr
	}
	h, ok := f.sessions[sessionID]
	if !ok {
		return flowdproto.BranchRenamed{}, fmt.Errorf("%w: session %s", flowdproto.ErrNotFound, sessionID)
	}
	out := flowdproto.BranchRenamed{Worktrees: []flowdproto.WorktreeBranch{}}
	for i, w := range h.state.Worktrees {
		if w.Branch == r.From && !f.KeepBranches[w.Repo] {
			if w.RenamedFrom == "" {
				w.RenamedFrom = w.Branch
			}
			w.Branch = r.To
			h.state.Worktrees[i] = w
			if h.state.Unit == flowdproto.UnitActive {
				f.append(h, event.KindWorktreeAdded, "", event.WorktreeAdded{Repo: w.Repo, Branch: w.Branch,
					Path: w.Path, BaseRef: w.BaseRef, BaseSHA: w.BaseSHA})
			}
		}
		out.Worktrees = append(out.Worktrees, flowdproto.WorktreeBranch{Repo: w.Repo, Path: w.Path, Branch: w.Branch})
	}
	f.notify()
	return out, nil
}

// CopySpecFiles implements flowdproto.API: it copies nothing, records the call (SpecFileCopies) and answers
// SpecFilesErr.
func (f *Fake) CopySpecFiles(_ context.Context, sessionID string, c flowdproto.SpecFilesCopy) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specFiles = append(f.specFiles, sessionID+" "+c.Spec)
	return f.SpecFilesErr
}

// SpecFileCopies lists every CopySpecFiles call as "<session> <spec>", in order.
func (f *Fake) SpecFileCopies() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.specFiles...)
}

// Renames lists every RenameBranch call's request, in order.
func (f *Fake) Renames() []flowdproto.BranchRename {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]flowdproto.BranchRename(nil), f.renames...)
}
