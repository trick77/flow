package sessions

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/sandboxwait"
)

// retitle asks Titles for a better title than the derived one, in the background: creation never waits for it or
// fails with it. The answer passes the owner's title rule (ownerTitle) and replaces the title
// only while it is still the derived one; open browsers learn it as they learn a rename (session.updated). No answer,
// an unusable one or an archive meanwhile ends the pending state alone: the derived title stands, and browsers learn
// that the same way. The name and worktree directories stay those of the derived title: they are made at creation
// and in use by then; the branch takes the new title where flowd can rename it (renameBranch).
func (s *Service) retitle(id, projectID, text string) {
	if s.Titles == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flushing {
		return // shutting down: the next Start ends the pending state
	}
	ctx := s.base
	if ctx == nil {
		ctx = context.Background()
	}
	s.titling.Go(func() {
		title, ok := s.Titles.Title(ctx, id, projectID, text)
		// The base context ends at shutdown, before the database closes: nothing is stored after it (the next Start
		// ends the pending state).
		if ctx.Err() != nil {
			return
		}
		if ok {
			title, ok = ownerTitle(title)
		}
		if !ok {
			s.endTitlePending(ctx, id)
			return
		}
		applied, err := s.Store.HelperTitle(ctx, id, title)
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("storing the helper title", "session", id, logging.Err(err))
			}
			s.endTitlePending(ctx, id)
			return
		}
		if !applied {
			s.endTitlePending(ctx, id) // archived meanwhile; an owner's title ended it already
			return
		}
		s.Publish(ctx, id)
		s.renameWhenIdle(ctx, id, title)
	})
}

// renameWhenIdle runs renameBranch at once while neither a turn nor a background task runs, else at their end
// (renameAfterTurn): a commit racing git branch -m can bring the old ref back, and an agent told its branch at the
// turn's start may push the old name. A push in the background outlives its turn by the minutes its gate takes, and
// flowd sees no trace of it on origin until it is through: the pull request then had the old name, the worktree the
// new one. Both are the row's, as the follower mirrored it. The wait lives in memory only: a restart loses it,
// the branch then keeps its name.
func (s *Service) renameWhenIdle(ctx context.Context, id, title string) {
	if s.branchInUse(ctx, id) {
		defer s.forgetIfGone(ctx, id) // archived meanwhile, its turn's end never mirrored
		s.mu.Lock()
		s.stateOf(id).rename = &title
		s.mu.Unlock()
		// They may have ended between the look and the note, the mirrored end finding nothing to do.
		if s.branchInUse(ctx, id) {
			return
		}
		s.mu.Lock()
		waits := s.takeRename(id)
		s.mu.Unlock()
		if waits == nil {
			return // the follower took it
		}
	}
	s.renameBranch(ctx, id, title)
}

// takeRename takes the title whose branch rename waits, nil when none does. Callers hold mu.
func (s *Service) takeRename(id string) *string {
	title := s.peekState(id).rename
	if title != nil {
		s.stateOf(id).rename = nil
	}
	return title
}

// renameAfterTurn starts the branch rename that waited for the session's turn (renameWhenIdle), once the follower
// mirrored its end, or that of the last background task, and no turn followed for renameQuiet (armRename); a turn or
// task the row shows then makes it wait again.
func (s *Service) renameAfterTurn(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	title := s.takeRename(id)
	if title == nil {
		return
	}
	if s.flushing || s.base == nil {
		return // shutting down: the branch keeps its name
	}
	ctx := s.base
	s.titling.Go(func() { s.renameWhenIdle(ctx, id, *title) })
}

// renameTimeout bounds renameBranch's flowd call: a few git commands per worktree. setBranchesTries bounds its
// store write.
const (
	renameTimeout    = 30 * time.Second
	setBranchesTries = 3
)

// renameBranch moves the session's branch from flow/<name> to the helper title's slug (flowd's RenameBranch), only
// while the sandbox runs: a title is no reason to start it, and the branch then keeps its name. flowd renames only a
// branch never pushed, in each worktree on it; the rows take the branches flowd answers, the session's when every
// worktree is on the same one (else it keeps the old). Any failure keeps the old branch; the title stands either way.
func (s *Service) renameBranch(ctx context.Context, id, title string) {
	se, err := s.Store.Get(ctx, id)
	if err != nil || se.ArchivedAt != nil || se.WorksIn != nil || se.Branch != "flow/"+se.Name {
		return // gone, without a branch of its own, or renamed before: the branch was made for the name only
	}
	slug := layout.Slug(title, 40, "")
	if slug == "" {
		return // nothing Latin in the title: flow/<name> says more than a fallback
	}
	to, err := s.freeBranch(ctx, se, slug)
	if err != nil {
		s.Log.Warn("renaming the session branch: reading the project's branches", "session", id, logging.Err(err))
		return
	}
	if to == se.Branch {
		return // the name's suffix is the slug's next free one already
	}
	api, err := s.Sandboxes.Warm(ctx)
	if sandboxwait.NotRunning(err) {
		return
	}
	if err != nil {
		s.Log.Warn("renaming the session branch: sandbox", "session", id, logging.Err(err))
		return
	}
	cctx, cancel := context.WithTimeout(ctx, renameTimeout)
	res, err := api.RenameBranch(cctx, id, flowdproto.BranchRename{From: se.Branch, To: to})
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("renaming the session branch", "session", id, "to", to, logging.Err(err))
		}
		return
	}
	byPath := map[string]string{}
	branch := ""
	for i, w := range res.Worktrees {
		byPath[w.Path] = w.Branch
		switch {
		case i == 0:
			branch = w.Branch
		case branch != w.Branch:
			branch = "" // the worktrees differ (one was pushed): the session's stays
		}
	}
	if branch == se.Branch {
		branch = ""
	}
	wts, err := s.Store.Worktrees(ctx, id)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("reading the worktrees of a renamed session branch", "session", id, logging.Err(err))
		}
		return
	}
	changed := branch != ""
	for _, w := range wts {
		if b, ok := byPath[w.Path]; ok && b != w.Branch {
			changed = true
		}
	}
	if !changed {
		return // flowd kept every branch (pushed, or the agent's own): nothing to store or tell
	}
	// flowd renamed already: rows that keep the old branch would show it, and give it to the next start's spec. A
	// few tries over a passing store error (locked).
	var applied bool
	for try := 1; ; try++ {
		applied, err = s.Store.SetBranches(ctx, id, branch, byPath)
		if err == nil || ctx.Err() != nil || try == setBranchesTries {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Duration(try) * 100 * time.Millisecond):
		}
	}
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Error("storing the renamed session branch: the rows keep the old one", "session", id, "to", to,
				logging.Err(err))
		}
		return
	}
	if applied {
		s.publishBranch(ctx, id)
	}
}

// publishBranch is Publish after the session's branch changed: the sessions working in its worktrees show it too,
// those it started, a build forked from it and the sessions working in that fork's worktrees.
func (s *Service) publishBranch(ctx context.Context, id string) {
	s.Publish(ctx, id)
	se, err := s.Store.Get(ctx, id)
	if err != nil {
		return
	}
	list, err := s.Store.List(ctx, ListFilter{ProjectID: se.ProjectID})
	if err != nil {
		return
	}
	forks := map[string]bool{}
	for _, c := range list {
		if forkOf(c) == id {
			forks[c.ID] = true
		}
	}
	for _, c := range list {
		if c.WorksIn != nil && (*c.WorksIn == id || forks[*c.WorksIn]) {
			s.Publish(ctx, c.ID)
		}
	}
}

// freeBranch is the first of flow/<slug>, flow/<slug>-2, … no other session of the project or its worktrees is on
// (Store.Branches, as uniqueName): a branch archived sessions left is gone from the checkouts, but the next session
// of that name would meet the renamed one. flowd still moves on past a name its checkouts or origin hold. The
// session's own branch is free for it.
func (s *Service) freeBranch(ctx context.Context, se Session, slug string) (string, error) {
	branches, err := s.Store.Branches(ctx, se.ProjectID)
	if err != nil {
		return "", err
	}
	own := map[string]bool{se.Branch: true}
	if wts, err := s.Store.Worktrees(ctx, se.ID); err == nil {
		for _, w := range wts {
			own[w.Branch] = true
		}
	}
	taken := map[string]bool{}
	for _, b := range branches {
		if !own[b] {
			taken[b] = true
		}
	}
	to := "flow/" + slug
	for n := 2; taken[to]; n++ {
		to = fmt.Sprintf("flow/%s-%d", slug, n)
	}
	return to, nil
}

// endTitlePending ends a session's pending title, its derived one stands; open browsers learn it.
func (s *Service) endTitlePending(ctx context.Context, id string) {
	ended, err := s.Store.EndTitlePending(ctx, id)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("ending the pending title", "session", id, logging.Err(err))
		}
		return
	}
	if ended {
		s.Publish(ctx, id)
	}
}

// FlushTitles waits up to d for the background title calls, at shutdown after the base context ended and before
// the database closes: a call ends with that context and stores nothing after it. Creations from now on ask for no
// title, so no call is counted after the wait began. false when d ran out first.
func (s *Service) FlushTitles(d time.Duration) bool {
	s.mu.Lock()
	s.flushing = true
	s.mu.Unlock()
	ch := make(chan struct{})
	go func() { s.titling.Wait(); close(ch) }()
	select {
	case <-ch:
		return true
	case <-time.After(d):
		return false
	}
}

// uniqueName is the first free name of base, base-2, base-3, …, with a suffix above after, and its suffix (1 for base
// itself). A name whose branch flow/<name> another session's branch took by a rename (renameBranch) is taken too:
// flowd would meet that branch in use, or with commits of its own, and refuse the new worktree. Only the branches
// Flow recorded count: asking flowd for the checkouts' branches would need a running sandbox at every create, and a
// rename between this look and the worktree's creation fails the create, which takes the session back out (undo).
func (s *Service) uniqueName(ctx context.Context, projectID, base string, after int) (string, int, error) {
	taken := map[string]bool{}
	for _, archived := range []bool{false, true} {
		list, err := s.Store.List(ctx, ListFilter{ProjectID: projectID, Archived: archived})
		if err != nil {
			return "", 0, err
		}
		for _, se := range list {
			taken[se.Name] = true
		}
	}
	branches, err := s.Store.Branches(ctx, projectID)
	if err != nil {
		return "", 0, err
	}
	for _, b := range branches {
		if name, ok := strings.CutPrefix(b, "flow/"); ok {
			taken[name] = true
		}
	}
	name, suffix := base, 1
	if after > 0 {
		suffix = after + 1
		name = fmt.Sprintf("%s-%d", base, suffix)
	}
	for taken[name] {
		suffix++
		name = fmt.Sprintf("%s-%d", base, suffix)
	}
	return name, suffix, nil
}

// renameQuiet is how long a session goes without a new turn after one ended before the branch rename that waited for
// it runs: the host starts a queued message right after a turn's end (as doneQuiet), and the follower must have
// mirrored that turn.started first.
const renameQuiet = doneQuiet

// armRename starts renameQuiet for a session whose branch rename waits (renameWhenIdle), after its turn.ended was
// mirrored; a turn.started mirrored before it fires stops it (stopRename), the next turn.ended arms it again.
func (s *Service) armRename(id string, ns *noteState) {
	s.mu.Lock()
	waits := s.peekState(id).rename != nil
	s.mu.Unlock()
	if !waits {
		return
	}
	ns.mu.Lock()
	defer ns.mu.Unlock()
	if ns.renameTimer != nil {
		ns.renameTimer.Stop()
	}
	var t *time.Timer
	t = time.AfterFunc(renameQuiet, func() {
		ns.mu.Lock()
		current := ns.renameTimer == t
		if current {
			ns.renameTimer = nil
		}
		ns.mu.Unlock()
		if current {
			s.renameAfterTurn(id)
		}
	})
	ns.renameTimer = t
}
