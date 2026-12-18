package course

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
)

// Bounds of what the fold keeps of the reviewers' answers.
const (
	maxPasses        = 8   // Fold.Passes: beyond it the oldest go
	maxFindings      = 32  // findings kept per pass: the first ones
	maxCheckSessions = 8   // plan review sessions waited for at once, and known for a further pass
	maxReviewText    = 300 // bytes of an objection's part, a finding's summary
	maxFindingFile   = 200 // bytes of a finding's file
	maxObjections    = 20  // Fold.Objections over the cycle's check passes (5 a pass): beyond it the oldest pass's go
)

// reviews is what the fold keeps for Objections and Passes: what the plan check and the code review answered. Nothing
// here changes a step but a check pass, which ends with its review session's answer.
type reviews struct {
	objections []objection        // the cycle's check passes', oldest pass first
	passes     []event.CoursePass // the cycle's code review passes, in order
	sessions   []checkWait        // plan review sessions whose answer is due (Fold.checkChild)
	// unread: a review session at rest gave the current pass no answer Flow could read (it failed, it is not done,
	// no OBJECTIONS: line): the pass then ends missing, never reviewed, also when another reviewer of its round
	// answered (its objections stay); a message to the one that failed checks again.
	unread bool
	// reviewers are the plan review sessions the session started, oldest first: a message to one is a further check
	// pass. Kept across cycles: the session is a reviewer whatever plan it checks.
	reviewers []reviewerSession
}

// reviewerSession is a plan review session and the model it runs on (zero: its child.started named none).
type reviewerSession struct {
	id    string
	model Model
}

// objection is a plan check objection and the review session that raised it ("": the plan-reviewer subagent): the
// reviewers of a round each answer the same pass.
type objection struct {
	event.CourseObjection
	by string
}

// checkWait is a plan review session whose answer to a check pass is due.
type checkWait struct {
	id   string
	pass int
}

// checkBegan begins check pass pass. The cycle's first forgets the earlier checks' objections; a further one keeps
// them: they are its earlier passes'.
func (f *Fold) checkBegan(pass int) {
	f.rv.unread = false
	if pass <= 1 {
		f.rv.objections = nil
	}
}

// checkSession notes a started plan review session running on model: its answer to pass comes in a wait_for_sessions
// answer, and a message to it later asks for a further pass. The check names its model when pass is the latest one
// begun (latest).
func (f *Fold) checkSession(id string, pass int, latest bool, model Model) {
	if id == "" {
		return
	}
	if !f.reviewer(id) {
		f.rv.reviewers = append(f.rv.reviewers, reviewerSession{id, model})
		if n := len(f.rv.reviewers) - maxCheckSessions; n > 0 {
			f.rv.reviewers = slices.Delete(f.rv.reviewers, 0, n)
		}
	}
	if latest {
		f.steps[event.CourseStepIdPlanCheck].model = model
	}
	if f.checkChild {
		f.checkAwait(id, pass)
	}
}

// reviewer: id is a plan review session the session started.
func (f *Fold) reviewer(id string) bool { return id != "" && f.reviewerAt(id) >= 0 }

func (f *Fold) reviewerAt(id string) int {
	return slices.IndexFunc(f.rv.reviewers, func(r reviewerSession) bool { return r.id == id })
}

// reviewerModel is the model plan review session id runs on; zero when not known.
func (f *Fold) reviewerModel(id string) Model {
	if i := f.reviewerAt(id); i >= 0 {
		return f.rv.reviewers[i].model
	}
	return Model{}
}

// checkAwait waits for a review session's answer to pass; an answer still due from it belongs to the newer pass.
func (f *Fold) checkAwait(id string, pass int) {
	f.rv.sessions = slices.DeleteFunc(f.rv.sessions, func(w checkWait) bool { return w.id == id })
	f.rv.sessions = append(f.rv.sessions, checkWait{id, pass})
	if n := len(f.rv.sessions) - maxCheckSessions; n > 0 {
		f.rv.sessions = slices.Delete(f.rv.sessions, 0, n)
	}
}

// checkSessionsGone forgets the plan review sessions' answers due: they count for no check any more (Fold.checkChild
// off). The sessions stay reviewers.
func (f *Fold) checkSessionsGone() { f.rv.sessions = nil }

// checkAnswered takes plan reviewer by's answer to check pass pass ("": the subagent's): its objections are its share
// of that pass's, when it is readable (ok); another reviewer's of the same pass stay. The cap drops the oldest pass's
// first.
func (f *Fold) checkAnswered(answer string, pass int, by string) (ok bool) {
	list, ok := adapterkit.Objections(answer)
	if !ok {
		return false
	}
	f.rv.objections = slices.DeleteFunc(f.rv.objections, func(o objection) bool { return o.Pass == pass && o.by == by })
	for _, o := range list {
		f.rv.objections = append(f.rv.objections, objection{event.CourseObjection{Claim: cutTitle(o.Claim, maxReviewText),
			Why: cutTitle(o.Why, maxReviewText), Change: cutTitle(o.Change, maxReviewText), Pass: pass}, by})
	}
	slices.SortStableFunc(f.rv.objections, func(a, b objection) int { return a.Pass - b.Pass })
	// Whole passes go, the oldest first, never the latest: a pass the list holds is all of it. A reviewer's answer holds
	// at most 5 (Objections), a round's at most maxCheckSessions of them: the latest stays whole even beyond the cap.
	for len(f.rv.objections) > maxObjections {
		oldest := f.rv.objections[0].Pass
		if oldest == f.rv.objections[len(f.rv.objections)-1].Pass {
			break
		}
		f.rv.objections = slices.DeleteFunc(f.rv.objections, func(o objection) bool { return o.Pass == oldest })
	}
	return true
}

// checkEnded forgets a plan review session the session ends (end_session): its answer will not come. A hung reviewer
// is ended before a new one checks again; still waited for, it would hold the next pass open until the approval.
func (f *Fold) checkEnded(id string) {
	f.rv.sessions = slices.DeleteFunc(f.rv.sessions, func(w checkWait) bool { return w.id == id })
}

// checkWaited reads the answers of the plan review sessions a wait_for_sessions answer tells at rest: each one's last
// text follows its head line, indented by two spaces. The answer ends the check's pass (at), once no other answer or
// reviewer call is due: the check is over before the plan it checked is proposed. A reviewer still waited for, or
// one whose create_session has no child.started yet, leaves the pass running (at the latest, the approval ends it).
// Only a session at status done whose answer has an OBJECTIONS: block reviewed the plan: one that
// failed, sits idle or answered otherwise ends the pass all the same (it waits no longer), but missing.
func (f *Fold) checkWaited(output string, at time.Time) {
	if len(f.rv.sessions) == 0 {
		return
	}
	ended := WaitedEnded(output)
	lines := strings.Split(output, "\n")
	answered := false
	for i := 0; i < len(lines); i++ {
		m := waitLine.FindStringSubmatch(lines[i])
		if m == nil || !slices.Contains(ended, m[1]) {
			continue
		}
		w := slices.IndexFunc(f.rv.sessions, func(w checkWait) bool { return w.id == m[1] })
		if w < 0 {
			continue
		}
		pass := f.rv.sessions[w].pass
		var text []string
		for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], "  ") || lines[i+1] == "") &&
			waitLine.FindStringSubmatch(lines[i+1]) == nil {
			i++
			text = append(text, strings.TrimPrefix(lines[i], "  "))
		}
		f.rv.sessions = slices.Delete(f.rv.sessions, w, w+1)
		if !f.checkAnswered(strings.Join(text, "\n"), pass, m[1]) || event.SessionStatus(m[2]) != event.SessionStatusDone {
			f.rv.unread = true
		}
		answered = true
	}
	if !answered || len(f.rv.sessions) > 0 || f.checkTool != "" ||
		slices.ContainsFunc(f.creates, func(c create) bool {
			// A reviewer of this pass still starting; one of an earlier pass whose child.started never came holds none,
			// nor a round whose sessions began (their answers are due as sessions).
			return !c.unit && !c.none && len(c.got) == 0 && c.pass == f.steps[event.CourseStepIdPlanCheck].count
		}) ||
		f.steps[event.CourseStepIdPlanCheck].state != event.CourseStateRunning {
		return
	}
	f.finish(event.CourseStepIdPlanCheck, at)
	f.checkChild, f.checkOK = false, !f.rv.unread
	if f.rv.unread {
		f.steps[event.CourseStepIdPlanCheck].state = event.CourseStateMissing
	}
}

// passBegan adds a code review pass at level, begun at at. One still open never ends: its call's end is not read.
func (f *Fold) passBegan(level string, at time.Time) {
	if n := len(f.rv.passes); n > 0 && f.rv.passes[n-1].End == nil {
		f.rv.passes = f.rv.passes[:n-1]
	}
	f.rv.passes = append(f.rv.passes, event.CoursePass{Level: level, At: at})
	if n := len(f.rv.passes) - maxPasses; n > 0 {
		f.rv.passes = slices.Delete(f.rv.passes, 0, n)
	}
}

// passEnded ends the open pass with its count (0 when cut) and the findings read from the output.
func (f *Fold) passEnded(at time.Time, count int, cut bool, list []event.CourseFinding) {
	n := len(f.rv.passes)
	if n == 0 || f.rv.passes[n-1].End != nil {
		return
	}
	p := &f.rv.passes[n-1]
	end := at
	p.End, p.Count, p.Cut = &end, count, cut
	if len(list) > maxFindings {
		list = list[:maxFindings]
	}
	p.Findings = list
}

// passGone takes the open pass back: its call failed or was stopped.
func (f *Fold) passGone() {
	if n := len(f.rv.passes); n > 0 && f.rv.passes[n-1].End == nil {
		f.rv.passes = f.rv.passes[:n-1]
	}
}

// countBefore is the findings of the last pass that ended before at (0: none, or its output was cut).
func (f *Fold) countBefore(at time.Time) int {
	for i := len(f.rv.passes) - 1; i >= 0; i-- {
		if p := f.rv.passes[i]; p.End != nil && !p.End.After(at) {
			return p.Count
		}
	}
	return 0
}

// reviewsNewCycle forgets the old cycle's passes; the objections stay when the plan check does (keepCheck).
func (f *Fold) reviewsNewCycle(keepCheck bool) {
	f.rv.passes = nil
	if !keepCheck {
		f.rv.objections, f.rv.sessions = nil, nil
	}
}

// reviewFindings reads the findings of a code-review skill's output: the JSON array after "Result:" (in a code fence
// or not). full: the whole array was read, n is its length; otherwise list holds the complete objects before the first
// unreadable one (a cut output) and n is 0. Only the first maxFindings are kept.
func reviewFindings(out string) (list []event.CourseFinding, n int, full bool) {
	if i := strings.Index(out, "Result:"); i >= 0 {
		out = out[i+len("Result:"):]
	}
	i := strings.IndexByte(out, '[')
	if i < 0 {
		return nil, 0, false
	}
	out = out[i:]
	type item struct {
		File    string `json:"file"`
		Line    int    `json:"line"`
		Summary string `json:"summary"`
	}
	add := func(it item) {
		if len(list) < maxFindings {
			list = append(list, event.CourseFinding{File: cutTitle(it.File, maxFindingFile), Line: it.Line,
				Summary: cutTitle(it.Summary, maxReviewText)})
		}
	}
	var all []item
	if err := json.NewDecoder(strings.NewReader(out)).Decode(&all); err == nil {
		for _, it := range all {
			add(it)
		}
		return list, len(all), true
	}
	dec := json.NewDecoder(strings.NewReader(out))
	if _, err := dec.Token(); err != nil { // the '['
		return nil, 0, false
	}
	for dec.More() {
		var it item
		if err := dec.Decode(&it); err != nil {
			break
		}
		add(it)
	}
	return list, 0, false
}

// Objections is the last finished plan check's objections (nil: none, or its answer was not readable).
func (f *Fold) Objections() []event.CourseObjection {
	if len(f.rv.objections) == 0 {
		return nil
	}
	out := make([]event.CourseObjection, len(f.rv.objections))
	for i, o := range f.rv.objections {
		out[i] = o.CourseObjection
	}
	return out
}

// Passes is the cycle's code review passes, in order (nil: none).
func (f *Fold) Passes() []event.CoursePass {
	if len(f.rv.passes) == 0 {
		return nil
	}
	out := slices.Clone(f.rv.passes)
	for i := range out {
		if out[i].End != nil {
			end := *out[i].End
			out[i].End = &end
		}
		out[i].Findings = slices.Clone(out[i].Findings)
	}
	return out
}
