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
	maxCheckSessions = 8   // plan review sessions waited for at once
	maxReviewText    = 300 // bytes of an objection's part, a finding's summary
	maxFindingFile   = 200 // bytes of a finding's file
)

// reviews is what the fold keeps for Objections and Passes: what the plan check and the code review answered. Nothing
// here changes a step.
type reviews struct {
	objections []event.CourseObjection // the last finished plan check's
	passes     []event.CoursePass      // the cycle's code review passes, in order
	sessions   []string                // plan review sessions started for the open check (Fold.checkChild), by id
}

// checkBegan forgets the last check's objections: a new check runs.
func (f *Fold) checkBegan() { f.rv.objections = nil }

// checkSession notes a started plan review session: its answer comes in a wait_for_sessions answer.
func (f *Fold) checkSession(id string) {
	if id == "" || !f.checkChild || slices.Contains(f.rv.sessions, id) {
		return
	}
	f.rv.sessions = append(f.rv.sessions, id)
	if n := len(f.rv.sessions) - maxCheckSessions; n > 0 {
		f.rv.sessions = slices.Delete(f.rv.sessions, 0, n)
	}
}

// checkSessionsGone forgets the plan review sessions: their answers count for no check any more (Fold.checkChild off).
func (f *Fold) checkSessionsGone() { f.rv.sessions = nil }

// checkAnswered takes a plan reviewer's answer: its objections are the check's, when it is readable.
func (f *Fold) checkAnswered(answer string) {
	list, ok := adapterkit.Objections(answer)
	if !ok {
		return
	}
	f.rv.objections = nil
	for _, o := range list {
		f.rv.objections = append(f.rv.objections, event.CourseObjection{Claim: cutTitle(o.Claim, maxReviewText),
			Why: cutTitle(o.Why, maxReviewText), Change: cutTitle(o.Change, maxReviewText)})
	}
}

// checkWaited reads the answers of the plan review sessions a wait_for_sessions answer tells at rest: each one's last
// text follows its head line, indented by two spaces.
func (f *Fold) checkWaited(output string) {
	if len(f.rv.sessions) == 0 {
		return
	}
	ended := WaitedEnded(output)
	lines := strings.Split(output, "\n")
	for i := 0; i < len(lines); i++ {
		m := waitLine.FindStringSubmatch(lines[i])
		if m == nil || !slices.Contains(f.rv.sessions, m[1]) || !slices.Contains(ended, m[1]) {
			continue
		}
		var text []string
		for i+1 < len(lines) && (strings.HasPrefix(lines[i+1], "  ") || lines[i+1] == "") &&
			waitLine.FindStringSubmatch(lines[i+1]) == nil {
			i++
			text = append(text, strings.TrimPrefix(lines[i], "  "))
		}
		f.rv.sessions = slices.DeleteFunc(f.rv.sessions, func(s string) bool { return s == m[1] })
		f.checkAnswered(strings.Join(text, "\n"))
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
	return slices.Clone(f.rv.objections)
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
