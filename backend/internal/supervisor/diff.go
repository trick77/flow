package supervisor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/gitdiff"
)

// diffWait bounds a diff: git reading the lists and the patch of a work tree. How much of that output is kept is up
// to gitdiff (gitdiff.MaxFiles and the byte and line limits there), not this package.
const diffWait = 2 * time.Minute

// diffCleanupWait bounds the removal of a diff's temporary index.
const diffCleanupWait = 10 * time.Second

// Diff implements flowdproto.API: the worktree of repo (owner/name) against the merge-base of HEAD and BaseRef
// (follows a rebase; the cut commit, the spec's baseSha, only when BaseRef does not resolve), committed and
// uncommitted changes and untracked files (.gitignore respected), as git sees them now. Untracked files are taken
// in as intent-to-add entries of a temporary index beside the worktree's own, never the real one: the agent's
// staging stays as it is. Output from git is read bounded (see the limits above).
func (s *Supervisor) Diff(ctx context.Context, id, repo string) (apitypes.Diff, error) {
	sp, err := s.readSpec(id)
	if err != nil {
		return apitypes.Diff{}, err
	}
	i := slices.IndexFunc(sp.Worktrees, func(w flowdproto.WorktreeState) bool { return w.Repo == repo })
	if i < 0 {
		return apitypes.Diff{}, fmt.Errorf("%w: worktree of %s in session %s", flowdproto.ErrNotFound, repo, id)
	}
	w := &sp.Worktrees[i]
	dir := s.p(w.Path)
	if _, err := os.Stat(dir); err != nil {
		return apitypes.Diff{}, fmt.Errorf("%w: worktree %s: %w", flowdproto.ErrNotFound, w.Path, err)
	}
	ctx, cancel := context.WithTimeout(ctx, diffWait)
	defer cancel()
	base := ""
	ref, err := s.git(ctx, dir, "rev-parse", "--verify", "--quiet", "--end-of-options", w.BaseRef+"^{commit}")
	if err != nil {
		if base = w.BaseSHA; base == "" {
			return apitypes.Diff{}, fmt.Errorf("resolve %s: %w", w.BaseRef, err)
		}
	} else if base, err = s.git(ctx, dir, "merge-base", "--end-of-options", "HEAD", ref); err != nil {
		return apitypes.Diff{}, fmt.Errorf("merge-base of HEAD and %s: %w", w.BaseRef, err)
	}
	index, err := s.git(ctx, dir, "rev-parse", "--git-path", "index")
	if err != nil {
		return apitypes.Diff{}, err
	}
	if !filepath.IsAbs(index) {
		index = filepath.Join(dir, index)
	}
	tmp := filepath.Join(filepath.Dir(index), "flow-diff-"+gitdiff.RandomHex()+".index")
	// The directory is the agent's (git's answer, in its worktree): removed as the agent, as the git calls run, never
	// as root by a path the agent controls. Its own bound: the diff's may be spent.
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), diffCleanupWait)
		defer cancel()
		_, _ = s.o.Run.Run(ctx, Cmd{Name: "rm", Args: []string{"-f", "--", tmp, tmp + ".lock"}, AsAgent: true})
	}()
	env := []string{"GIT_INDEX_FILE=" + tmp, "GIT_OPTIONAL_LOCKS=0"}
	run := func(limit int, args ...string) ([]byte, error) {
		return s.o.Run.Run(ctx, Cmd{Name: "git", Args: append([]string{"-c", "core.quotePath=false"}, args...), Dir: dir,
			AsAgent: true, Env: append([]string{"GIT_TERMINAL_PROMPT=0"}, env...), Limit: limit})
	}
	// A copy of the real index keeps its stat cache (only changed files are hashed again); without one, HEAD's tree.
	// The copy keeps the index's mtime too (-p): git trusts an entry's stat only when the file is older than the index,
	// so a fresh mtime would hide a same-size edit made in the second the real index was written.
	if _, err := os.Stat(index); err == nil {
		if _, err := s.o.Run.Run(ctx, Cmd{Name: "cp", Args: []string{"-p", index, tmp}, AsAgent: true}); err != nil {
			return apitypes.Diff{}, err
		}
	} else if _, err := run(1<<10, "read-tree", "HEAD"); err != nil {
		return apitypes.Diff{}, err
	}
	// Intent-to-add only: untracked files become known paths without a blob written for each (the working tree is
	// diffed, not the index), so a request adds nothing to the object store.
	if _, err := run(64<<10, "add", "--all", "--intent-to-add", "--", "."); err != nil {
		return apitypes.Diff{}, err
	}
	// One invocation: the file list, the counts and the patch are one snapshot of a work tree the agent may be
	// changing, so a file can never get its neighbour's hunks.
	limit := 2*gitdiff.MaxListBytes + gitdiff.MaxPatch
	raw, err := run(limit, "diff", "-M", "--no-color", "--no-ext-diff", "--no-textconv", "--raw", "--numstat", "-p",
		"--unified=3", "-z", base, "--")
	if err != nil {
		return apitypes.Diff{}, err
	}
	rawCut := len(raw) > limit
	names, counts, patch, listCut := gitdiff.SplitDiff(raw[:min(len(raw), limit)])
	out := apitypes.Diff{Repo: w.Repo, BaseRef: w.BaseRef, BaseSHA: base}
	files, sections, cut := gitdiff.ParseNameStatus(names)
	out.Truncated = cut || listCut || len(files) > gitdiff.MaxFiles
	if len(files) > gitdiff.MaxFiles {
		files = files[:gitdiff.MaxFiles]
	}
	gitdiff.ApplyNumstat(files, counts)
	gitdiff.ApplyPatch(files, sections, patch, listCut || rawCut || len(patch) > gitdiff.MaxPatch)
	out.Files = files
	return out, nil
}
