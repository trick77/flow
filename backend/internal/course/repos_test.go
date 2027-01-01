package course

import (
	"bufio"
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

func TestTargetOf(t *testing.T) {
	merge := func(seg string) bool { _, ok := Merging(seg, []string{"master"}); return ok }
	for _, c := range []struct {
		name, cwd, cmd string
		want           Target
	}{
		{"no cd", "/w/s/flow", "gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"relative cd", "/w/s/flow", "cd ../ship && git push origin HEAD:master", Target{Dir: "/w/s/ship"}},
		{"relative cd from nowhere", "", "cd ship && gh pr merge 3", Target{}},
		{"absolute cd from nowhere", "", "cd /w/s/ship && gh pr merge 3", Target{Dir: "/w/s/ship"}},
		{"git -C its own segment", "/w/s/flow", "git -C ../ship push origin a:master", Target{Dir: "/w/s/ship"}},
		{"git -C twice", "/w/s", "git -C ship -C sub push origin a:master", Target{Dir: "/w/s/ship/sub"}},
		{"git -C does not stay", "/w/s/flow", "git -C ../ship fetch && gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"gh --repo=", "/w/s/flow", "gh pr merge 3 --repo=github.com/trick77/ship", Target{Dir: "/w/s/flow", Repo: "trick77/ship"}},
		{"gh -R from a variable", "/w/s/flow", "gh pr merge 3 -R $R", Target{Dir: "/w/s/flow", Unnamed: true}},
		{"gh pr URL", "/w/s/flow", "gh pr merge https://github.com/o/ship/pull/5 --rebase", Target{Dir: "/w/s/flow", Repo: "o/ship"}},
		{"gh pr URL at run time", "/w/s/flow", "gh pr merge \"$URL\" --rebase", Target{Dir: "/w/s/flow", Unnamed: true}},
		{"gh pr number at run time beside a body", "/w/s/flow", "gh pr merge 3 --body \"$B\"", Target{Dir: "/w/s/flow"}},
		{"gh -R not owner/name", "/w/s/flow", "gh pr merge 3 -R ship", Target{Dir: "/w/s/flow", Unnamed: true}},
		{"cd into a variable", "/w/s/flow", "cd $D && gh pr merge 3", Target{}},
		{"cd -P", "/w/s/flow", "cd -P ../ship && gh pr merge 3", Target{Dir: "/w/s/ship"}},
		{"cd -L --", "/w/s/flow", "cd -L -- /w/s/ship && gh pr merge 3", Target{Dir: "/w/s/ship"}},
		{"cd -eP@", "/w/s/flow", "cd -eP@ /w/s/ship && gh pr merge 3", Target{Dir: "/w/s/ship"}},
		{"cd with an option it lacks", "/w/s/flow", "cd -x /w/s/ship && gh pr merge 3", Target{}},
		{"cd into a substitution", "/w/s/flow", "cd \"$(git rev-parse --show-toplevel)\" && gh pr merge 3", Target{}},
		{"cd with a glob", "/w/s/flow", "cd /w/s/sh* && gh pr merge 3", Target{}},
		{"bare cd", "/w/s/flow", "cd && gh pr merge 3", Target{}},
		{"cd -", "/w/s/flow", "cd - && gh pr merge 3", Target{}},
		{"known again after an unknown", "/w/s/flow", "cd $X; cd /w/s/ship && gh pr merge 3", Target{Dir: "/w/s/ship"}},
		{"popd", "/w/s/flow", "popd && gh pr merge 3", Target{}},
		{"pushd after the merge", "/w/s/flow", "gh pr merge 3 && pushd ../ship", Target{Dir: "/w/s/flow"}},
		{"absolute cd after pushd", "/w/s/flow", "pushd ../ship; cd /w/s/flow && gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"git --git-dir beside -C", "/w/s/flow", "git --git-dir=x/.git -C /w/s/ship push origin a:master", Target{}},
		{"git --git-dir does not stay", "/w/s/flow", "git --git-dir=../ship/.git fetch && gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"git --work-tree", "/w/s/flow", "git --work-tree=../ship push origin a:master", Target{Dir: "/w/s/flow"}},
		{"GIT_DIR before gh", "/w/s/flow", "GIT_DIR=../ship/.git gh pr merge 3", Target{}},
		{"GIT_DIR beside -C", "/w/s/flow", "GIT_DIR=../ship/.git git -C /w/s/flow push origin a:master", Target{}},
		{"GIT_DIR behind env", "/w/s/flow", "env GIT_DIR=../ship/.git git push origin a:master", Target{}},
		{"GIT_DIR exported", "/w/s/flow", "export GIT_DIR=../ship/.git; cd /w/s/flow && git push origin a:master", Target{}},
		{"GIT_DIR of another command", "/w/s/flow", "GIT_DIR=../ship/.git git fetch && gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"GIT_DIR taken out", "/w/s/flow", "env -u GIT_DIR git push origin a:master", Target{Dir: "/w/s/flow"}},
		{"env --chdir=", "/w/s/flow", "env --chdir=../ship gh pr merge 3", Target{}},
		{"env -C before an absolute git -C", "/w/s/flow", "env -C /tmp git -C /w/s/ship push origin a:master", Target{Dir: "/w/s/ship"}},
		{"sudo -C is no directory", "/w/s/flow", "sudo -C 3 gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"GH_REPO", "/w/s/flow", "GH_REPO=o/ship gh pr merge 3", Target{Dir: "/w/s/flow", Unnamed: true}},
		{"GH_REPO exported", "/w/s/flow", "GH_REPO=o/ship; export GH_REPO && gh pr merge 3", Target{Dir: "/w/s/flow", Unnamed: true}},
		{"GH_REPO before flowd land", "/w/s/flow", "GH_REPO=o/ship flowd land 3", Target{Dir: "/w/s/flow", Unnamed: true}},
		{"GH_REPO under -R", "/w/s/flow", "GH_REPO=o/ship gh pr merge 3 -R o/flow", Target{Dir: "/w/s/flow", Repo: "o/flow"}},
		{"GH_REPO before git", "/w/s/flow", "GH_REPO=o/ship git push origin a:master", Target{Dir: "/w/s/flow"}},
		{"GH_TOKEN", "/w/s/flow", "GH_TOKEN=x gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"cd deeper in a subshell", "/w/s/flow", "(git status; cd ../ship; make); gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"a quoted separator in a subshell", "/w/s/flow", "(cd ../ship && echo \"a;b\"); gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"a quoted parenthesis in a subshell", "/w/s/flow", "(cd ../ship && echo '(' \\( \"(\"); gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"an apostrophe in a comment", "/w/s/flow", "# don't; it's\n# can't\n(cd ../ship && make)\ngh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"cd in a quoted substitution", "/w/s/flow", "x=\"$(pwd; cd ../ship; pwd)\"; gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"behind a cd in a substitution", "/w/s/flow", "out=$(cd ../ship && git push origin a:master 2>&1)", Target{Dir: "/w/s/ship"}},
		{"behind a cd in a quoted substitution", "/w/s/flow", "echo \"$(cd ../ship && git push origin a:master 2>&1)\"", Target{Dir: "/w/s/ship"}},
		{"after a substitution with a cd", "/w/s/flow", "out=$(cd ../ship && make); gh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"find's second -exec", "/w/s/flow", "find . -exec git -C ../third status \\; -exec git -C ../ship push origin a:master \\;", Target{Dir: "/w/s/ship"}},
		{"behind a redirection of both outputs", "/w/s/flow", "cd ../ship;&>log git push origin a:master; cd ../third", Target{Dir: "/w/s/ship"}},
		{"a subshell in a subshell", "/w/s/flow", "(cd ../ship && (cd ../third; make); gh pr merge 3)", Target{Dir: "/w/s/ship"}},
		{"a subshell before a heredoc", "/w/s/flow", "(cd ../ship && make); cat <<E\ndon't\nE\ngh pr merge 3", Target{Dir: "/w/s/flow"}},
		{"a case pattern in a subshell", "/w/s/flow", "(cd ../ship; case x in x) make; gh pr merge 3;; esac)", Target{}},
		{"a case pattern before an open parenthesis", "/w/s/flow", "(cd ../ship; case x in x) make; gh pr merge 3;; esac; cat <<E\n(\nE\n)", Target{}},
		{"a parenthesis in an expansion", "/w/s/flow", "(cd ../ship; echo ${x%)}; gh pr merge 3)", Target{}},
		{"a parenthesis never closed", "/w/s/flow", "(cd ../ship; echo ${x%)} ${y%(}; gh pr merge 3; (make)", Target{}},
		{"parentheses in a heredoc", "/w/s/flow", "(cd ../ship; cat <<E\n) (\nE\ngh pr merge 3)", Target{}},
		{"an escaped quote in $''", "/w/s/flow", "(cd ../ship; echo $'\\') (\\''; gh pr merge 3)", Target{}},
		{"the merge inside the subshell", "/w/s/flow", "(cd ../ship && echo \":)\" $(date) && gh pr merge 3)", Target{Dir: "/w/s/ship"}},
		{"a subshell without cd", "/w/s/flow", "cd ../ship; (make; git status) && gh pr merge 3", Target{Dir: "/w/s/ship"}},
		{"absolute cd after a subshell", "/w/s/flow", "(cd ui && make); cd /w/s/ship; (make); gh pr merge 3", Target{Dir: "/w/s/ship"}},
	} {
		got, ok := TargetOf(c.cwd, c.cmd, merge)
		if !ok || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v", c.name, got, ok, c.want)
		}
	}
	if _, ok := TargetOf("/w", "cd /x && make", merge); ok {
		t.Error("a command that does not merge has a target")
	}
}

// TestTargetOfFixture holds TargetOf to the directories and repositories contract/fixtures/merge.jsonl names.
func TestTargetOfFixture(t *testing.T) {
	f, err := os.Open(mergeFixture)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	n := 0
	for sc.Scan() {
		var c struct {
			Case     string   `json:"case"`
			Command  string   `json:"command"`
			Defaults []string `json:"defaults"`
			Cwd      string   `json:"cwd"`
			Dir      *string  `json:"dir"`
			Repo     string   `json:"repo"`
		}
		if err := json.Unmarshal(sc.Bytes(), &c); err != nil {
			t.Fatal(err)
		}
		if c.Dir == nil {
			continue
		}
		n++
		got, ok := TargetOf(c.Cwd, c.Command, func(seg string) bool { _, ok := Merging(seg, c.Defaults); return ok })
		if !ok || got.Dir != *c.Dir || got.Repo != c.Repo {
			t.Errorf("%s: got %+v %v, want dir %q repo %q", c.Case, got, ok, *c.Dir, c.Repo)
		}
	}
	if n < 5 {
		t.Fatalf("only %d cases with a dir", n)
	}
}

func TestCommandDirs(t *testing.T) {
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/flow"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "trick77/flow", Branch: "agent", Path: "/w/s/flow",
			BaseRef: "origin/master"})
	named := func(cmd, cwd string) []string {
		dirs, _ := l.f.CommandDirs(cmd, cwd)
		return dirs
	}
	got := named("cd /w/s && git clone -q https://github.com/trick77/ship.git ship && cd ship && git switch -c agent", "/w/s/flow")
	if !slices.Equal(got, []string{"/w/s/ship"}) {
		t.Fatalf("dirs %q", got)
	}
	l.f.SawRepo("/w/s/ship", "trick77/ship", "master")
	if got := named("cd /w/s/ship/sub && git push", ""); got != nil {
		t.Fatalf("a known clone's dir asked again: %q", got)
	}
	if got := named("cd /elsewhere && git -C /w/s/other push", ""); !slices.Equal(got, []string{"/w/s/other"}) {
		t.Fatalf("dirs %q", got)
	}
	if got := named("cd -P -- /w/s/third && git status", ""); !slices.Equal(got, []string{"/w/s/third"}) {
		t.Fatalf("dirs after cd -P --: %q", got)
	}
	if got := named("pushd ../third && git push", "/w/s/flow"); !slices.Equal(got, []string{"/w/s/third"}) {
		t.Fatalf("dirs after pushd: %q", got)
	}
	for cmd, want := range map[string][]string{
		"timeout 600 git -C ../third push origin x":               {"/w/s/third"},
		"env -C ../third git push origin x":                       {"/w/s/third"},
		"env --chdir=.. git -C third push origin x":               {"/w/s/third"},
		"git --git-dir=../third/.git push origin x":               {"/w/s/third/.git"},
		"git --git-dir ../third/.git push origin x":               {"/w/s/third/.git"},
		"git -C .. --git-dir third/.git push origin x":            {"/w/s/third/.git"},
		"GIT_DIR=../third/.git git push origin x":                 {"/w/s/third/.git"},
		"export GIT_DIR=../third/.git; git push origin x":         {"/w/s/third/.git"},
		"out=$(cd ../third && git push origin x 2>&1)":            {"/w/s/third"},
		"out=`cd ../third && git push origin x`":                  {"/w/s/third"},
		"out=\"$(timeout 9 git -C ../third push origin x 2>&1)\"": {"/w/s/third"},
		"X=\"a;b\" git -C ../third push origin x":                 {"/w/s/third"},
		"find . -exec true \\; -exec git -C ../third push \\;":    {"/w/s/third"},
		"GIT_DIR=$D git push origin x":                            nil,
		"sudo -C 3 git push origin x":                             nil,
		"git --work-tree ../third push origin x":                  nil,
		"echo cd ../third; git push origin x":                     nil,
	} {
		if got := named(cmd, "/w/s/flow"); !slices.Equal(got, want) {
			t.Errorf("%q: dirs %q, want %q", cmd, got, want)
		}
	}
	if got := cwdAfter("/w/s/flow", "cd -L ../ship"); got != "/w/s/ship" {
		t.Fatalf("cwd after cd -L: %q", got)
	}
}

// bashOut is a shell call that ran in cwd and printed out.
func (l *log) bashOut(id, cmd, cwd, out string) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Cwd: cwd, Output: out})
}

// The incident: flow merged and released, then the session pushed a commit to master of its config repository from
// a temporary clone it named through a variable. The push merged nothing of flow's: the release stays done, no second
// merge. Without git's "To" line the push still counts for flow; the tag that holds the merge closes the release.
func TestCourse_aPushToAnotherRepositoryKeepsTheRelease(t *testing.T) {
	const flow = "trick77/flow"
	foreign := "W=$(mktemp -d /tmp/cfg.XXXXXX); cd $W/config && git commit -qm skills && git push origin HEAD:master 2>&1 | tail -3"
	start := func() *log {
		l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/flow"}).
			add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: flow, Branch: "agent", Path: "/w/s/flow",
				BaseRef: "origin/master"}).
			proposed().approved().agent("u1", "implementer").done("u1").
			add(event.KindCommitsAdded, event.CommitsAdded{Repo: flow, Count: 1, Ahead: 1, Head: "f1"}).
			review("r1", twoFindings).
			bashIn("p1", "git push -u origin agent", "/w/s/flow", event.ToolStatusOk)
		l.saw([]Git{{Repo: flow, Head: "f1", Pushed: "f1", Hook: true, Ahead: 1}})
		l.bashIn("m1", "gh pr merge 342 --rebase", "/w/s/flow", event.ToolStatusOk)
		l.bashOut("rel1", "gh workflow run Release -f bump=patch", "/w/s/flow",
			"https://github.com/trick77/flow/actions/runs/49087524958\n")
		l.add(event.KindCourseRun, event.CourseRun{Run: "https://github.com/trick77/flow/actions/runs/49087524958",
			Conclusion: RunSuccess})
		return l
	}
	git := []Git{{Repo: flow, Head: "f1", Pushed: "f1", Hook: true, Ahead: 1}}

	l := start()
	merged := want(t, l.f.Steps(git), event.CourseStepIdMerge, event.CourseStateDone, 0)
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateDone, 0)
	l.bashOut("cfg", foreign, "/w/s/flow", "To https://github.com/trick77/claude-config.git\n   d83ba19..913a9af  HEAD -> master\n")
	steps := l.f.Steps(git)
	want(t, steps, event.CourseStepIdRelease, event.CourseStateDone, 0)
	if m := want(t, steps, event.CourseStepIdMerge, event.CourseStateDone, 0); !m.At.Equal(*merged.At) {
		t.Fatalf("the config push stamped flow's merge again: %+v", m)
	}
	if a := l.f.AwaitingTag(); a != nil || slices.ContainsFunc(steps, func(s event.CourseStep) bool { return s.Repo != "" }) {
		t.Fatalf("awaiting %+v, steps %+v", a, steps)
	}

	// Its output cut (git push -q): the push counts for flow and puts the release back, until origin's tag holds
	// the pinned tip, as it does: the release came before the push, and flow's master did not move.
	l = start()
	l.bashOut("cfg", foreign, "/w/s/flow", "")
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStatePending, 0)
	a := l.f.AwaitingTag()
	if len(a) != 1 || a[0].Repo != flow || a[0].Self || a[0].Pin != "" {
		t.Fatalf("awaiting %+v", a)
	}
	l.add(event.KindCoursePinned, event.CoursePinned{Repo: flow, Commit: "e716b345"})
	l.add(event.KindCourseTagged, event.CourseTagged{Repo: flow, Tag: "0.1.210"})
	if r := want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateDone, 0); r.At == nil || !r.At.Equal(l.at) {
		t.Fatalf("release %+v", r)
	}
	if rel := l.f.Release(); rel == nil || rel.Version != "0.1.210" || !rel.Tagged || l.f.AwaitingTag() != nil {
		t.Fatalf("release %+v, awaiting %+v", rel, l.f.AwaitingTag())
	}
}

// A push that names a repository the fold does not know yet, from a directory of the session, is a clone not found
// yet (course.repo comes after the call): it still counts as a merge, where its directory says.
func TestCourse_aPushFromAFreshCloneStillMerges(t *testing.T) {
	const flow = "trick77/flow"
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/flow"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: flow, Branch: "agent", Path: "/w/s/flow",
			BaseRef: "origin/master"})
	l.bashOut("c1", "git clone -q https://github.com/trick77/ship.git /w/s/ship && cd /w/s/ship && git commit -qam x && "+
		"git push origin HEAD:master", "/w/s/flow", "To https://github.com/trick77/ship.git\n   a..b  HEAD -> master\n")
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 0)
}

// bashIn is a shell call that ran in cwd.
func (l *log) bashIn(id, cmd, cwd string, st event.ToolStatus) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st, Cwd: cwd})
}

func repoStep(t *testing.T, steps []event.CourseStep, id event.CourseStepId, repo string) event.CourseStep {
	t.Helper()
	i := slices.IndexFunc(steps, func(s event.CourseStep) bool { return s.ID == id && s.Repo == repo })
	if i < 0 {
		t.Fatalf("%s of %q missing from %+v", id, repo, steps)
	}
	return steps[i]
}

// The incident: a session of flow cloned ship next to its worktree and merged and released there. Every command
// counts for its own repository: ship's merge leaves flow's release alone, and flow's worktree, merged long ago and
// still ahead with its branch gone, holds no merge of ship.
func TestCourse_aCloneBesideTheWorktree(t *testing.T) {
	const flow, ship = "trick77/flow", "trick77/ship"
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/flow"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: flow, Branch: "agent", Path: "/w/s/flow",
			BaseRef: "origin/master"}).
		proposed().approved().agent("u1", "implementer").done("u1").
		add(event.KindCommitsAdded, event.CommitsAdded{Repo: flow, Count: 1, Ahead: 1, Head: "f1"}).
		review("r1", twoFindings).
		bashIn("p1", "git push -u origin agent", "/w/s/flow", event.ToolStatusOk)
	l.saw([]Git{{Repo: flow, Head: "f1", Pushed: "f1", Hook: true, Ahead: 1}})
	flowGit := []Git{{Repo: flow, Head: "f1", Pushed: "f1", Hook: true, Ahead: 1}}
	if v := l.f.CheckIn("gh pr merge 317 --rebase", "/w/s/flow", flowGit); len(v.Missing) != 0 || v.Repo != "" {
		t.Fatalf("flow's merge: %+v", v)
	}
	l.bashIn("m1", "gh pr merge 317 --rebase", "/w/s/flow", event.ToolStatusOk)
	// One repository so far: no repo anywhere.
	b, _ := json.Marshal(l.f.Steps(flowGit))
	if slices.ContainsFunc(l.f.Steps(flowGit), func(s event.CourseStep) bool { return s.Repo != "" }) ||
		l.f.Pulls() != nil || l.f.Releases() != nil {
		t.Fatalf("one repository named: %s", b)
	}

	// The clone, then ship's work: a new round after flow's merge.
	l.bashIn("c1", "cd /w/s && git clone -q https://github.com/trick77/ship.git ship && cd ship && git switch -c agent",
		"/w/s/flow", event.ToolStatusOk)
	l.add(event.KindCourseRepo, event.CourseRepo{Path: "/w/s/ship", Repo: ship, Default: "master"}) // the host found it
	l.f.SelfRelease(ship, true)
	l.agent("u2", "implementer").done("u2")
	if len(l.f.Earlier()) != 1 {
		t.Fatalf("flow's cycle not kept: %+v", l.f.Earlier())
	}
	// flow's release, in the new round.
	l.bashIn("rel1", "gh workflow run Release -f bump=patch", "/w/s/flow", event.ToolStatusOk)
	l.review("r2", twoFindings)
	l.bashIn("p2", "cd /w/s/ship && git push -u origin agent", "/w/s/flow", event.ToolStatusOk)
	// flow's worktree: rebase-merged, still ahead, its branch gone on origin.
	git := []Git{{Repo: flow, Head: "f1", Hook: true, Ahead: 1}, {Repo: ship, Head: "s1", Pushed: "s1", Hook: true, Ahead: 1}}
	l.saw(git)
	steps := l.f.Steps(git)
	want(t, []event.CourseStep{repoStep(t, steps, event.CourseStepIdGate, ship)}, event.CourseStepIdGate, event.CourseStateDone, 0)
	want(t, []event.CourseStep{repoStep(t, steps, event.CourseStepIdRelease, flow)}, event.CourseStepIdRelease, event.CourseStateDone, 0)
	if v := l.f.CheckIn("cd /w/s/ship && gh pr merge 128 --rebase", "/w/s/flow", git); len(v.Missing) != 0 || v.Repo != ship {
		t.Fatalf("ship's first merge: %+v", v)
	}
	l.bashIn("m2", "cd /w/s/ship && gh pr merge 128 --rebase", "/w/s/flow", event.ToolStatusOk)

	// More commits of the orchestrator's own in ship, pushed.
	l.bashIn("c2", "cd /w/s/ship && git commit -qam more", "/w/s/flow", event.ToolStatusOk)
	l.bashIn("p3", "cd /w/s/ship && git push", "/w/s/flow", event.ToolStatusOk)
	git = []Git{{Repo: flow, Head: "f1", Hook: true, Ahead: 1}, {Repo: ship, Head: "s3", Pushed: "s3", Hook: true, Ahead: 2}}
	l.saw(git)
	if v := l.f.CheckIn("cd /w/s/ship && gh pr merge 130 --rebase", "/w/s/flow", git); len(v.Missing) != 0 {
		t.Fatalf("ship's merge held by flow's gate: %+v", v)
	}
	// Not knowing where it runs, the guard reads every repository's gate, but flow's merged HEAD counts no more.
	if v := l.f.CheckIn("gh pr merge 130 --rebase", "", git); len(v.Missing) != 0 {
		t.Fatalf("strict check: %v", v.Missing)
	}
	moved := []Git{{Repo: flow, Head: "f2", Hook: true, Ahead: 2}, git[1]}
	if v := l.f.CheckIn("gh pr merge 130 --rebase", "", moved); !slices.Contains(v.Missing, event.CourseStepIdGate) {
		t.Fatalf("strict check with flow moved on: %v", v.Missing)
	}
	l.f.CheckIn("cd /w/s/ship && gh pr merge 130 --rebase", "/w/s/flow", git)
	l.bashIn("m3", "cd /w/s/ship && gh pr merge 130 --rebase", "/w/s/flow", event.ToolStatusOk)

	steps = l.f.Steps(git)
	var ids []string
	for _, s := range steps {
		ids = append(ids, string(s.ID)+"@"+s.Repo)
	}
	wantIDs := []string{"plan@", "plan_check@", "units@", "code_review@", "gate@" + flow, "merge@" + flow,
		"release@" + flow, "gate@" + ship, "merge@" + ship, "release@" + ship}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("steps %q, want %q", ids, wantIDs)
	}
	if r := repoStep(t, steps, event.CourseStepIdRelease, flow); r.State != event.CourseStateDone {
		t.Fatalf("flow's release after ship's merge: %+v", r)
	}
	if r := repoStep(t, steps, event.CourseStepIdRelease, ship); r.State != event.CourseStateCi {
		t.Fatalf("ship's release: %+v", r)
	}
	if m := repoStep(t, steps, event.CourseStepIdMerge, ship); m.State != event.CourseStateDone || m.Pr != 130 {
		t.Fatalf("ship's merge: %+v", m)
	}
	if m := repoStep(t, steps, event.CourseStepIdMerge, flow); m.State != event.CourseStatePending {
		t.Fatalf("flow's merge in ship's round: %+v", m)
	}
	if got := l.f.AwaitingTag(); len(got) != 1 || got[0].Repo != ship || !got[0].Merged.Equal(l.at) || got[0].Pin != "" {
		t.Fatalf("awaiting %+v", got)
	}
	l.add(event.KindCoursePinned, event.CoursePinned{Repo: ship, Commit: "m130"})
	if got := l.f.AwaitingTag(); len(got) != 1 || got[0].Pin != "m130" {
		t.Fatalf("awaiting after the pin %+v", got)
	}
	pulls := l.f.Pulls()
	if len(pulls) != 1 || pulls[0].Repo != ship || pulls[0].Number != 130 || pulls[0].MergedAt == nil {
		t.Fatalf("pulls %+v", pulls)
	}
	rels := l.f.Releases()
	if len(rels) != 1 || rels[0].Repo != flow {
		t.Fatalf("releases %+v", rels)
	}
	for _, s := range l.f.Spans() {
		if slices.Contains(repoSteps, s.Step) && s.Repo == "" {
			t.Fatalf("a %s span names no repository: %+v", s.Step, l.f.Spans())
		}
	}
	if !slices.ContainsFunc(l.f.Spans(), func(s event.CourseSpan) bool {
		return s.Step == event.CourseStepIdMerge && s.Repo == ship
	}) {
		t.Fatalf("no merge span of ship: %+v", l.f.Spans())
	}

	// The tag CI made holds the merge: done.
	l.add(event.KindCourseTagged, event.CourseTagged{Repo: ship, Tag: "v0.1.200"})
	at := l.at
	steps = l.f.Steps(git)
	if r := repoStep(t, steps, event.CourseStepIdRelease, ship); r.State != event.CourseStateDone || r.At == nil || !r.At.Equal(at) {
		t.Fatalf("ship's release after the tag: %+v", r)
	}
	if l.f.Tagged(ship, "v0.1.201", at) || l.f.AwaitingTag() != nil {
		t.Fatal("tagged twice")
	}
	if rels := l.f.Releases(); len(rels) != 2 || rels[1].Repo != ship || rels[1].Version != "v0.1.200" {
		t.Fatalf("releases %+v", rels)
	}
	// It all goes on the wire with the repo fields, and the first repository's pull and release stay where they were.
	b, err := json.Marshal(event.CourseUpdated{Steps: steps, Spans: l.f.Spans(), Pull: l.f.Pull(), Release: l.f.Release(),
		Pulls: l.f.Pulls(), Releases: l.f.Releases()})
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Steps    []map[string]any `json:"steps"`
		Release  map[string]any   `json:"release"`
		Releases []map[string]any `json:"releases"`
	}
	if err := json.Unmarshal(b, &wire); err != nil {
		t.Fatal(err)
	}
	if wire.Steps[4]["repo"] != flow || wire.Steps[0]["repo"] != nil || wire.Release["repo"] != nil ||
		wire.Releases[1]["repo"] != ship || wire.Releases[1]["version"] != "v0.1.200" {
		t.Fatalf("wire %s", b)
	}
}

// A merge in one repository is checked against that repository's gate alone; the code review is the session's.
func TestCheckIn_onlyTheTargetsGate(t *testing.T) {
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/a"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a", Branch: "x", Path: "/w/s/a", BaseRef: "origin/master"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/b", Branch: "x", Path: "/w/s/b", BaseRef: "origin/master"}).
		proposed().approved().agent("u1", "implementer").done("u1")
	git := []Git{{Repo: "o/a", Head: "a1", Pushed: "a1", Hook: true, Ahead: 1}, {Repo: "o/b", Head: "b1", Hook: true, Ahead: 1}}
	if v := l.f.CheckIn("gh pr merge 1", "/w/s/a", git); !slices.Equal(v.Missing, []event.CourseStepId{event.CourseStepIdCodeReview}) {
		t.Fatalf("before the review: %+v", v)
	}
	l.review("r1", twoFindings)
	for _, c := range []struct {
		cmd, cwd string
		gate     bool
		repo     string
	}{
		{"gh pr merge 1", "/w/s/a", false, "o/a"},
		{"gh pr merge 1", "/w/s/b", true, "o/b"},
		{"cd ../b && gh pr merge 1", "/w/s/a", true, "o/b"},
		{"gh pr merge 1 -R o/b", "/w/s/a", true, "o/b"},
		{"gh pr merge 1 -R O/A", "/w/s/b", false, "o/a"},                      // gh takes any case
		{"gh pr merge 1 -R o/c", "/w/s/a", true, "o/b"},                       // no repository of the session: strict
		{"gh pr merge 1 -R $R", "/w/s/a", true, "o/b"},                        // named at run time: strict
		{"gh pr merge \"$URL\"", "/w/s/a", true, "o/b"},                       // a pull request at run time: strict
		{"gh pr merge https://github.com/o/a/pull/1", "/w/s/b", false, "o/a"}, // its URL names a
		{"gh pr merge 1; cd ../b && gh pr merge 2", "/w/s/a", true, "o/b"},    // two repositories: strict
		{"gh pr merge 1 && gh pr merge 2 -R o/a", "/w/s/a", false, "o/a"},     // twice the same
		{"gh pr merge 1", "", true, "o/b"},                                    // unknown: every repository's gate
		{"gh pr merge 1", "/w/s", true, "o/b"},                                // the session directory itself: no repository's
		{"pushd ../b && gh pr merge 1", "/w/s/a", true, "o/b"},
		{"GH_REPO=o/b gh pr merge 1", "/w/s/a", true, "o/b"},
		{"(cd ../b && git status); gh pr merge 1", "/w/s/a", false, "o/a"},
	} {
		v := l.f.CheckIn(c.cmd, c.cwd, git)
		if slices.Contains(v.Missing, event.CourseStepIdGate) != c.gate || v.Repo != c.repo ||
			slices.Contains(v.Missing, event.CourseStepIdCodeReview) {
			t.Errorf("%s in %q: %+v", c.cmd, c.cwd, v)
		}
	}
	// The refusal of b's merge is b's: a's merge stands untouched.
	l.add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 1", Missing: []event.CourseStepId{event.CourseStepIdGate},
		Head: "b1", Repo: "o/b"})
	steps := l.f.Steps(git)
	if s := repoStep(t, steps, event.CourseStepIdMerge, "o/b"); s.State != event.CourseStateRefused {
		t.Fatalf("b's merge %+v", s)
	}
	if s := repoStep(t, steps, event.CourseStepIdGate, "o/b"); s.State != event.CourseStateMissing {
		t.Fatalf("b's gate %+v", s)
	}
	if s := repoStep(t, steps, event.CourseStepIdMerge, "o/a"); s.State != event.CourseStatePending {
		t.Fatalf("a's merge %+v", s)
	}
	if !slices.ContainsFunc(l.f.Backs(git), func(b event.CourseBack) bool { return b.To == event.CourseStepIdGate && b.Open }) {
		t.Fatalf("backs %+v", l.f.Backs(git))
	}
}

// A push's start knows only where the shell stood last; its end's cwd tells where it ran: the gate's pass and its
// running state move to that repository.
func TestCourse_aPushCountsWhereItEnded(t *testing.T) {
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/a"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a", Branch: "x", Path: "/w/s/a", BaseRef: "origin/master"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/b", Branch: "x", Path: "/w/s/b", BaseRef: "origin/master"}).
		proposed().approved().agent("u1", "implementer").done("u1").
		bashIn("c1", "cd \"$B\"", "/w/s/a", event.ToolStatusOk) // where the shell went is not known
	git := []Git{{Repo: "o/a", Head: "a1", Hook: true, Ahead: 1}, {Repo: "o/b", Head: "b1", Hook: true, Ahead: 1}}
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "p1", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git push -u origin x"})
	if s := want(t, l.f.Steps(git), event.CourseStepIdGate, event.CourseStateRunning, 1); s.Repo != "" {
		t.Fatalf("the guess: %+v", s)
	}
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "p1", Status: event.ToolStatusOk, Cwd: "/w/s/b"})
	steps := l.f.Steps(git)
	if s := repoStep(t, steps, event.CourseStepIdGate, "o/b"); s.State != event.CourseStateRunning {
		t.Fatalf("b's gate %+v", s)
	}
	if s := repoStep(t, steps, event.CourseStepIdGate, "o/a"); s.State == event.CourseStateRunning {
		t.Fatalf("a's gate %+v", s)
	}
	var gates []string
	for _, s := range l.f.Spans() {
		if s.Step == event.CourseStepIdGate {
			if s.End == nil {
				t.Fatalf("open pass %+v", s)
			}
			gates = append(gates, s.Repo)
		}
	}
	if !slices.Equal(gates, []string{"o/b"}) {
		t.Fatalf("gate passes of %q", gates)
	}
}

// A repository whose own CI releases it says so on its release step from the moment the host knows, before the merge
// too; the step's state still waits for the merge to read ci. Another repository's release says nothing.
func TestCourse_aSelfReleasingRepositorySaysSoBeforeTheMerge(t *testing.T) {
	l := newLog(t).add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/r", Branch: "x", Path: "/w/s/r",
		BaseRef: "origin/master"}).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
	if s := want(t, l.f.Steps(nil), event.CourseStepIdRelease, event.CourseStatePending, 0); s.SelfRelease {
		t.Fatalf("self release before the host knew: %+v", s)
	}
	l.f.SelfRelease("o/r", true)
	if s := want(t, l.f.Steps(nil), event.CourseStepIdRelease, event.CourseStatePending, 0); !s.SelfRelease {
		t.Fatalf("release before the merge %+v", s)
	}
	l.review("r", twoFindings).bash("m", "gh pr merge 12 --rebase", event.ToolStatusOk)
	if s := want(t, l.f.Steps(nil), event.CourseStepIdRelease, event.CourseStateCi, 0); !s.SelfRelease {
		t.Fatalf("release after the merge %+v", s)
	}
	l.f.SelfRelease("o/r", false)
	if s := want(t, l.f.Steps(nil), event.CourseStepIdRelease, event.CourseStatePending, 0); s.SelfRelease {
		t.Fatalf("self release kept after the workflows said otherwise: %+v", s)
	}

	l = twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1")
	l.f.SelfRelease("o/b", true)
	l.bashIn("pb", "git push -u origin x", "/w/s/b", event.ToolStatusOk)
	l.bashIn("pa", "git push -u origin x", "/w/s/a", event.ToolStatusOk)
	steps := l.f.Steps(nil)
	if s := repoStep(t, steps, event.CourseStepIdRelease, "o/b"); !s.SelfRelease || s.State != event.CourseStatePending {
		t.Fatalf("b's release before its merge %+v", s)
	}
	if s := repoStep(t, steps, event.CourseStepIdRelease, "o/a"); s.SelfRelease {
		t.Fatalf("a's release %+v", s)
	}
}

func twoTrees(t *testing.T) *log {
	return newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/a"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a", Branch: "x", Path: "/w/s/a", BaseRef: "origin/master"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/b", Branch: "x", Path: "/w/s/b", BaseRef: "origin/master"})
}

// A merge the guard cannot place is refused on the first repository lacking a stamp, named with its HEAD: that
// repository's merge shows the refusal, and the owner's override of that HEAD lets the same command on to the next.
func TestCheckIn_anUnplacedMergeNamesItsRepository(t *testing.T) {
	l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings)
	git := []Git{{Repo: "o/a", Head: "a1", Hook: true, Ahead: 1}, {Repo: "o/b", Head: "b1", Hook: true, Ahead: 1}}
	const cmd = "gh pr merge \"$URL\""
	v := l.f.CheckIn(cmd, "/w/s/a", git)
	if v.Repo != "o/a" || v.Head != "a1" || !slices.Equal(v.Missing, []event.CourseStepId{event.CourseStepIdGate}) {
		t.Fatalf("first refusal %+v", v)
	}
	l.add(event.KindCourseRefused, event.CourseRefused{Command: cmd, Missing: v.Missing, Head: v.Head, Repo: v.Repo})
	// a is the first repository, alone in the cycle so far: its merge is the course's own.
	if s := repoStep(t, l.f.Steps(git), event.CourseStepIdMerge, ""); s.State != event.CourseStateRefused || s.Commit != "a1" {
		t.Fatalf("a's merge %+v", s)
	}
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: "a1"})
	v = l.f.CheckIn(cmd, "/w/s/a", git)
	if v.Repo != "o/b" || v.Head != "b1" {
		t.Fatalf("after a's override %+v", v)
	}
	l.add(event.KindCourseRefused, event.CourseRefused{Command: cmd, Missing: v.Missing, Head: v.Head, Repo: v.Repo})
	steps := l.f.Steps(git)
	if s := repoStep(t, steps, event.CourseStepIdMerge, "o/b"); s.State != event.CourseStateRefused || s.Commit != "b1" {
		t.Fatalf("b's merge %+v", s)
	}
	l.add(event.KindCourseOverridden, event.CourseOverridden{Head: "b1"})
	if v := l.f.CheckIn(cmd, "/w/s/a", git); len(v.Missing) != 0 {
		t.Fatalf("both overridden, still %+v", v)
	}
}

// A push merges when it lands on the default branch of its own repository; where that is not known, on any default.
func TestCourse_aPushMergesOnlyOnItsRepositorysDefault(t *testing.T) {
	l := newLog(t)
	l.f.Defaults = nil // from the log alone
	l.add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/a"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a", Branch: "x", Path: "/w/s/a", BaseRef: "origin/master"}).
		add(event.KindCourseRepo, event.CourseRepo{Path: "/w/s/b", Repo: "o/b", Default: "main"})
	for _, c := range []struct {
		cmd, cwd string
		merge    bool
	}{
		{"git push origin HEAD:master", "/w/s/a", true},
		{"git push origin HEAD:main", "/w/s/a", false},
		{"cd ../b && git push origin HEAD:master", "/w/s/a", false}, // b's default is main
		{"cd ../b && git push origin HEAD:main", "/w/s/a", true},
		{"git -C /w/s/b push origin HEAD:main", "/w/s/a", true},
		{"cd \"$X\" && git push origin HEAD:main", "/w/s/a", true}, // not known where: any default
		{"git push origin HEAD:master", "", true},
		{"pushd ../b && git push origin HEAD:main", "/w/s/a", true},
		{"git --git-dir ../b/.git push origin HEAD:main", "/w/s/a", true},
		{"GIT_DIR=../b/.git git push origin HEAD:main", "/w/s/a", true},
		{"env -C ../b git push origin HEAD:main", "/w/s/a", true},
	} {
		m, ok := l.f.merging(c.cmd, c.cwd, true)
		if (ok && m.DefaultPush) != c.merge {
			t.Errorf("%s in %q: %+v %v", c.cmd, c.cwd, m, ok)
		}
	}
	// The guard reads it the same: b's push to master is no merge, so nothing is checked.
	if v := l.f.CheckIn("cd /w/s/b && git push origin HEAD:master", "/w/s/a", nil); v.Merge {
		t.Fatalf("b's push to master guarded as a merge: %+v", v)
	}
}

// A push's hooks may be off by what stands outside its own segment: the environment in front of it, or a git config
// before it in the line. The guard holds it on the gate, even pushed.
func TestCheckIn_hooksOffByConfiguration(t *testing.T) {
	l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings)
	git := []Git{{Repo: "o/a", Head: "a1", Pushed: "a1", Hook: true, Ahead: 1}}
	const env = "GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=core.hooksPath GIT_CONFIG_VALUE_0=/dev/null "
	for _, c := range []struct {
		cmd      string
		noVerify bool
	}{
		{env + "git push origin feature", true},
		{"git config core.hooksPath /dev/null && git push origin feature", true},
		{env + "git push origin HEAD:master", true},
		{"git config user.name x && git push origin feature", false},
	} {
		if m, _ := l.f.merging(c.cmd, "/w/s/a", true); m.NoVerify != c.noVerify {
			t.Errorf("%s: %+v, want NoVerify %v", c.cmd, m, c.noVerify)
		}
		v := l.f.CheckIn(c.cmd, "/w/s/a", git)
		if v.Merge != c.noVerify || slices.Contains(v.Missing, event.CourseStepIdGate) != c.noVerify {
			t.Errorf("%s: %+v, want held on the gate: %v", c.cmd, v, c.noVerify)
		}
	}
}

// A push that names no branch sends the one checked out: it merges from a clone on its default branch, not from a
// worktree on the session's.
func TestCourse_aBarePushMergesFromTheDefaultBranch(t *testing.T) {
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/a"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a", Branch: "agent", Path: "/w/s/a", BaseRef: "origin/master"}).
		add(event.KindCourseRepo, event.CourseRepo{Path: "/w/s/b", Repo: "o/b", Default: "main"}).
		proposed().approved().agent("u1", "implementer").done("u1")
	git := []Git{{Repo: "o/a", Dir: "/w/s/a", Branch: "agent", Head: "a1", Hook: true, Ahead: 1},
		{Repo: "o/b", Dir: "/w/s/b", Branch: "main", Head: "b1", Hook: true, Ahead: 1}}
	l.saw(git)
	for _, c := range []struct {
		cmd, cwd string
		merge    bool
	}{
		{"git push", "/w/s/a", false},
		{"git push", "/w/s/b/sub", true},
		{"git push origin HEAD 2>&1 | tail -3", "/w/s/b", true},
		{"git push -u origin @", "/w/s/b", true},
		{"cd ../b && git commit -qam x && git push", "/w/s/a", true},
		{"git -C /w/s/b push", "/w/s/a", true},
		{"out=$(git push)", "/w/s/b", true},
		{"git push --dry-run", "/w/s/b", false},
		{"git push --tags", "/w/s/b", false},
		{"git checkout a.go && git push", "/w/s/b", true},
		{"cd /srv/a && git push", "/w/s/a", true}, // in no worktree or clone: nobody read its branch
		{"cd /srv/a && git switch -c x && git push", "/w/s/a", false},
		{"git checkout agent && git push", "/w/s/b", false}, // a branch a worktree stands on
		{"git push origin HEAD --tags", "/w/s/b", true},
		{"git push -o ci.skip origin", "/w/s/b", true},
		{"git push origin --push-option ci.skip", "/w/s/b", true},
		{"git push -o ci.skip origin feature", "/w/s/b", false},
		{"git checkout master && git merge agent && cd backend && git push", "/w/s/a", true},
		{"git checkout -b x && cd sub && git push", "/w/s/b", false},
		{"git checkout - && git push", "/w/s/a", true},
		{"git switch @{-1} && git push", "/w/s/a", true},
		{"git checkout --track origin/master && git push", "/w/s/a", true},
		{"git checkout -t origin/feature && git push", "/w/s/b", false},
		{"git switch --create=x && git push", "/w/s/b", false},
		{"out=$(git checkout main && git push 2>&1); echo \"$out\"", "/w/s/a", true},
		{"out=$(git checkout - && git push)", "/w/s/a", true},
		{"cd /w/s/a && out=$(git push)", "/w/s/b", false},
		{"out=$(cd ../b && git push)", "/w/s/a", true},
		{"out=$(git -C ../b push)", "/w/s/a", true},
		{"root=$(cd .. && pwd); git push", "/w/s/a", false},
		{"(cd ui && npm test) && git push", "/w/s/a", false},
		{"pushd ../b && out=$(git push)", "/w/s/a", true},
		{"out=$(pushd ../b && git push)", "/w/s/a", true},
		{"out=$(GIT_DIR=../b/.git git push)", "/w/s/a", true},
		{"out=$(GH_TOKEN=x git push)", "/w/s/a", false},
	} {
		v := l.f.CheckIn(c.cmd, c.cwd, git)
		if v.Merge != c.merge || v.Merge && len(v.Missing) == 0 {
			t.Errorf("%s in %q: %+v, want a merge held: %v", c.cmd, c.cwd, v, c.merge)
		}
	}
	if v := l.f.CheckIn("git push", "/w/s/b", git); v.Repo != "o/b" {
		t.Errorf("repository %q", v.Repo)
	}
}

// What git printed tells which branch a bare push took, whatever is checked out when the log is read again.
func TestCourse_aBarePushsOutputNamesTheBranch(t *testing.T) {
	for out, merged := range map[string]event.CourseState{
		"To https://github.com/o/a.git\n   a1..a2  master -> master\n":         event.CourseStateDone,
		"To https://github.com/o/a.git\n * [new branch]      agent -> agent\n": event.CourseStatePending,
	} {
		l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/a"}).
			add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a", Branch: "agent", Path: "/w/s/a", BaseRef: "origin/master"}).
			proposed().approved().agent("u1", "implementer").done("u1").bashOut("p1", "git push", "/w/s/a", out)
		if s := repoStep(t, l.f.Steps(nil), event.CourseStepIdMerge, ""); s.State != merged {
			t.Errorf("%q: merge %s, want %s", out, s.State, merged)
		}
	}
}

// An implementer and a review whose agent process died get no tool.finished: their turn's end closes them, or the next
// host's start where the end does not tell of it, so the unit after the merge opens the next round and needs a review of
// its own.
func TestCourse_aLostTurnEndsItsUnits(t *testing.T) {
	for _, tc := range []struct {
		end     event.TurnEnded
		resumed bool
	}{
		{end: event.TurnEnded{Outcome: event.TurnOutcomeLost}},
		{end: event.TurnEnded{Outcome: event.TurnOutcomeError, ErrorCode: "adapter_exited"}},
		{end: event.TurnEnded{Outcome: event.TurnOutcomeInterrupted}, resumed: true},
		{end: event.TurnEnded{Outcome: event.TurnOutcomeCompleted}, resumed: true},
	} {
		end := tc.end
		l := newLog(t).proposed().approved().agent("u0", "implementer").done("u0").agent("u1", "implementer")
		l.add(event.KindTurnEnded, end)
		if tc.resumed {
			l.add(event.KindSessionResumed, event.SessionResumed{Reason: event.ResumeReasonMessage})
		}
		if l.f.unitRuns() || len(l.f.runs) > 0 {
			t.Errorf("%+v: a unit still runs", end)
			continue
		}
		l.review("r1", twoFindings).bash("m1", "gh pr merge 1", event.ToolStatusOk).agent("u2", "implementer").done("u2")
		if len(l.f.Earlier()) != 1 {
			t.Fatalf("%+v: no new round after the merge", end)
		}
		git := []Git{{Repo: "o/r", Head: "c2", Pushed: "c2", Hook: true, Ahead: 1}}
		if v := l.f.CheckIn("gh pr merge 2", "", git); !slices.Contains(v.Missing, event.CourseStepIdCodeReview) {
			t.Fatalf("%+v: the next round merges on the last one's review: %+v", end, v)
		}
	}
	// A turn that ends by itself leaves a background unit running.
	l := newLog(t).proposed().approved().agent("u0", "implementer").done("u0").agent("u1", "implementer").turnEnded()
	if !l.f.unitRuns() {
		t.Fatal("a completed turn ended a unit that still runs")
	}
}

// A create_session call open when its agent process died may still make its session: Flow carries it on. The unit runs
// until the session it made reported or the call was refused, and a session created anew takes its own call, not the
// lost one.
func TestCourse_aCreateLostWithItsTurn(t *testing.T) {
	lost := func(t *testing.T) *log {
		l := newLog(t).proposed().approved().add(event.KindToolStarted, event.ToolStarted{ToolID: "c1",
			Name: "mcp__flow__create_session", Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "unit"})})
		l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeLost})
		l.add(event.KindSessionResumed, event.SessionResumed{Reason: event.ResumeReasonMessage})
		want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
		return l
	}
	started := func(id string) event.ChildStarted { return event.ChildStarted{Session: id} }
	reported := func(id string) event.ChildReported {
		return event.ChildReported{Session: id, Outcome: event.ReportOutcomeDone}
	}
	t.Run("made after all", func(t *testing.T) {
		l := lost(t).add(event.KindChildStarted, started("S"))
		want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
		l.add(event.KindChildReported, reported("S"))
		want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
	})
	t.Run("refused", func(t *testing.T) {
		l := lost(t).add(event.KindToolFinished, event.ToolFinished{ToolID: "c1", Status: event.ToolStatusError})
		if l.f.unitRuns() {
			t.Error("the refused create still runs")
		}
	})
	t.Run("created anew", func(t *testing.T) {
		l := lost(t).session("c2", "S", "").add(event.KindToolFinished,
			event.ToolFinished{ToolID: "c2", Status: event.ToolStatusOk}).add(event.KindChildReported, reported("S"))
		want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateRunning, 1)
		l.add(event.KindChildStarted, started("S1")).add(event.KindChildReported, reported("S1"))
		want(t, l.f.Steps(nil), event.CourseStepIdUnits, event.CourseStateDone, 1)
	})
	// A further review beside the session still being made sees none of its commits: it pays no debt.
	t.Run("holds the merge", func(t *testing.T) {
		l := builtLog(t).review("r1", result(12)).add(event.KindToolStarted, event.ToolStarted{ToolID: "c1",
			Name: "mcp__flow__create_session", Kind: event.ToolKindMCP, Input: raw(map[string]string{"prompt": "fix"})}).
			fix("f1").add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeLost}).review("r2", result(1))
		if v := l.f.CheckIn("gh pr merge 1", "", pushed); !slices.Contains(v.Missing, event.CourseStepIdCodeReview) {
			t.Errorf("the merge runs beside the session still being made: %+v", v)
		}
	})
}

// The course's HEAD is the first repository's, also while another one has commits of its own and the first none.
func TestCourse_theHeadIsTheFirstRepositorys(t *testing.T) {
	l := twoTrees(t)
	if h := l.f.Head([]Git{{Repo: "o/a", Head: "a1"}, {Repo: "o/b", Head: "b1", Ahead: 2}}); h != "a1" {
		t.Fatalf("head %q", h)
	}
}

// A merge takes the HEAD the guard let through for it, not one it refused, and only once.
func TestCourse_aMergeTakesTheHeadLetThrough(t *testing.T) {
	l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings)
	if v := l.f.CheckIn("gh pr merge 1", "/w/s/b", []Git{{Repo: "o/b", Head: "b9", Hook: true, Ahead: 1}}); len(v.Missing) == 0 {
		t.Fatal("an unpushed HEAD let through")
	}
	l.f.SawGit([]Git{{Repo: "o/b", Head: "b3", Pushed: "b3", Hook: true, Ahead: 1}}, l.at)
	l.bashIn("m1", "gh pr merge 1", "/w/s/b", event.ToolStatusOk)
	if h := l.f.mergedHeads["o/b"]; h != "b3" {
		t.Fatalf("took %q after a refusal", h)
	}
	b4 := []Git{{Repo: "o/b", Head: "b4", Pushed: "b4", Hook: true, Ahead: 1}}
	if v := l.f.CheckIn("gh pr merge 2", "/w/s/b", b4); len(v.Missing) != 0 {
		t.Fatalf("refused %+v", v)
	}
	l.f.SawGit(b4, l.at)
	l.bashIn("m2", "gh pr merge 2", "/w/s/b", event.ToolStatusOk)
	b5 := []Git{{Repo: "o/b", Head: "b5", Pushed: "b5", Hook: true, Ahead: 1}}
	l.f.SawGit(b5, l.at)
	l.bashIn("m3", "gh pr merge 3", "/w/s/b", event.ToolStatusOk) // no check logged for it
	if h := l.f.mergedHeads["o/b"]; h != "b5" {
		t.Fatalf("the third merge took %q", h)
	}
}

// A push's end in another repository holds its gate running until a git read that began after it.
func TestCourse_aReadBeforeThePushEndedSaysNothing(t *testing.T) {
	l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").
		bashIn("c1", "cd ../b", "/w/s/a", event.ToolStatusOk).
		bashIn("p1", "git push", "/w/s/b", event.ToolStatusOk)
	end := l.at
	git := []Git{{Repo: "o/a", Head: "a1"}, {Repo: "o/b", Head: "b1", Hook: true, Ahead: 1}}
	l.f.SawGit(git, end.Add(-time.Second))
	if s := repoStep(t, l.f.Steps(git), event.CourseStepIdGate, "o/b"); s.State != event.CourseStateRunning {
		t.Fatalf("a read from before the push's end: %+v", s)
	}
	l.f.SawGit(git, end.Add(time.Second))
	if s := repoStep(t, l.f.Steps(git), event.CourseStepIdGate, "o/b"); s.State == event.CourseStateRunning {
		t.Fatalf("a read after it: %+v", s)
	}
}

// A running gate in another repository tells since when: the earliest push still running, then the last one's start
// until git is read again.
func TestCourse_anothersRunningGateHasItsStart(t *testing.T) {
	l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").
		bashIn("c1", "cd ../b", "/w/s/a", event.ToolStatusOk)
	git := []Git{{Repo: "o/a", Head: "a1"}, {Repo: "o/b", Head: "b1", Hook: true, Ahead: 1}}
	push := func(id string) time.Time {
		l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash,
			Command: "git push"})
		return l.at
	}
	end := func(id string) {
		l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Cwd: "/w/s/b"})
	}
	since := func(name string, start time.Time) {
		t.Helper()
		s := repoStep(t, l.f.Steps(git), event.CourseStepIdGate, "o/b")
		if s.State != event.CourseStateRunning || s.At == nil || !s.At.Equal(start) {
			t.Errorf("%s: gate %+v, want running since %v", name, s, start)
		}
	}
	first := push("p1")
	second := push("p2")
	since("two pushes running", first)
	end("p1")
	since("the later one still running", second)
	end("p2")
	since("ended, git not read since", second)
}

// A refusal that missed the code review stands by the review as shown, in the first repository and another alike: an
// off or none one holds it only while there is work, shown as missing then.
func TestCourse_aRefusalForTheReviewClosesAlikeInEveryRepository(t *testing.T) {
	for _, c := range []struct {
		review event.CourseState
		work   bool
		want   event.CourseState
	}{
		{event.CourseStateDone, false, event.CourseStatePending},
		{event.CourseStateDone, true, event.CourseStatePending},
		{event.CourseStateOff, false, event.CourseStatePending},
		{event.CourseStateNone, false, event.CourseStatePending},
		{event.CourseStateOff, true, event.CourseStateRefused},
		{event.CourseStatePending, false, event.CourseStateRefused},
		{event.CourseStateRunning, false, event.CourseStateRefused},
		{event.CourseStateStale, false, event.CourseStateRefused},
	} {
		for _, repo := range []string{"o/a", "o/b"} {
			l := twoTrees(t).proposed().approved().
				bashIn("p1", "git push -u origin x", "/w/s/b", event.ToolStatusOk).
				add(event.KindCourseRefused, event.CourseRefused{Command: "gh pr merge 1", Repo: repo, Head: "h1",
					Missing: []event.CourseStepId{event.CourseStepIdCodeReview}})
			l.f.steps[event.CourseStepIdCodeReview].state = c.review
			git := []Git{{Repo: "o/a", Head: "h1"}, {Repo: "o/b", Head: "h1"}}
			if c.work {
				git[0].Ahead, git[1].Ahead = 1, 1
			}
			if s := repoStep(t, l.f.Steps(git), event.CourseStepIdMerge, repo); s.State != c.want {
				t.Errorf("review %s, work %v: %s's merge %s, want %s", c.review, c.work, repo, s.State, c.want)
			}
		}
	}
}

// The round is over only when every repository of the cycle with commits of its own merged.
func TestCourse_theRoundWaitsForEveryRepository(t *testing.T) {
	l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings)
	l.f.SawGit([]Git{{Repo: "o/a", Head: "a1", Pushed: "a1", Hook: true, Ahead: 1},
		{Repo: "o/b", Head: "b1", Pushed: "b1", Hook: true, Ahead: 1}}, l.at)
	l.bashIn("m1", "gh pr merge 1", "/w/s/b", event.ToolStatusOk).agent("u2", "implementer").done("u2")
	if n := len(l.f.Earlier()); n != 0 {
		t.Fatalf("a's commits not merged, yet %d cycles closed", n)
	}
	l.bashIn("m2", "gh pr merge 2", "/w/s/a", event.ToolStatusOk).agent("u3", "implementer")
	if n := len(l.f.Earlier()); n != 1 {
		t.Fatalf("both merged, %d cycles closed", n)
	}
}

// A repository's gate keeps its pass after that repository's merge, while its worktree's pushed ref is gone; a HEAD
// other than the merged one decides the gate as before. Its push's end is not tellable live as the one that passed
// the kept commit: the kept gate carries no time.
func TestCourse_aGateKeptAfterItsRepositorysMerge(t *testing.T) {
	l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings).
		bashIn("p1", "git push -u origin x", "/w/s/b", event.ToolStatusOk)
	both := []Git{{Repo: "o/a", Head: "a1", Pushed: "a1", Hook: true, Ahead: 1},
		{Repo: "o/b", Head: "b1", Pushed: "b1", Hook: true, Ahead: 1}}
	l.saw(both)
	l.bashIn("m1", "gh pr merge 1", "/w/s/b", event.ToolStatusOk)
	gone := []Git{{Repo: "o/a", Head: "a1", Pushed: "a1", Hook: true, Ahead: 1},
		{Repo: "o/b", Head: "b1", Hook: true, Ahead: 1}} // b's merged branch's ref deleted
	s := repoStep(t, l.f.Steps(gone), event.CourseStepIdGate, "o/b")
	if s.State != event.CourseStateDone || s.Commit != "b1" || s.At != nil {
		t.Fatalf("b's gate %+v, want b1 without a time", s)
	}
	// a merged nothing: its gate reads git as ever.
	if s := repoStep(t, l.f.Steps(gone), event.CourseStepIdGate, "o/a"); s.State != event.CourseStateDone ||
		s.Commit != "a1" {
		t.Fatalf("a's gate %+v", s)
	}
	moved := []Git{{Repo: "o/a", Head: "a1", Pushed: "a1", Hook: true, Ahead: 1},
		{Repo: "o/b", Head: "b2", Hook: true, Ahead: 1}}
	if s := repoStep(t, l.f.Steps(moved), event.CourseStepIdGate, "o/b"); s.State != event.CourseStatePending {
		t.Fatalf("b at another HEAD: %+v", s)
	}
}

// Another repository's kept gate follows its last push call too: a commit after it takes the pass back for a replay;
// with nothing since, the replay keeps done at that push's end.
func TestCourse_aRepositorysGateKeptOnlyForItsLastPush(t *testing.T) {
	for _, c := range []struct {
		name  string
		after bool // a commit after the push
	}{
		{"nothing after the push", false},
		{"a commit after the push", true},
	} {
		l := twoTrees(t).proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings).
			bashIn("p1", "git push -u origin x", "/w/s/b", event.ToolStatusOk)
		end := l.at
		if c.after {
			l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/b", Count: 1, Ahead: 1, Head: "b2"})
		}
		l.bashIn("m1", "gh pr merge 1", "/w/s/b", event.ToolStatusOk)
		f := New()
		f.Defaults = []string{"master"}
		for _, e := range l.events {
			f.Apply(e)
		}
		f.Recovered()
		s := repoStep(t, f.Steps(nil), event.CourseStepIdGate, "o/b")
		if c.after {
			if s.State != event.CourseStatePending || s.At != nil {
				t.Fatalf("%s: b's gate %+v, want no pass", c.name, s)
			}
			continue
		}
		if s.State != event.CourseStateDone || s.At == nil || !s.At.Equal(end) {
			t.Fatalf("%s: b's gate %+v, want done at %v", c.name, s, end)
		}
	}
}

// The shell stands where the last call's cd left it: a push's start counts there.
func TestCourse_theShellStaysWhereACallMovedIt(t *testing.T) {
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/a"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a", Branch: "x", Path: "/w/s/a", BaseRef: "origin/master"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/b", Branch: "x", Path: "/w/s/b", BaseRef: "origin/master"}).
		proposed().approved().agent("u1", "implementer").done("u1").
		bashIn("c1", "git status && cd ../b", "/w/s/a", event.ToolStatusOk)
	git := []Git{{Repo: "o/a", Head: "a1", Hook: true, Ahead: 1}, {Repo: "o/b", Head: "b1", Hook: true, Ahead: 1}}
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "p1", Name: "Bash", Kind: event.ToolKindBash,
		Command: "git push -u origin x"})
	steps := l.f.Steps(git)
	if s := repoStep(t, steps, event.CourseStepIdGate, "o/b"); s.State != event.CourseStateRunning {
		t.Fatalf("b's gate %+v", s)
	}
	if s := repoStep(t, steps, event.CourseStepIdGate, "o/a"); s.State == event.CourseStateRunning {
		t.Fatalf("a's gate %+v", s)
	}
}

// A push guessed into a repository and moved out at its end leaves that repository out of the cycle.
func TestCourse_aWrongGuessJoinsNothing(t *testing.T) {
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/a"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/a", Branch: "x", Path: "/w/s/a", BaseRef: "origin/master"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/b", Branch: "x", Path: "/w/s/b", BaseRef: "origin/master"}).
		proposed().approved().agent("u1", "implementer").done("u1").
		bashIn("c1", "cd ../b", "/w/s/a", event.ToolStatusOk).
		bashIn("p1", "git push -u origin x", "/w/s/a", event.ToolStatusOk) // the shell was put back
	for _, s := range l.f.Steps(nil) {
		if s.Repo != "" {
			t.Fatalf("b joined on a guess: %+v", s)
		}
	}
	for _, s := range l.f.Spans() {
		if s.Repo != "" {
			t.Fatalf("span of %+v", s)
		}
	}
}

// A worktree or clone beside the first that nothing pushed, merged or released in leaves the course as it was with
// one repository.
func TestCourse_aQuietCloneNamesNothing(t *testing.T) {
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/flow"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/flow", Branch: "x", Path: "/w/s/flow", BaseRef: "origin/master"})
	l.f.SawRepo("/w/s/ship", "o/ship", "main")
	l.proposed().approved().agent("u1", "implementer").done("u1").review("r1", twoFindings).
		bashIn("b1", "cd /w/s/ship && git status", "/w/s/flow", event.ToolStatusOk).
		bashIn("m1", "gh pr merge 2", "/w/s/flow", event.ToolStatusOk)
	for _, s := range l.f.Steps(nil) {
		if s.Repo != "" {
			t.Fatalf("named %+v", s)
		}
	}
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 1)
	if !slices.Contains(l.f.Defaults, "main") {
		t.Fatalf("the clone's default branch: %q", l.f.Defaults)
	}
}
