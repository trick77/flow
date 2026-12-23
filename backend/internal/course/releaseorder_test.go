package course

import (
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

const (
	orderMain  = "trick77/flow"
	orderOther = "trick77/ship"
	orderRun   = "https://github.com/trick77/flow/actions/runs/49900000001"
	orderCmd   = "gh workflow run Release -f bump=patch && sleep 8 && gh run watch 49900000001"
)

// orderRepos are the repositories each case runs in: the session's first, and one beside it.
var orderRepos = map[string]struct{ repo, dir string }{
	"first": {orderMain, "/w/s/flow"},
	"other": {orderOther, "/w/s/ship"},
}

// orderLog is a session with worktrees of both repositories, the first one in the cycle already.
func orderLog(t *testing.T) *log {
	t.Helper()
	l := newLog(t).add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/flow"})
	for _, r := range []string{"first", "other"} {
		l.add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: orderRepos[r].repo, Branch: "agent",
			Path: orderRepos[r].dir, BaseRef: "origin/master"})
	}
	return l.proposed().approved().agent("u1", "implementer").done("u1")
}

// eachRepo runs a case in the first repository and in one beside it.
func eachRepo(t *testing.T, run func(t *testing.T, l *log, repo, dir string)) {
	for name, r := range orderRepos {
		t.Run(name, func(t *testing.T) { run(t, orderLog(t), r.repo, r.dir) })
	}
}

func (l *log) merged(id, dir string) *log {
	return l.bashIn(id, "gh pr merge 3 --rebase", dir, event.ToolStatusOk)
}

func (l *log) tagged(repo, tag string) *log {
	return l.add(event.KindCourseTagged, event.CourseTagged{Repo: repo, Tag: tag})
}

func (l *log) shellDone(id, dir, out string) *log {
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Cwd: dir, Output: out})
}

// repoStepOf is a step of repo, named or, alone in the cycle, not.
func (l *log) repoStepOf(id event.CourseStepId, repo string) event.CourseStep {
	l.t.Helper()
	for _, s := range l.f.Steps(nil) {
		if s.ID == id && (s.Repo == repo || s.Repo == "" && repo == orderMain) {
			return s
		}
	}
	l.t.Fatalf("no %s step of %s in %+v", id, repo, l.f.Steps(nil))
	return event.CourseStep{}
}

func (l *log) releaseIn(repo string) event.CourseRelease {
	l.t.Helper()
	if repo == orderMain {
		if r := l.f.Release(); r != nil {
			return *r
		}
	}
	for _, r := range l.f.Releases() {
		if r.Repo == repo {
			return r
		}
	}
	l.t.Fatalf("no release of %s", repo)
	return event.CourseRelease{}
}

// releaseSpans are the release passes of repo; each must have ended, not before it began.
func (l *log) releaseSpans(repo string) []event.CourseSpan {
	l.t.Helper()
	var out []event.CourseSpan
	for _, s := range l.f.Spans() {
		if s.Step != event.CourseStepIdRelease || s.Repo != repo && (s.Repo != "" || repo != orderMain) {
			continue
		}
		if s.End == nil || s.End.Before(s.At) {
			l.t.Fatalf("release span %+v", s)
		}
		out = append(out, s)
	}
	return out
}

func (l *log) wantRelease(repo string, state event.CourseState) event.CourseStep {
	l.t.Helper()
	s := l.repoStepOf(event.CourseStepIdRelease, repo)
	if s.State != state || s.At == nil {
		l.t.Fatalf("release %+v, want %s", s, state)
	}
	return s
}

// wantOnePass: the release has the one pass of the command begun at event seq, ended at end.
func (l *log) wantOnePass(repo string, seq int, end time.Time) {
	l.t.Helper()
	sp := l.releaseSpans(repo)
	if len(sp) != 1 || sp[0].Seq != seq || !sp[0].At.Equal(l.events[seq-1].TS) || !sp[0].End.Equal(end) {
		l.t.Fatalf("release spans %+v, want one from seq %d to %v", sp, seq, end)
	}
}

// The tag came while the command that dispatched the release still watched its run: one release, done since its
// command, with the run and the tag. The run's end, whatever it says, changes nothing more.
func TestReleaseOrder_tagWhileTheDispatchRuns(t *testing.T) {
	eachRepo(t, func(t *testing.T, l *log, repo, dir string) {
		l.merged("m1", dir).shellStarted("rel", orderCmd)
		seq := l.seq()
		began := l.at
		l.tagged(repo, "0.2.1")
		l.wantRelease(repo, event.CourseStateDone)
		l.shellDone("rel", dir, orderRun+"\n")
		end := l.at
		check := func() {
			t.Helper()
			if s := l.wantRelease(repo, event.CourseStateDone); !s.At.Equal(began) {
				t.Fatalf("done since %v, want the command's start %v", s.At, began)
			}
			if r := l.releaseIn(repo); r.Run != orderRun || r.Version != "0.2.1" || r.Tagged || !r.At.Equal(began) {
				t.Fatalf("release %+v", r)
			}
			l.wantOnePass(repo, seq, end)
			if l.f.AwaitingRun() != nil || l.f.AwaitingTag() != nil {
				t.Fatalf("awaiting run %q, tag %+v", l.f.AwaitingRun(), l.f.AwaitingTag())
			}
		}
		check()
		l.add(event.KindCourseRun, event.CourseRun{Run: orderRun, Conclusion: RunSuccess})
		check()
	})
}

// The same for a command that makes the release itself: the tag on origin stays the version.
func TestReleaseOrder_tagWhileTheReleaseCommandRuns(t *testing.T) {
	eachRepo(t, func(t *testing.T, l *log, repo, dir string) {
		l.merged("m1", dir).shellStarted("rel", "gh release create v1.2.3 && sleep 60")
		seq := l.seq()
		began := l.at
		l.tagged(repo, "v1.2.4").shellDone("rel", dir, "")
		l.wantRelease(repo, event.CourseStateDone)
		if r := l.releaseIn(repo); r.Version != "v1.2.4" || r.Tagged || !r.At.Equal(began) {
			t.Fatalf("release %+v", r)
		}
		l.wantOnePass(repo, seq, l.at)
	})
}

// A tag from before the command is an earlier release's: the command begins a pass of its own and waits for its run,
// with a merge in between or without.
func TestReleaseOrder_tagBeforeTheCommand(t *testing.T) {
	for _, again := range []bool{true, false} {
		eachRepo(t, func(t *testing.T, l *log, repo, dir string) {
			l.merged("m1", dir).tagged(repo, "0.2.1")
			if again {
				l.merged("m2", dir)
			}
			l.shellStarted("rel", orderCmd)
			seq := l.seq()
			l.shellDone("rel", dir, orderRun+"\n")
			l.wantRelease(repo, event.CourseStateCi)
			if r := l.releaseIn(repo); r.Run != orderRun || r.Version != "" || r.Tagged {
				t.Fatalf("merged again %v: release %+v", again, r)
			}
			if sp := l.releaseSpans(repo); len(sp) != 2 || sp[1].Seq != seq || !sp[1].End.Equal(l.at) {
				t.Fatalf("merged again %v: release spans %+v", again, sp)
			}
			l.add(event.KindCourseRun, event.CourseRun{Run: orderRun, Conclusion: RunSuccess})
			l.wantRelease(repo, event.CourseStateDone)
		})
	}
}

// The usual order: the tag comes after the command ended.
func TestReleaseOrder_tagAfterTheCommand(t *testing.T) {
	eachRepo(t, func(_ *testing.T, l *log, repo, dir string) {
		l.merged("m1", dir).shellStarted("rel", orderCmd)
		seq := l.seq()
		l.shellDone("rel", dir, orderRun+"\n")
		end := l.at
		l.wantRelease(repo, event.CourseStateCi)
		l.tagged(repo, "0.2.1")
		l.wantRelease(repo, event.CourseStateDone)
		l.wantOnePass(repo, seq, end)
	})
}

// The rerun of a failed run is a pass of its own, ended with its command.
func TestReleaseOrder_rerunEndsItsOwnPass(t *testing.T) {
	eachRepo(t, func(t *testing.T, l *log, repo, dir string) {
		l.merged("m1", dir).bashOut("rel", orderCmd, dir, orderRun+"\n")
		l.add(event.KindCourseRun, event.CourseRun{Run: orderRun, Conclusion: "failure"})
		l.shellStarted("rr", "gh run rerun 49900000001 && sleep 60")
		seq := l.seq()
		l.shellDone("rr", dir, "")
		l.wantRelease(repo, event.CourseStateCi)
		if sp := l.releaseSpans(repo); len(sp) != 2 || sp[1].Seq != seq || !sp[1].End.Equal(l.at) {
			t.Fatalf("release spans %+v", sp)
		}
	})
}

// One call merges and releases: the merge is stamped at the call's end, so the release does not begin before it.
func TestReleaseOrder_mergeAndReleaseInOneCall(t *testing.T) {
	for name, c := range map[string]struct{ cmd, out string }{
		"dispatched": {"gh pr merge 3 --rebase && " + orderCmd, orderRun + "\n"},
		"made":       {"gh pr merge 3 --rebase && gh release create v1.2.3", ""},
	} {
		// The tag may come while the call runs: with no merge known yet it closes nothing, after an earlier merge it
		// closes that one's release.
		for _, tag := range []string{"none", "unmerged", "earlier merge"} {
			t.Run(name+", tag "+tag, func(t *testing.T) {
				eachRepo(t, func(t *testing.T, l *log, repo, dir string) {
					if tag == "earlier merge" {
						l.merged("m0", dir)
					}
					l.shellStarted("rel", c.cmd)
					seq := l.seq()
					if tag != "none" {
						l.tagged(repo, "0.2.1")
					}
					l.shellDone("rel", dir, c.out)
					merged := l.at
					check := func(state event.CourseState) {
						t.Helper()
						if m := l.repoStepOf(event.CourseStepIdMerge, repo); m.At == nil || !m.At.Equal(merged) {
							t.Fatalf("merge %+v, want at %v", m, merged)
						}
						if s := l.wantRelease(repo, state); s.At.Before(merged) {
							t.Fatalf("released at %v, merged at %v", s.At, merged)
						}
						if r := l.releaseIn(repo); r.At.Before(merged) {
							t.Fatalf("release %+v, merged at %v", r, merged)
						}
						own := 0
						for _, s := range l.releaseSpans(repo) {
							if s.Seq == seq {
								own++
								if s.At.Before(merged) {
									t.Fatalf("release span %+v, merged at %v", s, merged)
								}
							}
						}
						if own != 1 {
							t.Fatalf("%d passes of the command in %+v", own, l.f.Spans())
						}
					}
					if c.out == "" {
						check(event.CourseStateDone)
						return
					}
					check(event.CourseStateCi)
					l.add(event.KindCourseRun, event.CourseRun{Run: orderRun, Conclusion: RunSuccess})
					check(event.CourseStateDone)
				})
			})
		}
	}
}
