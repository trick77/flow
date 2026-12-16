package course

import (
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

const shipRun = "https://github.com/trick77/flow/actions/runs/49896423847"

// shipped is a ship course that pushed, merged and dispatched its release workflow, which printed its run.
func shipped(t *testing.T) (*log, []Git) {
	t.Helper()
	const flow = "trick77/flow"
	l := &log{t: t, f: NewShip(), at: newLog(t).at, turn: "t1"}
	l.f.Defaults = []string{"master"}
	l.add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/flow"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: flow, Branch: "agent", Path: "/w/s/flow",
			BaseRef: "origin/master"}).
		add(event.KindCommitsAdded, event.CommitsAdded{Repo: flow, Count: 1, Ahead: 1, Head: "f1"}).
		bashIn("p1", "git push -u origin agent", "/w/s/flow", event.ToolStatusOk)
	l.saw([]Git{{Repo: flow, Head: "f1", Pushed: "f1", Hook: true, Ahead: 1}})
	l.bashIn("m1", "gh pr merge 394 --rebase", "/w/s/flow", event.ToolStatusOk)
	git := []Git{{Repo: flow, Head: "f1"}}
	l.saw(git)
	l.bashOut("rel1", "gh workflow run Release -f bump=patch && sleep 8 && gh run list --workflow=release.yaml -L 1",
		"/w/s/flow", shipRun+"\n49896423847 queued 2e231e73\n")
	return l, git
}

// The incident: the session dispatched the release workflow, the command ended ok and the run failed on GitHub. A
// dispatch releases nothing by itself: the step waits for its run in ci, fails with it, waits again after a rerun,
// and is done once the run succeeds.
func TestCourse_aDispatchedReleaseIsDoneOnlyWhenItsRunSucceeds(t *testing.T) {
	l, git := shipped(t)
	rel := want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateCi, 1)
	if r := l.f.Release(); r == nil || r.Run != shipRun || r.Version != "" || r.Tagged {
		t.Fatalf("release %+v", r)
	}
	if a := l.f.AwaitingRun(); !slices.Equal(a, []string{shipRun}) {
		t.Fatalf("awaiting %q", a)
	}
	if a := l.f.AwaitingTag(); len(a) != 1 {
		t.Fatalf("the tag closes it too: awaiting %+v", a)
	}
	// Watching the run is no release, whatever it prints.
	l.bashOut("w1", `gh run watch 49896423847 --exit-status >/dev/null 2>&1; echo "exit $?"`, "/w/s/flow", "exit 1\n")
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateCi, 1)

	l.add(event.KindCourseRun, event.CourseRun{Run: shipRun, Conclusion: "failure"})
	failed := want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateFailed, 1)
	if failed.At == nil || !failed.At.After(*rel.At) || l.f.AwaitingRun() != nil {
		t.Fatalf("failed %+v, awaiting %q", failed, l.f.AwaitingRun())
	}
	// Another run's end is not this release's.
	l.add(event.KindCourseRun, event.CourseRun{Run: shipRun + "1", Conclusion: RunSuccess})
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateFailed, 1)

	l.bashOut("rr", "gh run rerun 49896423847 && sleep 10", "/w/s/flow", "")
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateCi, 1)
	if a := l.f.AwaitingRun(); !slices.Equal(a, []string{shipRun}) {
		t.Fatalf("after the rerun: awaiting %q", a)
	}
	if n := len(l.f.Spans()); n == 0 || l.f.Spans()[n-1].Step != event.CourseStepIdRelease {
		t.Fatalf("the rerun is a pass of the release: %+v", l.f.Spans())
	}
	l.add(event.KindCourseRun, event.CourseRun{Run: shipRun, Conclusion: RunSuccess})
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateDone, 1)
	if a := l.f.AwaitingTag(); a != nil {
		t.Fatalf("done: awaiting %+v", a)
	}
}

// The tag that holds the merge closes a dispatched release as it closes any: it keeps the run the command printed
// and is the session's own release, not one found by its tag alone. A failed one too: the tag is what counts.
func TestCourse_aTagClosesADispatchedRelease(t *testing.T) {
	for _, failed := range []bool{false, true} {
		l, git := shipped(t)
		if failed {
			l.add(event.KindCourseRun, event.CourseRun{Run: shipRun, Conclusion: "cancelled"})
		}
		passes := len(l.f.Spans())
		l.add(event.KindCoursePinned, event.CoursePinned{Repo: "trick77/flow", Commit: "e716b345"})
		l.add(event.KindCourseTagged, event.CourseTagged{Repo: "trick77/flow", Tag: "0.1.254"})
		want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateDone, 1)
		if r := l.f.Release(); r == nil || r.Run != shipRun || r.Version != "0.1.254" || r.Tagged {
			t.Fatalf("failed %v: release %+v", failed, r)
		}
		if len(l.f.Spans()) != passes || l.f.AwaitingRun() != nil {
			t.Fatalf("failed %v: spans %+v, awaiting %q", failed, l.f.Spans(), l.f.AwaitingRun())
		}
	}
}

// A dispatch that printed no run address leaves nothing to ask how it ended: the command counts, as any other
// release command does. A merge after a dispatch is not in its run: the release is still to come.
func TestCourse_aDispatchWithoutARunCountsAsTheCommand(t *testing.T) {
	l, git := shipped(t)
	l.bashOut("rel2", "gh workflow run Release -f bump=patch >/dev/null", "/w/s/flow", "")
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateDone, 1)

	l, git = shipped(t)
	l.bashIn("m2", "gh pr merge 395 --rebase", "/w/s/flow", event.ToolStatusOk)
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStatePending, 0)
	if l.f.Release() != nil || l.f.AwaitingRun() != nil {
		t.Fatalf("release %+v, awaiting %q", l.f.Release(), l.f.AwaitingRun())
	}
}

// What the host reads of a run beside its end: a failed one that runs again waits again, one that succeeded after
// all is done; a run nobody could read counts as its command, one given up failed. A done release is done since its
// command, so a deploy begun between the run's end and the host's read of it is this release's.
func TestCourse_aRunsLaterWords(t *testing.T) {
	l, git := shipped(t)
	began := l.f.Release().At
	run := func(conclusion string) {
		l.add(event.KindCourseRun, event.CourseRun{Run: shipRun, Conclusion: conclusion})
	}
	if l.f.RunTells(shipRun, RunAgain) || !l.f.RunTells(shipRun, "failure") {
		t.Fatal("waiting: only an end tells")
	}
	run("failure")
	if l.f.RunTells(shipRun, "cancelled") || !slices.Equal(l.f.FailedRun(), []string{shipRun}) {
		t.Fatalf("failed: a second failure tells nothing; failed runs %q", l.f.FailedRun())
	}
	run(RunAgain)
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateCi, 1)
	run(RunGaveUp)
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateFailed, 1)
	run(RunSuccess) // rerun and read only once it ended
	if r := want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateDone, 1); r.At == nil || !r.At.Equal(began) {
		t.Fatalf("done since %v, want the command's start %v", r.At, began)
	}
	if l.f.RunTells(shipRun, "failure") || l.f.FailedRun() != nil || l.f.AwaitingRun() != nil {
		t.Fatal("done: nothing more to tell")
	}

	l, git = shipped(t)
	l.add(event.KindCourseRun, event.CourseRun{Run: shipRun, Conclusion: RunUnread})
	want(t, l.f.Steps(git), event.CourseStepIdRelease, event.CourseStateDone, 1)
}

// The run a dispatch waits for is the one its own call printed last, not one an earlier segment looked at.
func TestCourse_theDispatchedRunIsTheLastPrinted(t *testing.T) {
	l, _ := shipped(t)
	l.add(event.KindCourseRun, event.CourseRun{Run: shipRun, Conclusion: "failure"})
	const next = "https://github.com/trick77/flow/actions/runs/49896999999"
	l.bashOut("rel2", "gh run view 49896423847; gh workflow run Release -f bump=patch", "/w/s/flow",
		"View this run on GitHub: "+shipRun+"\n"+next+"\n")
	if a := l.f.AwaitingRun(); !slices.Equal(a, []string{next}) {
		t.Fatalf("awaiting %q", a)
	}
}

func TestDispatchingAndRerun(t *testing.T) {
	for cmd, want := range map[string]bool{
		"gh workflow run Release -f bump=patch":                         true,
		"gh workflow run release.yaml && sleep 8 && gh run list -L 1":   true,
		"gh workflow run Release && gh release create v1.2.3":           false,
		"gh release create v1.2.3":                                      false,
		"git push origin v1.2.3":                                        false,
		"gh workflow run ci.yaml":                                       false,
		"gh run watch 7 --exit-status":                                  false,
		"gh workflow run Release -f bump=patch && git push origin main": true,
	} {
		if got := Dispatching(cmd); got != want {
			t.Errorf("Dispatching(%q) = %v", cmd, got)
		}
	}
	for cmd, want := range map[string]string{
		"gh run rerun 49896423847 && sleep 10":   "49896423847",
		"gh run rerun --failed 49896423847":      "49896423847",
		"gh -R o/r run rerun 7":                  "7",
		"gh run rerun":                           "",
		"gh run rerun --job 61234567890":         "",
		"gh run rerun --job=61234567890":         "",
		"gh run view 49896423847 --log-failed":   "",
		"echo gh run rerun x; gh run rerun last": "",
	} {
		if got := Rerun(cmd); got != want {
			t.Errorf("Rerun(%q) = %q, want %q", cmd, got, want)
		}
	}
}

func ran(repo, head string, pass bool, l *log) event.CheckRan {
	r := event.CheckRan{Repo: repo, Head: head, Started: l.at, Ended: l.at, Result: event.CheckResultPass,
		Steps: []event.CheckStep{{Name: "conform", Status: event.CheckStatusPass}}}
	if !pass {
		r.Result = event.CheckResultFail
		r.Steps = append(r.Steps, event.CheckStep{Name: "go test", Status: event.CheckStatusFail})
	}
	return r
}

// The incident's gate: rebased, the push failed its gate, and the pull request merged anyway. Git only knows a
// pass, so the strip showed a gate still to come. The gate's own record tells: failed on HEAD before the merge, and
// after it, with nothing left to push, the last run on the session's head, the check by hand that passed.
func TestCourse_theGateReadsItsLastRunWhereGitCannotTell(t *testing.T) {
	const flow = "trick77/flow"
	l := &log{t: t, f: NewShip(), at: newLog(t).at, turn: "t1"}
	l.f.Defaults = []string{"master"}
	l.add(event.KindSessionStarted, event.SessionStarted{Cwd: "/w/s/flow"}).
		add(event.KindWorktreeAdded, event.WorktreeAdded{Repo: flow, Branch: "agent", Path: "/w/s/flow",
			BaseRef: "origin/master"}).
		add(event.KindCommitsAdded, event.CommitsAdded{Repo: flow, Count: 1, Ahead: 1, Head: "f1"})
	// Never pushed: a failed run on HEAD is a failed gate, one on another commit says nothing about this one.
	unpushed := []Git{{Repo: flow, Head: "f1", Hook: true, Ahead: 1}}
	l.saw(unpushed)
	l.add(event.KindCheckRan, ran(flow, "f0", false, l))
	want(t, l.f.Steps(unpushed), event.CourseStepIdGate, event.CourseStatePending, 0)
	l.add(event.KindCheckRan, ran(flow, "f1", false, l))
	if g := want(t, l.f.Steps(unpushed), event.CourseStepIdGate, event.CourseStateFailed, 0); g.Commit != "f1" ||
		g.At == nil || !g.At.Equal(l.at.Add(-time.Second)) { // the run's own end, not the event's time
		t.Fatalf("gate %+v", g)
	}
	// A check by hand that passes is no push: the gate is still to pass.
	l.add(event.KindCheckRan, ran(flow, "f1", true, l))
	want(t, l.f.Steps(unpushed), event.CourseStepIdGate, event.CourseStatePending, 0)
	// Pushed at an older commit and failed on the new HEAD: failed, not stale.
	stale := []Git{{Repo: flow, Head: "f2", Pushed: "f1", Hook: true, Ahead: 2}}
	l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: flow, Count: 1, Ahead: 2, Head: "f2"})
	l.saw(stale)
	want(t, l.f.Steps(stale), event.CourseStepIdGate, event.CourseStateStale, 0)
	l.add(event.KindCheckRan, ran(flow, "f2", false, l))
	want(t, l.f.Steps(stale), event.CourseStepIdGate, event.CourseStateFailed, 0)
	// A gate that passed stays what git says.
	pushed := []Git{{Repo: flow, Head: "f2", Pushed: "f2", Hook: true, Ahead: 2}}
	want(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 0)

	// Merged on a stale gate: nothing kept, nothing ahead. The last run on the session's head decides.
	l.bashIn("m1", "gh pr merge 394 --rebase", "/w/s/flow", event.ToolStatusOk)
	merged := []Git{{Repo: flow, Head: "f2"}}
	l.saw(merged)
	want(t, l.f.Steps(merged), event.CourseStepIdGate, event.CourseStateFailed, 0)
	l.add(event.KindCheckRan, ran(flow, "f2", true, l))
	if g := want(t, l.f.Steps(merged), event.CourseStepIdGate, event.CourseStateDone, 0); g.Commit != "f2" ||
		g.At == nil || !g.At.Equal(l.at.Add(-time.Second)) { // the run's own end, not the event's time
		t.Fatalf("gate after the check by hand: %+v", g)
	}
}
