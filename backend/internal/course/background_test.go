package course

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

const launchText = "Command running in background with ID: b1. Output is being written to: /tmp/b1.output"

// task is an event of the task the call parent launched.
func (l *log) task(parent string, kind event.EventKind, p any) *log {
	l.parent = parent
	defer func() { l.parent = "" }()
	return l.add(kind, p)
}

func (l *log) taskStarted(id string, background bool) *log {
	return l.task(id, event.KindTaskStarted, event.TaskStarted{TaskID: "task-" + id, Kind: event.TaskKindShell,
		Background: background})
}

func (l *log) taskEnded(id string, st event.TaskEndStatus) *log {
	return l.task(id, event.KindTaskEnded, event.TaskEnded{TaskID: "task-" + id, Status: st})
}

func (l *log) shellStarted(id, cmd string) *log {
	return l.add(event.KindToolStarted, event.ToolStarted{ToolID: id, Name: "Bash", Kind: event.ToolKindBash, Command: cmd})
}

func (l *log) launch(id, cwd string) *log {
	return l.add(event.KindToolFinished, event.ToolFinished{ToolID: id, Status: event.ToolStatusOk, Cwd: cwd,
		Output: launchText})
}

// background is a shell call run in the background from its start: its command runs until taskEnded.
func (l *log) background(id, cmd, cwd string) *log {
	return l.shellStarted(id, cmd).taskStarted(id, true).launch(id, cwd)
}

// moved is a shell call moved to the background after its timeout.
func (l *log) moved(id, cmd, cwd string) *log {
	l.shellStarted(id, cmd).taskStarted(id, false)
	l.task(id, event.KindTaskUpdated, event.TaskUpdated{TaskID: "task-" + id, Background: true})
	return l.launch(id, cwd)
}

// launches are the ways a command gets into the background.
var launches = map[string]func(l *log, id, cmd, cwd string) *log{
	"from its start": (*log).background,
	"after timeout":  (*log).moved,
}

var notPushed = []Git{{Repo: "o/r", Head: "c3", Hook: true, Ahead: 1}}

// spanOf is the latest pass of a step in a repository ("": the first, alone in the cycle).
func spanOf(t *testing.T, l *log, id event.CourseStepId, repo string) event.CourseSpan {
	t.Helper()
	spans := l.f.Spans()
	for i := len(spans) - 1; i >= 0; i-- {
		if spans[i].Step == id && spans[i].Repo == repo {
			return spans[i]
		}
	}
	t.Fatalf("no %s span of %q in %+v", id, repo, spans)
	return event.CourseSpan{}
}

func TestBackground_theGateRunsUntilThePushsTaskEnds(t *testing.T) {
	for name, launch := range launches {
		t.Run(name, func(t *testing.T) {
			l := builtLog(t)
			start := l.seq()
			launch(l, "p", "git push origin x 2>&1 | tail -3", "")
			running := func(when string) {
				t.Helper()
				l.saw(notPushed)
				if g := want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStateRunning, 1); g.At == nil ||
					!g.At.Equal(l.events[start].TS) {
					t.Fatalf("%s: gate %+v, want it running since the call's start", when, g)
				}
				if s := spanOf(t, l, event.CourseStepIdGate, ""); s.End != nil {
					t.Fatalf("%s: span %+v ended", when, s)
				}
			}
			running("launched")
			l.turnEnded()
			running("turn over")
			l.turn = "t2"
			l.bash("x", "ls", event.ToolStatusOk).turnEnded()
			running("next turn over")

			l.f.GitMoved()
			l.taskEnded("p", event.TaskEndStatusCompleted)
			end := l.at
			if !l.f.GitMoved() {
				t.Fatal("git not read after the push's end")
			}
			want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStateRunning, 1) // git not read since
			l.saw(pushed)
			if g := want(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 1); g.At == nil || !g.At.Equal(end) {
				t.Fatalf("gate %+v, want it done at %v", g, end)
			}
			s := spanOf(t, l, event.CourseStepIdGate, "")
			if s.Seq != start+1 || s.End == nil || !s.End.Equal(end) {
				t.Fatalf("span %+v, want seq %d ended at %v", s, start+1, end)
			}
			if len(l.f.shells) != 0 || len(l.f.starts) != 0 || len(l.f.bash) != 0 {
				t.Fatalf("kept after its end: %+v %+v %v", l.f.shells, l.f.starts, l.f.bash)
			}
		})
	}
}

// A push piped into another command completes though its gate failed: git and the gate's own record tell.
func TestBackground_aCompletedPushIsNoPassedGate(t *testing.T) {
	l := builtLog(t)
	l.background("p", "git push origin x 2>&1 | tail -3", "").turnEnded().taskEnded("p", event.TaskEndStatusCompleted)
	l.saw(notPushed)
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStatePending, 1)
	l.add(event.KindCheckRan, ran("o/r", "c3", false, l))
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStateFailed, 1)
}

func TestBackground_aFailedPush(t *testing.T) {
	l := builtLog(t)
	bgPush(l, "p")
	l.turnEnded().taskEnded("p", event.TaskEndStatusFailed)
	end := l.at
	l.saw(notPushed)
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStatePending, 1)
	if s := spanOf(t, l, event.CourseStepIdGate, ""); s.End == nil || !s.End.Equal(end) {
		t.Fatalf("span %+v, want it ended at %v", s, end)
	}
	if !l.f.pushFailed {
		t.Fatal("a unit from here on mends no failed push")
	}
}

func TestBackground_aMergeOrReleaseCountsAtItsTasksEnd(t *testing.T) {
	for cmd, step := range map[string]event.CourseStepId{
		"gh pr merge 5 --rebase":      event.CourseStepIdMerge,
		"git push origin HEAD:master": event.CourseStepIdMerge,
		"gh release create v1.2.3":    event.CourseStepIdRelease,
	} {
		for name, launch := range launches {
			for _, st := range event.TaskEndStatusValues {
				t.Run(fmt.Sprintf("%s %s %s", cmd, name, st), func(t *testing.T) {
					l := builtLog(t)
					start := l.seq()
					launch(l, "m", cmd, "")
					want(t, l.f.Steps(nil), step, event.CourseStatePending, 0)
					l.turnEnded()
					want(t, l.f.Steps(nil), step, event.CourseStatePending, 0)
					l.taskEnded("m", st)
					if st != event.TaskEndStatusCompleted {
						want(t, l.f.Steps(nil), step, event.CourseStatePending, 0)
						return
					}
					want(t, l.f.Steps(nil), step, event.CourseStateDone, 1)
					if s := spanOf(t, l, step, ""); s.Seq != start+1 || s.End == nil || !s.End.Equal(l.at) {
						t.Fatalf("span %+v, want seq %d ended at %v", s, start+1, l.at)
					}
				})
			}
		}
	}
}

// A task that ended before its call's tool.finished: the call's end is the command's, with the task's status when it
// ran in the background.
func TestBackground_aTaskThatEndedBeforeTheLaunch(t *testing.T) {
	for st, state := range map[event.TaskEndStatus]event.CourseState{
		event.TaskEndStatusCompleted: event.CourseStateDone,
		event.TaskEndStatusFailed:    event.CourseStatePending,
	} {
		l := builtLog(t).shellStarted("m", "gh pr merge 5 --rebase").taskStarted("m", true).taskEnded("m", st)
		want(t, l.f.Steps(nil), event.CourseStepIdMerge, event.CourseStatePending, 0)
		l.launch("m", "")
		want(t, l.f.Steps(nil), event.CourseStepIdMerge, state, 0)
		if len(l.f.shells) != 0 {
			t.Fatalf("%s: kept %+v", st, l.f.shells)
		}
	}
}

// A push in a repository beside the first, which its launch's cwd places there: its gate runs across the turn's end.
func TestBackground_aPushInAnotherRepository(t *testing.T) {
	l := twoTrees(t).background("p", "git push origin x", "/w/s/b")
	before := []Git{{Repo: "o/b", Head: "b1", Hook: true, Ahead: 1}}
	after := []Git{{Repo: "o/b", Head: "b1", Pushed: "b1", Hook: true, Ahead: 1}}
	check := func(git []Git, state event.CourseState, ended bool) {
		t.Helper()
		if g := repoStep(t, l.f.Steps(git), event.CourseStepIdGate, "o/b"); g.State != state {
			t.Fatalf("gate %+v, want %s", g, state)
		}
		if s := spanOf(t, l, event.CourseStepIdGate, "o/b"); (s.End != nil) != ended {
			t.Fatalf("span %+v, want ended %v", s, ended)
		}
	}
	check(before, event.CourseStateRunning, false)
	l.turnEnded().saw(before)
	check(before, event.CourseStateRunning, false)
	l.taskEnded("p", event.TaskEndStatusCompleted)
	end := l.at
	l.saw(after)
	check(after, event.CourseStateDone, true)
	if s := spanOf(t, l, event.CourseStepIdGate, "o/b"); !s.End.Equal(end) {
		t.Fatalf("span %+v, want it ended at %v", s, end)
	}
}

// The agent process is gone, and with it the end of what it ran in the background.
func TestBackground_goneWithTheAgentProcess(t *testing.T) {
	for name, gone := range map[string]func(l *log){
		"lost": func(l *log) { l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeLost}) },
		"adapter": func(l *log) {
			l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeError, ErrorCode: "adapter_exited"})
		},
		"provider": func(l *log) {
			l.add(event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeError, ErrorCode: "provider_exited"})
		},
		"restart": func(l *log) { l.f.Recovered() },
	} {
		t.Run(name, func(t *testing.T) {
			l := builtLog(t)
			bgPush(l, "p")
			l.turnEnded()
			l.f.GitMoved()
			gone(l)
			if !l.f.GitMoved() {
				t.Fatal("git not read again")
			}
			l.saw(notPushed)
			want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStatePending, 1)
			if s := spanOf(t, l, event.CourseStepIdGate, ""); s.End == nil || !s.End.Equal(l.at) {
				t.Fatalf("span %+v, want it ended at %v", s, l.at)
			}

			l = twoTrees(t).background("p", "git push origin x", "/w/s/b").turnEnded()
			gone(l)
			if s := spanOf(t, l, event.CourseStepIdGate, "o/b"); s.End == nil || len(l.f.otherOf("o/b").pushing) != 0 {
				t.Fatalf("another repository's push still runs: %+v", s)
			}
		})
	}
}

// A restart the log holds ends the calls of the process before it where that one's log ended, as the host that
// restarted then folded it: not at a later restart, nor when the host came back.
func TestBackground_aReplayFoldsAnEarlierRestart(t *testing.T) {
	l := builtLog(t)
	bgPush(l, "p")
	l.turnEnded()
	end := l.at
	l.f.Recovered()
	l.at = l.at.Add(8 * time.Hour)
	l.add(event.KindSessionBackground, event.SessionBackground{Count: 0}).
		add(event.KindSessionResumed, event.SessionResumed{Reason: event.ResumeReasonMessage})
	l.turn = "t2"
	l.bash("x", "ls", event.ToolStatusOk).turnEnded()

	f := New()
	f.Defaults = []string{"master"}
	for _, e := range l.events {
		f.Apply(e)
	}
	if len(f.shells) != 0 || len(f.pushing) != 0 || len(f.bash) != 0 {
		t.Fatalf("still running: %+v %v %v", f.shells, f.pushing, f.bash)
	}
	f.Recovered()
	if live, replayed := l.f.Spans(), f.Spans(); !reflect.DeepEqual(live, replayed) {
		t.Fatalf("replayed %+v, live %+v", replayed, live)
	}
	if s := spanOf(t, l, event.CourseStepIdGate, ""); s.End == nil || !s.End.Equal(end) {
		t.Fatalf("span %+v, want it ended at %v", s, end)
	}
}

func TestBackground_aForegroundPush(t *testing.T) {
	l := builtLog(t).shellStarted("p", "git push origin x").taskStarted("p", false).
		taskEnded("p", event.TaskEndStatusCompleted)
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStateRunning, 1)
	l.add(event.KindToolFinished, event.ToolFinished{ToolID: "p", Status: event.ToolStatusOk, Output: gateOut})
	end := l.at
	l.saw(pushed)
	if g := want(t, l.f.Steps(pushed), event.CourseStepIdGate, event.CourseStateDone, 1); g.At == nil || !g.At.Equal(end) {
		t.Fatalf("gate %+v, want it done at %v", g, end)
	}
	if got := l.f.GateLine(pushed); got != "ship: check passed in 3m1s" {
		t.Fatalf("gate line %q", got)
	}
	if len(l.f.shells) != 0 {
		t.Fatalf("kept %+v", l.f.shells)
	}

	// One still open when its turn ends is the turn's.
	l = builtLog(t).shellStarted("p", "git push origin x").taskStarted("p", false).turnEnded()
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStatePending, 1)
	if len(l.f.shells) != 0 {
		t.Fatalf("kept %+v", l.f.shells)
	}
}

func TestBackground_aSubagentsTaskIsNoShellCalls(t *testing.T) {
	l := builtLog(t)
	bgPush(l, "p")
	l.agent("u2", "implementer").taskStarted("u2", true).taskEnded("u2", event.TaskEndStatusCompleted)
	if len(l.f.shells) != 1 || !l.f.unitRuns() {
		t.Fatalf("shells %+v, unit runs %v", l.f.shells, l.f.unitRuns())
	}
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStateRunning, 1)
}

// The calls kept are bounded: the oldest push given up runs no gate any more.
func TestBackground_bounded(t *testing.T) {
	l := builtLog(t)
	bgPush(l, "p")
	for i := range maxShells {
		l.background(fmt.Sprintf("s%d", i), "sleep 1", "")
	}
	if len(l.f.shells) != maxShells {
		t.Fatalf("%d calls kept, want %d", len(l.f.shells), maxShells)
	}
	want(t, l.f.Steps(notPushed), event.CourseStepIdGate, event.CourseStatePending, 1)
	if s := spanOf(t, l, event.CourseStepIdGate, ""); s.End == nil {
		t.Fatalf("span %+v still open", s)
	}
}
