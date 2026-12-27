package course

import (
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/trick77/flow/internal/event"
)

// Bounds of what the fold keeps of the cycle's runs and mock pages.
const (
	maxUnits    = 64  // Fold.Units: beyond it the oldest go
	maxMocks    = 32  // Fold.Mocks: beyond it the oldest go
	maxTracks   = 64  // runs whose figures are followed at once: beyond it the oldest is no longer followed
	maxRunPaths = 64  // distinct paths kept per run: beyond it lines still count, files stays at the cap
	maxPending  = 64  // writes of a run waiting for their end: beyond it a write's lines are not counted
	maxTitle    = 200 // bytes of a unit's title
	maxDirs     = 16  // session directories known (one per worktree, usually one)
	maxMockCall = 64  // the orchestrator's own mock writes waiting for their end
)

// figures is what the fold keeps for Units and Mocks: the cycle's runs as the owner sees them, and the pages its mock
// rounds wrote. Nothing here changes a step.
type figures struct {
	units  []event.CourseUnit     // the cycle's runs counted as units, in start order
	mocks  []event.CourseMockFile // pages of mock rounds that ended or the orchestrator wrote, in write order
	tracks []*track               // implementer Agent calls running, oldest first
	calls  map[string]mockCall    // the orchestrator's own mock writes not yet ended, by tool id
	wrote  int                    // the latest mock round a spec session's run ended a write ok in, assets too (0: none)
	cwd    string                 // the session's working directory (session.started)
	dirs   []string               // session directories: the parents of the worktrees
}

// track is an implementer Agent call's figures while it runs.
type track struct {
	tool    string
	title   string
	start   time.Time
	unit    bool // counted as a unit (Fold.units has its entry)
	round   int  // the mock round it wrote a page in, while it is taken for one (0: none)
	files   []wrote
	added   int
	removed int
	pending map[string]int // its writes not yet ended, by tool id: the index in files (-1: beyond maxRunPaths)
}

// wrote is one path a run wrote, with the lines of its writes so far. ok: a write of it ended ok.
type wrote struct {
	path           string
	added, removed int
	ok             bool
}

// written is the number of paths a run wrote with a write that ended ok.
func (t *track) written() int {
	n := 0
	for _, w := range t.files {
		if w.ok {
			n++
		}
	}
	return n
}

// mockKey is one page of one mock round.
type mockKey struct {
	round int
	file  string
}

// mockCall is the orchestrator's own write of a mock page not yet ended. added: the write made the page's entry.
type mockCall struct {
	mockKey
	added bool
}

// cutTitle shortens s to at most n bytes, on a rune boundary.
func cutTitle(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// trackOf is the figures of a running implementer call, nil when none are followed.
func (f *Fold) trackOf(tool string) *track {
	if i := slices.IndexFunc(f.fig.tracks, func(t *track) bool { return t.tool == tool }); tool != "" && i >= 0 {
		return f.fig.tracks[i]
	}
	return nil
}

// follow begins following an implementer call's writes.
func (f *Fold) follow(tool, title string, at time.Time) {
	if tool == "" || f.trackOf(tool) != nil {
		return
	}
	f.fig.tracks = append(f.fig.tracks, &track{tool: tool, title: cutTitle(title, maxTitle), start: at,
		pending: map[string]int{}})
	if n := len(f.fig.tracks) - maxTracks; n > 0 {
		f.fig.tracks = slices.Delete(f.fig.tracks, 0, n)
	}
}

// unitBegan adds the run of an implementer call to the cycle's units, counted for step.
func (f *Fold) unitBegan(tool string, step event.CourseStepId) {
	t := f.trackOf(tool)
	if t == nil || t.unit {
		return
	}
	t.unit, t.round = true, 0
	f.addUnit(event.CourseUnit{ID: tool, Step: step, Title: t.title, State: event.CourseUnitStateRunning, At: t.start})
}

// sessionBegan adds a started unit session to the cycle's units.
func (f *Fold) sessionBegan(id, title string, step event.CourseStepId, at time.Time) {
	f.addUnit(event.CourseUnit{ID: id, Step: step, Title: cutTitle(title, maxTitle), State: event.CourseUnitStateRunning,
		Session: true, At: at})
}

func (f *Fold) addUnit(u event.CourseUnit) {
	if u.Step != event.CourseStepIdFixes {
		u.Step = event.CourseStepIdUnits
	} else {
		u.After = f.countBefore(u.At)
	}
	f.fig.units = append(f.fig.units, u)
	if n := len(f.fig.units) - maxUnits; n > 0 {
		f.fig.units = slices.Delete(f.fig.units, 0, n)
	}
}

// runningUnit is the index of the running unit entry with id, -1: none.
func (f *Fold) runningUnit(id string, session bool) int {
	for i := len(f.fig.units) - 1; i >= 0; i-- {
		if u := f.fig.units[i]; u.ID == id && u.Session == session && u.State == event.CourseUnitStateRunning {
			return i
		}
	}
	return -1
}

// sessionEnded ends a started unit session's entry.
func (f *Fold) sessionEnded(id string, failed bool, at time.Time) {
	i := f.runningUnit(id, true)
	if i < 0 {
		return
	}
	u := &f.fig.units[i]
	u.State, u.Ms = event.CourseUnitStateDone, max(int(at.Sub(u.At).Milliseconds()), 0)
	if failed {
		u.State = event.CourseUnitStateFailed
	}
}

// trackEnded ends an implementer call's figures: a unit gets its end and lines, a mock round's pages join the mocks.
func (f *Fold) trackEnded(at time.Time, p *event.ToolFinished) {
	i := slices.IndexFunc(f.fig.tracks, func(t *track) bool { return t.tool == p.ToolID })
	if i < 0 {
		return
	}
	t := f.fig.tracks[i]
	f.fig.tracks = slices.Delete(f.fig.tracks, i, i+1)
	switch {
	case t.unit:
		j := f.runningUnit(t.tool, false)
		if j < 0 {
			return // dropped beyond maxUnits
		}
		u := &f.fig.units[j]
		u.Files, u.Added, u.Removed = t.written(), t.added, t.removed
		u.Ms = int(p.DurationMs)
		if u.Ms <= 0 {
			u.Ms = max(int(at.Sub(t.start).Milliseconds()), 0)
		}
		u.State = event.CourseUnitStateDone
		if p.Status != event.ToolStatusOk {
			u.State = event.CourseUnitStateFailed
		}
	case t.round > 0:
		f.fig.mocks = f.mockPages(f.fig.mocks, t, true)
	}
}

// mockPages adds the pages a run of a mock round writes to list; of one that ended only those a write of it ended ok
// for: the rest may not exist.
func (f *Fold) mockPages(list []event.CourseMockFile, t *track, ended bool) []event.CourseMockFile {
	for _, w := range t.files {
		if html(w.path) && (w.ok || !ended) {
			list = f.addMock(list, t.round, w.path, w.added, w.removed)
		}
	}
	return list
}

// addMock adds lines to a page of a round in list: the page written again in the same round sums up, in a later
// round it is a new entry.
func (f *Fold) addMock(list []event.CourseMockFile, round int, file string, added, removed int) []event.CourseMockFile {
	if i := slices.IndexFunc(list, func(m event.CourseMockFile) bool { return m.Round == round && m.File == file }); i >= 0 {
		list[i].Added += added
		list[i].Removed += removed
		return list
	}
	list = append(list, event.CourseMockFile{Round: round, File: file, To: f.previewPath(file), Added: added,
		Removed: removed})
	if n := len(list) - maxMocks; n > 0 {
		list = slices.Delete(list, 0, n)
	}
	return list
}

// mockWrite takes the orchestrator's own write of a mock page: an entry of the round now, its lines with its end.
func (f *Fold) mockWrite(tool, file string) {
	round := max(f.steps[event.CourseStepIdMock].rounds, 1)
	k := mockKey{round, file}
	added := f.mockAt(k) < 0
	f.fig.mocks = f.addMock(f.fig.mocks, round, file, 0, 0)
	if tool == "" || len(f.fig.calls) >= maxMockCall {
		return
	}
	if f.fig.calls == nil {
		f.fig.calls = map[string]mockCall{}
	}
	f.fig.calls[tool] = mockCall{k, added}
}

// mockPageDone reports whether the mock round running has something to look at: a page whose write ended, or any file
// a run wrote (a round may change only a style sheet).
func (f *Fold) mockPageDone() bool {
	round := max(f.steps[event.CourseStepIdMock].rounds, 1)
	return f.fig.wrote == round || slices.ContainsFunc(f.Mocks(), func(m event.CourseMockFile) bool { return m.Round == round && !m.Open })
}

// mockAt is the index of a page's entry in the mocks, -1: none.
func (f *Fold) mockAt(k mockKey) int {
	return slices.IndexFunc(f.fig.mocks, func(m event.CourseMockFile) bool { return m.Round == k.round && m.File == k.file })
}

// mockWriteEnded adds the lines of the orchestrator's own mock write to its page. A write that failed adds none; the
// entry it made goes with it, unless another write of the page is still open (that one made it then).
func (f *Fold) mockWriteEnded(p *event.ToolFinished) {
	c, ok := f.fig.calls[p.ToolID]
	if !ok {
		return
	}
	delete(f.fig.calls, p.ToolID)
	i := f.mockAt(c.mockKey)
	if i < 0 {
		return
	}
	if p.Status != event.ToolStatusOk {
		if !c.added {
			return
		}
		for id, o := range f.fig.calls {
			if o.mockKey == c.mockKey {
				o.added = true
				f.fig.calls[id] = o
				return
			}
		}
		f.fig.mocks = slices.Delete(f.fig.mocks, i, i+1)
		return
	}
	if p.Result != nil {
		f.fig.mocks[i].Added += p.Result.Added
		f.fig.mocks[i].Removed += p.Result.Removed
	}
}

// childFigures reads a subagent's write and its end into its run's figures.
func (f *Fold) childFigures(e event.Event) {
	t := f.trackOf(e.ParentTool)
	if t == nil || (e.Kind != event.KindToolStarted && e.Kind != event.KindToolFinished) {
		return
	}
	p, err := e.Payload()
	if err != nil {
		return
	}
	switch p := p.(type) {
	case *event.ToolStarted:
		if (p.Kind != event.ToolKindEdit && p.Kind != event.ToolKindWrite) || p.Path == "" || p.ToolID == "" {
			return
		}
		if _, ok := t.pending[p.ToolID]; ok || len(t.pending) >= maxPending {
			return
		}
		i := slices.IndexFunc(t.files, func(w wrote) bool { return w.path == p.Path })
		if i < 0 && len(t.files) < maxRunPaths {
			t.files = append(t.files, wrote{path: p.Path})
			i = len(t.files) - 1
		}
		t.pending[p.ToolID] = i
	case *event.ToolFinished:
		i, ok := t.pending[p.ToolID]
		if !ok {
			return
		}
		delete(t.pending, p.ToolID)
		if i >= 0 && p.Status == event.ToolStatusOk {
			t.files[i].ok = true
			if f.spec {
				f.fig.wrote = max(f.steps[event.CourseStepIdMock].rounds, 1)
			}
		}
		if p.Result == nil {
			return
		}
		t.added += p.Result.Added
		t.removed += p.Result.Removed
		if i >= 0 {
			t.files[i].added += p.Result.Added
			t.files[i].removed += p.Result.Removed
		}
	}
}

// runRound notes the mock round a run not yet known as unit or mock is taken for, once it wrote a page.
func (f *Fold) runRound(tool string) {
	t := f.trackOf(tool)
	if t == nil || t.unit || t.round > 0 {
		return
	}
	if slices.ContainsFunc(f.runs, func(r *run) bool { return r.tool == tool && r.mock }) {
		t.round = max(f.steps[event.CourseStepIdMock].rounds, 1)
	}
}

// sawCwd notes the session's working directory: relative paths are below it.
func (f *Fold) sawCwd(cwd string) {
	if cwd != "" {
		f.fig.cwd = path.Clean(cwd)
	}
}

// sawWorktree notes the session directory a worktree lies in.
func (f *Fold) sawWorktree(p string) {
	if !path.IsAbs(p) {
		return
	}
	d := path.Dir(path.Clean(p))
	if d == "/" || slices.Contains(f.fig.dirs, d) || len(f.fig.dirs) >= maxDirs {
		return
	}
	f.fig.dirs = append(f.fig.dirs, d)
}

// previewPath is file below the session directory as a URL path, with a leading slash ("": outside it, or unknown).
func (f *Fold) previewPath(file string) string {
	p := file
	if !path.IsAbs(p) {
		if f.fig.cwd == "" {
			return ""
		}
		p = path.Join(f.fig.cwd, p)
	}
	p = path.Clean(p)
	for _, d := range f.fig.dirs {
		rel, ok := strings.CutPrefix(p, d+"/")
		if !ok || rel == "" || slices.Contains(strings.Split(rel, "/"), "..") {
			continue
		}
		return (&url.URL{Path: "/" + rel}).EscapedPath()
	}
	return ""
}

// newCycle forgets the old cycle's runs; its mock pages stay when the mock step does (keepMocks).
func (f *Fold) newCycle(keepMocks bool) {
	f.fig.units, f.fig.tracks, f.fig.calls = nil, nil, nil
	if !keepMocks {
		f.fig.mocks, f.fig.wrote = nil, 0
	}
}

// waitFailed is the sessions a wait_for_sessions answer tells failed.
func waitFailed(output string) []string {
	var out []string
	for _, l := range strings.Split(output, "\n") {
		if m := waitLine.FindStringSubmatch(l); m != nil && event.SessionStatus(m[2]) == event.SessionStatusFailed {
			out = append(out, m[1])
		}
	}
	return out
}

// Units is the cycle's runs, in start order (nil: none). A running one has no files and lines yet: they come with its
// end, so a run's writes do not change the course one by one.
func (f *Fold) Units() []event.CourseUnit {
	if len(f.fig.units) == 0 {
		return nil
	}
	return slices.Clone(f.fig.units) // trackEnded sets the figures, only at the end
}

// Mocks is the pages the cycle's mock rounds wrote (nil: none): those of a run still taken for a mock round too. A
// page a run or write call still writes is open and has no lines yet: they come with its end.
func (f *Fold) Mocks() []event.CourseMockFile {
	out := slices.Clone(f.fig.mocks)
	var open []mockKey
	for _, c := range f.fig.calls {
		open = append(open, c.mockKey)
	}
	for _, r := range f.runs {
		if t := f.trackOf(r.tool); r.mock && t != nil && t.round > 0 {
			out = f.mockPages(out, t, false)
			for _, w := range t.files {
				open = append(open, mockKey{t.round, w.path})
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	for i := range out {
		if slices.Contains(open, mockKey{out[i].Round, out[i].File}) {
			out[i].Added, out[i].Removed, out[i].Open = 0, 0, true
		}
	}
	return out
}
