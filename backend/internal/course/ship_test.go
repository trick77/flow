package course

import (
	"reflect"
	"testing"

	"github.com/trick77/flow/internal/event"
)

// run is a shell call that prints out and ends with st.
func (l *log) run(id, cmd, out string, st event.ToolStatus) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: st, Output: out})
}

// created is a gh pr create call whose end names pull request n of o/r.
func (l *log) created(id, cmd string, n int) *log {
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk,
		Output: "https://github.com/o/r/pull/7\n",
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "o/r", Number: n}}})
}

func (l *log) worktree(branch, base string) *log {
	return l.add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: "o/r", Branch: branch, Path: "/w/" + branch,
		BaseRef: base})
}

// Every pull request the session created stays known with its repository: a stack's lower one, one of a repository the
// session does not hold, one of an earlier cycle; a second end of the same create adds none.
func TestOpened(t *testing.T) {
	l := builtLog(t)
	if got := l.f.Opened(); got != nil {
		t.Fatalf("before any: %v", got)
	}
	l.created("c1", "gh pr create --fill", 7).created("c2", "gh pr create --fill --base flow/a", 8).
		created("c3", "gh pr create --fill", 8).bash("m", "gh pr merge 8", event.ToolStatusOk)
	l.add(event.KindToolStarted, event.ToolStarted{ToolID: "c4", Name: "Bash", Kind: event.ToolKindBash,
		Command: "gh pr create -R other/b --fill"})
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "c4", Status: event.ToolStatusOk,
		Result: &event.ToolResult{PullRequest: &event.PullRequestRef{Repo: "other/b", Number: 12}}})
	want := []event.PullRequestRef{{Repo: "o/r", Number: 7}, {Repo: "o/r", Number: 8}, {Repo: "other/b", Number: 12}}
	if got := l.f.Opened(); !reflect.DeepEqual(got, want) {
		t.Errorf("opened %v, want %v", got, want)
	}
	for n := range maxOpened {
		l.created("x", "gh pr create --fill", 100+n)
	}
	if got := l.f.Opened(); len(got) != maxOpened || got[0].Number != 100 {
		t.Errorf("%d kept from %v on", len(got), got[0])
	}
}

const gateOut = "Enumerating objects: 5, done.\nremote: ok\n\x1b[32mship: check passed in 3m1s\x1b[0m\n\n"

func builtLog(t *testing.T) *log {
	return newLog(t).proposed().approved().agent("u1", "implementer").done("u1").commit("c3")
}

func TestGateLine(t *testing.T) {
	unpushed := []Git{{Repo: "o/r", Head: "c3", Pushed: "c2", Hook: true, Ahead: 1}}
	l := builtLog(t).run("p1", "git push -u origin flow/a 2>&1", gateOut, event.ToolStatusOk)
	if got := l.f.GateLine(pushed); got != "" {
		t.Fatalf("before git was read: %q", got)
	}
	l.saw(pushed)
	if got := l.f.GateLine(pushed); got != "ship: check passed in 3m1s" {
		t.Fatalf("passed push: %q", got)
	}
	if got := l.f.GateLine(unpushed); got != "" {
		t.Fatalf("gate not done: %q", got)
	}

	for name, after := range map[string]func(l *log){
		"background push": func(l *log) { bgPush(l, "p2"); l.taskEnded("p2", event.TaskEndStatusCompleted) },
		"failing push":    func(l *log) { l.run("p2", "git push", "error: hook failed\n", event.ToolStatusError) },
		"empty output":    func(l *log) { l.run("p2", "git push", "\n", event.ToolStatusOk) },
		"not last":        func(l *log) { l.run("p2", "git push && gh pr create --fill", gateOut, event.ToolStatusOk) },
		"a unit":          func(l *log) { l.agent("u2", "implementer").done("u2") },
	} {
		l := builtLog(t).run("p1", "git push", gateOut, event.ToolStatusOk)
		l.saw(pushed)
		after(l)
		l.saw(pushed)
		if got := l.f.GateLine(pushed); got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestGateLine_gitReport(t *testing.T) {
	hook := "ship: gate\n\x1b[32mship: check passed in 3m53s\x1b[0m\n"
	for name, c := range map[string]struct{ out, want string }{
		"ref update": {hook + "To github.com:o/r.git\n   49fb359..59f6b5a  master -> master\n",
			"ship: check passed in 3m53s"},
		"-u": {hook + "To github.com:o/r.git\n * [new branch]      flow/a -> flow/a\n" +
			"branch 'flow/a' set up to track 'origin/flow/a'.\n", "ship: check passed in 3m53s"},
		"progress": {hook + "Enumerating objects: 5, done.\nCounting objects: 100% (5/5), done.\n" +
			"Delta compression using up to 8 threads\nCompressing objects:  50% (1/2)\rCompressing objects: 100% (2/2), done.\n" +
			"Writing objects: 100% (3/3), 300 bytes | 300.00 KiB/s, done.\n" +
			"Total 3 (delta 2), reused 0 (delta 0), pack-reused 0\nremote: Resolving deltas: 100% (2/2)\n" +
			"To github.com:o/r.git\n + 1234567...89abcde flow/a -> flow/a (forced update)\n",
			"ship: check passed in 3m53s"},
		"git only": {"Enumerating objects: 5, done.\nTotal 3 (delta 2)\nTo github.com:o/r.git\n" +
			"   49fb359..59f6b5a  master -> master\n", ""},
		"up to date": {"Everything up-to-date\n", ""},
	} {
		if got := gateLine(c.out); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestPull_created(t *testing.T) {
	for cmd, title := range map[string]string{
		`gh pr create --title "ui: the list" --body "x"`:   "ui: the list",
		`gh pr create --title 'ui: the list' --fill`:       "ui: the list",
		`gh pr create --title=ui --fill`:                   "ui",
		`gh pr create -t "ui: a" --body x`:                 "ui: a",
		`gh pr create --title "$(git log -1 --format=%s)"`: "",
		`git push -u origin flow/a && gh pr create --fill`: "",
	} {
		l := builtLog(t).worktree("flow/a", "origin/master").created("c", cmd, 7)
		p := l.f.Pull()
		if p == nil || p.Number != 7 || p.Title != title || p.Branch != "flow/a" || p.Base != "master" ||
			p.Commits != 1 || p.MergedAt != nil {
			t.Errorf("%s: %+v", cmd, p)
		}
	}
}

func TestPull_branchAndBase(t *testing.T) {
	l := builtLog(t).worktree("flow/a", "origin/main").worktree("flow/renamed", "origin/main").
		created("c", "gh pr create --fill", 7)
	if p := l.f.Pull(); p.Branch != "flow/renamed" || p.Base != "main" {
		t.Fatalf("renamed: %+v", p)
	}
	l = builtLog(t).worktree("flow/a", "refs/heads/main").created("c", "gh pr create --fill --base release/1", 7)
	if p := l.f.Pull(); p.Branch != "flow/a" || p.Base != "release/1" {
		t.Fatalf("--base: %+v", p)
	}
	l = builtLog(t).worktree("flow/a", "origin/main").created("c", "gh pr create --fill -B dev", 7)
	if p := l.f.Pull(); p.Base != "dev" {
		t.Fatalf("-B: %+v", p)
	}
}

func TestPull_commitsHeldAtMerge(t *testing.T) {
	l := builtLog(t).worktree("flow/a", "origin/master").created("c", "gh pr create --fill", 7)
	l.saw([]Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 3}})
	if p := l.f.Pull(); p.Commits != 3 {
		t.Fatalf("after git read: %+v", p)
	}
	l.bash("m", "gh pr merge 7 --squash --delete-branch", event.ToolStatusOk)
	l.saw([]Git{{Repo: "o/r", Head: "c4", Pushed: "c4", Hook: true, Ahead: 0}})
	l.commit("c5")
	p := l.f.Pull()
	if p.Commits != 3 || p.MergedAt == nil || !p.MergedAt.Equal(l.events[len(l.events)-2].TS) ||
		p.Method != event.CourseMergeMethodSquash || p.Title != "" || p.Branch != "flow/a" {
		t.Fatalf("merged: %+v", p)
	}
}

func TestPull_merged(t *testing.T) {
	for cmd, method := range map[string]event.CourseMergeMethod{
		"gh pr merge 12 --rebase": event.CourseMergeMethodRebase,
		"gh pr merge 12 -s":       event.CourseMergeMethodSquash,
		"gh pr merge 12 --merge":  event.CourseMergeMethodMerge,
		"gh pr merge 12":          "",
	} {
		// Never created in this log: the number alone.
		l := builtLog(t).bash("m", cmd, event.ToolStatusOk)
		p := l.f.Pull()
		if p == nil || p.Number != 12 || p.Method != method || p.MergedAt == nil || p.Branch != "" || p.Commits != 0 {
			t.Errorf("%s: %+v", cmd, p)
		}
	}
	// Another number than the one created replaces it.
	l := builtLog(t).worktree("flow/a", "origin/master").created("c", `gh pr create --title "a"`, 7).
		bash("m", "gh pr merge 9 --rebase", event.ToolStatusOk)
	if p := l.f.Pull(); p.Number != 9 || p.Title != "" || p.Branch != "" || p.Commits != 0 || p.MergedAt == nil {
		t.Fatalf("other number: %+v", p)
	}
	// No number: the created one.
	l = builtLog(t).created("c", "gh pr create --fill", 7).bash("m", "gh pr merge --squash", event.ToolStatusOk)
	if p := l.f.Pull(); p.Number != 7 || p.MergedAt == nil {
		t.Fatalf("branch's: %+v", p)
	}
	// Auto-merge, a failed merge: not merged.
	for _, m := range []struct {
		cmd string
		st  event.ToolStatus
	}{{"gh pr merge 7 --auto --squash", event.ToolStatusOk}, {"gh pr merge 7 --squash", event.ToolStatusError}} {
		l = builtLog(t).created("c", "gh pr create --fill", 7).bash("m", m.cmd, m.st)
		if p := l.f.Pull(); p.MergedAt != nil {
			t.Errorf("%s %s: %+v", m.cmd, m.st, p)
		}
	}
}

func TestRelease(t *testing.T) {
	l := builtLog(t).run("r", "gh workflow run Release",
		"✓ Created workflow_dispatch event for release.yaml at master\n\nTo see runs for this workflow, try: gh run list\nhttps://github.com/o/r/actions/runs/123456\n",
		event.ToolStatusOk)
	start := l.events[len(l.events)-2].TS
	r := l.f.Release()
	if r == nil || !r.At.Equal(start) || r.Run != "https://github.com/o/r/actions/runs/123456" || r.Version != "" {
		t.Fatalf("workflow run: %+v", r)
	}
	l.run("r2", "gh release create v1.2.3 --generate-notes", "https://github.com/o/r/releases/tag/v1.2.3\n",
		event.ToolStatusOk)
	if r := l.f.Release(); r.Version != "v1.2.3" || r.Run != "" {
		t.Fatalf("release create: %+v", r)
	}
	l.run("r3", "git tag v1.2.4 && git push origin v1.2.4", "", event.ToolStatusOk)
	if r := l.f.Release(); r.Version != "v1.2.4" {
		t.Fatalf("tag push: %+v", r)
	}
	l.run("r4", "gh release create v1.2.5", "", event.ToolStatusError)
	if r := l.f.Release(); r.Version != "v1.2.4" {
		t.Fatalf("failed release: %+v", r)
	}
	// A new merge is in no release made before it.
	l.bash("m", "gh pr merge 7 --squash", event.ToolStatusOk)
	if r := l.f.Release(); r != nil {
		t.Fatalf("after a merge: %+v", r)
	}
}

func TestShip_newCycle(t *testing.T) {
	l := builtLog(t).created("c", "gh pr create --fill", 7).bash("m", "gh pr merge 7", event.ToolStatusOk).
		bash("r", "gh release create v1.0.0", event.ToolStatusOk)
	if l.f.Pull() == nil || l.f.Release() == nil {
		t.Fatal("nothing kept")
	}
	l.proposed()
	if p, r := l.f.Pull(), l.f.Release(); p != nil || r != nil {
		t.Fatalf("new cycle: %+v %+v", p, r)
	}
}

func TestShip_replay(t *testing.T) {
	l := builtLog(t).worktree("flow/a", "origin/master").created("c", `gh pr create -t "x y"`, 7).commit("c4").
		bash("m", "gh pr merge 7 --rebase", event.ToolStatusOk).
		run("r", "gh release create v1.0.0", "https://github.com/o/r/actions/runs/9\n", event.ToolStatusOk)
	f := New()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	if !reflect.DeepEqual(f.Pull(), l.f.Pull()) || !reflect.DeepEqual(f.Release(), l.f.Release()) {
		t.Fatalf("replay: %+v %+v, live %+v %+v", f.Pull(), f.Release(), l.f.Pull(), l.f.Release())
	}
	// Copies: the caller's changes stay its own.
	p := l.f.Pull()
	p.Title = "changed"
	if l.f.Pull().Title != "x y" {
		t.Fatal("Pull hands out the fold's own")
	}
}
