package course

import (
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
)

func TestNote(t *testing.T) {
	at := time.Date(2026, 12, 15, 20, 58, 2, 0, time.UTC)
	step := func(id event.CourseStepId, st event.CourseState) event.CourseStep {
		return event.CourseStep{ID: id, State: st, Round: 1, At: &at}
	}
	gate := step(event.CourseStepIdGate, event.CourseStateDone)
	gate.Commit = "cea28e4b13c309dd3e699fec10f943c159833289"
	merge := step(event.CourseStepIdMerge, event.CourseStateDone)
	merge.Pr = 376
	pull := &event.CoursePull{Number: 376, Method: event.CourseMergeMethodRebase}

	for _, tc := range []struct {
		name string
		c    event.CourseUpdated
		want string // the lines after the head; "" for no note
	}{
		{"nothing established", event.CourseUpdated{Steps: []event.CourseStep{
			step(event.CourseStepIdGate, event.CourseStatePending), step(event.CourseStepIdMerge, event.CourseStatePending),
			step(event.CourseStepIdRelease, event.CourseStatePending)}}, ""},
		{"the gate alone", event.CourseUpdated{Steps: []event.CourseStep{gate,
			step(event.CourseStepIdMerge, event.CourseStatePending)}}, ""},
		{"a tag closed the release", event.CourseUpdated{Pull: pull,
			Release: &event.CourseRelease{At: at, Version: "0.1.237", Tagged: true},
			Steps: []event.CourseStep{gate, merge, step(event.CourseStepIdRelease, event.CourseStateDone),
				step(event.CourseStepIdDeploy, event.CourseStatePending)}},
			"trick77/flow: #376 merged by rebase · released 0.1.237 (tag on origin, no release command of this session)"},
		{"the session's own release, deployed", event.CourseUpdated{Pull: pull,
			Release: &event.CourseRelease{At: at, Version: "0.1.237"},
			Deploy: &event.CourseDeploy{State: event.CourseDeployStateDone, Version: "0.1.237", Server: "flow",
				Target: "flow/flow", At: at},
			Steps: []event.CourseStep{gate, merge, step(event.CourseStepIdRelease, event.CourseStateDone),
				step(event.CourseStepIdDeploy, event.CourseStateDone)}},
			"trick77/flow: #376 merged by rebase · released 0.1.237 (this session's release command ended ok)\n" +
				"deployed 0.1.237 to flow/flow on flow"},
		{"the merge refused", event.CourseUpdated{Steps: []event.CourseStep{
			step(event.CourseStepIdGate, event.CourseStateStale), step(event.CourseStepIdMerge, event.CourseStateRefused)}},
			""},
		{"two repositories", event.CourseUpdated{
			Pulls:    []event.CoursePull{{Number: 1, Repo: "trick77/flow"}, {Number: 2, Repo: "trick77/ship", Method: event.CourseMergeMethodSquash}},
			Releases: []event.CourseRelease{{At: at, Version: "v0.1.201", Tagged: true, Repo: "trick77/ship"}},
			Steps: []event.CourseStep{
				{ID: event.CourseStepIdGate, State: event.CourseStateRunning, Round: 1, Repo: "trick77/flow"},
				{ID: event.CourseStepIdMerge, State: event.CourseStateDone, Round: 1, Repo: "trick77/flow", Pr: 1},
				{ID: event.CourseStepIdRelease, State: event.CourseStatePending, Round: 1, Repo: "trick77/flow"},
				{ID: event.CourseStepIdMerge, State: event.CourseStateDone, Round: 1, Repo: "trick77/ship", Pr: 2},
				{ID: event.CourseStepIdRelease, State: event.CourseStateDone, Round: 1, Repo: "trick77/ship"}}},
			"trick77/flow: #1 merged\n" +
				"trick77/ship: #2 merged by squash · released v0.1.201 (tag on origin, no release command of this session)"},
	} {
		got := Note(tc.c, "trick77/flow")
		if tc.want == "" {
			if got != "" {
				t.Errorf("%s: a note for nothing: %q", tc.name, got)
			}
			continue
		}
		if want := noteHead + "\n" + tc.want + "]"; got != want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, want)
		}
		if strings.Contains(got, "pending") || strings.Contains(got, "gate") {
			t.Errorf("%s: a pending step or the gate in the note: %q", tc.name, got)
		}
	}
}

// A deploy reads as what its answer said then, never as what the server runs now; a part it lacks leaves no word behind.
func TestDeployNote(t *testing.T) {
	for _, tc := range []struct {
		d    event.CourseDeploy
		want string
	}{
		{event.CourseDeploy{State: event.CourseDeployStateDone, Version: "0.1.233", Target: "flow/flow", Server: "flow"},
			"deployed 0.1.233 to flow/flow on flow"},
		{event.CourseDeploy{State: event.CourseDeployStateDone, Target: "flow/flow", Server: "flow"},
			"deployed to flow/flow on flow"},
		{event.CourseDeploy{State: event.CourseDeployStateDone, Version: "0.1.233", Server: "flow"}, "deployed 0.1.233 on flow"},
		{event.CourseDeploy{State: event.CourseDeployStateDone, Version: "0.1.233", Target: "flow/flow"},
			"deployed 0.1.233 to flow/flow"},
		{event.CourseDeploy{State: event.CourseDeployStateDone}, "deployed"},
		{event.CourseDeploy{State: event.CourseDeployStateRunning, Target: "flow/flow", Server: "flow"},
			"deploy running, flow/flow on flow"},
		{event.CourseDeploy{State: event.CourseDeployStateFailed, Version: "0.1.233", Target: "flow/flow", Server: "flow"},
			"deploy failed, flow/flow on flow"},
		{event.CourseDeploy{State: event.CourseDeployStateRunning, Server: "flow"}, "deploy running on flow"},
		{event.CourseDeploy{State: event.CourseDeployStateFailed}, "deploy failed"},
	} {
		if got := deployNote(&tc.d); got != tc.want {
			t.Errorf("%+v:\n got %q\nwant %q", tc.d, got, tc.want)
		}
	}
	if got := deployNote(nil); got != "" {
		t.Errorf("no deploy: %q", got)
	}
}

// The text is the course's alone: the same course at another time, with or without git's word, is the same text, so
// it is told once.
func TestNote_holdsNoTimeAndNoGit(t *testing.T) {
	c := func(at time.Time, work []event.CourseWork, gate event.CourseState) event.CourseUpdated {
		return event.CourseUpdated{Release: &event.CourseRelease{At: at, Version: "1.0.0", Tagged: true}, Work: work,
			Head:   work[0].Repo,
			Deploy: &event.CourseDeploy{State: event.CourseDeployStateRunning, At: at},
			Steps: []event.CourseStep{{ID: event.CourseStepIdGate, State: gate, Round: 1},
				{ID: event.CourseStepIdRelease, State: event.CourseStateDone, Round: 1, At: &at}}}
	}
	a := Note(c(time.Unix(1, 0), []event.CourseWork{{}}, event.CourseStatePending), "o/r")
	b := Note(c(time.Unix(999, 0), []event.CourseWork{{Repo: "o/r", Ahead: 2, Pushed: true}}, event.CourseStateDone), "o/r")
	if a != b || a == "" {
		t.Fatalf("%q and %q", a, b)
	}
}
