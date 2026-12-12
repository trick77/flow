package course

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
)

// deployDone is the state of a run the server's agent reported done.
const deployDone = "done"

// deployLine is the first line of a deploy answer about one run, as sessions' runText writes it:
// deploy <id> <state> <server> <project>/<service>[ <before> -> <after>].
var deployLine = regexp.MustCompile(`^deploy (\S+) (done|failed|running) .+ \S*/\S*(?: \S+ -> \S+)?$`)

// DeployEnded reads a deploy tool answer: the state of the run it reports (done, failed, running), ok only when its
// first line is a run's. The list of targets (a call without arguments) reports no run.
func DeployEnded(output string) (state string, ok bool) {
	_, state, ok = deployRun(output)
	return state, ok
}

// deployRun is DeployEnded with the run's id.
func deployRun(output string) (id, state string, ok bool) {
	first, _, _ := strings.Cut(output, "\n")
	m := deployLine.FindStringSubmatch(strings.TrimRight(first, "\r"))
	if m == nil {
		return "", "", false
	}
	return m[1], m[2], true
}

// deployCall is a deploy tool call running: whether it is a start, when it began, and whether it is stale (it began
// before a release, merge or new cycle that came while it ran).
type deployCall struct {
	start bool
	at    time.Time
	stale bool
}

// deployStarted reads a deploy call's input. A start is a call without id that names a project or a service: the
// same decision as the server's switch in sessions.(*Service).deploy (an id is a status query, whatever else is set).
func deployStarted(input json.RawMessage, at time.Time) deployCall {
	var in struct {
		ID      string `json:"id"`
		Project string `json:"project"`
		Service string `json:"service"`
	}
	_ = json.Unmarshal(input, &in)
	return deployCall{start: in.ID == "" && (in.Project != "" || in.Service != ""), at: at}
}

// deployFinished takes a deploy call's end: a start's answer makes its run this session's (from the call's begin);
// a run of this session reported done stamps the step, its pass from m (the call's start), unless its start began
// before the release it would deploy, or a merge put the release back to pending and no new one is done. A stale
// call's answer records nothing.
func (f *Fold) deployFinished(c deployCall, ok bool, output string, m mark, at time.Time) {
	if c.stale {
		return
	}
	id, state, found := deployRun(output)
	if !found {
		return
	}
	if _, known := f.deployRuns[id]; c.start && !known {
		f.deployRuns[id] = c.at
	}
	began, mine := f.deployRuns[id]
	if !ok || !mine || state != deployDone || f.anyUnreleased() {
		return
	}
	if rel := f.steps[event.CourseStepIdRelease]; rel.state == event.CourseStateDone && !began.After(rel.at) {
		return
	}
	f.finishFrom(event.CourseStepIdDeploy, m, at)
}

// deploying reports whether tool is a deploy call running.
func (f *Fold) deploying(tool string) bool {
	_, ok := f.deploys[tool]
	return ok
}

// forgetDeploys drops the runs this session started and marks its deploy calls running stale: a new release, merge
// or cycle is deployed by a later start. A stale call stays known, so its end is still taken as a deploy call's.
func (f *Fold) forgetDeploys() {
	for tool, c := range f.deploys {
		c.stale = true
		f.deploys[tool] = c
	}
	f.deployRuns = map[string]time.Time{}
}
