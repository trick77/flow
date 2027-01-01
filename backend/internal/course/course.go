// Package course folds an orchestrated session's log into its course: mock, mock review, plan, plan check, units,
// code review, fixes, acceptance, gate, merge, release, deploy, each with a stamp Flow saw for itself (a plan approval, a subagent
// or session it ran, a skill call and its end, a commit, git's own refs, a deploy agent's answer Flow relayed), never
// the agent's word. The session host keeps one Fold per orchestrator session (a spec session's: NewSpec, its first
// part up to the plan check; an orchestrator's from an approved spec: NewFromSpec, the spec in place of that part),
// writes course.updated when a stamp
// changes and asks CheckIn before a merge command runs (docs/course.md, "Course and merge guard").
//
// The course is not a line: the owner's look at a mock asks for another round, a plan check's objections send the
// plan back, a new plan approval after units opens a new cycle, and so does a unit that starts after the merge (a
// round of work without a plan: plan and plan check are none in it). A step that begins again counts a round. The
// merge guard reads only the latest cycle; the finished ones before it are kept small (Earlier).
package course

import (
	"cmp"
	"encoding/json"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/trick77/flow/internal/event"
)

// Names of the calls the fold reads. The orchestrator runs on Claude in both compositions: its subagents are Agent
// calls, its code review is Claude Code's code-review skill, its started sessions are flow tool calls.
const (
	toolAgent        = "Agent"
	toolTask         = "Task" // an older SDK's name for Agent
	toolSkill        = "Skill"
	toolPlan         = "ExitPlanMode"
	toolCreate       = "mcp__flow__create_session"
	toolSend         = "mcp__flow__send_message"
	toolWait         = "mcp__flow__wait_for_sessions"
	toolEnd          = "mcp__flow__end_session"
	toolDeploy       = "mcp__flow__deploy" // in older logs also the list of targets and a run's status
	toolDeployStatus = "mcp__flow__deploy_status"
	agentImplementer = "implementer"
	agentPlanReview  = "plan-reviewer"
	agentAcceptance  = "acceptance-reviewer"
	agentCodeReview  = "code-reviewer" // runs the code-review skill on its own model
	agentMockWriter  = "mock-writer"   // a spec session's mock subagent
	skillReview      = "code-review"
)

// specSteps are the steps of a spec session's course: it plans and mocks, never builds.
var specSteps = []event.CourseStepId{event.CourseStepIdMock, event.CourseStepIdMockReview, event.CourseStepIdPlan,
	event.CourseStepIdPlanCheck}

// checkRead is the plan version the cycle's latest plan check read (Steps' read). A check runs before the proposal
// it belongs to: the first plan proposed after its start fixes it.
type checkRead struct {
	on    bool // a check began in this cycle
	read  int  // the version it read, once fixed
	fixed bool // a plan was proposed since it began
}

// Git is what the host read from one worktree's git when it asked: HEAD, the commit its branch's remote-tracking
// ref points at (empty: never pushed), whether a pre-push hook is installed (the gate), whether the repository has a
// gate (ship.yaml in HEAD) and whether a passing run of it on HEAD is on record (Ran, told only where it has one), and
// the commits on HEAD its base does not have. Only a worktree with commits of its own is merged, so only those count
// for the gate; read at check time, so a turn's commits count before its commits.added (logged at the turn's end). Dir
// is where it lies, Branch what it has checked out ("": detached): a bare push there sends that branch. Risk is what
// the host found in its diff (nil: not read), only handed on to Work: no step, stamp or guard reads it.
type Git struct {
	Repo   string
	Dir    string
	Branch string
	Head   string
	Pushed string
	Hook   bool
	Gated  bool
	Ran    bool
	Ahead  int
	Risk   *event.CourseRisk
}

// ahead is the worktrees with commits of their own.
func ahead(git []Git) []Git {
	var out []Git
	for _, g := range git {
		if g.Ahead > 0 && g.Head != "" {
			out = append(out, g)
		}
	}
	return out
}

// step is one step's fold state.
type step struct {
	state  event.CourseState
	rounds int
	at     time.Time
	commit string
	count  int
	cut    bool
	level  string
	pr     int
	model  Model // what its latest pass ran on (zero: not known, or a step no model runs)
}

// Model is the model a step's pass runs on.
type Model struct {
	Provider event.Provider
	Model    string
}

// create is a create_session call whose child.started has not come yet, or a plan reviewer's whose call has not
// ended: it starts a round, one review session per model, each with its child.started before the call's end.
type create struct {
	tool  string
	unit  bool     // an implementer, not a plan reviewer
	none  bool     // a plan reviewer in a course from a spec: counts for nothing
	pass  int      // a plan reviewer's: the check pass it answers
	seq   int      // a plan reviewer's: Fold.checkSeq of that pass
	check checkWas // a plan reviewer's: the check before its start, put back when no session came of it
	begun begun    // what its start counted, taken back when no session came of it
	fixed bool     // Fold.fixed before it
	model Model    // a unit's: its step's model before it, put back when no session came of it
	at    time.Time
	// lost: the agent process died with the call open (unitsGone). Flow carries the create on all the same, so it goes
	// on counting as a running unit; a child.started is a later call's first (nextCreate).
	lost bool
	// A plan reviewer's round so far: the sessions its child.started named, and their title (a round shares it).
	got   []string
	title string
}

// joins: child.started p is a further review session of the round c started, not the next call's child. A round's
// sessions share their title and run in plan mode.
func (c create) joins(p *event.ChildStarted) bool {
	return !c.unit && len(c.got) > 0 && p.Mode == event.PermissionModePlan && p.Title == c.title
}

// queuedReport is a started session's report waiting in the host's queue: its message id and the session.
type queuedReport struct{ id, session string }

// send is a send_message call that started a unit: its session, and the steps it changed as they were before, put back
// when the message was not delivered.
type send struct {
	session  string
	was      map[event.CourseStepId]step
	mockTurn string // Fold.mockTurn before it
	begun    begun  // what its start counted
	fixed    bool   // Fold.fixed before it
}

// begun is what a unit's start counted beyond its step: the way back from the gate, and the pass it opened.
type begun struct {
	mended *way               // the way back it counted
	pass   event.CourseStepId // the step whose pass it opened ("": one ran already)
	seq    int                // that pass's seq
	step   event.CourseStepId // the step it counted for: units or fixes
	staled bool               // it made the acceptance stale
	work   int                // the work it counted for the review debt (reviewWork; 0: none)
	debt   *reviewDebt        // the debt of a review it took back (nil: it took none back)
}

// run is an implementer Agent call of a cycle with no unit yet: what it writes tells whether it builds a unit or a
// mock. Until its first write that is open.
type run struct {
	tool  string
	turn  string   // the turn its Agent call ran in
	start mark     // its Agent call's event
	model Model    // what it runs on
	mock  bool     // it wrote an HTML page and nothing else so far: a mock round
	was   *mockWas // what its mock round changed, put back when it turns out a unit (nil: it changed nothing)
}

// mockWas is the course before a run's mock round changed it.
type mockWas struct {
	seq        int // the order the rounds changed the course in: put back in reverse
	steps      map[event.CourseStepId]step
	approved   bool
	approvedAt time.Time
	mockRan    bool
	checkOK    bool
	checkTurn  string
	version    int                // Fold.planVersion
	check      checkRead          // Fold.check
	back       bool               // it counted the way mock review → mock
	spans      []event.CourseSpan // the spans then: those of the steps above are put back
}

// mark is where a step's pass began: the event's seq and time.
type mark struct {
	seq int
	at  time.Time
}

// maxSpans bounds Fold.spans: beyond it the oldest go.
const maxSpans = 64

// maxStarts bounds Fold.starts: beyond it the oldest call's start goes (a call that never ended).
const maxStarts = 64

// started is where a main-thread tool call began.
type started struct {
	tool string
	at   mark
}

// Fold is one session's course, fed every logged event in order (Apply). Not safe for concurrent use: the host
// holds its lock.
type Fold struct {
	// Defaults are the default branches of the session's repositories: a push to one is a merge.
	Defaults []string
	// PlanReviewer is the model the plan-reviewer subagent runs on, stamped on the plan check its call begins; zero:
	// not known, the check names none.
	PlanReviewer Model
	// Implementer is the model the implementer subagent runs on, stamped on the units, fixes or mock its call begins;
	// zero: not known, the turn's model stands in (as for a spec session's mock-writer, which inherits it).
	Implementer Model
	// AcceptanceReviewer is the model the acceptance-reviewer subagent runs on, stamped on the acceptance step; zero:
	// the session has no such subagent, its course no such step.
	AcceptanceReviewer Model
	// CodeReviewer is the model the code-reviewer subagent runs on, stamped on the code review it runs; zero: not
	// known, the step names none.
	CodeReviewer Model
	// Deployable: the session may deploy and its project has a target on a deploy server, as Flow read it for this
	// host's start. Without it a deploy call alone shows no deploy step (deployShown).
	Deployable bool
	// turnModel is the model the latest turn.started names: the session's own, stamped on the plan, the code review
	// and a mock it writes itself (zero: an older log that names none).
	turnModel Model
	turnOpen  bool // a turn runs
	// planJudged is the latest ExitPlanMode call when its plan gave a verdict on an objection (PlanJudged), else "".
	planJudged string
	// spec: a spec session's course (NewSpec): mock, mock review, plan and plan check only. Its mock is a mock-writer
	// run; nothing it runs is a unit, a review, a push, a merge, a release or a deploy, and the guard never stops it.
	spec bool
	// fromSpec: an orchestrator's course from an approved spec (NewFromSpec): the spec step, done from the start, in
	// place of mock, mock review, plan and plan check. The spec is its approved plan: no proposal, approval or plan
	// check counts (the role text forbids them), so none can open a cycle or take the approval back; a unit after the
	// merge opens the next one (nextRound). specRef: the spec as the first owner message named it, replaced by each
	// approved revision delivered since (nil: not yet).
	fromSpec bool
	specRef  *event.CourseSpec
	// ship: the course of a session without steps of its own (NewShip), a standard session's: no plan, mock, unit,
	// code review or plan check counts, only its gate, merge, release and deploy; new commits after a merge open the
	// next cycle (a unit does in an orchestrator's), as do new commits after a release or deploy without a merge, and
	// the guard never stops it. mergeTurn: the turn the cycle's merge ended in, which tells the merged commit's
	// commits.added from a new one's; shipTurn: the turn of the cycle's last release or deploy.
	ship                bool
	mergeTurn, shipTurn string
	// gates is the last gate run (check.ran) per repository: the commit it checked, whether it failed and in which
	// step.
	gates map[string]gateRun
	// deployTargets are the targets the session deployed in this release, the last answered last (deployTold); openStarts
	// the starts whose answer named no run but may have started one, by their begin; failedRuns the runs found failed.
	// At most maxDeploys each, dropped with a new release (forgetDeploys). deployFails counts the runs of the session's
	// found failed, never reset.
	deployTargets []deployTarget
	openStarts    []deployCall
	failedRuns    []string
	deployFails   int
	// deployLate: the call's end just folded only found earlier failed runs healthy (listedHealthy).
	deployLate bool
	steps      map[event.CourseStepId]*step
	// planVersion: the plans proposed in this cycle; planWaiting: the last one waits for the owner's answer.
	planVersion int
	planWaiting bool
	check       checkRead // what the cycle's latest plan check read
	checkPass   int       // the check pass the open plan-reviewer call (checkTool) answers
	// checkSeq counts every check pass begun, never reset: pass numbers start over after an approval, so a late
	// child.started tells by it whether its pass is still the latest.
	checkSeq int
	// cycle facts: since the latest plan approval
	approved   bool
	unitsOpen  map[string]bool  // implementer Agent calls not finished, by tool id
	creates    []create         // create_session calls waiting for their child.started, in order
	children   map[string]bool  // implementer sessions started and not ended (done or failed), by session id
	reports    []queuedReport   // done or failed reports of started sessions in the host's queue, oldest first
	implement  map[string]Model // implementer sessions ever started, ended too, and their model: a message runs one again
	review     reviewRound      // the code-review skill calls running side by side (one per worktree)
	debt       reviewDebt       // the further review a heavy one's fixes need
	reviewers  map[string]bool  // code-reviewer Agent calls not finished, by tool id
	checkTool  string           // the open plan-reviewer Agent call
	checkChild bool             // a plan review session started and not yet waited for
	mockTurn   string           // the turn of a round built with its turn's end while it runs ("": none): own write, spec mock-writer
	runs       []*run           // implementer Agent calls not yet known as unit or mock round, in start order
	unitSeen   bool             // a unit counted in this cycle: every implementer run is one from its start
	mockSeq    int              // mock rounds that changed the course (mockWas.seq)
	committed  bool             // the session added commits (commits.added), in any cycle
	bash       map[string]string
	sends      map[string]send       // send_message calls that started a unit, by tool id
	checkSends map[string]checkWas   // send_message calls to a plan review session, by tool id
	waits      map[string]bool       // wait_for_sessions calls running, by tool id
	ends       map[string]string     // end_session calls running, by tool id: the session each ends
	deploys    map[string]deployCall // deploy and deploy_status calls running, by tool id
	deployRuns map[string]deployCall // runs a start call of this session answered first, by run id: that call
	runsSeen   map[string]time.Time  // every run id a deploy answer named, by id: when it was first named
	deploySeen bool                  // the session called deploy or deploy_status, answered or not (deployShown)
	targetSeen bool                  // a deploy answer proved a target of the project's: never reset (deployShown)
	ownRuns    map[string]bool       // release runs a command of this session dispatched, by address
	images     map[string]string     // the image of each target the last list named, by "<server> <project>/<service>"
	unreleased bool                  // a merge put the done release back to pending: no deploy stamps until a new one
	heads      map[string]string     // HEAD by repo from commits.added
	repos      []string              // repos in the order their worktrees were added (head)
	overrides  map[string]bool       // heads the owner let through
	refusedFor []event.CourseStepId  // what the last refusal found missing
	gitMoved   bool                  // git may have moved, or a stamp waits for its commit (GitMoved)
	approvedAt time.Time             // the latest plan approval
	pushing    map[string]time.Time  // git push calls running (the pre-push gate runs inside), by tool id: start
	shells     []*shell              // main-thread shell calls whose task runs, oldest first (background.go)
	pushStart  time.Time             // the last push call that ended ok: its start and end
	pushEnd    time.Time
	pushRead   bool   // git not read since that push ended (SawGit): the gate shows running meanwhile
	pushedOk   bool   // the cycle's last push call ended ok, nothing committed since (a replay's kept gate)
	gateHead   string // the HEAD the gate was last seen passed on (SawGit), and when (zero: unknown)
	gateAt     time.Time
	gateKept   *keptGate   // the gate this cycle's merge found: kept while git can no longer tell it
	gateBase   bool        // the next git read only learns the gate as it stands (after a replay): no pass of the gate's
	mockRan    bool        // a mock round ran in this cycle: a review counts with the approval taken back
	backs      map[way]int // the ways back taken, each with how often
	pushFailed bool        // the last push call failed: a unit that starts now goes back from the gate
	refusedCmd string      // the command the guard refused last: its call's end is no failed gate
	fixed      bool        // a fix started since the last review began: the next review reviews it
	checkOK    bool        // a plan reviewer call on this plan ended ok, none started since
	// tried: a spec session's plan reviewer session call (create_session, send_message to its review session) ended
	// in this cycle, whatever its outcome (PlanChecked); tryCalls: those calls still open, by tool id. Apart from the
	// check step and its snapshots: a refused call is put back there, here it ended.
	tried     bool
	tryCalls  map[string]bool
	checkTurn string // the turn the last plan check started in
	mockRunAt string // the turn of the last implementer run that built a mock round: a further one in it is that round
	lookWas   step   // mock review before the last built round began its pass: back to it when that round runs on

	spans  []event.CourseSpan // where each pass of a step in this cycle began, by seq
	seq    int                // the seq of the last event applied
	now    time.Time          // the time of the last event applied, a session.background of 0 left out
	starts []started          // main-thread tool calls not yet ended, oldest first: a pass a call makes begins there
	fig    figures            // the cycle's runs and mock pages (Units, Mocks)
	acc    acceptance         // the check of what was built against the spec (Acceptance)
	rv     reviews            // what the plan check and the code review answered (Objections, Passes)
	sh     ship               // what the push, the pull request and the release printed or named (GateLine, Pull, Release)
	// earlier is the finished cycles before this one, oldest first (Earlier); never cleared.
	earlier []event.CourseEarlier
	// git is what the last read of git said (SawGit), one entry per worktree: a closing cycle's gate is read from it.
	// Not in the log: nil after a replay until the next read.
	git []Git
	// cycleHeads is each worktree's HEAD as the last git read said when this cycle opened (repo and head only, at
	// most maxShipRepos): the old cycle's push. While every worktree with commits of its own is still there, the gate
	// says nothing about this cycle (Steps shows it pending). Dropped for good by the first read that finds one moved;
	// nil when none (no read before the cycle opened, as after a replay).
	cycleHeads []Git

	// Repositories (repos.go). trees: the worktrees (worktree.added); clones: repositories the host found below the
	// session directory (SawRepo); others: the repositories beside the first one in this cycle, as they joined;
	// self: repositories whose CI releases them (SelfRelease); mergedHeads: what each repository's last merge took,
	// across cycles; checked: the HEAD the guard last let through per repository; lastCwd: the cwd of the last shell
	// call's end that carried one; pushRepos: the repository beside the first a running push call pushes in;
	// pushMarks: where each running push call began (pushMoved).
	trees       []tree
	clones      []clone
	others      []*other
	self        map[string]bool
	mergedHeads map[string]string
	landed      map[string]*landing // merges by flowd land whose HEAD is still to be learnt, per repository
	landNotes   map[string]landNote // calls whose flowd land told of itself, until they end
	checked     map[string]string
	lastCwd     string
	cwdLost     bool              // the last call moved the shell where the log cannot tell
	pins        map[string]pin    // per repository, the course.pinned of its last merge
	defs        map[string]string // per repository (owner/name), its default branch
	pushRepos   map[string]string
	pushMarks   map[string]mark

	// goW is the owner's go in force (go.go), nil when none; turnSeq the seq of the latest turn.started.
	goW     *goWord
	turnSeq int
	// decisions is what the owner decided in this cycle (Decisions); refusals the cycle's last refused merge by head,
	// which an override of that head names.
	decisions []event.CourseOwnerDecision
	refusals  map[string]refusal
}

// startOf is where the tool call began; the current event when the fold never saw its start.
func (f *Fold) startOf(tool string, at time.Time) mark {
	if i := slices.IndexFunc(f.starts, func(s started) bool { return s.tool == tool }); tool != "" && i >= 0 {
		return f.starts[i].at
	}
	return mark{f.seq, at}
}

// remember keeps where a tool call began, the oldest forgotten beyond maxStarts.
func (f *Fold) remember(tool string, m mark) {
	if tool == "" {
		return
	}
	f.starts = append(f.starts, started{tool, m})
	if n := len(f.starts) - maxStarts; n > 0 {
		f.starts = slices.Delete(f.starts, 0, n)
	}
}

// refusedStart is where the latest running shell call of the refused command began; the current event when none
// was logged before the refusal.
func (f *Fold) refusedStart(cmd string, at time.Time) mark {
	for i := len(f.starts) - 1; i >= 0; i-- {
		if c, ok := f.bash[f.starts[i].tool]; ok && c == cmd {
			return f.starts[i].at
		}
	}
	return mark{f.seq, at}
}

// ended forgets a tool call's start.
func (f *Fold) ended(tool string) {
	f.starts = slices.DeleteFunc(f.starts, func(s started) bool { return s.tool == tool })
}

// way is a way back: from a step to an earlier one.
type way struct{ from, to event.CourseStepId }

// back counts a way back the course took.
func (f *Fold) back(from, to event.CourseStepId) { f.backs[way{from, to}]++ }

// unback takes a counted way back again: the call it was counted for came to nothing.
func (f *Fold) unback(w way) {
	if f.backs[w]--; f.backs[w] <= 0 {
		delete(f.backs, w)
	}
}

// Backs is the ways back taken so far, in course order, given what git says now. The way a refused merge points
// down is open while the refusal stands and the step it missed is still not there.
func (f *Fold) Backs(git []Git) []event.CourseBack {
	if len(f.backs) == 0 {
		return nil
	}
	steps := f.Steps(git)
	state := func(id event.CourseStepId) event.CourseState {
		i := slices.IndexFunc(steps, func(s event.CourseStep) bool { return s.ID == id })
		if i < 0 {
			return event.CourseStatePending
		}
		return steps[i].State
	}
	order := func(id event.CourseStepId) int { return slices.Index(event.CourseStepIdValues, id) }
	ways := slices.SortedFunc(maps.Keys(f.backs), func(a, b way) int {
		return cmp.Or(order(a.from)-order(b.from), order(a.to)-order(b.to))
	})
	refused := state(event.CourseStepIdMerge) == event.CourseStateRefused
	out := make([]event.CourseBack, 0, len(ways))
	for _, w := range ways {
		b := event.CourseBack{From: w.from, To: w.to, Count: f.backs[w]}
		if s := state(w.to); w.from == event.CourseStepIdMerge && refused && slices.Contains(f.refusedFor, w.to) {
			b.Open = !satisfied(s)
		}
		if w.from == event.CourseStepIdMerge && !b.Open {
			b.Open = f.otherOpen(steps, w.to)
		}
		out = append(out, b)
	}
	return out
}

// GitMoved reports, once, whether git may have moved since the last call (a shell command that may have pushed or
// merged, a unit's end) or the review stamp waits for its commit: the host reads git again then (SawGit).
func (f *Fold) GitMoved() bool {
	m := f.gitMoved
	f.gitMoved = false
	return m && !f.spec
}

// SawGit takes what the host read from git, in a read that began at began: a finished review without its commit gets
// HEAD as it is now, the gate its time.
func (f *Fold) SawGit(git []Git, began time.Time) {
	if f.spec {
		return // no step of a spec session's course reads git
	}
	f.git = slices.Clone(git)
	f.shellsSawGit(began)
	f.bindKept(git, began)
	f.bindLanded(git, began)
	if f.headsMoved(git) {
		f.cycleHeads = nil // a later reset back to the old commit is this cycle's own doing
	}
	f.pullSaw(git)
	for _, o := range f.others {
		if len(o.pushing) == 0 && !began.Before(o.pushEnd) {
			o.pushRead = false // the read after its push: git says what it did
		}
	}
	git = f.gitOf(git, "") // the first repository's gate
	for _, id := range []event.CourseStepId{event.CourseStepIdCodeReview, event.CourseStepIdMerge} {
		if s := f.steps[id]; s.state == event.CourseStateDone && s.commit == "" &&
			(id != event.CourseStepIdMerge || !began.Before(s.at)) { // a landing rebases before its merge
			s.commit = headOf(git, f.head())
		}
	}
	// A push runs, or ended after this read began: the read after its end says what it did.
	if len(f.pushing) > 0 || (f.pushRead && began.Before(f.pushEnd)) {
		return
	}
	// The gate passed on a new HEAD: at the end of the push call just read after, when one was; otherwise it was
	// pushed outside this session's own calls (before the course, a unit, by hand), or its run came after the push, and
	// it has no time.
	end := began
	if f.pushRead {
		end = f.pushEnd
	}
	g := gateStep(event.CourseStep{}, git)
	base := f.gateBase
	f.gateBase = false
	if g.State == event.CourseStateDone && g.Commit != f.gateHead {
		f.gateHead, f.gateAt = g.Commit, time.Time{}
		if f.pushRead {
			f.gateAt = f.pushEnd
		}
		// A gate passed with no push of this session's in the cycle (a unit's, by hand): its span is where the log
		// stood when git told. Not the first read after a replay: when that gate passed is in no event, and a span at
		// the log's end would file everything after it under the gate.
		if !base && !f.pushRead && !slices.ContainsFunc(f.spans, func(s event.CourseSpan) bool {
			return s.Step == event.CourseStepIdGate
		}) {
			f.addSpan(event.CourseStepIdGate, mark{f.seq, began})
		}
	}
	// A pass no push call of this session's ends (the one just added) ends where git tells it.
	if g.State == event.CourseStateDone || g.State == event.CourseStateOff {
		f.closeSpan(event.CourseStepIdGate, end)
	}
	f.pushRead = false
}

// GitUnread tells the fold the host's read of git failed. A push's read still due is given up rather than show the
// gate running on: the strip falls back to what git said before, the next read corrects it.
func (f *Fold) GitUnread() { f.pushRead = false }

// Recovered tells the fold the log is replayed. A push in it was read long ago, or never will be: none of it is due
// any more (the gate's own time does not survive a restart; a kept gate carries its push's end through one). The
// next git read learns the gate as it stands: a pass it finds is no pass of the gate's (no span), only one seen
// after it. The agent process that ran the log's background commands is gone, and with it their ends.
func (f *Fold) Recovered() {
	f.shellsGone(f.now)
	f.pushRead, f.gateBase = false, true
}

// headOf is the HEAD a merge would take: the first worktree with commits of its own, else the first one, else
// fallback.
func headOf(git []Git, fallback string) string {
	if a := ahead(git); len(a) > 0 {
		return a[0].Head
	}
	if len(git) > 0 && git[0].Head != "" {
		return git[0].Head
	}
	return fallback
}

// headsMoved: a worktree with commits of its own stands elsewhere than when the cycle opened (cycleHeads).
func (f *Fold) headsMoved(git []Git) bool {
	if f.cycleHeads == nil {
		return false
	}
	return slices.ContainsFunc(ahead(git), func(g Git) bool {
		return !slices.ContainsFunc(f.cycleHeads, func(c Git) bool { return c.Repo == g.Repo && c.Head == g.Head })
	})
}

// headsKept: every worktree with commits of its own (at least one) stands where it stood when the cycle opened.
func (f *Fold) headsKept(git []Git) bool {
	return f.cycleHeads != nil && len(ahead(git)) > 0 && !f.headsMoved(git)
}

// Head is the HEAD the course is about: the one a merge would take (headOf), else the log's.
func (f *Fold) Head(git []Git) string { return headOf(f.gitOf(git, ""), f.head()) }

// work: there is something to merge, by git (a worktree with commits of its own), by the log, or because units ran
// in this cycle (a started session commits in its own worktree, which this host does not read), or an implementer
// runs that may still turn out one.
func (f *Fold) work(git []Git) bool {
	return f.committed || len(ahead(git)) > 0 || f.built() || len(f.runs) > 0
}

// New is an empty course.
func New() *Fold {
	f := &Fold{steps: map[event.CourseStepId]*step{}, unitsOpen: map[string]bool{}, children: map[string]bool{},
		reviewers: map[string]bool{},
		implement: map[string]Model{}, sends: map[string]send{}, checkSends: map[string]checkWas{}, waits: map[string]bool{}, ends: map[string]string{}, deploys: map[string]deployCall{},
		deployRuns: map[string]deployCall{}, runsSeen: map[string]time.Time{},
		ownRuns: map[string]bool{}, images: map[string]string{},
		bash: map[string]string{}, heads: map[string]string{}, overrides: map[string]bool{},
		pushing: map[string]time.Time{}, backs: map[way]int{}, refusals: map[string]refusal{},
		mergedHeads: map[string]string{}, landed: map[string]*landing{}, landNotes: map[string]landNote{}, checked: map[string]string{}, pushRepos: map[string]string{},
		pushMarks: map[string]mark{}, pins: map[string]pin{}, defs: map[string]string{}, gates: map[string]gateRun{}}
	for _, id := range event.CourseStepIdValues {
		f.steps[id] = &step{state: event.CourseStatePending}
	}
	return f
}

// NewSpec is an empty course of a spec session: the first part of an orchestrated one, up to the plan check.
func NewSpec() *Fold {
	f := New()
	f.spec = true
	return f
}

// NewFromSpec is an empty course of an orchestrator session started from an approved spec: the spec stands for the
// approved plan from the start, the units come next.
func NewFromSpec() *Fold {
	f := New()
	f.fromSpec, f.approved = true, true
	s := f.steps[event.CourseStepIdSpec]
	s.state, s.rounds = event.CourseStateDone, 1
	return f
}

// NewShip is an empty course of a session without steps of its own: its gate, merge, release and deploy.
func NewShip() *Fold {
	f := New()
	f.ship = true
	return f
}

// Spec reports whether this is a spec session's course: no git, no repositories, no merge guard.
func (f *Fold) Spec() bool { return f.spec }

// Ship reports whether this is a ship course (NewShip): no merge guard, no override.
func (f *Fold) Ship() bool { return f.ship }

// shipSteps are the steps a ship course has.
var shipSteps = []event.CourseStepId{event.CourseStepIdGate, event.CourseStepIdMerge, event.CourseStepIdRelease,
	event.CourseStepIdDeploy}

// gateRun is a repository's last gate run (check.ran).
type gateRun struct {
	head   string
	failed bool
	step   string // the step it failed in ("": passed, or not known)
	at     time.Time
}

// ranGate reads a repository's gate from its last run (check.ran) where git cannot tell it. With commits to push git
// only knows a pass (the pushed ref): a run that failed on HEAD shows as failed, not as still to come. After a merge
// that kept no gate nothing is left to push and git says nothing: the last run on the head the log knows decides,
// passed or failed (a check by hand on the merged tree counts as the gate it is). merged: the repository's merge is
// done; head: its HEAD as the log knows it.
func (f *Fold) ranGate(cs event.CourseStep, repo string, git []Git, merged bool, head string) event.CourseStep {
	r, ok := f.gates[repo]
	if !ok || r.head == "" || cs.State == event.CourseStateDone || cs.State == event.CourseStateRunning ||
		cs.State == event.CourseStateOff {
		return cs
	}
	a := ahead(git)
	switch {
	case len(a) > 0:
		if !r.failed || !slices.ContainsFunc(a, func(g Git) bool { return g.Head == r.head }) {
			return cs
		}
	case !merged || r.head != head:
		return cs
	}
	cs.State, cs.Commit, cs.At = event.CourseStateDone, r.head, nil
	if r.failed {
		cs.State = event.CourseStateFailed
	}
	if !r.at.IsZero() {
		at := r.at
		cs.At = &at
	}
	return cs
}

// begin moves a step to running, counting a round when it was not running already.
func (f *Fold) begin(id event.CourseStepId, at time.Time) *step {
	return f.beginAt(id, mark{f.seq, at}, at)
}

// beginAt is begin with the pass's span at m.
func (f *Fold) beginAt(id event.CourseStepId, m mark, at time.Time) *step {
	s := f.steps[id]
	if s.state != event.CourseStateRunning {
		s.rounds++
		f.addSpan(id, m)
	}
	s.state, s.at = event.CourseStateRunning, at
	return s
}

// finish marks a step done, ending its pass; a step that ends with no pass open was a pass of its own, begun and
// ended at once.
func (f *Fold) finish(id event.CourseStepId, at time.Time) {
	f.finishFrom(id, mark{f.seq, at}, at)
}

// finishFrom is finish with a pass of its own beginning at m: where the call that made it began.
func (f *Fold) finishFrom(id event.CourseStepId, m mark, at time.Time) *step {
	s := f.steps[id]
	if s.rounds == 0 {
		s.rounds = 1
	}
	if !f.closeSpan(id, at) && s.state != event.CourseStateRunning {
		f.addSpan(id, m)
		f.closeSpan(id, at)
	}
	s.state, s.at = event.CourseStateDone, at
	return s
}

// addSpan records a pass of a step that began at m, in seq order (stable), the oldest dropped beyond maxSpans.
func (f *Fold) addSpan(id event.CourseStepId, m mark) { f.addSpanOf(id, "", m) }

// addSpanOf is addSpan for a repository beside the first (repo; "": a step of the first or the session's); the
// index of the new span, -1 when it was dropped at once.
func (f *Fold) addSpanOf(id event.CourseStepId, repo string, m mark) int {
	i := len(f.spans)
	for i > 0 && f.spans[i-1].Seq > m.seq {
		i--
	}
	f.spans = slices.Insert(f.spans, i, event.CourseSpan{Step: id, Seq: m.seq, At: m.at, Repo: repo})
	if n := len(f.spans) - maxSpans; n > 0 {
		f.spans = slices.Delete(f.spans, 0, n)
		i -= n
	}
	return i
}

// closeSpan ends the latest open pass of a step at at; false: none open.
func (f *Fold) closeSpan(id event.CourseStepId, at time.Time) bool {
	i := f.lastSpan(id)
	if i < 0 || f.spans[i].End != nil {
		return false
	}
	end := at
	f.spans[i].End = &end
	return true
}

// lastSpan is the index of a step's latest span, -1: none. A repository's beside the first is not the step's.
func (f *Fold) lastSpan(id event.CourseStepId) int { return f.lastRepoSpan(id, "") }

// gateOpen: a pass of the gate runs (a push's).
func (f *Fold) gateOpen() bool {
	i := f.lastSpan(event.CourseStepIdGate)
	return i >= 0 && f.spans[i].End == nil
}

// reopenSpan takes the end of a step's latest pass back: it runs on.
func (f *Fold) reopenSpan(id event.CourseStepId) {
	if i := f.lastSpan(id); i >= 0 {
		f.spans[i].End = nil
	}
}

// dropSpan forgets the pass of a step that began at seq: what began it came to nothing.
func (f *Fold) dropSpan(id event.CourseStepId, seq int) {
	f.spans = slices.DeleteFunc(f.spans, func(s event.CourseSpan) bool { return s.Step == id && s.Seq == seq && s.Repo == "" })
}

// settleSpans ends the open pass of every step the event left not running (a unit's end, a call put back).
func (f *Fold) settleSpans(at time.Time) {
	for id, s := range f.steps {
		if id != event.CourseStepIdGate && s.state != event.CourseStateRunning {
			f.closeSpan(id, at)
		}
	}
}

// Spans is where each pass of a step in this cycle began, by seq (nil: none). With other repositories in the cycle
// the first one's gate, merge and release name it too.
func (f *Fold) Spans() []event.CourseSpan {
	if len(f.spans) == 0 {
		return nil
	}
	out := slices.Clone(f.spans) // closeSpan sets End anew, never through the pointer
	if len(f.others) > 0 {
		main := f.mainRepo()
		for i := range out {
			if out[i].Repo == "" && slices.Contains(repoSteps, out[i].Step) {
				out[i].Repo = main
			}
		}
	}
	return out
}

// reset puts steps of a new cycle back to pending; their rounds stay. So does the model: the marker of the step's
// last pass, still its newest span, is drawn anew from this step (ui fold) and keeps naming what that pass ran on;
// the next pass stamps its own.
func (f *Fold) reset(ids ...event.CourseStepId) {
	for _, id := range ids {
		s := f.steps[id]
		s.state, s.at, s.commit, s.count, s.cut, s.level, s.pr = event.CourseStatePending, time.Time{}, "", 0, false, "", 0
	}
}

// resetBefore puts the steps done before at back to pending.
func (f *Fold) resetBefore(at time.Time, ids ...event.CourseStepId) {
	for _, id := range ids {
		if s := f.steps[id]; s.state == event.CourseStateDone && s.at.Before(at) {
			f.reset(id)
		}
	}
}

// Apply folds one logged event. Only the main thread's events count: a subagent's own calls (ParentTool) are its
// work inside a step the fold already counts. Only the writes of a run not yet known as unit or mock tell which, and
// the task of a main-thread shell call tells when a command in the background ended (shellTask).
func (f *Fold) Apply(e event.Event) {
	pre := f.goSnap()
	f.apply(e)
	f.goAfter(e, pre) // every kind of course: the go is read before a branch below returns
}

func (f *Fold) apply(e event.Event) {
	last := f.now
	f.seq, f.now = int(e.Seq), e.TS
	defer f.settleSpans(e.TS)
	if e.ParentTool != "" {
		if !f.shellTask(e) {
			f.childEvent(e)
		}
		return
	}
	p, err := e.Payload()
	if err != nil {
		return
	}
	at := e.TS
	if f.ship {
		switch p.(type) {
		case *event.PlanProposed, *event.PlanResolved:
			return // a standard session's plan mode is no step of a ship course
		}
	}
	if f.fromSpec {
		switch p := p.(type) {
		case *event.PlanProposed, *event.PlanResolved:
			return // the spec is the plan: a proposal anyway changes nothing
		case *event.UserMessage:
			// The first message carries the spec (the host drops it on any later one but an approved revision's,
			// which replaces it: the build works by that one now).
			if p.Spec != nil && (f.specRef == nil || p.Spec.Revision == event.SpecRevisionApproved) {
				if f.specRef == nil {
					f.steps[event.CourseStepIdSpec].at = at
				}
				f.specRef = &event.CourseSpec{SessionID: p.Spec.SessionID, Title: p.Spec.Title, Version: p.Spec.Version}
				f.acceptanceSpec(p.Spec.Plan)
			}
			return
		}
	}
	switch p := p.(type) {
	case *event.UserMessage:
		// A revision spec session starts from the spec in force: its first proposal is that one's next version.
		if f.spec && p.Spec != nil && p.Spec.Revision == event.SpecRevisionBase && f.planVersion == 0 && !f.approved {
			f.planVersion = max(p.Spec.Version, 0)
		}
	case *event.AssistantText:
		f.verdictsGiven(p.Text)
	case *event.QuestionAsked:
		// A spec session asks about the mock in the turn that wrote it: the owner looks at it now, not at the turn's end.
		// With no page written there is nothing to look at: the round goes on.
		if f.spec && f.mockTurn != "" && f.mockPageDone() {
			f.mockBuilt(at)
		}
	case *event.PlanProposed:
		// The plan after a mock: the owner's look is done, the final plan is on the table. A mock the orchestrator
		// wrote itself in this turn (a spec session's mock-writer too) is built first: the owner sees it only now,
		// with the plan, and the plan's answer ends that look (PlanResolved; a rejection leaves it open, the next round
		// went back from it).
		withPlan := f.mockTurn != ""
		if withPlan {
			f.mockBuilt(at)
		}
		if !withPlan && f.steps[event.CourseStepIdMockReview].state == event.CourseStateRunning {
			f.finish(event.CourseStepIdMockReview, at)
		}
		if f.approved {
			// The course came back to the plan after an approval: a new cycle, from the furthest step it had reached.
			f.openCycle(mark{f.seq, at}, true, "")
		}
		// The plan's pass begins with the call that proposed it. A plan still waiting (rejected, not approved) whose
		// pass began before the latest check pass did (the owner's "check again", a reviewer call after the rejection)
		// ended where that check began: the proposal after the check is a pass of its own, else the UI files it under the
		// check, the latest span before it.
		start := f.startOf(p.ToolID, at)
		if pl := f.steps[event.CourseStepIdPlan]; pl.state == event.CourseStateRunning {
			if ci, pi := f.lastSpan(event.CourseStepIdPlanCheck), f.lastSpan(event.CourseStepIdPlan); ci >= 0 && pi >= 0 &&
				f.spans[ci].Seq > f.spans[pi].Seq && start.seq > f.spans[ci].Seq {
				f.closeSpan(event.CourseStepIdPlan, f.spans[ci].At)
				pl.rounds++
				f.addSpan(event.CourseStepIdPlan, start)
			}
		}
		f.beginAt(event.CourseStepIdPlan, start, at).model = f.turnModel
		f.planVersion++
		f.planWaiting = true
		f.versionProposed()
	case *event.PlanResolved:
		f.planWaiting = false
		if p.Decision != event.PlanDecisionApproved {
			break
		}
		f.approved, f.approvedAt = true, at
		f.pushFailed = false // a push before the plan is none of this cycle's
		f.finish(event.CourseStepIdPlan, at)
		// The plan approved after the mock accepts it.
		for _, id := range []event.CourseStepId{event.CourseStepIdMock, event.CourseStepIdMockReview} {
			if f.steps[id].state == event.CourseStateRunning {
				f.finish(id, at)
			}
		}
		f.mockTurn = ""
		if f.checkChild || f.steps[event.CourseStepIdPlanCheck].state == event.CourseStateRunning {
			f.finish(event.CourseStepIdPlanCheck, at)
		}
		// A check still open checked the plan just approved: its later end belongs to no newer plan.
		f.checkTool, f.checkChild = "", false
		f.checkSessionsGone()
		// The next plan needs a check attempt of its own; a call still open tried the approved one.
		f.tried, f.tryCalls = false, nil
	case *event.TurnStarted:
		f.turnModel, f.turnOpen = Model{p.Provider, p.Model}, true
	case *event.TurnEnded:
		f.turnOpen = false
		clear(f.landed)
		f.deploysGone()
		f.acceptanceGone() // a check still open ended with its turn, unanswered
		clear(f.reviewers)
		f.reviewsGone(at, func(r openReview) bool { return r.in != "" })
		// A reviewer call still open ended with its turn.
		if len(f.tryCalls) > 0 {
			f.tried, f.tryCalls = true, nil
		}
		// A round is whole by its call's end, in the call's turn: one whose tool.finished never came takes no later
		// child.started.
		f.creates = slices.DeleteFunc(f.creates, func(c create) bool { return len(c.got) > 0 })
		lost := p.Outcome == event.TurnOutcomeLost || p.ErrorCode == "adapter_exited"
		if lost || p.ErrorCode == "provider_exited" {
			f.shellsGone(at)
		}
		f.turnShells(at)
		f.refusedCmd = "" // the refused call ended with its turn
		if lost {
			f.unitsGone(at)
		}
		// The orchestrator's own mock (a spec session's mock-writer round) is built with the turn that wrote it, also
		// one that ended by interrupt or error: the owner looks at it now.
		if f.mockTurn != "" {
			f.mockBuilt(at)
		}
	case *event.ToolStarted:
		f.toolStarted(e, p)
	case *event.ToolFinished:
		cmd := f.bash[p.ToolID]
		f.stampedIn(e.Turn, func() { f.toolFinished(at, p) })
		if path.IsAbs(p.Cwd) {
			// Where the shell stands after the call: its cwd, moved by the call's own cd segments.
			f.lastCwd = cwdAfter(p.Cwd, cmd)
			f.cwdLost = f.lastCwd == ""
		}
	case *event.ChildStarted:
		// A handoff is the owner's own session, not a started one: no unit, no review round.
		if p.Kind != "" {
			break
		}
		// child.started follows its create_session call: the oldest one still waiting is this child's. A plan
		// reviewer's call stays first until its round is whole: its call ended, or a child not of its round came.
		i := f.nextCreate()
		if i >= 0 && len(f.creates[i].got) > 0 && !f.creates[i].joins(p) {
			f.creates = slices.Delete(f.creates, i, i+1)
			i = f.nextCreate()
		}
		if i >= 0 {
			c := f.creates[i]
			if c.unit {
				f.creates = slices.Delete(f.creates, i, i+1)
			} else {
				f.creates[i].got, f.creates[i].title = append(c.got, p.Session), p.Title
			}
			switch {
			case c.none:
			case c.unit:
				m := Model{p.Provider, p.Model}
				f.children[p.Session] = true
				f.implement[p.Session] = m
				f.sessionBegan(p.Session, p.Title, c.begun.step, c.at)
				if s := f.steps[c.begun.step]; c.begun.step != "" && s.state == event.CourseStateRunning {
					s.model = m
				}
			default:
				// The step names the round's first model: a step names one.
				f.checkSession(p.Session, c.pass, c.seq == f.checkSeq && len(c.got) == 0, Model{p.Provider, p.Model})
			}
		}
	case *event.ChildReported:
		// A started session reports on every stop; only done or failed ends its unit, waiting for the owner does not.
		if p.Peer || p.Outcome == event.ReportOutcomeNeedsUser {
			break
		}
		// One out of the host's queue ended its unit when it was queued; one delivered at once has its command's id.
		if i := slices.IndexFunc(f.reports, func(r queuedReport) bool { return r.session == p.Session }); i >= 0 && e.Cmd == "" {
			f.reports = slices.Delete(f.reports, i, i+1)
			break
		}
		f.childReported(at, event.ChildReport(*p))
	case *event.MessageQueued:
		// A started session's report that waits for the turn's end: its unit is over now. Until it is delivered the
		// orchestrator may hand the session its next unit, which that report does not end.
		r := p.Report
		if r == nil || r.Peer || r.Outcome == event.ReportOutcomeNeedsUser ||
			slices.ContainsFunc(f.reports, func(q queuedReport) bool { return q.id == p.MessageID }) {
			break
		}
		f.reports = append(f.reports, queuedReport{p.MessageID, r.Session})
		f.childReported(at, *r)
	case *event.MessageDequeued:
		if p.Reason == event.DequeueReasonRemoved { // withdrawn: no child.reported comes
			f.reports = slices.DeleteFunc(f.reports, func(r queuedReport) bool { return r.id == p.MessageID })
		}
	case *event.GateStarted:
		if p.Landing && (p.Failed || p.Merged) || p.Confirms {
			n := f.landNotes[p.ToolID]
			if p.Failed || p.Merged {
				n.failed, n.merged = !p.Merged, p.Merged
			}
			n.confirms = n.confirms || p.Confirms
			f.landNotes[p.ToolID] = n
		}
	case *event.CommitsAdded:
		if l := f.landed[p.Repo]; l != nil {
			// Without a git read: a rebase makes every commit of the branch new. Fewer, and they came after the merge.
			if !l.bound && p.Count >= p.Ahead {
				f.mergedHeads[p.Repo] = p.Head
			}
			delete(f.landed, p.Repo)
		}
		// A ship course's next cycle is new commits after the merge (an orchestrator's is a unit after it).
		if f.ship && f.nextShip(p.Repo, p.Head, e.Turn) {
			f.openCycle(mark{f.seq, at}, false, e.Turn)
			clear(f.mergedHeads) // the closed cycle's: a later merge takes its own
			f.mergeTurn, f.shipTurn = "", ""
		}
		if _, ok := f.heads[p.Repo]; !ok && !slices.Contains(f.repos, p.Repo) {
			f.repos = append(f.repos, p.Repo)
		}
		f.heads[p.Repo] = p.Head
		f.committed = true
		f.aheadSeen(p.Repo, p.Ahead)
		// A commit after the last push that ended ok: its pass says nothing about HEAD any more.
		f.pushedOk = false
		for _, o := range f.others {
			o.pushedOk = false
		}
	case *event.CourseRefused:
		f.refusedCmd = p.Command
		// A push --no-verify to a feature branch is refused for its gate, but no merge was tried.
		if m, ok := f.merging(p.Command, "", false); ok && !m.PRMerge && !m.DefaultPush {
			break
		}
		f.reviewRefused(p.Missing)
		f.refusals[p.Head] = refusal{p.Repo, slices.Clone(p.Missing)}
		if o := f.join(p.Repo); o != nil {
			o.merge.state, o.merge.at, o.merge.commit = event.CourseStateRefused, at, p.Head
			o.merge.rounds = max(o.merge.rounds, 1)
			f.addRepoSpan(event.CourseStepIdMerge, o.repo, f.refusedStart(p.Command, at), at)
			o.refusedFor = slices.Clone(p.Missing)
			for _, id := range p.Missing {
				f.back(event.CourseStepIdMerge, id)
			}
			break
		}
		s := f.steps[event.CourseStepIdMerge]
		s.state, s.at, s.commit = event.CourseStateRefused, at, p.Head
		if s.rounds == 0 {
			s.rounds = 1
		}
		// The merge tried and stopped: a pass of its own, from the refused call's start when it was logged first.
		f.addSpan(event.CourseStepIdMerge, f.refusedStart(p.Command, at))
		f.closeSpan(event.CourseStepIdMerge, at)
		f.refusedFor = slices.Clone(p.Missing)
		for _, id := range p.Missing {
			f.back(event.CourseStepIdMerge, id)
		}
	case *event.CheckRan:
		g := gateRun{head: p.Head, failed: p.Result == event.CheckResultFail, at: p.Ended}
		for _, s := range p.Steps {
			if s.Status == event.CheckStatusFail {
				g.step = s.Name
			}
		}
		if p.Repo != "" {
			f.gates[p.Repo] = g
		}
		if o := f.otherOf(p.Repo); o != nil {
			o.gateKept.ran(p, f.heads[p.Repo])
		} else if p.Repo != "" && p.Repo == f.mainRepo() {
			f.gateKept.ran(p, f.heads[p.Repo])
		}
	case *event.CourseOverridden:
		f.overrides[p.Head] = true
		r := f.refusals[p.Head]
		f.decided(event.CourseOwnerDecision{Kind: event.CourseOwnerDecisionKindOverride, At: at, Repo: r.repo, Missing: r.missing})
	case *event.CourseRepo:
		f.SawRepo(p.Path, p.Repo, p.Default)
	case *event.CoursePinned:
		f.pinned(p.Repo, p.Commit)
	case *event.CourseTagged:
		f.Tagged(p.Repo, p.Tag, at)
	case *event.CourseRun:
		f.RunEnded(p.Run, p.Conclusion, at)
	case *event.SessionStarted:
		f.sawCwd(p.Cwd)
	case *event.SessionBackground:
		// A restarted host logs a count of 0 before its session.resumed: the log ended for the old process before it.
		if p.Count == 0 {
			f.now = last
		}
	case *event.SessionResumed:
		// A host started again, as Recovered told the fold then: the old agent process ended with the log before.
		f.shellsGone(last)
		// Units too: one in the background outlives its turn, and a turn the host ended itself (interrupted) ended none.
		f.unitsGone(last)
	case *event.WorktreeAdded:
		f.Worktree(p)
	}
}

// Worktree takes a worktree the session works in: from its worktree.added, or for a build forked from its spec
// session (which logs none) the spec's, handed in at the host's start.
func (f *Fold) Worktree(p *event.WorktreeAdded) {
	f.sawWorktree(p.Path)
	f.worktreeAdded(p)
	if path.IsAbs(p.Path) && p.Repo != "" && len(f.trees) < maxDirs &&
		!slices.Contains(f.trees, tree{path.Clean(p.Path), p.Repo}) {
		f.trees = append(f.trees, tree{path.Clean(p.Path), p.Repo})
	}
	if !slices.Contains(f.repos, p.Repo) {
		f.repos = append(f.repos, p.Repo)
	}
	// A worktree is cut from origin/<default>: that branch is what a push must not land on unguarded.
	if b, ok := strings.CutPrefix(p.BaseRef, "origin/"); ok && b != "" {
		f.sawDefault(p.Repo, b)
	}
}

func (f *Fold) toolStarted(e event.Event, p *event.ToolStarted) {
	at := e.TS
	here := mark{int(e.Seq), at}
	f.remember(p.ToolID, here)
	switch p.Name {
	case toolAgent, toolTask:
		if f.ship {
			break // no unit, check or mock in a ship course
		}
		switch p.AgentType {
		case agentImplementer:
			if f.spec {
				break // a spec session builds nothing: no unit
			}
			// A run after the merge begins the next round: a unit from its start. Before follow: the new cycle
			// forgets the old one's runs.
			fresh := f.nextRound(here)
			f.follow(p.ToolID, p.Description, at)
			if !f.unitSeen && !fresh && !f.fromSpec {
				// The cycle's first runs may build a mock: their writes tell (childWrote, runEnded). A course from a
				// spec has its mock in the spec session: every run is a unit.
				f.runs = append(f.runs, &run{tool: p.ToolID, turn: e.Turn, start: here, model: f.implementer()})
				break
			}
			f.unitsOpen[p.ToolID] = true
			f.unitBegan(p.ToolID, f.unitStarted(here, f.implementer()).step)
		case agentPlanReview:
			if f.fromSpec {
				break // the spec was checked in its spec session: a check anyway counts for nothing
			}
			f.checkPass = f.checkStarted(at, e.Turn)
			f.steps[event.CourseStepIdPlanCheck].model = f.PlanReviewer
			// From here the calls tell how the check ends (checkOK): the session before it no longer stands for one.
			f.checkTool, f.checkChild = p.ToolID, false
			f.checkSessionsGone()
		case agentAcceptance:
			f.acceptanceBegan(p, at)
		case agentCodeReview:
			f.reviewers[p.ToolID] = true // the skill call inside it is the review (childReview)
		case agentMockWriter:
			// A spec session names its mock: the run is a mock round from its start, whatever it writes. An
			// orchestrator's runs tell by their writes alone. The round is built with the turn that ran it, as the
			// session's own write is: the lead renders and links the mock after the run, the owner looks then.
			if f.spec {
				f.follow(p.ToolID, p.Description, at)
				r := &run{tool: p.ToolID, turn: e.Turn, start: here, mock: true, model: f.turnModel}
				f.runs = append(f.runs, r)
				f.runMock(r)
				f.mockTurn = e.Turn
				f.runRound(p.ToolID)
			}
		}
	case toolCreate:
		if f.ship {
			break
		}
		var in struct {
			Role string `json:"role"`
			Kind string `json:"kind"`
		}
		_ = json.Unmarshal(p.Input, &in)
		if in.Kind != "" {
			break // a handoff: the owner's own session, not a started unit or review
		}
		unit := in.Role != agentPlanReview
		if !unit && f.fromSpec {
			// Kept in line so the next child.started is matched to its own call, but no check pass.
			f.creates = append(f.creates, create{tool: p.ToolID, none: true})
			break
		}
		if !unit {
			f.tryCall(p.ToolID)
			was := f.checkCall(at, e.Turn)
			// Its model comes with its child.started.
			f.steps[event.CourseStepIdPlanCheck].model = Model{}
			f.creates = append(f.creates, create{tool: p.ToolID, pass: was.pass, seq: f.checkSeq, check: was})
			f.checkChild = true
			break
		}
		if f.spec {
			break
		}
		f.nextRound(here)
		fixed := f.fixed
		models := map[event.CourseStepId]Model{}
		for _, id := range []event.CourseStepId{event.CourseStepIdUnits, event.CourseStepIdFixes} {
			models[id] = f.steps[id].model
		}
		// Its model comes with its child.started.
		b := f.unitStarted(here, Model{})
		f.creates = append(f.creates, create{tool: p.ToolID, unit: true, begun: b, fixed: fixed,
			model: models[b.step], at: at})
	case toolSend:
		if f.ship {
			break
		}
		// An orchestrator hands an implementer session that reported done its next unit by message, not a new
		// session: it runs again until its next done or failed report. A message to one still running steers it.
		var in struct {
			Session string `json:"session"`
		}
		_ = json.Unmarshal(p.Input, &in)
		if f.reviewer(in.Session) {
			// A message to a plan review session asks it to check again: a further pass, answered in the next
			// wait_for_sessions answer that tells it at rest. A message not delivered asked for nothing (toolFinished).
			f.tryCall(p.ToolID)
			pc := f.steps[event.CourseStepIdPlanCheck]
			if f.checkChild && f.checkTurn == e.Turn && pc.state == event.CourseStateRunning &&
				slices.ContainsFunc(f.rv.sessions, func(w checkWait) bool { return w.pass == pc.count && w.id != in.Session }) {
				// Messages to a round's reviewers side by side, another's answer to this turn's pass still due: one pass.
				f.checkSends[p.ToolID] = checkWas{session: in.Session, pass: pc.count, joined: true}
				f.checkAwait(in.Session, pc.count)
				break
			}
			was := f.checkCall(at, e.Turn)
			was.session = in.Session
			f.steps[event.CourseStepIdPlanCheck].model = f.reviewerModel(in.Session)
			f.checkSends[p.ToolID] = was
			f.checkChild = true
			f.checkAwait(in.Session, was.pass)
			break
		}
		model, ok := f.implement[in.Session]
		if f.spec || !ok || f.children[in.Session] {
			break
		}
		// Runs not yet known are units from here, whether the message goes out or not: counted before the steps are
		// kept, so a message not delivered does not take them back. So is a new round it begins after the merge.
		f.nextRound(here)
		f.decide(at)
		was := map[event.CourseStepId]step{}
		for _, id := range []event.CourseStepId{event.CourseStepIdUnits, event.CourseStepIdFixes,
			event.CourseStepIdCodeReview, event.CourseStepIdMock, event.CourseStepIdMockReview} {
			was[id] = *f.steps[id]
		}
		f.children[in.Session] = true
		fixed, mockTurn := f.fixed, f.mockTurn
		f.sends[p.ToolID] = send{session: in.Session, was: was, mockTurn: mockTurn,
			begun: f.unitStarted(here, model), fixed: fixed}
	case toolPlan:
		// The verdicts come with the plan: text between two calls reaches Flow reworded, as thinking, a call's input as
		// it was written. plan.proposed has the plan without them (host, planLogged).
		var in struct {
			Plan string `json:"plan"`
		}
		_ = json.Unmarshal(p.Input, &in)
		f.planJudged = ""
		if f.verdictsGiven(in.Plan) {
			f.planJudged = p.ToolID
		}
	case toolWait:
		f.waits[p.ToolID] = true
	case toolEnd:
		var in struct {
			Session string `json:"session"`
		}
		_ = json.Unmarshal(p.Input, &in)
		f.ends[p.ToolID] = in.Session // the session is ended once the call ends ok
	case toolDeploy, toolDeployStatus:
		if f.spec {
			break
		}
		c := deployStarted(p.Input, at)
		if p.Name == toolDeployStatus {
			c.start = false // it only reads, whatever its input names
		}
		f.deploys[p.ToolID] = c
		f.deploySeen = true
		f.stampDeploy() // a start is out: not done until its answer
	case toolSkill:
		f.reviewBegan(p, at, "", f.turnModel)
	default:
		switch p.Kind {
		case event.ToolKindEdit, event.ToolKindWrite:
			if f.ship {
				break // a page written is no mock in a ship course
			}
			// A mock is also an HTML page the orchestrator writes itself before the plan is approved; writes of one
			// turn are one round, built when the turn ends.
			// A spec session's mock may bring its assets along: they write a round too, only its pages are listed. It
			// builds nothing, so its writes after the approval are a mock round as well, as its mock-writer's are.
			if (html(p.Path) || (f.spec && mockAsset(p.Path))) && (!f.approved || f.spec) {
				f.mockWrote(at, e.Turn)
				if html(p.Path) {
					f.mockWrite(p.ToolID, p.Path)
				}
			}
		case event.ToolKindBash:
			if p.Command != "" {
				f.bash[p.ToolID] = p.Command
			}
			if f.spec {
				break // a spec session pushes nothing the course counts: no gate, merge or release
			}
			// A push in a repository beside the first runs that one's gate. Where the call runs is told only by its
			// end (cwd): until then where the shell stood last.
			if pushes(p.Command) {
				f.pushMarks[p.ToolID] = here
				if o := f.join(f.repoOf(p.Command, "", pushSeg, 0)); o != nil {
					f.pushRepos[p.ToolID] = o.repo
					f.pushStarted(o, p.ToolID, here)
					break
				}
				f.pushing[p.ToolID] = at
				// The push runs the pre-push gate: a pass of it, unless one runs already.
				if !f.gateOpen() {
					f.addSpan(event.CourseStepIdGate, here)
				}
			}
		}
	}
}

// checkStarted counts a plan check. The first one after an approval checks the next plan: it counts from zero, the
// approved plan's checks are no part of it.
//
// The same plan checked again went back from the check before: a reviewer call that ended ok, or a review session
// started in an earlier turn (its end is in no event). A retry of a failed call and reviewers side by side are one
// check.
//
// It returns the check's pass: the step's count with it.
func (f *Fold) checkStarted(at time.Time, turn string) int {
	s := f.steps[event.CourseStepIdPlanCheck]
	if f.approved && !s.at.After(f.approvedAt) {
		s.count, f.checkOK = 0, false
	}
	if s = f.begin(event.CourseStepIdPlanCheck, at); s.count > 0 && (f.checkOK || (f.checkChild && f.checkTurn != turn)) {
		f.back(event.CourseStepIdPlanCheck, event.CourseStepIdPlan)
	}
	f.checkOK, f.checkTurn = false, turn
	s.count++
	f.checkSeq++
	f.check = checkRead{on: true}
	f.checkBegan(s.count)
	return s.count
}

// checkWas is the plan check before a call to a review session (create_session with role plan-reviewer, a message to
// one) began its pass: put back when the call does not end ok. The server refuses a second reviewer while one is open,
// a message to an archived one is not delivered: neither asked for a pass.
type checkWas struct {
	session    string // a message's review session ("": a create)
	pass       int    // the pass the call counted
	joined     bool   // a message's that joined the pass another of the round's messages began: it counted none
	span       int    // the seq of the pass's span it opened (0: the check ran already)
	back       bool   // it counted the way plan check → plan
	step       step
	ok         bool // Fold.checkOK
	turn       string
	check      checkRead
	child      bool
	sessions   []checkWait
	objections []objection
	answers    []event.CourseCheckAnswer
	unread     bool
}

// checkCall counts a pass for a call to a review session (checkStarted) and returns the check as it was before.
func (f *Fold) checkCall(at time.Time, turn string) checkWas {
	pc := f.steps[event.CourseStepIdPlanCheck]
	w := checkWas{step: *pc, ok: f.checkOK, turn: f.checkTurn, check: f.check, child: f.checkChild,
		sessions: slices.Clone(f.rv.sessions), objections: slices.Clone(f.rv.objections),
		answers: slices.Clone(f.rv.answers), unread: f.rv.unread}
	backs := f.backs[way{event.CourseStepIdPlanCheck, event.CourseStepIdPlan}]
	if pc.state != event.CourseStateRunning {
		w.span = f.seq
	}
	w.pass = f.checkStarted(at, turn)
	w.back = f.backs[way{event.CourseStepIdPlanCheck, event.CourseStepIdPlan}] > backs
	return w
}

// checkUndone puts the check back as it was before a call to a review session that did not end ok. A pass begun since
// stands: then only the call's own answer is no longer due.
func (f *Fold) checkUndone(w checkWas) {
	drop := func() {
		f.rv.sessions = slices.DeleteFunc(f.rv.sessions, func(c checkWait) bool {
			return c.id == w.session && c.pass == w.pass
		})
	}
	if f.steps[event.CourseStepIdPlanCheck].count != w.pass || w.joined {
		drop()
		return
	}
	if w.session != "" {
		// A pass another message of the round shares: delivered (or any other answer of the pass due), it stands. Still
		// on its way, that message takes the pass's opening over: not delivered either, the pass was never opened.
		pending := map[string]string{} // session → the tool of a joined message of the pass not yet ended
		for tool, s := range f.checkSends {
			if s.joined && s.pass == w.pass && (pending[s.session] == "" || tool < pending[s.session]) {
				pending[s.session] = tool
			}
		}
		if slices.ContainsFunc(f.rv.sessions, func(c checkWait) bool {
			return c.pass == w.pass && c.id != w.session && pending[c.id] == ""
		}) {
			drop()
			return
		}
		if len(pending) > 0 {
			drop()
			var heir string
			for _, tool := range pending {
				if heir == "" || tool < heir {
					heir = tool
				}
			}
			h := w
			h.session = f.checkSends[heir].session
			f.checkSends[heir] = h
			return
		}
	}
	if w.span != 0 {
		f.dropSpan(event.CourseStepIdPlanCheck, w.span)
	}
	if w.back {
		f.unback(way{event.CourseStepIdPlanCheck, event.CourseStepIdPlan})
	}
	*f.steps[event.CourseStepIdPlanCheck] = w.step
	f.checkOK, f.checkTurn, f.check, f.checkChild = w.ok, w.turn, w.check, w.child
	f.rv.sessions, f.rv.objections, f.rv.answers, f.rv.unread = w.sessions, w.objections, w.answers, w.unread
}

// versionProposed fixes what the latest check read: the plan just proposed (planVersion), when none was proposed
// since it began. In a spec session a revision after a finished check, none begun since, leaves that check stale: it
// read an older version. An orchestrator does not check twice: its check stays as it was.
func (f *Fold) versionProposed() {
	if !f.check.on {
		return
	}
	if !f.check.fixed {
		f.check.read, f.check.fixed = f.planVersion, true
		return
	}
	if s := f.steps[event.CourseStepIdPlanCheck]; f.spec && s.state == event.CourseStateDone && f.check.read < f.planVersion {
		s.state = event.CourseStateStale
	}
}

// readNow is the version the latest check read: fixed by the proposal after it, else the plan waiting for the
// owner, else the version the next proposal gets (1 after an approval: that proposal opens a new cycle).
func (f *Fold) readNow() int {
	switch {
	case f.check.fixed:
		return f.check.read
	case f.planWaiting:
		return f.planVersion
	case f.approved:
		return 1
	}
	return f.planVersion + 1
}

func html(path string) bool { return strings.HasSuffix(strings.ToLower(path), ".html") }

// mockAsset: a file a UI mock is made of, beside its pages.
func mockAsset(p string) bool {
	switch strings.ToLower(path.Ext(p)) {
	case ".html", ".htm", ".css", ".js", ".mjs", ".svg", ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".ico":
		return true
	}
	return false
}

// mockBuilding: a run's mock round is still being written.
func (f *Fold) mockBuilding() bool {
	return slices.ContainsFunc(f.runs, func(r *run) bool { return r.mock })
}

// nextMock begins a mock round at at, its span at m. One while the owner looks at the last one went back from that
// look. model is what writes it.
func (f *Fold) nextMock(m mark, at time.Time, model Model) (back bool) {
	if f.steps[event.CourseStepIdMockReview].state == event.CourseStateRunning {
		f.back(event.CourseStepIdMockReview, event.CourseStepIdMock)
		f.finish(event.CourseStepIdMockReview, at)
		back = true
	}
	f.mockRan = true
	f.beginAt(event.CourseStepIdMock, m, at).model = model
	return back
}

// mockBuilt ends the mock round being written: the owner looks at it now. Not while a run still writes one.
func (f *Fold) mockBuilt(at time.Time) {
	f.mockTurn = ""
	if f.steps[event.CourseStepIdMock].state != event.CourseStateRunning || f.mockBuilding() {
		return
	}
	f.finish(event.CourseStepIdMock, at)
	f.lookWas = *f.steps[event.CourseStepIdMockReview]
	f.begin(event.CourseStepIdMockReview, at)
}

// mockRunsOn takes the build of the last round back: a further run of the turn that built it writes a mock too, the
// same round before the owner has seen it (not in a spec session, runMock). The mock runs again in its own pass; the owner's look, just begun, begins
// when that run ends.
func (f *Fold) mockRunsOn() {
	r := f.steps[event.CourseStepIdMockReview]
	if i := f.lastSpan(event.CourseStepIdMockReview); i >= 0 && f.spans[i].End == nil {
		f.spans = slices.Delete(f.spans, i, i+1)
	}
	*r = f.lookWas
	f.steps[event.CourseStepIdMock].state = event.CourseStateRunning
	f.reopenSpan(event.CourseStepIdMock)
}

// overByUnits ends the mock and the owner's look at it once a unit counts: the course went on to build without a
// new plan. Units run, the look is over.
func (f *Fold) overByUnits() {
	if f.steps[event.CourseStepIdMock].state == event.CourseStateRunning {
		f.mockTurn = ""
		f.finish(event.CourseStepIdMock, f.now)
	}
	if f.steps[event.CourseStepIdMockReview].state == event.CourseStateRunning {
		f.finish(event.CourseStepIdMockReview, f.now)
	}
}

// mockWrote takes the orchestrator's own write of an HTML page before the approval: a mock round from it, unless one
// runs already.
func (f *Fold) mockWrote(at time.Time, turn string) {
	if f.steps[event.CourseStepIdMock].state == event.CourseStateRunning {
		if f.mockTurn != "" {
			f.mockTurn = turn
		}
		return
	}
	f.mockTurn = turn
	f.nextMock(mark{f.seq, at}, at, f.turnModel)
}

// childEvent reads a subagent's own event: its writes and their ends count for its run's figures; for the course
// only a write of a run not yet known as unit or mock counts (childWrite).
func (f *Fold) childEvent(e event.Event) {
	f.childFigures(e)
	f.childWrite(e)
	f.acceptanceHandback(e)
	f.childReview(e)
	f.runRound(e.ParentTool)
}

// childWrite reads a write of a run not yet known as unit or mock. An HTML page makes it a mock round; anything else a
// unit, and every other such run with it.
func (f *Fold) childWrite(e event.Event) {
	i := slices.IndexFunc(f.runs, func(r *run) bool { return r.tool == e.ParentTool })
	if f.spec || i < 0 || e.Kind != event.KindToolStarted {
		return // a spec session's runs are mock rounds from their start (mock-writer)
	}
	p, err := e.Payload()
	if err != nil {
		return
	}
	s, ok := p.(*event.ToolStarted)
	if !ok || (s.Kind != event.ToolKindEdit && s.Kind != event.ToolKindWrite) || s.Path == "" {
		return
	}
	r := f.runs[i]
	if !html(s.Path) {
		f.decide(e.TS)
		return
	}
	if r.mock {
		return
	}
	r.mock = true
	f.runMock(r)
}

// runMock takes a run as a mock round: part of the round being written, the round its turn built still unseen, or
// the next round.
func (f *Fold) runMock(r *run) {
	sameTurn := r.turn != "" && f.mockRunAt == r.turn
	f.mockRunAt = r.turn
	if f.steps[event.CourseStepIdMock].state == event.CourseStateRunning {
		return // another round is being written: this run is part of it
	}
	if sameTurn && !f.spec && f.steps[event.CourseStepIdMockReview].state == event.CourseStateRunning {
		// The round a run of this turn built, the owner has not seen it yet: this run is part of it too. A take-back
		// of this run (a unit after all) leaves it built (decide). A spec session's round is built only with its turn
		// or with a plan the owner saw it with: a run after that is the next round.
		f.mockRunsOn()
		return
	}
	f.mockSeq++
	was := &mockWas{seq: f.mockSeq, steps: map[event.CourseStepId]step{}, approved: f.approved,
		approvedAt: f.approvedAt, mockRan: f.mockRan, checkOK: f.checkOK, checkTurn: f.checkTurn,
		version: f.planVersion, check: f.check, spans: slices.Clone(f.spans)}
	for _, id := range mockSteps {
		was.steps[id] = *f.steps[id]
	}
	r.was = was
	m := r.start
	if f.approved && !f.spec {
		// The short plan approved before the mock belongs to the mock, not to the plan: the plan is still to come.
		// Its span, from its proposal on, is this round's. So are its checks: the real plan's first check is no
		// check again. A spec session's approval is of its real, checked plan: it and its check stand, the mock
		// round after it is a round of its own, and a plan proposed after it opens the next cycle.
		f.approved = false
		f.planVersion = max(f.planVersion-1, 0)
		pl := f.steps[event.CourseStepIdPlan]
		pl.state, pl.at, pl.rounds, pl.model = event.CourseStatePending, time.Time{}, max(pl.rounds-1, 0), Model{}
		if i := f.lastSpan(event.CourseStepIdPlan); i >= 0 {
			m = mark{f.spans[i].Seq, f.spans[i].At}
			f.spans = slices.Delete(f.spans, i, i+1)
		}
		if pc := f.steps[event.CourseStepIdPlanCheck]; !pc.at.After(f.approvedAt) && pc.state != event.CourseStateRunning {
			f.reset(event.CourseStepIdPlanCheck)
			pc.rounds, f.checkOK, f.checkTurn, f.check = 0, false, "", checkRead{}
			approvedAt := f.approvedAt
			f.spans = slices.DeleteFunc(f.spans, func(s event.CourseSpan) bool {
				return s.Step == event.CourseStepIdPlanCheck && !s.At.After(approvedAt)
			})
		}
	}
	was.back = f.nextMock(m, r.start.at, r.model)
}

// mockSteps are the steps a run's mock round changes (mockWas).
var mockSteps = []event.CourseStepId{event.CourseStepIdPlan, event.CourseStepIdPlanCheck, event.CourseStepIdMock,
	event.CourseStepIdMockReview}

// decide makes every run not yet known a unit, from its start: a mock round it began is taken back. From here every
// run of the cycle is a unit. A round a run that already ended began stays a mock round: it waited only for these
// runs, and it is built now (at).
func (f *Fold) decide(at time.Time) {
	runs := f.runs
	f.runs = nil
	f.unitSeen = true
	var was []*mockWas
	for _, r := range runs {
		if r.was != nil {
			was = append(was, r.was)
		}
	}
	slices.SortFunc(was, func(a, b *mockWas) int { return b.seq - a.seq })
	for _, w := range was {
		for id, s := range w.steps {
			*f.steps[id] = s
		}
		f.approved, f.approvedAt, f.mockRan = w.approved, w.approvedAt, w.mockRan
		f.checkOK, f.checkTurn = w.checkOK, w.checkTurn
		f.planVersion, f.check = w.version, w.check
		if w.back {
			f.unback(way{event.CourseStepIdMockReview, event.CourseStepIdMock})
		}
	}
	if len(was) > 0 {
		// The spans of the steps put back are as they were before the first round taken back; the rest stay.
		first := was[len(was)-1].spans
		spans := slices.DeleteFunc(slices.Clone(f.spans), func(s event.CourseSpan) bool {
			return slices.Contains(mockSteps, s.Step)
		})
		for _, s := range first {
			if slices.Contains(mockSteps, s.Step) {
				spans = append(spans, s)
			}
		}
		slices.SortStableFunc(spans, func(a, b event.CourseSpan) int { return a.Seq - b.Seq })
		f.spans = spans[max(len(spans)-maxSpans, 0):]
	}
	if len(runs) > 0 && f.mockTurn == "" && f.steps[event.CourseStepIdMock].state == event.CourseStateRunning {
		f.mockBuilt(at)
	}
	for _, r := range runs {
		f.unitsOpen[r.tool] = true
		f.unitBegan(r.tool, f.unitStarted(r.start, r.model).step)
	}
}

// runEnded ends a run not yet known as unit or mock: a mock round is built, the owner looks at it; one that wrote
// nothing was a unit. A spec session's round waits for its turn's end (mockTurn); one whose turn ended first is
// built now.
func (f *Fold) runEnded(at time.Time, tool string) {
	i := slices.IndexFunc(f.runs, func(r *run) bool { return r.tool == tool })
	if !f.runs[i].mock {
		f.decide(at)
		delete(f.unitsOpen, tool)
		f.unitEnded(at)
		return
	}
	f.runs = slices.Delete(f.runs, i, i+1)
	f.gitMoved = true // the mock's commits are its own, in no event of this log
	if f.spec && f.mockTurn != "" {
		return
	}
	f.mockBuilt(at)
}

// unitsGone ends every implementer and reviewer call still open: their agent process died, no tool.finished comes. One
// left open would keep the round from ever being over (roundOver), and the next one would merge on this one's review.
// Sessions the turn started run on (children), and so may one whose create_session call was still open (create.lost).
func (f *Fold) unitsGone(at time.Time) {
	for i := range f.creates {
		f.creates[i].lost = true
	}
	for _, r := range slices.Clone(f.runs) {
		if slices.Contains(f.runs, r) { // one that was a unit made the others units too (decide)
			f.runEnded(at, r.tool)
		}
	}
	if len(f.unitsOpen) > 0 {
		clear(f.unitsOpen)
		f.reviewWork(f.seq)
		f.unitEnded(at)
	}
	if f.checkTool != "" {
		f.checkTool, f.checkOK = "", false
		f.finish(event.CourseStepIdPlanCheck, at)
	}
	f.reviewsGone(at, func(openReview) bool { return true })
}

// built: units ran in this cycle (or a fix did), so a code review now reviews them.
func (f *Fold) built() bool {
	u := f.steps[event.CourseStepIdUnits]
	return u.state != event.CourseStatePending
}

// unitStarted counts an implementer run: a unit before the cycle's review, a fix after it. It returns the way back
// from the gate it counted, if any, and the pass it opened: taken back when the run never came about (unstarted).
// Runs not yet known as unit or mock are units from here, counted first. A mock round and the owner's look at it end
// here: the course builds. A unit that starts once the merge is done begins a new cycle (nextRound). model is what it
// runs on, stamped on its step; zero: not known yet (a session's comes with its child.started).
func (f *Fold) unitStarted(m mark, model Model) begun {
	f.nextRound(m)
	f.decide(m.at)
	f.overByUnits()
	f.pushElsewhere()
	at := m.at
	review := f.steps[event.CourseStepIdCodeReview]
	id := event.CourseStepIdUnits
	var debt *reviewDebt
	switch {
	case (review.state == event.CourseStateDone || f.debt.owed()) && f.built():
		id = event.CourseStepIdFixes // also while the further review runs
	case (review.state == event.CourseStateDone || review.state == event.CourseStateStale) && !review.at.After(at):
		// The review ran before any unit: it reviewed none of them, and what it owed goes with it. One that ended after
		// the unit's start (a run counted once its writes told) saw it run.
		f.reset(event.CourseStepIdCodeReview)
		was := f.debt
		debt, f.debt = &was, reviewDebt{ids: was.ids}
	}
	if id == event.CourseStepIdFixes {
		f.fixed = true
	}
	b := begun{step: id, staled: f.acceptanceStale(), work: f.reviewWork(f.seq), debt: debt}
	s := f.steps[id]
	if s.state != event.CourseStateRunning {
		b.pass, b.seq = id, m.seq
		s.model = Model{} // the last pass's: this one's is model
	}
	if model != (Model{}) {
		s.model = model
	}
	f.beginAt(id, m, at).count++
	if !f.pushFailed {
		return b
	}
	f.pushFailed = false
	f.back(event.CourseStepIdGate, id) // the push failed, a unit mends it
	b.mended = &way{event.CourseStepIdGate, id}
	return b
}

// implementer is the model an implementer subagent call runs on: its definition's, else the turn's.
func (f *Fold) implementer() Model {
	if f.Implementer.Model == "" {
		return f.turnModel
	}
	return f.Implementer
}

// unitRuns: an implementer runs, or a session for one is being started.
func (f *Fold) unitRuns() bool {
	return len(f.unitsOpen) > 0 || len(f.children) > 0 ||
		slices.ContainsFunc(f.creates, func(c create) bool { return c.unit })
}

// fixRuns: another fix still runs, so there is one to review though this one never started.
func (f *Fold) fixRuns() bool {
	return f.unitRuns() && f.steps[event.CourseStepIdFixes].state == event.CourseStateRunning
}

// unstarted takes back what a unit's start counted from the gate: no session ran for it, the push is still failed.
// Not while another unit runs: that one mends the push, the way stays.
func (f *Fold) unstarted(w *way) {
	if w != nil && !f.unitRuns() {
		f.unback(*w)
		f.pushFailed = true
	}
}

// waitLine is the head of one session in a wait_for_sessions answer, as mcp's infoLine writes it:
// <session> "<title>" status=<status>[ ended] mode=…; the session's last text follows on lines indented by two spaces.
var waitLine = regexp.MustCompile(`^(\S+) "(?:[^"\\]|\\.)*" status=([a-z_]+)( ended)? `)

// WaitedEnded is the sessions a wait_for_sessions answer tells are at rest: done, failed, idle or ended. One that waits
// for the owner is not: its unit goes on once answered. mcp's tests hold infoLine to it.
func WaitedEnded(output string) []string {
	var out []string
	for _, l := range strings.Split(output, "\n") {
		m := waitLine.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		switch event.SessionStatus(m[2]) {
		case event.SessionStatusDone, event.SessionStatusFailed, event.SessionStatusIdle:
			out = append(out, m[1])
		default:
			if m[3] != "" {
				out = append(out, m[1])
			}
		}
	}
	return out
}

// childReported ends the unit of a started session that reported done or failed.
func (f *Fold) childReported(at time.Time, r event.ChildReport) {
	if !f.children[r.Session] {
		return
	}
	delete(f.children, r.Session)
	f.reviewWork(f.seq)
	f.sessionEnded(r.Session, r.Outcome == event.ReportOutcomeFailed, at)
	f.unitEnded(at)
}

// unitEnded marks units or fixes done once none runs.
func (f *Fold) unitEnded(at time.Time) {
	if f.unitRuns() {
		return
	}
	f.gitMoved = true // the unit's commits and pushes are its own, in no event of this log
	for _, id := range []event.CourseStepId{event.CourseStepIdFixes, event.CourseStepIdUnits} {
		if s := f.steps[id]; s.state == event.CourseStateRunning {
			s.state, s.at = event.CourseStateDone, at
		}
	}
}

func (f *Fold) toolFinished(at time.Time, p *event.ToolFinished) {
	if f.tryCalls[p.ToolID] {
		delete(f.tryCalls, p.ToolID)
		f.tried = true // ok or not: the attempt is over
	}
	defer f.ended(p.ToolID)
	defer f.trackEnded(at, p) // after the course decided what the run was
	f.mockWriteEnded(p)
	if !f.spec {
		f.pullCreated(p)
	}
	switch {
	case slices.ContainsFunc(f.runs, func(r *run) bool { return r.tool == p.ToolID }):
		f.runEnded(at, p.ToolID)
	case f.unitsOpen[p.ToolID]:
		delete(f.unitsOpen, p.ToolID)
		f.reviewWork(f.seq) // what it did since its start, a review beside it may have missed
		f.unitEnded(at)
	case p.ToolID == f.checkTool:
		f.checkTool, f.checkOK = "", p.Status == event.ToolStatusOk
		f.finish(event.CourseStepIdPlanCheck, at)
		if f.checkOK {
			f.checkAnswered(p.Output, f.checkPass, "")
		}
	case p.ToolID == f.acc.tool:
		f.acceptanceEnded(at, p)
	case f.reviewers[p.ToolID]:
		delete(f.reviewers, p.ToolID)
		f.reviewsGone(at, func(r openReview) bool { return r.in == p.ToolID }) // stopped within the skill
	case f.reviewOpen(p.ToolID):
		f.reviewEnded(at, p)
	case f.checkSends[p.ToolID].session != "":
		w := f.checkSends[p.ToolID]
		delete(f.checkSends, p.ToolID)
		if p.Status != event.ToolStatusOk {
			f.checkUndone(w) // not delivered (the session archived, gone): no pass, no answer due
		}
	case f.sends[p.ToolID].session != "":
		s := f.sends[p.ToolID]
		delete(f.sends, p.ToolID)
		if p.Status != event.ToolStatusOk {
			// Not delivered: the session does not run for it, and no unit or fix was handed out.
			delete(f.children, s.session)
			for id, was := range s.was {
				if was.state == event.CourseStateRunning && f.steps[id].state != event.CourseStateRunning {
					f.reopenSpan(id) // a look its start ended runs on
				}
				*f.steps[id] = was
			}
			f.mockTurn = s.mockTurn
			if s.begun.pass != "" {
				f.dropSpan(s.begun.pass, s.begun.seq)
			}
			f.fixed = s.fixed || f.fixRuns()
			f.unstarted(s.begun.mended)
			f.acceptanceHolds(s.begun)
			f.reviewHolds(s.begun)
			f.unitEnded(at)
		}
	case f.ends[p.ToolID] != "":
		id := f.ends[p.ToolID]
		delete(f.ends, p.ToolID)
		if p.Status == event.ToolStatusOk {
			f.checkEnded(id)
			if f.children[id] {
				// An implementer hung or no longer wanted: no report of it comes, its unit would run for good.
				delete(f.children, id)
				f.reviewWork(f.seq)
				f.sessionEnded(id, false, at)
				f.unitEnded(at)
			}
		}
	case f.waits[p.ToolID]:
		delete(f.waits, p.ToolID)
		if p.Status == event.ToolStatusOk {
			f.checkWaited(p.Output, at) // a plan review session's answer is only here
		}
		if p.Status != event.ToolStatusOk || p.OutputTruncated {
			break
		}
		// A wait's answer tells the sessions' state, and their reports are withdrawn for it: no child.reported comes.
		ended := false
		failed := waitFailed(p.Output)
		for _, id := range WaitedEnded(p.Output) {
			if f.children[id] {
				delete(f.children, id)
				f.sessionEnded(id, slices.Contains(failed, id), at)
				ended = true
			}
		}
		if ended {
			f.reviewWork(f.seq)
			f.unitEnded(at)
		}
	case f.deploying(p.ToolID):
		c := f.deploys[p.ToolID]
		delete(f.deploys, p.ToolID)
		// Only runs of this session the server's agent reported done stamp, the last of every target it deployed: a
		// failed one, or one still running, holds the step. Its pass begins with the call.
		f.deployFinished(c, p.Status, p.Output, f.startOf(p.ToolID, at), at)
	case f.roundStarted(p.ToolID):
		// A plan reviewer's call whose round began: whole now. One that failed ended the sessions made before the
		// failure: no pass, no answer due.
		i := slices.IndexFunc(f.creates, func(c create) bool { return c.tool == p.ToolID })
		c := f.creates[i]
		f.creates = slices.Delete(f.creates, i, i+1)
		if p.Status != event.ToolStatusOk && !c.none {
			for _, id := range c.got {
				f.checkEnded(id)
			}
			f.checkUndone(c.check)
		}
	case p.Status != event.ToolStatusOk && f.createWaiting(p.ToolID):
		// A create_session call that failed before its child.started: no session ran. One that ended ok waits on: its
		// child.started may come after the call's end.
		i := slices.IndexFunc(f.creates, func(c create) bool { return c.tool == p.ToolID })
		c := f.creates[i]
		f.creates = slices.Delete(f.creates, i, i+1)
		if c.unit {
			f.fixed = c.fixed || f.fixRuns()
			f.unstarted(c.begun.mended)
			f.acceptanceHolds(c.begun)
			f.reviewHolds(c.begun)
			// The pass its start opened, unless another unit runs in it.
			if c.begun.pass != "" && !f.unitRuns() {
				f.dropSpan(c.begun.pass, c.begun.seq)
				f.steps[c.begun.pass].model = c.model
			}
		} else if !c.none {
			f.checkUndone(c.check) // refused (a reviewer still open: too_many_sessions): no pass
		}
		f.unitEnded(at)
	default:
		if end := f.shellReturned(at, p); end != nil {
			if end != p {
				f.landUnread(p.ToolID) // in the background, and its task ended before the launch returned
			}
			f.shellEnded(at, end, nil)
		}
	}
}

// landNote is what the log told of the flowd land a shell call runs, beside the call's own end.
type landNote struct {
	failed, merged bool // its word at its end, the last one's when the call ran several
	confirms       bool // it tells its merge; false in a log from before it did
}

// landUnread takes a call that ran in the background: nothing read what its command said, and its status may be a
// pipe's. A landing that confirms its merge and did not merged nothing.
func (f *Fold) landUnread(tool string) {
	if n := f.landNotes[tool]; n.confirms && !n.merged {
		n.failed = true
		f.landNotes[tool] = n
	}
}

// shellEnded takes the end of a shell call's command: the gate a push ran, the merge or release it made. launch is the
// call when it ran on in the background: what git said then counts, not what it says at the end (nil: it did not).
func (f *Fold) shellEnded(at time.Time, p *event.ToolFinished, launch *shell) {
	git := f.git
	if launch != nil {
		git = launch.git
	}
	cmd, ok := f.bash[p.ToolID]
	delete(f.bash, p.ToolID)
	if f.spec {
		return // nothing a spec session's shell runs is a step of its course
	}
	if ok && p.Cwd != "" {
		f.pushMoved(p.ToolID, cmd, p.Cwd)
	}
	delete(f.pushMarks, p.ToolID)
	if repo, other := f.pushRepos[p.ToolID]; other {
		delete(f.pushRepos, p.ToolID)
		if o := f.otherOf(repo); o != nil {
			f.pushFinished(o, p.ToolID, p.Status == event.ToolStatusOk, at)
		}
	}
	refused := ok && cmd == f.refusedCmd
	if refused {
		f.refusedCmd = ""
	}
	if ok && (!refused || p.Status == event.ToolStatusOk) {
		f.reviewShell(cmd, f.startOf(p.ToolID, at).seq, p.Status)
	}
	if start, pushing := f.pushing[p.ToolID]; pushing {
		delete(f.pushing, p.ToolID)
		// A push the guard refused or the owner stopped ran no gate to its end: only an error is a failed one.
		f.pushFailed = p.Status == event.ToolStatusError && !refused
		if p.Status == event.ToolStatusOk {
			f.pushStart, f.pushEnd, f.pushRead, f.pushedOk = start, at, true, true
		} else {
			f.pushedOk = false // a push call that did not end ok: its pass is not the HEAD's
		}
		f.pushEnded(cmd, p)
		if len(f.pushing) == 0 {
			f.closeSpan(event.CourseStepIdGate, at)
		}
	}
	// A git command may have moved HEAD (commit, rebase, reset) or the remote-tracking ref; a push or merge through
	// a wrapper (make push, a script) too.
	if ok && MovesGit(cmd) {
		f.gitMoved = true
	}
	if launch != nil {
		f.landUnread(p.ToolID)
	}
	// The output may hold the marker of an earlier try than the one that merged.
	land := f.landNotes[p.ToolID]
	notMerged := land.failed || !land.merged && strings.Contains(p.Output, LandNotMerged)
	delete(f.landNotes, p.ToolID)
	if !ok || p.Status != event.ToolStatusOk {
		return
	}
	if changesWork(cmd) {
		f.acceptanceStale()
	}
	if pushesAny(cmd) {
		f.pushFailed = false // a push through a wrapper (make push, a script) passed
	}
	m, found := f.mergingIn(git, cmd, cmp.Or(p.Cwd, f.shellCwd()), p.Output, false)
	if m.Land && notMerged {
		found, m = false, Merge{} // ok is a pipe's
	}
	// --auto only turns auto-merge on: the merge has not happened.
	merges := (m.PRMerge && !m.Auto) || m.DefaultPush
	// The HEAD a merge took is the one the command found, unless it committed that itself.
	took := git
	if changesWork(cmd) {
		took = f.git
	}
	var own *step // the merge step this call stamped
	// A push says where it went (git's "To <remote>"), wherever its directory: one to a repository not the
	// session's (cd $TMP/other && git push origin HEAD:master) merges nothing here, nor undoes a release.
	pushedTo, named := "", false
	// A repository it does not know yet in a directory of the session is a clone not found yet (course.repo comes
	// after the call): that push counts where its directory says.
	if found && m.DefaultPush && !m.PRMerge && f.mainRepo() != "" {
		if r, ok := PushedTo(p.Output); ok {
			t, _ := TargetOf(cmp.Or(p.Cwd, f.shellCwd()), cmd, f.mergeSeg(m))
			switch c := f.canonical(r); {
			case c != "":
				pushedTo, named = c, true
			case !f.inSession(t.Dir):
				found = false
			}
		}
	}
	// A merge or release counts for the repository it runs in (repos.go): another one than the first keeps its own.
	if found && (m.PRMerge || m.DefaultPush) {
		repo := f.repoOf(cmd, p.Cwd, f.mergeSeg(m), m.PR)
		if named {
			repo = pushedTo
		}
		if o := f.join(repo); o != nil {
			f.mergedIn(o, m, cmd, took, f.startOf(p.ToolID, at), at)
			f.resetBefore(at, event.CourseStepIdDeploy)
			f.forgetDeploys()
			found = false
			if merges {
				own = &o.merge
			}
		}
	}
	// A merge or release is a pass of its own, from its command's start to its end.
	if found && merges {
		s := f.finishFrom(event.CourseStepIdMerge, f.startOf(p.ToolID, at), at)
		s.pr, s.commit = m.PR, "" // from git (SawGit)
		if launch != nil && !changesWork(cmd) && !m.Land {
			s.commit = headOf(f.gitOf(took, ""), "") // the next read may find a later one
		}
		f.keepGate(m, cmd, took, period{f.startOf(p.ToolID, at).at, at})
		f.pullMerged(m, at)
		f.mergedHeadOf("", took)
		if m.Land {
			f.landed[f.mainRepo()] = &landing{at: at}
		}
		own = s
	}
	// A new merge, now or by auto-merge later, is not in the release made before it, nor in its deploy.
	if found && (m.PRMerge || m.DefaultPush) {
		if r := f.steps[event.CourseStepIdRelease]; r.state == event.CourseStateDone && r.at.Before(at) {
			f.unreleased = true
		}
		// A run dispatched before it, still to end or failed, does not hold it either.
		if r := f.steps[event.CourseStepIdRelease]; dispatchState(r.state) && r.at.Before(at) {
			f.reset(event.CourseStepIdRelease)
		}
		f.resetBefore(at, event.CourseStepIdRelease, event.CourseStepIdDeploy)
		f.unrelease()
		f.forgetDeploys()
	}
	if id := Rerun(cmd); id != "" {
		f.rerun(id, f.startOf(p.ToolID, at), at)
	}
	if Releasing(cmd) {
		f.releaseEnded(p, cmd, own, at)
	}
}

// releaseEnded takes the end of a release command that ended ok: its repository's release, done or, of a workflow it
// only dispatched, waiting for its run. own is the merge step the same call stamped (nil: none). A merge another call
// made while the command ran came after the release was cut, unless a tag that holds it closed the release meanwhile.
func (f *Fold) releaseEnded(p *event.ToolFinished, cmd string, own *step, at time.Time) {
	start := f.startOf(p.ToolID, at)
	o := f.join(f.repoOf(cmd, p.Cwd, releaseSeg, 0))
	merge, s := f.steps[event.CourseStepIdMerge], f.steps[event.CourseStepIdRelease]
	if o != nil {
		merge, s = &o.merge, &o.release
	}
	// A workflow the command only dispatched releases later, or not: its run decides (RunEnded), or the tag.
	// Without the run's address nobody could tell how it ended: the command counts, as before.
	run := ""
	if Dispatching(cmd) {
		run = dispatchedRun(p.Output)
	}
	tag, since := f.takeTag(o, start.at), at
	if merge.state == event.CourseStateDone && merge.at.After(start.at) {
		if merge != own && tag == "" {
			f.releaseOutdated(o, run != "", start, at)
			return
		}
		start.at = merge.at // never released before the merge it holds
	}
	if tag != "" {
		since = s.at // done since the tag: a deploy begun after it is this release's
	} else {
		f.releaseDone(at) // a new release is not deployed yet
	}
	if run != "" {
		if onlyRun(cmd, p.Output) {
			f.ownRuns[run] = true
		}
		f.dispatched(o, run, tag, start, at)
		return
	}
	if o != nil {
		f.releasedIn(o, &event.CourseRelease{At: start.at, Run: runURL.FindString(p.Output),
			Version: cmp.Or(tag, releaseTag(cmd))}, start, at)
		s.at = since
		return
	}
	f.unreleased = false
	s.state, s.at, s.rounds = event.CourseStateDone, since, max(s.rounds, 1)
	f.addRepoSpan(event.CourseStepIdRelease, "", start, at)
	f.released(cmd, p.Output, start.at)
	if tag != "" {
		f.sh.release = ofRun(f.sh.release, tag)
	}
}

// stampedIn runs a call's end in turn and keeps the turn a ship course's merge, release or deploy came in.
func (f *Fold) stampedIn(turn string, end func()) {
	merged, shipped := f.anyMerged(), f.shipped()
	f.deployLate = false
	end()
	if !merged && f.anyMerged() {
		f.mergeTurn = turn
	}
	// A turn that only found an earlier run healthy shipped nothing: its commits open the next cycle.
	if f.shipped() != shipped && !f.deployLate {
		f.shipTurn = turn
	}
}

// head is the session's HEAD as the log knows it: the first repo's (worktree order) last commits.added. Steps
// prefers git's own.
func (f *Fold) head() string {
	for _, r := range f.repos {
		if h := f.heads[r]; h != "" {
			return h
		}
	}
	return ""
}

// roundStarted: tool is a plan reviewer's create_session call a child.started came for.
func (f *Fold) roundStarted(tool string) bool {
	return slices.ContainsFunc(f.creates, func(c create) bool { return c.tool == tool && len(c.got) > 0 })
}

// nextCreate is the create a child.started belongs to: the oldest waiting, one lost with its agent process only when no
// other waits; -1: none.
func (f *Fold) nextCreate() int {
	if i := slices.IndexFunc(f.creates, func(c create) bool { return !c.lost }); i >= 0 {
		return i
	}
	return min(len(f.creates), 1) - 1
}

func (f *Fold) createWaiting(tool string) bool {
	return slices.ContainsFunc(f.creates, func(c create) bool { return c.tool == tool })
}

func isReviewSkill(name string) bool {
	return name == skillReview || strings.HasSuffix(name, ":"+skillReview)
}

func firstWord(s string) string {
	if w := strings.Fields(s); len(w) > 0 {
		return w[0]
	}
	return ""
}

// finding is the start of one finding in the code-review skill's JSON result: each object carries a summary.
var finding = regexp.MustCompile(`"summary"\s*:`)

// findings counts the findings in a code-review skill's output ("Result:" and a JSON array of objects).
func findings(out string) int {
	return len(finding.FindAllStringIndex(out, -1))
}

// Steps is the course to show, given what git says now (nil: not read, the gate stays as the log left it). A step the
// course never reached in a way the owner would look for stays out: the mock and its review unless a mock round ran,
// the fixes unless any ran, the deploy as deployShown says (pending again after a reset).
func (f *Fold) Steps(git []Git) []event.CourseStep {
	out := f.mainSteps(git)
	if f.spec || len(f.others) == 0 {
		return out
	}
	return f.withOthers(out, git)
}

// mainSteps is Steps with the first repository's gate, merge and release; its gate over every git entry but those of
// the other repositories in the cycle.
func (f *Fold) mainSteps(all []Git) []event.CourseStep {
	git := f.gitOf(all, "")
	head := headOf(git, f.head())
	out := make([]event.CourseStep, 0, len(event.CourseStepIdValues))
	for _, id := range event.CourseStepIdValues {
		s := *f.steps[id]
		// The owner's override of the merged HEAD stays told (below).
		if id == event.CourseStepIdCodeReview &&
			(!f.overrides[head] || f.steps[event.CourseStepIdMerge].state != event.CourseStateDone) {
			s = f.reviewStep(all)
		}
		if (id == event.CourseStepIdMock || id == event.CourseStepIdMockReview || id == event.CourseStepIdFixes) &&
			s.rounds == 0 {
			continue
		}
		if f.spec && !slices.Contains(specSteps, id) || f.ship && !slices.Contains(shipSteps, id) {
			continue
		}
		// The spec step is a course from a spec's alone, and stands for the spec session's steps.
		if id == event.CourseStepIdSpec && !f.fromSpec || f.fromSpec && slices.Contains(specSteps, id) {
			continue
		}
		if id == event.CourseStepIdDeploy && !f.deployShown() ||
			id == event.CourseStepIdAcceptance && !f.acceptanceShown() {
			continue
		}
		cs := event.CourseStep{ID: id, State: s.state, Round: max(s.rounds, 1), Commit: s.commit, Count: s.count,
			Cut: s.cut, Level: s.level, Pr: s.pr, Provider: s.model.Provider, Model: s.model.Model}
		if !s.at.IsZero() {
			at := s.at
			cs.At = &at
		}
		switch id {
		case event.CourseStepIdSpec:
			if f.specRef != nil {
				ref := *f.specRef
				cs.Spec = &ref
			}
		case event.CourseStepIdPlan:
			cs.Version = f.planVersion
		case event.CourseStepIdPlanCheck:
			if f.check.on {
				cs.Read = f.readNow()
			}
		case event.CourseStepIdGate:
			cs = gateStep(cs, git)
			gated := len(ahead(git)) > 0 && cs.State != event.CourseStateOff // a pre-push hook, something to push
			switch {
			case gated && (len(f.pushing) > 0 || f.pushRead):
				// A push runs the pre-push gate, or ended and git is not read since: what git says now is from before.
				started := f.pushStart
				if len(f.pushing) > 0 {
					started = slices.MinFunc(slices.Collect(maps.Values(f.pushing)), time.Time.Compare)
				}
				cs.State, cs.Commit, cs.At = event.CourseStateRunning, "", &started
			case f.steps[event.CourseStepIdMerge].state == event.CourseStateDone && f.gateKept.holds(git):
				// The merge is done: the gate keeps what it was at it while git can no longer tell.
				cs = f.gateKept.shown(cs)
			case cs.State == event.CourseStateDone && f.headsKept(git):
				// HEAD is still what the old cycle pushed: this cycle has nothing through the gate yet.
				cs.State, cs.Commit, cs.At = event.CourseStatePending, "", nil
			case cs.State == event.CourseStateDone && cs.Commit == f.gateHead && !f.gateAt.IsZero():
				gateAt := f.gateAt
				cs.At = &gateAt
			}
			cs = f.ranGate(cs, f.mainRepo(), git, f.steps[event.CourseStepIdMerge].state == event.CourseStateDone, f.head())
		case event.CourseStepIdMerge:
			if s.state == event.CourseStateRefused && f.overrides[head] {
				cs.State = event.CourseStateOverridden // the owner's pass, the agent's next try still to come
			}
		case event.CourseStepIdAcceptance:
			if f.acceptanceSkipped(all) {
				cs.State = event.CourseStateMissing
			}
		case event.CourseStepIdCodeReview:
			if s.state != event.CourseStateDone && s.state != event.CourseStateRunning && f.work(all) {
				merge := f.steps[event.CourseStepIdMerge]
				switch {
				case f.overrides[head] && merge.state == event.CourseStateDone:
					cs.State = event.CourseStateOverridden
				case s.state == event.CourseStateStale: // refused or not: one ran, its fixes are what is unreviewed
				case merge.state == event.CourseStateRefused || f.otherRefused():
					cs.State = event.CourseStateMissing
				}
			}
		}
		out = append(out, cs)
	}
	if mi, ri := slices.IndexFunc(out, func(s event.CourseStep) bool { return s.ID == event.CourseStepIdMerge }),
		slices.IndexFunc(out, func(s event.CourseStep) bool { return s.ID == event.CourseStepIdRelease }); mi >= 0 && ri >= 0 {
		f.ciRelease(f.mainRepo(), &out[mi], &out[ri])
	}
	return f.settled(out)
}

// settled reads a refusal against what it found missing: a gate it missed and that is still not passed shows as
// missing (the card lists it), and once every missed stamp is there the merge waits for the agent's next try, no
// longer for the owner. A step the refusal did not miss is no part of it, whatever its state.
func (f *Fold) settled(out []event.CourseStep) []event.CourseStep {
	i := slices.IndexFunc(out, func(s event.CourseStep) bool { return s.ID == event.CourseStepIdMerge })
	if i < 0 || out[i].State != event.CourseStateRefused {
		return out
	}
	open := false
	for j := range out {
		s := &out[j]
		if !slices.Contains(f.refusedFor, s.ID) || satisfied(s.State) {
			continue
		}
		open = true
		if s.ID == event.CourseStepIdGate && s.State == event.CourseStatePending {
			s.State = event.CourseStateMissing
		}
	}
	if !open {
		out[i].State = event.CourseStatePending
	}
	return out
}

// gateStep reads the gate from git, over the worktrees with commits of their own (none: as the log left it): missing
// when one of them has a gate (ship.yaml in HEAD) but no pre-push hook, or was pushed at HEAD with no passing gate run
// on record for it (the hook came after the push), whatever the others' hooks did; off without a hook in any of them,
// done when every one's remote-tracking ref is HEAD, stale when one was pushed at another commit, pending before its
// first push.
func gateStep(cs event.CourseStep, git []Git) event.CourseStep {
	git = ahead(git)
	if len(git) == 0 {
		return cs
	}
	hook, ungated, stale, pending := false, false, "", false
	for _, g := range git {
		hook = hook || g.Hook
		ungated = ungated || g.Gated && (!g.Hook || g.Pushed == g.Head && !g.Ran)
		switch {
		case g.Pushed == "":
			pending = true
		case g.Pushed != g.Head:
			stale = g.Pushed
		}
	}
	cs.Round = 1
	switch {
	case ungated:
		cs.State, cs.Commit = event.CourseStateMissing, ""
	case !hook:
		cs.State, cs.Commit = event.CourseStateOff, ""
	case stale != "":
		cs.State, cs.Commit = event.CourseStateStale, stale
	case pending:
		cs.State, cs.Commit = event.CourseStatePending, ""
	default:
		cs.State, cs.Commit = event.CourseStateDone, git[0].Head
	}
	return cs
}

// keptGate is the gate as a cycle's merge found it: done with the commit it passed on and its time, off, or missing
// (a gate in HEAD that no hook ran, the merge let through by the owner's override; no time of its own). It is
// kept while git can no longer tell it (the merged branch's remote-tracking ref deleted, the SHA a rebase rewrote):
// the strip shows it until git speaks again; the next cycle's gate reads git as before.
type keptGate struct {
	state  event.CourseState
	commit string    // the HEAD it passed on: the log's last head or the first git read fills it in
	at     time.Time // zero: no time the log could place
	// guessed is the push call the gate ran in when no git read named its commit (a replay): the log's last head may be
	// older than the commit pushed, as a turn's commits are logged at its end. The run's record names it (ran).
	guessed period
	// after: only a git read begun then or later names the commit (a landing rebases while it runs).
	after time.Time
	named bool // a run's record named the commit
}

// period is a tool call's, from its start to its end.
type period struct{ from, to time.Time }

// ran takes the commit of a gate run that passed inside the push call a guessed gate was kept from. The record is
// logged at its turn's end, so after the merge and the turn's commits: of several runs (a check by hand beside the
// push) the one on head, the repository's as the log knows it now, stays.
func (k *keptGate) ran(r *event.CheckRan, head string) {
	if k == nil || k.guessed.to.IsZero() || r.Head == "" || r.Result != event.CheckResultPass ||
		r.Started.Before(k.guessed.from) || r.Ended.After(k.guessed.to) || k.named && k.commit == head {
		return
	}
	k.commit, k.named = r.Head, true
}

// holds: nothing git says now contradicts the kept gate: no worktree with a pushed ref again, none at a HEAD other
// than the kept commit, and no gate of its own to say (worktrees ahead without a hook: git's `off` or `missing`
// decides then). An empty read holds as well; git that says anything else decides the gate as before.
func (k *keptGate) holds(git []Git) bool {
	if k == nil {
		return false
	}
	if g := gateStep(event.CourseStep{}, git); g.State == event.CourseStateOff || g.State == event.CourseStateMissing {
		return false
	}
	return !slices.ContainsFunc(ahead(git), func(g Git) bool {
		return g.Pushed != "" || k.commit != "" && g.Head != k.commit
	})
}

// shown is the gate step as the kept gate shows it: its state and commit (none for missing: nothing passed on it),
// its time when it has one.
func (k *keptGate) shown(cs event.CourseStep) event.CourseStep {
	cs.State, cs.Commit, cs.At = k.state, k.commit, nil
	if k.state == event.CourseStateMissing {
		cs.Commit = ""
	}
	if !k.at.IsZero() {
		at := k.at
		cs.At = &at
	}
	return cs
}

// keptGateOf is the gate as a merge in one repository found it (repo "" the first). What git said to the merge's
// command (all: every worktree) decides (none read: a replay keeps done on the head the log knows, at pushed); a
// default push that ran the gate in its own call is done at that push's end, missing when a worktree had a gate but no
// hook to run it. pushed is the repository's last push call that ended ok with nothing committed since (zero: none),
// call the merge's own. A gate in any other state keeps nothing.
func (f *Fold) keptGateOf(repo string, mg Merge, cmd string, all []Git, pushed, call period) *keptGate {
	head := f.heads[repo]
	if repo == "" {
		head = f.head()
	}
	git := f.gitOf(all, repo)
	if mg.Land || mg.DefaultPush && pushes(cmd) && !mg.NoVerify {
		// The push that is the merge ran the gate in its own call: done at that push's end. One that skipped it
		// (--no-verify, a dry run) keeps no pass of its own: what git said decides, as for a gh pr merge.
		switch g := gateStep(event.CourseStep{}, git); g.State {
		case event.CourseStateOff:
			return &keptGate{state: event.CourseStateOff, at: call.to}
		case event.CourseStateMissing:
			return &keptGate{state: event.CourseStateMissing}
		}
		k := &keptGate{state: event.CourseStateDone, commit: headOf(git, head), at: call.to}
		if mg.Land {
			k.commit, k.after = "", call.to // it may have rebased: the next read tells the HEAD it merged (bindKept)
		}
		if all == nil || mg.Land {
			k.guessed = call
		}
		return k
	}
	if all == nil {
		if pushed.to.IsZero() {
			return nil
		}
		return &keptGate{state: event.CourseStateDone, commit: head, at: pushed.to, guessed: pushed}
	}
	g := gateStep(event.CourseStep{}, git)
	switch g.State {
	case event.CourseStateDone, event.CourseStateOff:
	case event.CourseStateMissing:
		return &keptGate{state: event.CourseStateMissing}
	default:
		return nil
	}
	// The time is the gate's own pass on the kept commit (SawGit), zero included: a HEAD pushed outside this
	// session's calls has none, and another repository's push's end cannot be told live as the one that passed it.
	when := time.Time{}
	if repo == "" && g.Commit == f.gateHead {
		when = f.gateAt
	}
	return &keptGate{state: g.State, commit: g.Commit, at: when}
}

// keepGate records the gate as this cycle's merge of the first repository found it, git what git said to its command.
func (f *Fold) keepGate(mg Merge, cmd string, git []Git, call period) {
	pushed := period{}
	if f.pushedOk {
		pushed = period{f.pushStart, f.pushEnd}
	}
	f.gateKept = f.keptGateOf("", mg, cmd, git, pushed, call)
}

// bindKept gives a kept gate that still has no commit one: the HEAD the first git read after its merge found, per
// repository. From then on it holds for that HEAD alone.
func (f *Fold) bindKept(git []Git, began time.Time) {
	if k := f.gateKept; k != nil && k.commit == "" && !began.Before(k.after) {
		k.commit = headOf(f.gitOf(git, ""), "")
	}
	for _, o := range f.others {
		if k := o.gateKept; k != nil && k.commit == "" && !began.Before(k.after) {
			k.commit = headOf(f.gitOf(git, o.repo), "")
		}
	}
}

// Verdict is the merge guard's answer for a command: the steps it lacks (none: let it run), the HEAD they are
// lacked for, the repository it merges in ("": unknown, or the session has one), and whether it merges at all.
type Verdict struct {
	Missing []event.CourseStepId
	Head    string
	Repo    string
	Merge   bool
}

// CheckIn is the merge guard's answer for a command line started in cwd ("": unknown): the steps it lacks for HEAD
// (none: let it run); a command that merges nothing needs nothing. The code review is the session's; the gate is the
// repository's the command merges in (TargetOf, repoAt; a directory no worktree or clone holds is the first
// repository's). Where it merges is not known: the gate of every repository with commits of its own, but those whose
// HEAD is still what their merge took.
func (f *Fold) CheckIn(command, cwd string, git []Git) Verdict {
	m, ok := f.merging(command, cwd, true)
	if !ok || f.spec {
		return Verdict{} // a spec session's course has no review or gate to ask for
	}
	repo, known := f.guardRepo(cwd, command, m)
	if !known && f.multi() {
		return f.checkEvery(m, git, f.reviewLacks(command, git))
	}
	mine := f.unmerged(git, "")
	if known {
		mine = f.gitOf(git, repo)
	}
	v := Verdict{Head: headOf(mine, f.head()), Merge: true}
	if known && f.multi() {
		v.Repo = cmp.Or(repo, f.mainRepo())
	}
	// The HEAD a merge let through is the one its end took (mergedHeadOf); a refused one takes nothing.
	defer func() {
		if known && len(v.Missing) == 0 {
			f.checked[cmp.Or(repo, f.mainRepo())] = v.Head
		}
	}()
	if f.overrides[v.Head] {
		return v
	}
	// A push --no-verify that merges nothing skips only the gate: a branch push needs no review.
	merges := m.PRMerge || m.DefaultPush
	keep := ""
	if known {
		keep = cmp.Or(repo, f.mainRepo())
	}
	if merges && f.work(f.unmerged(git, keep)) && f.reviewLacks(command, git) {
		v.Missing = append(v.Missing, event.CourseStepIdCodeReview)
	}
	gate := gateStep(event.CourseStep{}, mine)
	if gateLacks(m, mine, gate.State) {
		v.Missing = append(v.Missing, event.CourseStepIdGate)
	}
	return v
}

// gateLacks: the merge m lacks the gate, which stands at state for git. A flowd land runs it itself; without a hook to
// run it (missing) it lacks it all the same.
func gateLacks(m Merge, git []Git, state event.CourseState) bool {
	if m.NoVerify {
		return true
	}
	if len(ahead(git)) == 0 || state == event.CourseStateDone || state == event.CourseStateOff {
		return false
	}
	return !m.Land || state == event.CourseStateMissing
}

// multi: the session knows another repository than its first (a worktree or clone of another, or one in the cycle).
func (f *Fold) multi() bool {
	main := f.mainRepo()
	return len(f.others) > 0 || slices.ContainsFunc(f.trees, func(t tree) bool { return t.repo != main }) ||
		slices.ContainsFunc(f.clones, func(c clone) bool { return c.repo != main })
}

// mergedCommit reports whether commits.added of repo at head in turn tells the commit the cycle's merge took, not a
// new one: one of the merge's turn (a commit and a push to the default branch in one call report it at that turn's
// end, while git last said the HEAD before it), else what the merge took when git said it (mergedHeadOf).
func (f *Fold) mergedCommit(repo, head, turn string) bool {
	if turn != "" && turn == f.mergeTurn {
		return true
	}
	h := f.mergedHeads[cmp.Or(repo, f.mainRepo())]
	return h != "" && h == head
}

// shipped is what the cycle shipped past its merge, as a ship course tells a change of: the release done, every
// target's last run and its state.
func (f *Fold) shipped() string {
	s := string(f.steps[event.CourseStepIdRelease].state)
	for _, t := range f.deployTargets {
		s += " " + t.run + " " + t.state
	}
	return s
}

// nextShip reports whether commits.added of repo at head in turn opens a ship course's next cycle: new commits after
// the merge, or after a release or deploy without one (a redeploy, a release by hand) in a later turn; the turn that
// shipped may commit what it then released.
func (f *Fold) nextShip(repo, head, turn string) bool {
	if f.roundOver() {
		return !f.mergedCommit(repo, head, turn)
	}
	done := f.steps[event.CourseStepIdRelease].state == event.CourseStateDone || len(f.deployTargets) > 0
	return done && !f.anyMerged() && turn != f.shipTurn
}

// Work is each worktree and clone as git last said, the course's first repository's first, with its last gate run
// when that checked HEAD; nil before the first read.
func (f *Fold) Work(git []Git) []event.CourseWork {
	if git == nil {
		return nil
	}
	out := make([]event.CourseWork, 0, len(git))
	for _, g := range git {
		w := event.CourseWork{Repo: g.Repo, Ahead: g.Ahead, Pushed: g.Head != "" && g.Pushed == g.Head, Risk: g.Risk}
		if r, ok := f.gates[g.Repo]; ok && r.failed && r.head != "" && r.head == g.Head {
			w.GateFailed, w.GateStep = true, r.step
		}
		out = append(out, w)
	}
	// The course's first repository leads: with one repository in the cycle its steps name none, and the line reads
	// them for the first entry's repository only.
	main := f.mainRepo()
	slices.SortStableFunc(out, func(a, b event.CourseWork) int {
		return cmp.Compare(boolRank(a.Repo != main), boolRank(b.Repo != main))
	})
	return out
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}
