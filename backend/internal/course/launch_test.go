package course

import (
	"testing"

	"github.com/trick77/flow/internal/event"
)

// What a background call stamps is its launch's: the cycle, the turn, the branch. And what came while a release
// command ran: another call's merge, a tag, a deploy.

func (l *log) completed(id string) *log { return l.taskEnded(id, event.TaskEndStatusCompleted) }

// A call launched in a cycle closed since stamps nothing in the next one, whichever way that one opened.
func TestLaunch_aClosedCyclesCallStampsNothing(t *testing.T) {
	for name, open := range map[string]func(l *log){
		"unit": func(l *log) { l.agent("u9", "implementer") },
		"plan": func(l *log) { l.proposed() },
	} {
		for cmd, step := range map[string]event.CourseStepId{
			"gh release create v1.2.3":    event.CourseStepIdRelease,
			"gh workflow run Release":     event.CourseStepIdRelease,
			"gh pr merge 8 --rebase":      event.CourseStepIdMerge,
			"git push origin HEAD:master": event.CourseStepIdMerge,
		} {
			t.Run(name+" "+cmd, func(t *testing.T) {
				l, _ := mergedLog(t)
				l.background("b", cmd, "").turnEnded()
				l.turn = "t2"
				open(l)
				l.completed("b")
				want(t, l.f.Steps(nil), step, event.CourseStatePending, 0)
				if l.f.Release() != nil || len(l.f.shells) != 0 || len(l.f.bash) != 0 {
					t.Fatalf("release %+v, shells %+v, bash %v", l.f.Release(), l.f.shells, l.f.bash)
				}
			})
		}
	}
}

// A push of the closed cycle still running is not the new one's gate; its end has git read again. The new cycle's own
// push is.
func TestLaunch_aClosedCyclesPushRunsNoGate(t *testing.T) {
	l, _ := mergedLog(t)
	bgPush(l, "p9")
	l.turnEnded().agent("u9", "implementer")
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStatePending, 0)
	bgPush(l, "p10")
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStateRunning, 0)
	l.f.GitMoved()
	l.completed("p9")
	if !l.f.GitMoved() {
		t.Fatal("git not read after the old push's end")
	}
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStateRunning, 0)
	if s := spanOf(t, l, event.CourseStepIdGate, ""); s.End != nil {
		t.Fatalf("the new push's pass %+v ended with the old one's", s)
	}
}

// A call that opened before the cycle and goes to the background only after it is the old cycle's too.
func TestLaunch_movedAfterTheCycleOpened(t *testing.T) {
	l, _ := mergedLog(t)
	l.shellStarted("p9", "git push origin HEAD:master").taskStarted("p9", false).agent("u9", "implementer")
	l.task("p9", event.KindTaskUpdated, event.TaskUpdated{TaskID: "task-p9", Background: true}).launch("p9", "")
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStatePending, 0)
	l.completed("p9")
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStatePending, 0)

	l, _ = mergedLog(t)
	l.shellStarted("m9", "gh pr merge 8").taskStarted("m9", true).agent("u9", "implementer").completed("m9").launch("m9", "")
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStatePending, 0)
	if len(l.f.shells) != 0 || len(l.f.bash) != 0 {
		t.Fatalf("kept %+v %v", l.f.shells, l.f.bash)
	}
}

// A ship course logs the commits that open its next cycle at their turn's end: the push launched in that turn ships
// them, a release launched in it does not.
func TestLaunch_theCommitsOwnPushStays(t *testing.T) {
	merged := func() *log {
		l := newShipLog(t).commit("c3")
		l.saw(notPushed)
		l.bash("m", "git push origin HEAD:master", event.ToolStatusOk).turnEnded()
		l.turn = "t2"
		return l
	}
	l := merged().background("p", "git push origin HEAD:master", "").commit("c4").turnEnded()
	if len(l.f.Earlier()) != 1 {
		t.Fatal("no next cycle")
	}
	l.turn = "t3"
	l.completed("p")
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 0)

	l = merged().background("r", "gh release create v1.2.3", "").commit("c4").turnEnded()
	l.completed("r")
	want(t, l.f.Steps(nil), event.CourseStepIdRelease, event.CourseStatePending, 0)
}

// The push that ships the new cycle's commits keeps its repository and its gate's pass, from the push call to its end.
func TestLaunch_theCommitsOwnPushKeepsItsGate(t *testing.T) {
	for name, r := range orderRepos {
		t.Run(name, func(t *testing.T) {
			l := newShipLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/flow"})
			for _, w := range []string{"first", "other"} {
				l.add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: orderRepos[w].repo, Branch: "agent",
					Path: orderRepos[w].dir, BaseRef: "origin/master"})
			}
			l.bashIn("m", "git push origin HEAD:master", "/w/s/flow", event.ToolStatusOk).turnEnded()
			l.turn = "t2"
			start := l.seq() + 1
			l.background("p", "git push origin x", r.dir)
			l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: r.repo, Count: 1, Ahead: 1, Head: "c4"}).turnEnded()
			if len(l.f.Earlier()) != 1 {
				t.Fatal("no next cycle")
			}
			named := r.repo // the first repository, alone in the cycle, goes unnamed
			if name == "first" {
				named = ""
			}
			git := []Git{{Repo: r.repo, Dir: r.dir, Head: "c4", Hook: true, Ahead: 1}}
			l.saw(git)
			if g := repoStep(t, l.f.Steps(git), event.CourseStepIdGate, named); g.State != event.CourseStateRunning {
				t.Fatalf("gate %+v, want running", g)
			}
			if s := spanOf(t, l, event.CourseStepIdGate, named); s.Seq != start || s.End != nil {
				t.Fatalf("span %+v, want it open from seq %d", s, start)
			}
			l.turn = "t3"
			l.completed("p")
			end := l.at
			git[0].Pushed = "c4"
			l.saw(git)
			if g := repoStep(t, l.f.Steps(git), event.CourseStepIdGate, named); g.State != event.CourseStateDone {
				t.Fatalf("gate %+v, want done", g)
			}
			if s := spanOf(t, l, event.CourseStepIdGate, named); s.Seq != start || s.End == nil || !s.End.Equal(end) {
				t.Fatalf("span %+v, want seq %d ended at %v", s, start, end)
			}
			if len(l.f.pushMarks)+len(l.f.pushRepos)+len(l.f.pushing) != 0 {
				t.Fatalf("kept %v %v %v", l.f.pushMarks, l.f.pushRepos, l.f.pushing)
			}
		})
	}
}

// What a background merge stamps is its launch's: a commit made while it ran is neither gated nor merged by it.
func TestLaunch_theGateAndCommitAreTheLaunchs(t *testing.T) {
	for cmd, before := range map[string]string{"git push origin HEAD:master": "", "gh pr merge 5 --rebase": "c3"} {
		t.Run(cmd, func(t *testing.T) {
			eachRepo(t, func(t *testing.T, l *log, repo, dir string) {
				git := func(head, pushed string, ahead int) []Git {
					return []Git{{Repo: repo, Dir: dir, Branch: "agent", Head: head, Pushed: pushed, Hook: true, Ahead: ahead}}
				}
				l.saw(git("c3", before, 1))
				l.background("m", cmd, dir).turnEnded()
				l.turn = "t2"
				l.bashIn("c", "git commit -am y", dir, event.ToolStatusOk)
				l.saw(git("c4", before, 2))
				l.completed("m")
				l.saw(git("c4", before, 2))
				gone := git("c3", "", 0) // nothing left to push: the kept gate shows
				named := repo
				if repo == orderMain {
					named = ""
					if m := repoStep(t, l.f.Steps(gone), event.CourseStepIdMerge, ""); m.Commit != "c3" {
						t.Fatalf("merge %+v, want c3", m)
					}
				}
				g := repoStep(t, l.f.Steps(gone), event.CourseStepIdGate, named)
				if g.State != event.CourseStateDone || g.Commit != "c3" {
					t.Fatalf("gate %+v, want done on c3", g)
				}
			})
		})
	}
}

// A merge another call made while the release command ran is not in that release: the step waits for the next one, a
// deploy with it. A tag that holds the merge closes it.
func TestLaunch_aReleaseOvertakenByAMerge(t *testing.T) {
	for name, tag := range map[string]bool{"no tag": false, "tagged": true} {
		for cmd, out := range map[string]string{"gh release create v1.2.3": "", orderCmd: orderRun + "\n"} {
			t.Run(name+" "+cmd, func(t *testing.T) {
				eachRepo(t, func(t *testing.T, l *log, repo, dir string) {
					l.merged("m1", dir).shellStarted("rel", cmd)
					seq := l.seq()
					l.merged("m2", dir)
					merged := l.at
					if tag {
						l.tagged(repo, "v1.2.4")
					}
					l.shellDone("rel", dir, out)
					l.wantReleasePass(repo, seq)
					if tag {
						l.wantRelease(repo, event.CourseStateDone)
						if r := l.releaseIn(repo); !r.At.Equal(merged) || r.Version != "v1.2.4" {
							t.Fatalf("release %+v, want v1.2.4 at the merge %v", r, merged)
						}
						return
					}
					if s := l.repoStepOf(event.CourseStepIdRelease, repo); s.State != event.CourseStatePending || s.At != nil {
						t.Fatalf("release %+v, want pending", s)
					}
					if l.f.Release() != nil || l.f.Releases() != nil && len(l.f.Releases()) != 0 {
						t.Fatalf("release %+v %+v", l.f.Release(), l.f.Releases())
					}
					if a := l.f.AwaitingTag(); len(a) != 1 || a[0].Repo != repo {
						t.Fatalf("awaiting %+v", a)
					}
					if out == "" {
						l.deploy("d", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
						l.f.Deployable = true
						wantDeployPending(t, l)
					}
					l.tagged(repo, "v1.2.5")
					l.wantRelease(repo, event.CourseStateDone)
				})
			})
		}
	}
}

// wantReleasePass: the release has an ended pass from event seq.
func (l *log) wantReleasePass(repo string, seq int) {
	l.t.Helper()
	for _, s := range l.releaseSpans(repo) {
		if s.Seq == seq {
			return
		}
	}
	l.t.Fatalf("no release pass from seq %d in %+v", seq, l.f.Spans())
}

// The same in the background, across turns; a newer release that closed the step meanwhile stands.
func TestLaunch_aBackgroundReleaseOvertaken(t *testing.T) {
	l := orderLog(t).merged("m1", "/w/s/flow").background("rel", "gh release create v1.2.3", "/w/s/flow").turnEnded()
	l.turn = "t2"
	l.merged("m2", "/w/s/flow")
	l.bashIn("rel2", "gh release create v1.2.4", "/w/s/flow", event.ToolStatusOk)
	at := l.at
	l.completed("rel")
	if s := l.wantRelease(orderMain, event.CourseStateDone); !s.At.Equal(at) {
		t.Fatalf("release %+v, want v1.2.4's at %v", s, at)
	}
	if r := l.f.Release(); r == nil || r.Version != "v1.2.4" {
		t.Fatalf("release %+v", r)
	}
}

// A deploy begun once the tag closed the release is that release's: the end of the command that made it, or
// dispatched it, takes nothing back.
func TestLaunch_aDeployBetweenTagAndCommandsEnd(t *testing.T) {
	for cmd, out := range map[string]string{"gh release create v1.2.3 && sleep 60": "", orderCmd: orderRun + "\n"} {
		t.Run(cmd, func(t *testing.T) {
			eachRepo(t, func(t *testing.T, l *log, repo, dir string) {
				l.f.Deployable = true
				l.merged("m1", dir).shellStarted("rel", cmd).tagged(repo, "v1.2.3")
				l.start("d", "web", "").answer("d", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
				at := l.at
				l.start("d2", "api", "")
				l.shellDone("rel", dir, out)
				l.answer("d2", event.ToolStatusOk, "deploy r2 running prod app/api")
				wantDeployPending(t, l)
				l.query("q", "r2", "deploy r2 failed prod app/api 1 -> ?")
				wantShown(t, l, "app/api", event.CourseDeployStateFailed)
				l.start("d3", "api", "").answer("d3", event.ToolStatusOk, "deploy r3 done prod app/api 1 -> 2")
				wantDeployDone(t, l, l.at)
				if len(l.f.deployTargets) != 2 || !l.f.deployTargets[0].at.Equal(at) {
					t.Fatalf("targets %+v", l.f.deployTargets)
				}
			})
		})
	}
}

// branchGit is the first worktree with a branch checked out at a HEAD.
func branchGit(branch, head string) []Git {
	return []Git{{Repo: orderMain, Dir: "/w/s/flow", Branch: branch, Head: head, Hook: true, Ahead: 1}}
}

// A push that names no branch sent the one checked out at its launch, whatever is checked out at its end.
func TestLaunch_theBranchIsTheLaunchs(t *testing.T) {
	for _, c := range []struct {
		launched, then string
		state          event.CourseState
	}{
		{"feature", "master", event.CourseStatePending},
		{"master", "feature", event.CourseStateDone},
	} {
		for name, launch := range launches {
			t.Run(c.launched+" "+name, func(t *testing.T) {
				l := orderLog(t)
				l.saw(branchGit(c.launched, "c3"))
				launch(l, "p", "git push", "/w/s/flow").turnEnded()
				l.turn = "t2"
				l.bashIn("co", "git checkout "+c.then, "/w/s/flow", event.ToolStatusOk)
				l.saw(branchGit(c.then, "c4"))
				l.completed("p")
				if s := l.repoStepOf(event.CourseStepIdMerge, orderMain); s.State != c.state {
					t.Fatalf("merge %+v, want %s", s, c.state)
				}
			})
		}
	}
	// No read before the launch: the first one after it tells.
	l := orderLog(t).background("p", "git push", "/w/s/flow")
	l.saw(branchGit("feature", "c3"))
	l.saw(branchGit("master", "c4"))
	l.completed("p")
	if s := l.repoStepOf(event.CourseStepIdMerge, orderMain); s.State != event.CourseStatePending {
		t.Fatalf("merge %+v", s)
	}
	// A read begun before the launch and landed after it tells the launch's branch.
	l = orderLog(t)
	l.saw(branchGit("master", "c3"))
	began := l.at
	l.background("p", "git push", "/w/s/flow")
	l.f.SawGit(branchGit("feature", "c3"), began)
	l.completed("p")
	if s := l.repoStepOf(event.CourseStepIdMerge, orderMain); s.State != event.CourseStatePending {
		t.Fatalf("merge %+v", s)
	}
}

// Work done in the turn a background push to the default branch ends in, not the one it was launched in, is new: it
// opens the next ship cycle, also when git told its HEAD before the push ended. A replay folds the same.
func TestLaunch_workAfterTheLaunchIsNew(t *testing.T) {
	l := newShipLog(t).commit("c3")
	l.saw(notPushed)
	l.background("p", "git push origin HEAD:master", "").turnEnded()
	l.turn = "t2"
	l.bash("c", "git commit -am y", event.ToolStatusOk)
	l.saw([]Git{{Repo: "o/r", Head: "c4", Hook: true, Ahead: 1}})
	l.completed("p")
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 0)
	if l.f.mergeTurn != "t1" {
		t.Fatalf("merged in %q", l.f.mergeTurn)
	}
	l.commit("c4").turnEnded()
	want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStatePending, 0)
	if len(l.f.Earlier()) != 1 {
		t.Fatalf("earlier %+v", l.f.Earlier())
	}
	f := NewShip()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	if len(f.Earlier()) != 1 {
		t.Fatalf("replayed: earlier %+v", f.Earlier())
	}

	// A release: the turn it was launched in may commit what it released, a later one not.
	l = newShipLog(t).background("r", "gh release create v1.2.3", "").turnEnded()
	l.turn = "t2"
	l.completed("r")
	want(t, l.f.Steps(nil), event.CourseStepIdRelease, event.CourseStateDone, 0)
	l.commit("c4")
	want(t, l.f.Steps(nil), event.CourseStepIdRelease, event.CourseStatePending, 0)
}

// An error that does not prove no run began leaves the start open: the step waits, and the run is claimed once an
// answer names it. One that proves it changes nothing.
func TestDeployErrorOfAStart(t *testing.T) {
	done := func() *log {
		return released(t).start("a", "web", "").answer("a", event.ToolStatusOk, "deploy r1 done prod app/web 1 -> 2")
	}
	for _, out := range []string{
		"upstream: the deploy server could not be asked; Flow's log has the details",
		"internal: Flow could not decide the request.",
		"busy",
		"Flow's answer cannot be read.",
		"MCP error -32001: Request timed out",
		unreachable,
		"",
	} {
		l := done().start("b", "api", "2").answer("b", event.ToolStatusError, out)
		if wantDeployPending(t, l); len(l.f.openStarts) != 1 {
			t.Errorf("%q: open %+v", out, l.f.openStarts)
		}
		l.query("q", "r2", "deploy r2 done prod app/api 1 -> 2")
		wantDeployDone(t, l, l.at)
	}
	for _, out := range []string{
		busy,
		"conflict: not deployable: no_label",
		"not_found: no such target or run",
		"not_found: no deploy server prod",
		"forbidden: that target's image does not belong to this project",
		"invalid_request: a deploy needs server, project and service; missing: server",
		"not_implemented: this Flow deploys nothing",
		"upstream: no deploy agent answers at that server's URL",
		"internal: the server's token is unreadable",
		"unauthorized",
		"The arguments do not fit: `server`, `project`, `service`, `version` and `id` are strings.",
		"The arguments do not fit: `server`, `project`, `service` and `version` are strings.",
		"A deploy needs `server`, `project` and `service`. Targets and a run's status: `deploy_status`.",
		"Flow does not answer; nothing was started. Try again in a moment.",
		"This session cannot start sessions.",
		"<tool_use_error>InputValidationError: mcp__flow__deploy failed</tool_use_error>",
		"Permission for this action was denied by the classifier",
	} {
		l := done()
		at := l.at
		l.start("b", "api", "2").answer("b", event.ToolStatusError, out)
		if len(l.f.openStarts) != 0 {
			t.Errorf("%q: open %+v", out, l.f.openStarts)
		}
		wantDeployDone(t, l, at)
	}
	l := done()
	at := l.at
	l.start("b", "api", "2").answer("b", event.ToolStatusDenied, "The user denied this action.")
	wantDeployDone(t, l, at)
}
