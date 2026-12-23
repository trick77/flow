package turnfacts

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/trick77/flow/internal/gitdiff"
	"github.com/trick77/flow/internal/layout"
)

// What the session host reads of a repository a session works in beside its worktrees (a clone below the session
// directory), and of any of them whose CI releases it: internal/course keeps gate, merge and release per repository.

// RepoID is a repository found at a directory: its toplevel, owner/name from origin's URL, and its default branch.
type RepoID struct {
	Top, Repo, Default string
}

// RepoGit is the git the host runs for the course's repositories; Repos is git itself.
type RepoGit interface {
	// Identify reads the repository at dir.
	Identify(ctx context.Context, dir string) (RepoID, error)
	// SelfRelease reads whether the repository's CI releases on every push to its default branch (SelfReleasing),
	// from the workflows on origin/<def>.
	SelfRelease(ctx context.Context, dir, def string) (bool, error)
	// Tip is the commit origin's default branch points at now, asked of origin ("": none).
	Tip(ctx context.Context, dir, def string) (string, error)
	// Tags are origin's tags now, each with the commit it names (an annotated tag's peeled commit).
	Tags(ctx context.Context, dir string) ([]Tag, error)
	// Fetch fetches commits by id from origin into the object store, writing no ref and no FETCH_HEAD.
	Fetch(ctx context.Context, dir string, shas ...string) error
	// IsAncestor reports whether commit a is an ancestor of b (or b itself).
	IsAncestor(ctx context.Context, dir, a, b string) (bool, error)
	// Run reads the GitHub Actions run at url (https://github.com/<owner>/<repo>/actions/runs/<id>).
	Run(ctx context.Context, url string) (Run, error)
}

// Run is a GitHub Actions run as its last attempt stands: a rerun is a new attempt of the same run.
type Run struct {
	Attempt    int    // from 1
	Ended      bool   // the attempt is completed
	Conclusion string // of an ended one, as GitHub names it: success, failure, cancelled, ...
	Head       string // the commit it ran on
}

// runAddress reads a run's address: owner/name and the run's id.
var runAddress = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9._-]+/[A-Za-z0-9._-]+)/actions/runs/([0-9]+)$`)

// errNoRun: the address names no GitHub Actions run.
var errNoRun = errors.New("no GitHub Actions run address")

// Run asks GitHub through gh, which reads the token flowd keeps current (layout.GHConfigDir) on every call.
func (Repos) Run(ctx context.Context, url string) (Run, error) {
	m := runAddress.FindStringSubmatch(url)
	if m == nil {
		return Run{}, errNoRun
	}
	// The path is the two matches above, a repository name and digits; the rest are fixed words.
	cmd := exec.CommandContext(ctx, "gh", "api", "repos/"+m[1]+"/actions/runs/"+m[2], //nolint:gosec // see above
		"--jq", `[.status, (.conclusion // ""), (.run_attempt // 1 | tostring), (.head_sha // "")] | join(",")`)
	cmd.Env = os.Environ()
	if _, ok := os.LookupEnv("GH_CONFIG_DIR"); !ok {
		cmd.Env = append(cmd.Env, "GH_CONFIG_DIR="+layout.GHConfigDir)
	}
	cmd.WaitDelay = time.Second
	out, errOut := gitdiff.NewCapped(1<<10), gitdiff.NewCapped(4<<10)
	cmd.Stdout, cmd.Stderr = out, errOut
	if err := cmd.Run(); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			err = cerr
		}
		return Run{}, fmt.Errorf("gh api run %s: %w: %s", m[2], err, strings.TrimSpace(errOut.String()))
	}
	return parseRun(string(out.Bytes()))
}

// errRunAnswer: gh's answer is not the four fields asked for.
var errRunAnswer = errors.New("run answer not read")

// parseRun reads "<status>,<conclusion>,<attempt>,<head commit>".
func parseRun(out string) (Run, error) {
	f := strings.Split(strings.TrimSpace(out), ",")
	if len(f) != 4 || f[0] == "" {
		return Run{}, errRunAnswer
	}
	n, err := strconv.Atoi(f[2])
	if err != nil || n < 1 {
		return Run{}, errRunAnswer
	}
	r := Run{Attempt: n, Ended: f[0] == "completed", Head: f[3]}
	if r.Ended {
		r.Conclusion = cmp.Or(f[1], "unknown")
	}
	return r, nil
}

// Tag is one tag on origin and the commit it names.
type Tag struct{ Name, SHA string }

// Repos is RepoGit on git itself.
type Repos struct{}

var _ RepoGit = Repos{}

// errNoRepo: the directory lies in no repository, or its origin names none.
var errNoRepo = errors.New("no repository with an origin")

// Identify reads the toplevel, origin's owner/name and the default branch (refs/remotes/origin/HEAD, else master, else
// main, if origin has it, else master).
func (Repos) Identify(ctx context.Context, dir string) (RepoID, error) {
	top, err := answer(ctx, gitCall{dir: dir, limit: 4 << 10, args: []string{"rev-parse", "--show-toplevel"}})
	if err != nil {
		return RepoID{}, err
	}
	if top == "" {
		return RepoID{}, errNoRepo
	}
	url, err := answer(ctx, gitCall{dir: top, limit: 4 << 10, args: []string{"config", "--get", "remote.origin.url"}})
	if err != nil {
		return RepoID{}, err
	}
	repo := OwnerName(url)
	if repo == "" {
		return RepoID{}, errNoRepo
	}
	id := RepoID{Top: top, Repo: repo, Default: "master"}
	head, err := answer(ctx, gitCall{dir: top, limit: 1 << 10, args: []string{"symbolic-ref", "-q", "refs/remotes/origin/HEAD"}})
	if err != nil {
		return RepoID{}, err
	}
	if b, ok := strings.CutPrefix(head, "refs/remotes/origin/"); ok && b != "" {
		id.Default = b
		return id, nil
	}
	for _, b := range []string{"master", "main"} {
		sha, err := answer(ctx, gitCall{dir: top, limit: 1 << 10,
			args: []string{"rev-parse", "--verify", "-q", "refs/remotes/origin/" + b}})
		if err != nil {
			return RepoID{}, err
		}
		if sha != "" {
			id.Default = b
			break
		}
	}
	return id, nil
}

// ownerNameURL is a GitHub-style remote URL: https://host/owner/name(.git), ssh://git@host/owner/name(.git),
// git@host:owner/name(.git).
var ownerNameURL = regexp.MustCompile(`^(?:[a-z+]+://(?:[^@/]+@)?[^/]+/|[^@/:]+@[^:/]+:)([A-Za-z0-9._-]+)/([A-Za-z0-9._-]+?)(?:\.git)?/?$`)

// OwnerName is owner/name of a remote URL in the https or ssh forms; "" for anything else (a local path).
func OwnerName(url string) string {
	m := ownerNameURL.FindStringSubmatch(strings.TrimSpace(url))
	if m == nil {
		return ""
	}
	return m[1] + "/" + m[2]
}

// maxWorkflows bounds the workflow files read; maxWorkflow the bytes kept of one.
const (
	maxWorkflows = 32
	maxWorkflow  = 256 << 10
)

// SelfRelease reads .github/workflows/*.yaml|yml on origin/<def> (SelfReleasing).
func (Repos) SelfRelease(ctx context.Context, dir, def string) (bool, error) {
	if def == "" || strings.HasPrefix(def, "-") {
		return false, nil
	}
	ref := "origin/" + def
	out, err := runGit(ctx, gitCall{dir: dir, limit: 64 << 10,
		args: []string{"ls-tree", "--name-only", ref, ".github/workflows/"}})
	if err != nil {
		var ge *gitError
		if errors.As(err, &ge) && ctx.Err() == nil {
			return false, nil // no such ref or tree: nothing releases it
		}
		return false, err
	}
	var files [][]byte
	for _, name := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if ext := path.Ext(name); (ext != ".yaml" && ext != ".yml") || len(files) >= maxWorkflows {
			continue
		}
		b, err := runGit(ctx, gitCall{dir: dir, limit: maxWorkflow, args: []string{"show", ref + ":" + name}})
		if err != nil {
			return false, err
		}
		files = append(files, b)
	}
	return SelfReleasing(files, def), nil
}

// SelfReleasing reports whether one of a repository's workflow files releases on a push to its default branch: it
// runs on push (on: push, on: [push], or on.push with branches naming def or none) and has a job named release or
// one whose uses names a release (a reusable release workflow). A file that does not parse counts for nothing.
func SelfReleasing(files [][]byte, def string) bool {
	for _, b := range files {
		var wf struct {
			On   yaml.Node `yaml:"on"`
			Jobs map[string]struct {
				Uses string `yaml:"uses"`
			} `yaml:"jobs"`
		}
		if yaml.Unmarshal(b, &wf) != nil || !onPush(&wf.On, def) {
			continue
		}
		for name, j := range wf.Jobs {
			if name == "release" || strings.Contains(strings.ToLower(j.Uses), "release") {
				return true
			}
		}
	}
	return false
}

// onPush: a workflow's on runs it on a push to def.
func onPush(on *yaml.Node, def string) bool {
	switch on.Kind {
	case yaml.ScalarNode:
		return on.Value == "push"
	case yaml.SequenceNode:
		return slices.ContainsFunc(on.Content, func(n *yaml.Node) bool { return n.Value == "push" })
	case yaml.MappingNode:
		for i := 0; i+1 < len(on.Content); i += 2 {
			if on.Content[i].Value != "push" {
				continue
			}
			var push struct {
				Branches       []string `yaml:"branches"`
				BranchesIgnore []string `yaml:"branches-ignore"`
				Tags           []string `yaml:"tags"`
				TagsIgnore     []string `yaml:"tags-ignore"`
			}
			if v := on.Content[i+1]; v.Kind == yaml.MappingNode && v.Decode(&push) != nil {
				return false
			}
			switch {
			case push.Branches != nil:
				return branchesMatch(push.Branches, def)
			case push.BranchesIgnore != nil:
				return !branchesMatch(push.BranchesIgnore, def)
			default:
				// A tag filter alone runs the workflow on tag pushes only (GitHub's rule).
				return push.Tags == nil && push.TagsIgnore == nil
			}
		}
	}
	return false
}

// branchesMatch: GitHub's branch filter patterns, in order, take def (a later !pattern takes it out again).
func branchesMatch(patterns []string, def string) bool {
	in := false
	for _, p := range patterns {
		if neg, ok := strings.CutPrefix(p, "!"); ok {
			if globMatch(neg, def) {
				in = false
			}
		} else if globMatch(p, def) {
			in = true
		}
	}
	return in
}

// globMatch is GitHub's filter glob: * any run without /, ** any run, ? one character, + one or more of the
// character before it; all else literal.
func globMatch(pattern, name string) bool {
	var re strings.Builder
	re.WriteString("^")
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '*' && i+1 < len(pattern) && pattern[i+1] == '*':
			re.WriteString(".*")
			i++
		case c == '*':
			re.WriteString("[^/]*")
		case c == '?':
			re.WriteString(".")
		case c == '+' && i > 0:
			re.WriteString("+")
		default:
			re.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	re.WriteString("$")
	r, err := regexp.Compile(re.String())
	return err == nil && r.MatchString(name)
}

// Tip asks origin for refs/heads/<def>.
func (Repos) Tip(ctx context.Context, dir, def string) (string, error) {
	if def == "" || strings.HasPrefix(def, "-") {
		return "", nil
	}
	out, err := runGit(ctx, gitCall{dir: dir, limit: 4 << 10, args: []string{"ls-remote", "origin", "refs/heads/" + def}})
	if err != nil {
		return "", err
	}
	sha, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\t")
	return sha, nil
}

// maxTagList bounds the bytes of origin's tag list read.
const maxTagList = 4 << 20

// Tags asks origin for its tags, an annotated one's peeled commit (^{}) in place of the tag object.
func (Repos) Tags(ctx context.Context, dir string) ([]Tag, error) {
	out, err := runGit(ctx, gitCall{dir: dir, limit: maxTagList, args: []string{"ls-remote", "--tags", "origin"}})
	if err != nil {
		return nil, err
	}
	return parseTags(string(out)), nil
}

// parseTags reads ls-remote --tags: <sha>\trefs/tags/<name>[^{}] per line.
func parseTags(out string) []Tag {
	var tags []Tag
	at := map[string]int{}
	for _, l := range strings.Split(out, "\n") {
		sha, ref, ok := strings.Cut(strings.TrimSpace(l), "\t")
		name, isTag := strings.CutPrefix(ref, "refs/tags/")
		if !ok || !isTag || name == "" {
			continue
		}
		name, peeled := strings.CutSuffix(name, "^{}")
		if i, seen := at[name]; seen {
			if peeled {
				tags[i].SHA = sha
			}
			continue
		}
		at[name] = len(tags)
		tags = append(tags, Tag{name, sha})
	}
	return tags
}

// Fetch fetches the commits into the object store only: no ref (refs/remotes/* is the base the course counts ahead
// from, and the agent's own git takes its locks), no FETCH_HEAD.
func (Repos) Fetch(ctx context.Context, dir string, shas ...string) error {
	args := []string{"fetch", "--quiet", "--no-tags", "--no-write-fetch-head", "--no-auto-maintenance", "origin"}
	for _, s := range shas {
		if !hexID(s) {
			return errors.New("not a commit id: " + s)
		}
		args = append(args, s)
	}
	_, err := runGit(ctx, gitCall{dir: dir, limit: 4 << 10, args: args})
	return err
}

// IsAncestor runs merge-base --is-ancestor: exit 0 yes, 1 no, anything else an error.
func (Repos) IsAncestor(ctx context.Context, dir, a, b string) (bool, error) {
	if !hexID(a) || !hexID(b) {
		return false, errors.New("not a commit id")
	}
	_, err := runGit(ctx, gitCall{dir: dir, limit: 1 << 10, args: []string{"merge-base", "--is-ancestor", a, b}})
	var ge *gitError
	switch {
	case err == nil:
		return true, nil
	case errors.As(err, &ge) && ge.code == 1:
		return false, nil
	}
	return false, err
}

var hexRE = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

func hexID(s string) bool { return hexRE.MatchString(s) }
