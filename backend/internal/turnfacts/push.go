package turnfacts

import (
	"context"
	"os"
	"strings"
)

// PushState is what the merge guard reads from a worktree: HEAD, the commit the branch's remote-tracking ref
// (refs/remotes/origin/<branch>) points at, empty when the branch was never pushed or HEAD is detached, and whether a
// pre-push hook is installed.
type PushState struct {
	Head   string
	Pushed string
	Hook   bool
}

// Push reads the PushState of the worktree at dir. A push only moves the remote-tracking ref once the remote took
// it, and the repo's pre-push hook (the gate) runs before: the ref at HEAD with a hook in place says the gate passed
// on HEAD, whatever the agent's tool row showed. The hook is looked up where git runs it (git rev-parse --git-path
// hooks/pre-push follows core.hooksPath), and only an executable file counts: a configured path proves nothing.
func Push(ctx context.Context, dir string) (PushState, error) {
	s, err := heads(ctx, dir)
	if err != nil {
		return PushState{}, err
	}
	out := PushState{Head: s.Head}
	if s.Branch != "" && !strings.HasPrefix(s.Branch, "-") {
		if out.Pushed, err = answer(ctx, gitCall{dir: dir, limit: 1 << 10,
			args: []string{"rev-parse", "--verify", "-q", "refs/remotes/origin/" + s.Branch + "^{commit}"}}); err != nil {
			return PushState{}, err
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
