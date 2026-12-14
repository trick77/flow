package supervisor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path"
	"strings"
	"time"

	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
)

// archiveCheckWait bounds one ArchiveCheck: a git status and two short listings per worktree.
const archiveCheckWait = time.Minute

// archiveCheckOutput bounds what one listing keeps; a longer one counts what it kept.
const archiveCheckOutput = 4 << 20

// ArchiveCheck implements flowdproto.API: what StopSession's remove would drop now, judged by the same guards. A
// session without a spec (or one behind a link, errPlantedPath), a directory another session claims and a worktree flowd did not make lose nothing (remove
// leaves them). Per worktree that exists: ChangedFiles is git status's entry count; UnpushedCommits the commits of
// HEAD no remote holds that git cherry finds no equivalent of in the base (BaseRef, else BaseSHA, else none: all of
// them count), so a branch rebased onto the base upstream and pruned there counts none. Stray is the number of
// entries in the session directory that are no worktree: a multi-repository session works there, and remove drops
// them with the directory. Its scratch directory (layout.SessionScratch) is not one of them.
func (s *Supervisor) ArchiveCheck(ctx context.Context, id string) (flowdproto.ArchiveLoss, error) {
	loss := flowdproto.ArchiveLoss{Repos: []flowdproto.RepoLoss{}}
	sp, err := s.readSpec(id)
	if errors.Is(err, flowdproto.ErrNotFound) || errors.Is(err, errPlantedPath) {
		return loss, nil
	}
	if err != nil {
		return loss, err
	}
	sessionDir := path.Clean(layout.SessionDir(sp.Session.ProjectDir, sp.Session.Name))
	if !layout.ValidName(sp.Session.Name) || !layout.ValidProjectDir(sp.Session.ProjectDir) ||
		path.Clean(sp.Dir) != sessionDir {
		return loss, nil
	}
	if b, err := os.ReadFile(s.p(layout.SessionClaim(sp.Session.ProjectDir, sp.Session.Name))); err == nil { //nolint:gosec // layout path
		if strings.TrimSpace(string(b)) != id {
			return loss, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return loss, err
	}
	ctx, cancel := context.WithTimeout(ctx, archiveCheckWait)
	defer cancel()
	worktrees := map[string]bool{}
	for _, w := range sp.Worktrees {
		if _, ok := repoDir(w.Repo); !ok || path.Dir(path.Clean(w.Path)) != sessionDir || !sessionBranch(w.Branch) {
			continue
		}
		worktrees[path.Base(path.Clean(w.Path))] = true
		dir := s.p(w.Path)
		if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
			continue
		}
		r, err := s.worktreeLoss(ctx, dir, w)
		if err != nil {
			return flowdproto.ArchiveLoss{}, err
		}
		if r.ChangedFiles > 0 || r.UnpushedCommits > 0 {
			loss.Repos = append(loss.Repos, r)
		}
	}
	entries, err := os.ReadDir(s.p(sp.Dir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return flowdproto.ArchiveLoss{}, err
	}
	// The scratch directory is nobody's work: mocks, screenshots, a copy of the spec session's.
	scratch := path.Base(layout.SessionScratch(sp.Session.ProjectDir, sp.Session.Name))
	for _, e := range entries {
		if !worktrees[e.Name()] && e.Name() != scratch {
			loss.Stray++
		}
	}
	return loss, nil
}

// worktreeLoss counts one worktree's changed files and the commits only it holds.
func (s *Supervisor) worktreeLoss(ctx context.Context, dir string, w flowdproto.WorktreeState) (flowdproto.RepoLoss,
	error) {
	r := flowdproto.RepoLoss{Repo: w.Repo}
	// The agent may be working here: no index refresh written behind its back.
	run := func(args ...string) ([]byte, error) {
		return s.o.Run.Run(ctx, Cmd{Name: "git", Args: args, Dir: dir, AsAgent: true,
			Env: []string{"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"}, Limit: archiveCheckOutput})
	}
	status, err := run("status", "--porcelain", "-z")
	if err != nil {
		return r, err
	}
	r.ChangedFiles = countStatus(status)
	own, err := run("rev-list", "HEAD", "--not", "--remotes")
	if err != nil {
		return r, err
	}
	unpushed := lines(own)
	if len(unpushed) == 0 {
		return r, nil
	}
	base := ""
	for _, ref := range []string{w.BaseRef, w.BaseSHA} {
		if ref == "" || strings.HasPrefix(ref, "-") {
			continue
		}
		if out, err := run("rev-parse", "--verify", "--quiet", ref+"^{commit}"); err == nil {
			base = strings.TrimSpace(string(out))
			break
		}
	}
	if base == "" {
		r.UnpushedCommits = len(unpushed)
		return r, nil
	}
	cherry, err := run("cherry", base, "HEAD")
	if err != nil {
		return r, err
	}
	only := map[string]bool{}
	for _, l := range lines(cherry) {
		if sha, ok := strings.CutPrefix(l, "+ "); ok {
			only[sha] = true
		}
	}
	for _, sha := range unpushed {
		if only[sha] {
			r.UnpushedCommits++
		}
	}
	return r, nil
}

// countStatus counts the entries of git status --porcelain -z: NUL-terminated, a rename or copy followed by its
// source path as one more field.
func countStatus(out []byte) int {
	n := 0
	fields := bytes.Split(out, []byte{0})
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		if len(f) < 3 {
			continue
		}
		n++
		if f[0] == 'R' || f[0] == 'C' || f[1] == 'R' || f[1] == 'C' {
			i++ // the source path
		}
	}
	return n
}

// lines splits git output into its non-empty lines.
func lines(out []byte) []string {
	var l []string
	for f := range strings.SplitSeq(string(out), "\n") {
		if f = strings.TrimSpace(f); f != "" {
			l = append(l, f)
		}
	}
	return l
}
