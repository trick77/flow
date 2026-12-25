package course

import (
	"cmp"
	"maps"
	"slices"
	"time"

	"github.com/trick77/flow/internal/event"
)

// A shell call that runs in the background (from its start, or moved there after its timeout) gets its tool.finished
// at once: that is only the launch. The command ends with the task.ended that names the call as its parentTool,
// often turns later, and only then does what it did count.

// maxShells bounds Fold.shells: beyond it the oldest call goes, as one whose end never comes.
const maxShells = 64

// shell is a main-thread shell call whose task has started and not ended, or ended before the call's tool.finished.
// Where it ran, which branch it found and which turn it belongs to are its launch's: until its end the session may go
// elsewhere.
type shell struct {
	tool, task string
	turn       string // the turn it was called in
	start      mark
	background bool
	stale      bool             // called in a cycle closed since: its end stamps nothing
	launched   bool             // its tool.finished came: the command runs on by itself
	launchedAt time.Time        // when
	cwd        string           // the cwd that tool.finished carried, else where the shell stood then
	git        []Git            // what git said at the launch (shellsSawGit)
	ended      event.ToolStatus // how its task ended before that tool.finished ("": not yet)
}

// shellAt is the index of a call in f.shells, -1: not tracked.
func (f *Fold) shellAt(tool string) int {
	return slices.IndexFunc(f.shells, func(s *shell) bool { return s.tool == tool })
}

// runsOn: the call was launched into the background and runs past its turn's end.
func (f *Fold) runsOn(tool string) bool {
	i := f.shellAt(tool)
	return i >= 0 && f.shells[i].launched
}

// shellTask takes a task event of a main-thread shell call; false: the event is none.
func (f *Fold) shellTask(e event.Event) bool {
	switch e.Kind {
	case event.KindTaskStarted, event.KindTaskUpdated, event.KindTaskEnded:
	default:
		return false
	}
	i := f.shellAt(e.ParentTool)
	if _, open := f.bash[e.ParentTool]; !open && i < 0 {
		return false
	}
	p, err := e.Payload()
	if err != nil {
		return true
	}
	switch p := p.(type) {
	case *event.TaskStarted:
		if i < 0 {
			f.shellBegan(&shell{tool: e.ParentTool, task: p.TaskID, turn: e.Turn, background: p.Background,
				start: f.startOf(e.ParentTool, e.TS)}, e.TS)
		}
	case *event.TaskUpdated:
		if i >= 0 && f.shells[i].task == p.TaskID && p.Background {
			f.shells[i].background = true
		}
	case *event.TaskEnded:
		if i >= 0 && f.shells[i].task == p.TaskID {
			f.shellTaskEnded(i, endStatus(p.Status), e)
		}
	}
	return true
}

// endStatus is a task's end as the end of the call that launched it.
func endStatus(s event.TaskEndStatus) event.ToolStatus {
	switch s {
	case event.TaskEndStatusCompleted:
		return event.ToolStatusOk
	case event.TaskEndStatusFailed:
		return event.ToolStatusError
	}
	return event.ToolStatusInterrupted
}

// shellBegan tracks a call, the oldest given up beyond maxShells.
func (f *Fold) shellBegan(s *shell, at time.Time) {
	f.shells = append(f.shells, s)
	if len(f.shells) <= maxShells {
		return
	}
	old := f.shells[0]
	f.shells = slices.Delete(f.shells, 0, 1)
	if old.launched {
		f.shellGone(old, at)
	}
}

// shellTaskEnded takes the end of the task of f.shells[i]. A call still to finish ends with its tool.finished; one
// launched before ends here.
func (f *Fold) shellTaskEnded(i int, status event.ToolStatus, e event.Event) {
	s := f.shells[i]
	if s.background && !s.launched {
		s.ended = status
		return
	}
	f.shells = slices.Delete(f.shells, i, i+1)
	if !s.background {
		return
	}
	if s.stale {
		f.staleEnded(s.tool, status)
		return
	}
	// The launch forgot the call's start: its passes begin there all the same.
	f.starts = append(f.starts, started{s.tool, s.start})
	defer f.ended(s.tool)
	f.stampedIn(s.turn, func() {
		f.shellEnded(e.TS, &event.ToolFinished{ToolID: s.tool, Status: status, Cwd: s.cwd}, s)
	})
}

// shellReturned is the command's end a shell call's tool.finished tells at at; nil when it is only the launch of one
// that runs on, or one of an older cycle. Of a background task that ended first the task's status counts, not the
// launch's ok and text.
func (f *Fold) shellReturned(at time.Time, p *event.ToolFinished) *event.ToolFinished {
	i := f.shellAt(p.ToolID)
	if i < 0 {
		return p
	}
	s := f.shells[i]
	if s.background && s.ended == "" {
		s.launched, s.launchedAt = true, at
		s.cwd, s.git = cmp.Or(p.Cwd, f.shellCwd()), f.git
		switch {
		case s.stale:
			f.pushGone(p.ToolID, at)
		case p.Cwd != "":
			f.pushMoved(p.ToolID, f.bash[p.ToolID], p.Cwd)
		}
		return nil
	}
	f.shells = slices.Delete(f.shells, i, i+1)
	switch {
	case s.background && s.stale:
		f.pushGone(p.ToolID, at)
		f.staleEnded(p.ToolID, s.ended)
		return nil
	case s.background:
		return &event.ToolFinished{ToolID: p.ToolID, Status: s.ended, Cwd: p.Cwd}
	}
	return p
}

// shellsSawGit tells the calls running in the background what a git read that began at began found, as far as it is
// about their launch: all of it when it began before, else only the worktrees and clones no read had told by then.
func (f *Fold) shellsSawGit(began time.Time) {
	for _, s := range f.shells {
		if !s.launched {
			continue
		}
		if !began.After(s.launchedAt) {
			s.git = f.git
			continue
		}
		for _, g := range f.git {
			if !slices.ContainsFunc(s.git, func(h Git) bool { return h.Dir == g.Dir && h.Repo == g.Repo }) {
				s.git = append(slices.Clip(s.git), g) // a copy: the read is shared
			}
		}
	}
}

// staleShells marks the shell calls running when a new cycle opens at at stale: one that is or goes in the background
// ends as the old cycle's, and its push is no gate of the new one. But a call of turn that pushes or merges stays:
// turn is the one whose commits opened the cycle ("": none did), logged only at its end, and it ships them.
func (f *Fold) staleShells(turn string, at time.Time) {
	for _, s := range f.shells {
		if turn != "" && s.turn == turn && f.ships(f.bash[s.tool]) {
			continue
		}
		s.stale = true
		if s.launched {
			f.pushGone(s.tool, at)
		}
	}
}

// pushesGoOn puts the running pushes staleShells kept into the cycle just opened: each its repository, and the gate a
// pass from the first one's call. What the closed cycle knew of any other push goes.
func (f *Fold) pushesGoOn() {
	over := func(tool string) bool {
		i := f.shellAt(tool)
		return i < 0 || f.shells[i].stale
	}
	maps.DeleteFunc(f.pushRepos, func(tool, _ string) bool { return over(tool) })
	maps.DeleteFunc(f.pushMarks, func(tool string, _ mark) bool { return over(tool) })
	tools := slices.SortedFunc(maps.Keys(f.pushMarks), func(a, b string) int {
		return cmp.Compare(f.pushMarks[a].seq, f.pushMarks[b].seq)
	})
	for _, tool := range tools {
		if o := f.join(f.pushRepos[tool]); o != nil {
			f.pushStarted(o, tool, f.pushMarks[tool])
		} else if _, first := f.pushing[tool]; first && !f.gateOpen() {
			f.addSpan(event.CourseStepIdGate, f.pushMarks[tool])
		}
	}
}

// ships: a command pushes or merges commits.
func (f *Fold) ships(cmd string) bool {
	m, _ := Merging(cmd, f.Defaults)
	return pushes(cmd) || m.PRMerge || m.DefaultPush || m.Bare
}

// staleEnded takes the end of a background call of an older cycle: it stamps nothing, only what it did to git and to
// the branch still holds.
func (f *Fold) staleEnded(tool string, status event.ToolStatus) {
	cmd := f.bash[tool]
	delete(f.bash, tool)
	if MovesGit(cmd) {
		f.gitMoved = true
	}
	if status == event.ToolStatusOk && changesWork(cmd) {
		f.acceptanceStale() // no work to the review debt: every review of this cycle began after the call
	}
}

// turnShells ends what the turn's own shell calls left open, whether their tool.finished came or not (a lost turn, a
// dead adapter). A launched background call is not the turn's: its push still runs, and so does its gate's pass.
func (f *Fold) turnShells(at time.Time) {
	f.shells = slices.DeleteFunc(f.shells, func(s *shell) bool { return !s.launched })
	// A push's read still due (pushRead) stays: it may land after the turn's end.
	running := len(f.pushing) > 0
	if running || f.pushRead {
		f.gitMoved = true
	}
	over := func(tool string, _ time.Time) bool { return !f.runsOn(tool) }
	maps.DeleteFunc(f.pushing, over)
	if running && len(f.pushing) == 0 {
		f.closeSpan(event.CourseStepIdGate, at)
	}
	for _, o := range f.others {
		if len(o.pushing) > 0 {
			f.gitMoved = true
		}
		maps.DeleteFunc(o.pushing, over)
		if len(o.pushing) == 0 {
			f.closeRepoSpan(event.CourseStepIdGate, o.repo, at)
		}
	}
	maps.DeleteFunc(f.pushRepos, func(tool, _ string) bool { return !f.runsOn(tool) })
	maps.DeleteFunc(f.pushMarks, func(tool string, _ mark) bool { return !f.runsOn(tool) })
	for tool, cmd := range f.bash {
		if !f.runsOn(tool) && cmd != f.refusedCmd { // a refused one ran nothing
			f.reviewShellGone(cmd, f.startOf(tool, at).seq)
		}
	}
}

// shellsGone gives up every background call: the agent process they ran in is gone, no task.ended comes.
func (f *Fold) shellsGone(at time.Time) {
	shells := f.shells
	f.shells = nil
	for _, s := range shells {
		if s.background {
			f.shellGone(s, at)
		}
	}
}

// shellGone forgets a background call whose end no event tells: git says what it did. The review debt reads no git, to
// it the call did its work.
func (f *Fold) shellGone(s *shell, at time.Time) {
	f.gitMoved = true
	f.reviewShellGone(f.bash[s.tool], s.start.seq)
	delete(f.bash, s.tool)
	f.pushGone(s.tool, at)
}

// pushGone forgets the push a background call runs: no gate waits for it.
func (f *Fold) pushGone(tool string, at time.Time) {
	delete(f.pushMarks, tool)
	if _, ok := f.pushing[tool]; ok {
		delete(f.pushing, tool)
		f.pushElsewhere()
		if len(f.pushing) == 0 {
			f.closeSpan(event.CourseStepIdGate, at)
		}
	}
	if o := f.otherOf(f.pushRepos[tool]); o != nil {
		delete(o.pushing, tool)
		if len(o.pushing) == 0 {
			f.closeRepoSpan(event.CourseStepIdGate, o.repo, at)
		}
	}
	delete(f.pushRepos, tool)
}
