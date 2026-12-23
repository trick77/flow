package turnfacts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func workflow(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "workflows", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// Copies of the real files: ship's CI releases on every master push, flow's CI and its dispatched release do not.
func TestSelfReleasing_realWorkflows(t *testing.T) {
	ship, flowCI, flowRelease := workflow(t, "ship-ci.yaml"), workflow(t, "flow-ci.yaml"), workflow(t, "flow-release.yaml")
	if !SelfReleasing([][]byte{ship}, "master") {
		t.Fatal("ship's CI does not release")
	}
	if SelfReleasing([][]byte{ship}, "main") {
		t.Fatal("ship's CI releases on a push to main")
	}
	if SelfReleasing([][]byte{flowCI, flowRelease}, "master") {
		t.Fatal("flow's workflows release on a push")
	}
}

func TestSelfReleasing_forms(t *testing.T) {
	for _, c := range []struct {
		name, yaml string
		want       bool
	}{
		{"on push", "on: push\njobs:\n  release:\n    runs-on: x\n", true},
		{"on a list", "on: [push, pull_request]\njobs:\n  release:\n    runs-on: x\n", true},
		{"push without filter", "on:\n  push:\n  pull_request:\njobs:\n  release:\n    runs-on: x\n", true},
		{"push to tags only", "on:\n  push:\n    tags: ['v*']\n    branches: []\njobs:\n  release:\n    runs-on: x\n", false},
		{"a tag filter alone", "on:\n  push:\n    tags: ['v*']\njobs:\n  release:\n    runs-on: x\n", false},
		{"a tag-ignore filter alone", "on:\n  push:\n    tags-ignore: ['x*']\njobs:\n  release:\n    runs-on: x\n", false},
		{"branches and tags", "on:\n  push:\n    branches: [main]\n    tags: ['v*']\njobs:\n  release:\n    runs-on: x\n", true},
		{"main ignored", "on:\n  push:\n    branches-ignore: [main]\njobs:\n  release:\n    runs-on: x\n", false},
		{"others ignored", "on:\n  push:\n    branches-ignore: ['dependabot/**']\njobs:\n  release:\n    runs-on: x\n", true},
		{"glob *", "on:\n  push:\n    branches: ['ma*']\njobs:\n  release:\n    runs-on: x\n", true},
		{"glob ?", "on:\n  push:\n    branches: ['mai?']\njobs:\n  release:\n    runs-on: x\n", true},
		{"glob ** only", "on:\n  push:\n    branches: ['**']\njobs:\n  release:\n    runs-on: x\n", true},
		{"negated", "on:\n  push:\n    branches: ['**', '!main']\njobs:\n  release:\n    runs-on: x\n", false},
		{"reusable release", "on:\n  push:\n    branches: [main]\njobs:\n  ship:\n    uses: o/r/.github/workflows/Release.yaml@main\n", true},
		{"no release job", "on:\n  push:\n    branches: [main]\njobs:\n  check:\n    runs-on: x\n", false},
		{"dispatch only", "on: workflow_dispatch\njobs:\n  release:\n    runs-on: x\n", false},
		{"not yaml", "on: [push\n", false},
	} {
		if got := SelfReleasing([][]byte{[]byte(c.yaml)}, "main"); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func TestGlobMatch(t *testing.T) {
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"rel/*", "rel/a", true}, {"rel/*", "rel/a/b", false}, {"rel/**", "rel/a/b", true},
		{"v?.x", "v1.x", true}, {"v?.x", "v1x", false}, {"main+", "mainn", true}, {"a.b", "axb", false},
	} {
		if got := globMatch(c.pattern, c.name); got != c.want {
			t.Errorf("%s ~ %s: got %v", c.pattern, c.name, got)
		}
	}
}

func TestOwnerName(t *testing.T) {
	for url, want := range map[string]string{
		"https://github.com/trick77/ship.git":            "trick77/ship",
		"https://github.com/trick77/ship":                "trick77/ship",
		"https://x-access-token:t@github.com/o/n.git":    "o/n",
		"git@github.com:trick77/ship.git":                "trick77/ship",
		"ssh://git@github.com/trick77/ship.git":          "trick77/ship",
		"https://github.com/trick77/my.repo-1.git":       "trick77/my.repo-1",
		"/srv/git/ship.git":                              "",
		"file:///srv/git/ship.git":                       "",
		"":                                               "",
		"https://github.com/trick77/ship/extra/path.git": "",
	} {
		if got := OwnerName(url); got != want {
			t.Errorf("%q: got %q, want %q", url, got, want)
		}
	}
}

// Only a completed run has ended; a rerun is in progress again, whatever its last attempt concluded. An address that
// is no run's is refused before anything is asked.
func TestParseRun(t *testing.T) {
	for out, want := range map[string]Run{
		"completed,failure,1,c1\n": {Attempt: 1, Ended: true, Conclusion: "failure", Head: "c1"},
		"completed,success,2,c1\n": {Attempt: 2, Ended: true, Conclusion: "success", Head: "c1"},
		"completed,,1,\n":          {Attempt: 1, Ended: true, Conclusion: "unknown"},
		"in_progress,,2,c1\n":      {Attempt: 2, Head: "c1"},
		"queued,,1,c1\n":           {Attempt: 1, Head: "c1"},
	} {
		if got, err := parseRun(out); err != nil || got != want {
			t.Errorf("parseRun(%q) = %+v, %v, want %+v", out, got, err, want)
		}
	}
	for _, out := range []string{"", "completed,failure", "completed,failure,1", "completed,failure,0,c1", ",,1,c1", "{\"message\":\"Not Found\"}"} {
		if _, err := parseRun(out); !errors.Is(err, errRunAnswer) {
			t.Errorf("parseRun(%q): %v", out, err)
		}
	}
	for _, url := range []string{"", "https://github.com/o/r/actions/runs/7/job/1", "https://example.com/o/r/actions/runs/7",
		"https://github.com/o/r/actions/runs/7 --jq x"} {
		if _, err := (Repos{}).Run(t.Context(), url); !errors.Is(err, errNoRun) {
			t.Errorf("Run(%q): %v", url, err)
		}
	}
}

func TestParseTags(t *testing.T) {
	got := parseTags("a1\trefs/tags/v0.1.0\nb1\trefs/tags/v0.2.0\nb2\trefs/tags/v0.2.0^{}\nc1\trefs/heads/x\n")
	want := []Tag{{"v0.1.0", "a1"}, {"v0.2.0", "b2"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
}

// A clone of a local origin: identity from origin's URL, the default branch from origin/HEAD, origin's tip and tags
// asked of it, a tag's commit fetched without a ref, and ancestry.
func TestRepos_againstALocalOrigin(t *testing.T) {
	ctx := context.Background()
	src := repo(t)
	write(t, src, ".github/workflows/ci.yaml", []byte("on:\n  push:\n    branches: [main]\njobs:\n  release:\n    runs-on: x\n"))
	commit(t, src, "one")
	origin := filepath.Join(t.TempDir(), "origin.git")
	git(t, src, "clone", "-q", "--bare", src, origin)
	clone := filepath.Join(t.TempDir(), "ship")
	git(t, src, "clone", "-q", origin, clone)
	git(t, clone, "remote", "set-url", "origin", "git@github.com:trick77/ship.git")
	git(t, clone, "config", "url."+origin+".insteadOf", "git@github.com:trick77/ship.git")

	r := Repos{}
	id, err := r.Identify(ctx, filepath.Join(clone, ".github"))
	if err != nil {
		t.Fatal(err)
	}
	if real, _ := filepath.EvalSymlinks(clone); id.Repo != "trick77/ship" || id.Default != "main" ||
		(id.Top != clone && id.Top != real) {
		t.Fatalf("identity %+v", id)
	}
	if self, err := r.SelfRelease(ctx, clone, "main"); err != nil || !self {
		t.Fatalf("self release %v %v", self, err)
	}
	if self, err := r.SelfRelease(ctx, clone, "nope"); err != nil || self {
		t.Fatalf("no such branch: %v %v", self, err)
	}
	if _, err := r.Identify(ctx, t.TempDir()); err == nil {
		t.Fatal("a directory in no repository identified")
	}

	// The merge lands on origin's main; a release tag comes later, on a commit after it.
	write(t, src, "a", []byte("1"))
	commit(t, src, "merged")
	git(t, src, "push", "-q", origin, "HEAD:main")
	merged := head(t, src)
	tip, err := r.Tip(ctx, clone, "main")
	if err != nil || tip != merged {
		t.Fatalf("tip %q %v, want %q", tip, err, merged)
	}
	write(t, src, "b", []byte("2"))
	commit(t, src, "after")
	git(t, src, "tag", "-a", "-m", "v", "v0.1.1")
	git(t, src, "push", "-q", origin, "HEAD:main", "v0.1.1")
	tags, err := r.Tags(ctx, clone)
	if err != nil || len(tags) != 1 || tags[0].Name != "v0.1.1" || tags[0].SHA != head(t, src) {
		t.Fatalf("tags %+v %v", tags, err)
	}
	refsBefore := git(t, clone, "for-each-ref")
	if err := r.Fetch(ctx, clone, merged, tags[0].SHA); err != nil {
		t.Fatal(err)
	}
	if after := git(t, clone, "for-each-ref"); after != refsBefore {
		t.Fatalf("the fetch wrote a ref:\n%s\nwas\n%s", after, refsBefore)
	}
	if _, err := os.Stat(filepath.Join(clone, ".git", "FETCH_HEAD")); err == nil &&
		strings.Contains(git(t, clone, "rev-parse", "FETCH_HEAD"), tags[0].SHA) {
		t.Fatal("the fetch wrote FETCH_HEAD")
	}
	if ok, err := r.IsAncestor(ctx, clone, merged, tags[0].SHA); err != nil || !ok {
		t.Fatalf("the tag does not hold the merge: %v %v", ok, err)
	}
	if ok, err := r.IsAncestor(ctx, clone, tags[0].SHA, merged); err != nil || ok {
		t.Fatalf("the merge holds the later tag: %v %v", ok, err)
	}
	if err := r.Fetch(ctx, clone, "--upload-pack=x"); err == nil {
		t.Fatal("an option fetched as a commit")
	}
}
