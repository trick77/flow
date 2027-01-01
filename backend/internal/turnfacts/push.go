package turnfacts

import (
	"context"
	"os"
	"strings"
)

// PushState is what the merge guard reads from a worktree: HEAD, the commit the branch's remote-tracking ref
// (refs/remotes/origin/<branch>) points at, empty when the branch was never pushed or HEAD is detached, whether a
// pre-push hook is installed, and the commits on HEAD the base does not have (1 when the base does not resolve: the
// guard then counts the worktree as one with work). An unpushed HEAD whose changes the base already holds counts 0:
// GitHub's rebase merge writes new SHAs, and the fetch after it drops the branch's remote-tracking ref, so a merged
// branch would read as unpushed work and the guard would refuse every later merge of the session. Gated is true when
// ship.yaml is in HEAD's tree (the repository has a gate): read from HEAD, not the working tree, so an uncommitted
// deletion does not flip it. Ran is true when a passing, clean gate run on HEAD is on record (GateRan), read only when
// Gated. Branch is the one checked out, empty when HEAD is detached.
type PushState struct {
	Head   string
	Branch string
	Pushed string
	Hook   bool
	Gated  bool
	Ran    bool
	Ahead  int
}

// Push reads the PushState of the worktree at dir. A push only moves the remote-tracking ref once the remote took
// it, and the repo's pre-push hook (the gate) runs before, whatever the agent's tool row showed. But the hook may be
// younger than the push: in a repository with ship's gate only Ran says it passed on HEAD. The hook is looked up where
// git runs it (git rev-parse --git-path hooks/pre-push follows core.hooksPath), and only an executable file counts: a
// configured path proves nothing.
func Push(ctx context.Context, dir, base string) (PushState, error) {
	s, err := heads(ctx, dir)
	if err != nil {
		return PushState{}, err
	}
	out := PushState{Head: s.Head, Branch: s.Branch, Ahead: 1}
	if s.Branch != "" && !strings.HasPrefix(s.Branch, "-") {
		if out.Pushed, err = answer(ctx, gitCall{dir: dir, limit: 1 << 10,
			args: []string{"rev-parse", "--verify", "-q", "refs/remotes/origin/" + s.Branch + "^{commit}"}}); err != nil {
			return PushState{}, err
		}
	}
	if s.Head != "" {
		// Not answer: ls-tree exits 0 without the file, so a failure is git's own and must not read as "no gate".
		gate, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"ls-tree", "--full-tree", "HEAD", "--", "ship.yaml"}})
		if err != nil {
			return PushState{}, err
		}
		out.Gated = len(gate) > 0
	}
	if out.Gated {
		if out.Ran, err = GateRan(ctx, dir, s.Head); err != nil {
			return PushState{}, err
		}
	}
	if s.Head == "" {
		out.Ahead = 0
	} else if base != "" && !strings.HasPrefix(base, "-") {
		b, err := answer(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "--verify", "-q", base + "^{commit}"}})
		if err != nil {
			return PushState{}, err
		}
		if b != "" {
			if out.Ahead, err = revCount(ctx, dir, b+"..HEAD", "--"); err != nil {
				return PushState{}, err
			}
			// Only an unpushed HEAD is judged by its commits; a pushed one passes the gate anyway.
			if out.Ahead > 0 && out.Pushed != out.Head {
				if out.Ahead, err = taken(ctx, dir, b, out.Ahead); err != nil {
					return PushState{}, err
				}
			}
		}
	}
	hook, err := gitPath(ctx, dir, "--git-path", "hooks/pre-push")
	if err != nil {
		return PushState{}, err
	}
	if fi, err := os.Stat(hook); err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0 {
		out.Hook = true
	}
	return out, nil
}

// taken is ahead, or 0 when base already holds HEAD's changes: merging HEAD into base gives base's own tree. Judged
// by content, not patch-ids: a rebase onto a master that changed lines near the branch's hunks gives new patch-ids.
// A merge with conflicts, or a git without merge-tree --write-tree, keeps ahead: the guard then asks for the gate.
func taken(ctx context.Context, dir, base string, ahead int) (int, error) {
	merged, err := answer(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"merge-tree", "--write-tree", base, "HEAD"}})
	if err != nil {
		return 0, err
	}
	tree, err := answer(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"rev-parse", "--verify", "-q", base + "^{tree}"}})
	if err != nil {
		return 0, err
	}
	if merged != "" && merged == tree {
		return 0, nil
	}
	return ahead, nil
}
