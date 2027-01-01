package supervisor

import (
	"context"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// renameTries bounds the names RenameBranch tries: To, then To-2 up to To-<renameTries>.
const renameTries = 9

// RenameBranch implements flowdproto.API. A session is made on flow/<name> before its helper title is known; the
// branch then takes the title's slug, the name and every directory stay (the host, the claim and the agent's cwd use
// them). Only a branch nobody outside the sandbox knows yet is renamed: one with an upstream or a branch of its name
// on origin was pushed, and a pull request or the owner may use that name. The worktree's spec entry records the
// branch flowd made (RenamedFrom), so an archive still deletes the renamed one as the session's own (ownBranch).
// Under the unit's lock, as EnsureSession and StopSession: both read and write the spec. A running host is told
// the new branch (worktree.added), so its turn facts and a later start's note name it.
func (s *Supervisor) RenameBranch(ctx context.Context, id string, r flowdproto.BranchRename) (flowdproto.BranchRenamed,
	error) {
	out := flowdproto.BranchRenamed{Worktrees: []flowdproto.WorktreeBranch{}}
	if !layout.ValidName(id) || !sessionBranch(r.From) || !sessionBranch(r.To) ||
		!layout.ValidName(strings.TrimPrefix(r.To, "flow/")) {
		return out, invalid("session id %q, branch %q or %q", id, r.From, r.To)
	}
	unit := layout.HostUnit(id)
	defer s.lock(unit)()
	sp, err := s.readSpec(id)
	if err != nil {
		return out, err
	}
	sessionDir, ok := specSessionDir(sp)
	if !ok {
		return out, invalid("session %s: spec names a directory flowd did not make", id)
	}
	// Worktrees in a directory another session claims are not this session's to rename.
	owner, err := s.claimOwner(sp.Session.ProjectDir, sp.Session.Name)
	if err != nil || owner != id {
		return out, invalid("session %s: session directory not claimed by it", id)
	}
	running := false
	if st, err := s.o.Units.State(ctx, unit); err == nil {
		running = st.Running()
	}
	for i, w := range sp.Worktrees {
		dir, ok := repoDir(w.Repo)
		if ok && w.Branch == r.From && path.Dir(path.Clean(w.Path)) == sessionDir && sessionBranch(w.Branch) &&
			ownBranch(w, sp.Session.Name) {
			checkout := s.p(layout.Checkout(sp.Session.ProjectDir, dir))
			unlock := s.lock(checkout)
			to, err := s.renameWorktreeBranch(ctx, checkout, w.Path, r.From, r.To)
			unlock()
			switch {
			case err != nil:
				s.o.Log.Warn("session branch not renamed", "session", id, "repo", w.Repo, "branch", r.From, logging.Err(err))
			case to != "":
				if w.RenamedFrom == "" {
					w.RenamedFrom = w.Branch
				}
				w.Branch = to
				sp.Worktrees[i] = w
				// Written after every rename: a later step that fails must not lose which branch is the session's.
				if err := s.writeSpec(sp); err != nil {
					return out, err
				}
				s.o.Log.Info("session branch renamed", "session", id, "repo", w.Repo, "from", r.From, "to", to)
				if running {
					if err := s.announceWorktree(ctx, id, w); err != nil {
						// The next start announces it (EnsureSession compares the logged branch).
						s.o.Log.Warn("renamed branch not logged", "session", id, "repo", w.Repo, logging.Err(err))
					}
				}
			}
		}
		out.Worktrees = append(out.Worktrees, flowdproto.WorktreeBranch{Repo: w.Repo, Path: w.Path, Branch: w.Branch})
	}
	return out, nil
}

// renameWorktreeBranch renames from to to, or the first free (no local branch, none on origin) of to-2 …
// to-<renameTries>, when the worktree at rel (a layout path) is
// on from and from was never pushed; callers hold the checkout's lock. The new name, "" when the branch stays. A
// candidate equal to from is the branch already right (a name of x-2 whose title slugs to x, x taken): never
// counted as taken, which would move it on to x-3.
func (s *Supervisor) renameWorktreeBranch(ctx context.Context, checkout, rel, from, to string) (string, error) {
	list, err := s.git(ctx, checkout, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	if !worktreeOn(list, rootPaths(s.o.Root), rel, from) {
		// The agent switched branches: that one is not flowd's to rename. Or flowd renamed it and ended before the
		// spec had it.
		return s.renamedBefore(ctx, checkout, list, rel, from, to), nil
	}
	if _, err := s.git(ctx, checkout, "rev-parse", "--verify", "--quiet", "--end-of-options", from+"@{upstream}"); err == nil {
		return "", nil
	}
	if _, err := s.git(ctx, checkout, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+from); err == nil {
		return "", nil
	}
	for _, name := range renameNames(to) {
		if name == from {
			return "", nil
		}
		// Taken locally, or on origin as fetched: a push of the renamed branch would land on another's branch.
		if _, err := s.git(ctx, checkout, "rev-parse", "--verify", "--quiet", "refs/heads/"+name); err == nil {
			continue
		}
		if _, err := s.git(ctx, checkout, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+name); err == nil {
			continue
		}
		// -m, not -M: a branch made between the look and the rename is refused, never overwritten. It moves the
		// worktree's HEAD along.
		if _, err := s.git(ctx, checkout, "branch", "-m", from, name); err != nil {
			return "", err
		}
		return name, nil
	}
	return "", nil
}

// renameNames are the names a rename to to tries, in order.
func renameNames(to string) []string {
	names := []string{to}
	for n := 2; n <= renameTries; n++ {
		names = append(names, fmt.Sprintf("%s-%d", to, n))
	}
	return names
}

// renamedBefore is the branch of the worktree at rel when an earlier rename from from to to made it and never reached
// the spec: one of that rename's names, from gone, and the branch's reflog naming the rename; "" otherwise. list is
// git worktree list --porcelain.
func (s *Supervisor) renamedBefore(ctx context.Context, checkout, list, rel, from, to string) string {
	for _, name := range renameNames(to) {
		if !worktreeOn(list, rootPaths(s.o.Root), rel, name) {
			continue
		}
		if _, err := s.git(ctx, checkout, "rev-parse", "--verify", "--quiet", "refs/heads/"+from); err == nil {
			return ""
		}
		out, err := s.git(ctx, checkout, "log", "-g", "--format=%gs", "refs/heads/"+name, "--")
		if err == nil && slices.Contains(strings.Split(out, "\n"),
			"Branch: renamed refs/heads/"+from+" to refs/heads/"+name) {
			return name
		}
		return ""
	}
	return ""
}

// rootPaths is root, followed by root with its links resolved when that differs: git may report a worktree's path
// resolved. Only the root is resolved, never a directory below it: those are the agent's to write, and a link
// planted there must not make another worktree match.
func rootPaths(root string) []string {
	roots := []string{root}
	if resolved, err := filepath.EvalSymlinks(root); err == nil && resolved != root {
		roots = append(roots, resolved)
	}
	return roots
}

// worktreeOn reports whether git worktree list --porcelain shows the worktree at rel (a layout path below one of
// roots) on branch.
func worktreeOn(list string, roots []string, rel, branch string) bool {
	rel = path.Clean(rel)
	for _, block := range strings.Split(list, "\n\n") {
		var at, on string
		for _, line := range strings.Split(block, "\n") {
			if v, ok := strings.CutPrefix(line, "worktree "); ok {
				at = v
			} else if v, ok := strings.CutPrefix(line, "branch "); ok {
				on = v
			}
		}
		if got, ok := layoutPathBelow(filepath.Clean(at), roots, rel); at != "" && ok && got == rel {
			return on == "refs/heads/"+branch
		}
	}
	return false
}

// announceCommandID is the id of the worktree.add that announces st: the repo's alone for the branch the worktree
// was made on, with the branch for a renamed one, so the host takes the rename as a new command and not as the
// first announce's duplicate.
func announceCommandID(id string, st flowdproto.WorktreeState) string {
	cmd := "wt-" + id + "-" + strings.ReplaceAll(st.Repo, "/", "-")
	if st.RenamedFrom != "" {
		cmd += "-" + strings.ReplaceAll(st.Branch, "/", "-")
	}
	return cmd
}
