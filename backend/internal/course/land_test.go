package course

import (
	"slices"
	"testing"

	"github.com/trick77/flow/internal/event"
)

const landCmd = "/opt/flow/bin/flowd land 7 2>&1 | tail -20"

// rebased is the worktree after a landing that rebased: another HEAD than the one reviewed.
var rebased = []Git{{Repo: "o/r", Head: "d4", Pushed: "d4", Hook: true, Ahead: 1}}

// The guard asks for the review and not for the gate, which the command runs itself; with no hook to run it, for both.
func TestLand_guard(t *testing.T) {
	l := builtLog(t)
	missing := func(cmd string, git []Git) []event.CourseStepId { return l.f.CheckIn(cmd, "", git).Missing }
	if got := missing(landCmd, notPushed); !slices.Equal(got, []event.CourseStepId{event.CourseStepIdCodeReview}) {
		t.Fatalf("without a review: %v", got)
	}
	l.review("r", "Result:\n[]")
	l.saw(notPushed)
	if got := missing(landCmd, notPushed); len(got) != 0 {
		t.Fatalf("reviewed, not gated: %v", got)
	}
	gate := []event.CourseStepId{event.CourseStepIdGate}
	if got := missing(landCmd, []Git{{Repo: "o/r", Head: "c3", Ahead: 1, Gated: true}}); !slices.Equal(got, gate) {
		t.Fatalf("no hook: %v", got)
	}
	for _, cmd := range []string{"gh pr merge 7", landCmd + "; gh pr merge 8", landCmd + "; git push --no-verify",
		"/opt/flow/bin/flowd land 7; T=\"a; b\" gh pr merge 8 --rebase"} {
		if got := missing(cmd, notPushed); !slices.Equal(got, gate) {
			t.Errorf("%s: %v", cmd, got)
		}
	}
}

// The gate and the merge are done at the landing's end, on the HEAD it rebased to.
func TestLand_stamps(t *testing.T) {
	for name, launch := range map[string]func(l *log){
		"foreground": func(l *log) { l.bash("m", landCmd, event.ToolStatusOk) },
		"background": func(l *log) {
			l.background("m", landCmd, "").turnEnded()
			want(t, l.f.Steps(notPushed), event.CourseStepIdMerge, event.CourseStatePending, 0)
			l.taskEnded("m", event.TaskEndStatusCompleted)
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := builtLog(t).review("r", "Result:\n[]")
			l.saw(notPushed)
			launch(l)
			if !l.f.GitMoved() {
				t.Fatal("the landing moved git, nobody reads it")
			}
			l.saw(rebased)
			for _, id := range []event.CourseStepId{event.CourseStepIdGate, event.CourseStepIdMerge} {
				if s := want(t, l.f.Steps(rebased), id, event.CourseStateDone, 0); s.Commit != "d4" {
					t.Errorf("%s of %q, want the rebased HEAD", id, s.Commit)
				}
			}
		})
	}
	l := builtLog(t).review("r", "Result:\n[]")
	l.bash("m", landCmd, event.ToolStatusError)
	want(t, l.f.Steps(notPushed), event.CourseStepIdMerge, event.CourseStatePending, 0)
	// Behind a pipe a landing that failed ends ok.
	l.bashOut("m2", landCmd, "", "the push did not pass (gate output above): exit status 1\n"+LandNotMerged)
	want(t, l.f.Steps(notPushed), event.CourseStepIdMerge, event.CourseStatePending, 0)
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStatePending, 0)
}

// In the background a failed landing behind a pipe completes, with no output: its own word counts.
func TestLand_failedInTheBackground(t *testing.T) {
	l := builtLog(t).review("r", "Result:\n[]")
	l.saw(notPushed)
	l.background("m", landCmd, "").turnEnded()
	l.add(event.KindGateStarted, event.GateStarted{ToolID: "m", Landing: true, Failed: true})
	l.taskEnded("m", event.TaskEndStatusCompleted)
	for _, id := range []event.CourseStepId{event.CourseStepIdGate, event.CourseStepIdMerge} {
		want(t, l.f.Steps(notPushed), id, event.CourseStatePending, 0)
	}
}

// In the background a landing that confirms its merge counts only with that word: its failure's may be lost. One of a
// log from before it confirmed counts by its status, as does one in the foreground.
func TestLand_confirms(t *testing.T) {
	background := func(l *log) { l.background("m", landCmd, "") }
	ended := func(l *log) { l.taskEnded("m", event.TaskEndStatusCompleted) }
	for name, c := range map[string]struct {
		launch func(l *log)
		notes  []event.GateStarted
		end    func(l *log)
		want   event.CourseState
	}{
		"no word": {background, []event.GateStarted{{ToolID: "m", Landing: true, Confirms: true}}, ended,
			event.CourseStatePending},
		"no word, held for load": {background, []event.GateStarted{{ToolID: "m", WaitedMs: 1500, Confirms: true},
			{ToolID: "m", WaitedMs: 1500, Landing: true}}, ended, event.CourseStatePending},
		"no word, ended before its launch returned": {
			func(l *log) { l.shellStarted("m", landCmd).taskStarted("m", true) },
			[]event.GateStarted{{ToolID: "m", Landing: true, Confirms: true}},
			func(l *log) { ended(l); l.launch("m", "") }, event.CourseStatePending},
		"merged": {background, []event.GateStarted{{ToolID: "m", Landing: true, Confirms: true},
			{ToolID: "m", Landing: true, Merged: true}}, ended, event.CourseStateDone},
		"old log": {background, []event.GateStarted{{ToolID: "m", WaitedMs: 1500, Landing: true}}, ended,
			event.CourseStateDone},
		"foreground": {func(l *log) { l.shellStarted("m", landCmd) },
			[]event.GateStarted{{ToolID: "m", Landing: true, Confirms: true}},
			func(l *log) { l.launch("m", "") }, event.CourseStateDone},
		// flowd land 7 || (sleep 60; flowd land 7): the last word counts.
		"failed, then merged": {background, []event.GateStarted{{ToolID: "m", Landing: true, Confirms: true},
			{ToolID: "m", Landing: true, Failed: true}, {ToolID: "m", Landing: true, Confirms: true},
			{ToolID: "m", Landing: true, Merged: true}}, ended, event.CourseStateDone},
		"merged, then failed": {background, []event.GateStarted{{ToolID: "m", Landing: true, Confirms: true},
			{ToolID: "m", Landing: true, Merged: true}, {ToolID: "m", Landing: true, Confirms: true},
			{ToolID: "m", Landing: true, Failed: true}}, ended, event.CourseStatePending},
		"failed, then merged, in the foreground": {func(l *log) { l.shellStarted("m", landCmd) },
			[]event.GateStarted{{ToolID: "m", Landing: true, Failed: true}, {ToolID: "m", Landing: true, Merged: true}},
			func(l *log) {
				l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m", Status: event.ToolStatusOk,
					Output: LandNotMerged + "\nmerged #7 (d4)"})
			}, event.CourseStateDone},
	} {
		t.Run(name, func(t *testing.T) {
			l := builtLog(t).review("r", "Result:\n[]")
			l.saw(notPushed)
			c.launch(l)
			for _, n := range c.notes {
				l.add(event.KindGateStarted, n)
			}
			c.end(l)
			git := notPushed
			if c.want == event.CourseStateDone {
				git = rebased
			}
			l.saw(git)
			for _, id := range []event.CourseStepId{event.CourseStepIdGate, event.CourseStepIdMerge} {
				want(t, l.f.Steps(git), id, c.want, 0)
			}
			if len(l.f.landNotes) != 0 {
				t.Errorf("notes kept after the call's end: %v", l.f.landNotes)
			}
		})
	}
}

// A git read begun before the landing's end may show the HEAD from before its rebase: it names no commit.
func TestLand_readBegunBeforeItsEnd(t *testing.T) {
	l := builtLog(t).review("r", "Result:\n[]")
	l.saw(notPushed)
	l.shellStarted("m", landCmd)
	began := l.at
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "m", Status: event.ToolStatusOk})
	l.f.SawGit(notPushed, began)
	l.saw(rebased)
	for _, id := range []event.CourseStepId{event.CourseStepIdGate, event.CourseStepIdMerge} {
		if s := want(t, l.f.Steps(rebased), id, event.CourseStateDone, 0); s.Commit != "d4" {
			t.Errorf("%s of %q, want the rebased HEAD", id, s.Commit)
		}
	}
}

// New work of the turn after a landing is the next cycle's, also when no commits.added told the landing's own: git
// had, or it rebased nothing.
func TestLand_workAfterIt(t *testing.T) {
	for name, saw := range map[string]bool{"git told": true, "nothing rebased, no git": false} {
		t.Run(name, func(t *testing.T) {
			l := newShipLog(t)
			l.commit("c3")
			l.background("m", landCmd, "").turnEnded()
			l.taskEnded("m", event.TaskEndStatusCompleted)
			if saw {
				l.saw(rebased)
			}
			l.turn = "t2"
			l.add(event.KindCommitsAdded, event.CommitsAdded{Repo: "o/r", Count: 1, Ahead: 2, Head: "e5"})
			want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStatePending, 0)
		})
	}
}

// The rebased commits a landing leaves are the merge's, not a next cycle's, also when it ends after its turn and on a
// replay, which reads no git; the commits after them are.
func TestLand_shipCycle(t *testing.T) {
	for name, saw := range map[string]bool{"live": true, "replay": false} {
		for _, between := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				l := newShipLog(t)
				l.commit("c3")
				l.background("m", landCmd, "")
				if between {
					l.turnEnded()
				}
				l.taskEnded("m", event.TaskEndStatusCompleted)
				if saw {
					l.saw(rebased)
				}
				l.turn = "t2"
				l.commit("d4").turnEnded()
				want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStateDone, 1)
				l.turn = "t3"
				l.commit("e5")
				want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStatePending, 0)
			})
		}
	}
}
