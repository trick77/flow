package course

import (
	"cmp"
	"encoding/json"
	"math"
	"path"
	"regexp"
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
	maxAnswers       = 24  // Fold.Answers: beyond it the oldest go
)

// reviews is what the fold keeps for Objections and Passes: what the plan check and the code review answered. Nothing
// here changes a step but a check pass, which ends with its review session's answer.
type reviews struct {
	objections []objection               // the cycle's check passes', oldest pass first
	answers    []event.CourseCheckAnswer // the review sessions' readable answers to them, oldest pass first
	passes     []reviewPass              // the cycle's code review passes, in order of their start
	sessions   []checkWait               // plan review sessions whose answer is due (Fold.checkChild)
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
		f.rv.objections, f.rv.answers = nil, nil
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
// of that pass's, when it is readable (ok, n of them); another reviewer's of the same pass stay. The cap drops the
// oldest pass's first.
func (f *Fold) checkAnswered(answer string, pass int, by string) (n int, ok bool) {
	list, ok := adapterkit.Objections(answer)
	if !ok {
		return 0, false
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
	return len(list), true
}

// answerCounted keeps that a review session answered a pass with count objections. Only a session at status done: a
// cut-short one's text may hold a block, yet it did not review the plan.
func (f *Fold) answerCounted(pass int, by string, count int) {
	f.rv.answers = slices.DeleteFunc(f.rv.answers, func(a event.CourseCheckAnswer) bool {
		return a.Pass == pass && a.Session == by
	})
	f.rv.answers = append(f.rv.answers, event.CourseCheckAnswer{Session: by, Pass: pass, Count: count})
	slices.SortStableFunc(f.rv.answers, func(a, b event.CourseCheckAnswer) int { return a.Pass - b.Pass })
	if n := len(f.rv.answers) - maxAnswers; n > 0 {
		f.rv.answers = slices.Delete(f.rv.answers, 0, n)
	}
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
		if n, ok := f.checkAnswered(strings.Join(text, "\n"), pass, m[1]); ok && event.SessionStatus(m[2]) == event.SessionStatusDone {
			f.answerCounted(pass, m[1], n)
		} else {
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

// childReview follows the code-review skill inside a code-reviewer run. The skill runs on the model of whoever calls
// it, so the subagent is there for its model alone: the skill's own call is the review, its output holds the
// findings, not the subagent's account of them. A run that never calls the skill reviewed nothing.
func (f *Fold) childReview(e event.Event) {
	if !f.reviewers[e.ParentTool] || e.Kind != event.KindToolStarted && e.Kind != event.KindToolFinished {
		return
	}
	p, err := e.Payload()
	if err != nil {
		return
	}
	switch p := p.(type) {
	case *event.ToolStarted:
		if p.Name == toolSkill {
			f.reviewBegan(p, e.TS, e.ParentTool, f.CodeReviewer)
		}
	case *event.ToolFinished:
		if f.reviewOpen(p.ToolID) {
			f.reviewEnded(e.TS, p)
		}
	}
}

// reviewBegan begins a code review when the Skill call p is one; in is the code-reviewer Agent call it runs in, ""
// for the main thread's own, model what it runs on.
func (f *Fold) reviewBegan(p *event.ToolStarted, at time.Time, in string, model Model) {
	var args struct {
		Skill string `json:"skill"`
		Args  string `json:"args"`
	}
	_ = json.Unmarshal(p.Input, &args)
	// Any review after the approval counts: the orchestrator may commit a fix itself, no unit. One review per build, two
	// when the first was heavy (reviewDebt): any other fixes keep its stamp, only the build's first unit takes back one
	// that ran before it (unitStarted). After a mock round the approval is taken back, but the round's commits are work
	// a merge takes: a review of them counts too. A ship course has no code review step.
	if f.ship || f.spec || !isReviewSkill(args.Skill) || (!f.approved && !f.built() && !f.mockRan) {
		return
	}
	// One of an earlier turn never ends any more: its call's end was lost.
	f.reviewsGone(at, func(r openReview) bool { return r.turn != f.turnSeq })
	level := firstWord(args.Args)
	if len(f.review.open) == 0 {
		was := *f.steps[event.CourseStepIdCodeReview]
		// The fixes are reviewed again: counted when the round ends ok.
		f.review = reviewRound{was: was, began: f.seq,
			back: f.fixed && (was.state == event.CourseStateStale || was.state == event.CourseStateDone)}
		s := f.begin(event.CourseStepIdCodeReview, at)
		s.count, s.cut, s.level, s.commit, s.model = 0, false, level, "", model
	}
	of := reviewTarget(args.Args)
	if i := slices.Index(f.review.lost, of); i >= 0 {
		f.review.lost = slices.Delete(f.review.lost, i, i+1) // the failed one, again
	}
	f.review.open = append(f.review.open, openReview{tool: p.ToolID, in: in, of: of, turn: f.turnSeq})
	if !f.debt.paid {
		f.debt.reviews = append(f.debt.reviews, debtReview{tool: p.ToolID, of: of, round: f.review.began, began: f.seq,
			alone: !f.unitRuns() && len(f.runs) == 0})
	}
	f.passBegan(p.ToolID, level, at)
}

// reviewRound is the code reviews that overlap: the orchestrator starts one per worktree, side by side in one message.
// The step runs until the last of them ended. It is done only when each ended ok, a failed one when run again: a
// merge would else take a worktree nobody reviewed.
type reviewRound struct {
	open  []openReview
	was   step     // the step before the round: back to it when one was lost
	back  bool     // the round reviews fixes: the way back from them counts when it ends ok
	lost  []string // the targets (reviewTarget) of those that failed or were stopped, not begun again since
	count int      // the findings of those that ended ok
	cut   bool     // the output of one of them was cut
	began int      // the seq its first one began at
}

// heavyReview is the findings from which on a review's fixes are reviewed once more.
const heavyReview = 10

// reviewDebt is the further review the cycle owes once work follows a heavy one: heavyReview findings or more over the
// worktrees, or a cut output, whose findings nobody counted. It arises and is paid at most once a cycle: every review
// breeds fixes, so a third would never be the last. Told by logged work alone, not by HEAD, as acceptanceStale is.
//
// It is weighed anew from the reviews and the work each time: a command in the background tells only at its end what it
// did back when it was called, and a unit's start may turn out never to have come about.
type reviewDebt struct {
	reviews []debtReview // the cycle's, in order of their start, until paid
	works   []debtWork   // the work since the first of them began, until paid
	ids     int          // debtWork.id
	heavy   bool         // the latest review is heavy, or the one whose fixes the debt is for
	arose   bool         // work followed it
	paid    bool         // never reset in the cycle
	count   int          // that review's, shown while the step is stale
	cut     bool
	was     step  // the step before it turned stale
	next    *step // the stamp of a round that left the step stale: it is due should its obstacle never come about
}

// debtReview is a code-review skill call, its fields as openReview has them; round and began are seqs, ended too (0:
// still open).
type debtReview struct {
	tool, of            string
	round, began, ended int
	alone               bool // no unit or fix was open when it began
	ok                  bool
	read                bool // its findings array was readable, or the output cut
	count               int
	cut                 bool
}

// debtWork is work from one seq to another: a shell call's start and end, a unit's start.
type debtWork struct {
	id         int
	start, end int
}

// owed: work followed a heavy review and the further one has not been through.
func (d *reviewDebt) owed() bool { return d.arose && !d.paid }

// since: w came after r's findings, or while its round still ran.
func (w debtWork) since(r debtReview) bool { return r.ok && w.end > r.ended && w.start > r.round }

// unseen: r may have missed w. A command called before r's round is taken as seen, though it ends later: what it
// commits it commits first, the push behind it takes the minutes.
func (w debtWork) unseen(r debtReview) bool { return w.end > r.began && w.start > r.round }

// ends takes the end of review tool at seq.
func (d *reviewDebt) ends(tool string, seq int, r debtReview) {
	if i := slices.IndexFunc(d.reviews, func(o debtReview) bool { return o.tool == tool && o.ended == 0 }); i >= 0 {
		o := &d.reviews[i]
		o.ended, o.ok, o.read, o.count, o.cut = seq, r.ok, r.read, r.count, r.cut
	}
}

// first is the review the debt is about: the rounds up to the first work after one of them that ended ok, begun anew
// with the next round while it is light. later is the rounds after a heavy one, followed whether work came after it.
func (d *reviewDebt) first() (first, later []debtReview, followed bool) {
	from := 0
	worked := func(to, before int) bool {
		return slices.ContainsFunc(d.works, func(w debtWork) bool {
			return w.start < before && slices.ContainsFunc(d.reviews[from:to], w.since)
		})
	}
	for i, r := range d.reviews {
		if i == from || r.round == d.reviews[i-1].round || !worked(i, r.round) {
			continue
		}
		if h := d.sum(d.reviews[from:i]); h.heavy() {
			return d.reviews[from:i], d.reviews[i:], true
		}
		from = i
	}
	return d.reviews[from:], nil, worked(len(d.reviews), math.MaxInt)
}

// debtSum is what a review found over its worktrees, and what a further one has to cover: the worktrees by path, those
// whose review failed too, and how many reviews named none.
type debtSum struct {
	count   int
	cut     bool
	trees   map[string]bool
	unnamed int
}

func (s debtSum) heavy() bool { return s.count >= heavyReview || s.cut }

func (d *reviewDebt) sum(rs []debtReview) debtSum {
	s := debtSum{trees: map[string]bool{}}
	last := map[string]debtReview{}
	var lost []int // where the failed ones that named no worktree ended
	for _, r := range slices.SortedStableFunc(slices.Values(rs), func(a, b debtReview) int { return a.ended - b.ended }) {
		switch {
		case r.ended == 0:
			continue
		case r.of != "":
			s.trees[r.of] = true
		case r.ok:
			s.unnamed++
			if i := slices.IndexFunc(lost, func(end int) bool { return end < r.began }); i >= 0 {
				lost = slices.Delete(lost, i, i+1) // the failed one, again
			}
		case slices.ContainsFunc(rs, func(o debtReview) bool { return o.round == r.round && o.tool != r.tool }):
			lost = append(lost, r.ended) // one alone is an earlier one's again
		}
		if !r.ok {
			continue
		}
		key := cmp.Or(r.of, "\x00"+r.tool) // two that name no worktree may be two worktrees
		old, again := last[key]
		if again && (old.cut || old.count > r.count) && slices.ContainsFunc(d.works, func(w debtWork) bool {
			return w.since(old) && w.end < r.ended
		}) {
			continue // work began on the old one's findings meanwhile
		}
		last[key] = r
	}
	s.unnamed += len(lost)
	for _, r := range last {
		s.count, s.cut = s.count+r.count, s.cut || r.cut
	}
	return s
}

// weigh reads the debt from the reviews and the work; idle: no review is open.
func (d *reviewDebt) weigh(idle bool) {
	if d.paid {
		return
	}
	first, later, followed := d.first()
	s := d.sum(first)
	d.heavy, d.count, d.cut = s.heavy(), s.count, s.cut
	d.arose = d.heavy && followed
	if d.arose && idle && d.covered(s, later) {
		d.paid = true
		d.reviews, d.works = nil, nil
	}
}

// covered: later reviews went over all that s names, each begun with no unit or fix open, ended ok with findings Flow
// can read, and no work since it began. A review that names no worktree covers one that named none, or the only one.
func (d *reviewDebt) covered(s debtSum, later []debtReview) bool {
	if len(later) == 0 {
		return false
	}
	round := later[len(later)-1].round
	unnamed, trees := 0, map[string]bool{}
	for _, r := range later {
		if r.round == round && !r.ok && !slices.ContainsFunc(later, func(o debtReview) bool {
			return o.ok && o.of == r.of && o.began > r.ended
		}) {
			return false // the round lost it: the step is not done by it
		}
		if !r.alone || !r.ok || !r.read || slices.ContainsFunc(d.works, func(w debtWork) bool { return w.unseen(r) }) {
			continue
		}
		if r.of == "" {
			unnamed++
		} else {
			trees[r.of] = true
		}
	}
	if len(s.trees) == 1 && s.unnamed == 0 && unnamed > 0 {
		return true
	}
	for t := range s.trees {
		if !trees[t] {
			return false
		}
	}
	return unnamed+len(trees)-len(s.trees) >= s.unnamed
}

// reviewWork takes work of the cycle that ran from seq start until now; its id, 0 when no review can owe for it.
func (f *Fold) reviewWork(start int) int {
	d := &f.debt
	if d.paid || len(d.reviews) == 0 {
		return 0
	}
	d.ids++
	d.works = append(d.works, debtWork{d.ids, start, f.seq})
	f.reviewSettle()
	return d.ids
}

// reviewShell takes the end of a shell call's command begun at seq start as work, when it changed the branch's own.
// One that failed did so too when more came after the commit: git commit && git push, the push refused.
func (f *Fold) reviewShell(cmd, cwd string, start int, st event.ToolStatus) {
	if st == event.ToolStatusDenied || !changesWork(cmd) || st != event.ToolStatusOk && !changesThenMore(cmd) ||
		f.mergedAlready(cmd, cwd) {
		return
	}
	f.reviewWork(start)
}

// mergedAlready: what the command commits comes after the merge of its repository, in every one it commits in. From the
// log alone, unlike allMerged: no git read is in it, and a replay would take one merged repository for all.
func (f *Fold) mergedAlready(cmd, cwd string) bool {
	if !f.anyMerged() || !f.multi() {
		return f.anyMerged()
	}
	return !slices.ContainsFunc(targetsOf(cwd, cmd, changesWork, false), func(t Target) bool {
		repo, ok := f.repoOfTarget(t)
		if !ok {
			return true
		}
		if o := f.otherOf(repo); o != nil {
			return o.merge.state != event.CourseStateDone
		}
		return repo != f.mainRepo() || f.steps[event.CourseStepIdMerge].state != event.CourseStateDone
	})
}

// quotedText is a quoted word's text, redirection a > or < that holds an &: both hold separators to
// adapterkit.Segments that end no command.
var (
	quotedText  = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'[^']*'`)
	redirection = regexp.MustCompile(`\d*[<>]&[\d-]*|&>>?`)
)

// changesThenMore: a segment that changes the branch's work has another one after it.
func changesThenMore(cmd string) bool {
	if bare := redirection.ReplaceAllString(quotedText.ReplaceAllString(cmd, "Q"), " "); changesWork(bare) {
		cmd = bare
	}
	segs := slices.DeleteFunc(adapterkit.Segments(cmd), func(s string) bool { return strings.TrimSpace(s) == "" })
	i := slices.IndexFunc(segs, changesWork)
	return i >= 0 && i < len(segs)-1
}

// reviewLacks: a merge by command lacks the code review: none stands, or the command commits first what a heavy one's
// further review has yet to see.
func (f *Fold) reviewLacks(command, cwd string) bool {
	return f.steps[event.CourseStepIdCodeReview].state != event.CourseStateDone ||
		f.debt.heavy && !f.debt.paid && changesWork(command) && !f.mergedAlready(command, cwd)
}

// reviewSettle stamps the step by the debt: stale with the heavy review's findings while the further one is owed, else
// as it was. A round still running stamps it at its end.
func (f *Fold) reviewSettle() {
	d := &f.debt
	open := len(f.review.open) > 0
	d.weigh(!open)
	s := f.steps[event.CourseStepIdCodeReview]
	if open {
		s = &f.review.was
	}
	stale := s.state == event.CourseStateStale
	switch {
	case d.owed():
		if !stale && open {
			return
		}
		if !stale {
			d.was, d.next = *s, nil
		}
		s.state, s.count, s.cut = event.CourseStateStale, d.count, d.cut
	case stale && d.next != nil:
		rounds := s.rounds
		*s = *d.next
		s.rounds, d.next, f.gitMoved = rounds, nil, true // its commit is HEAD from git (SawGit)
		if d.paid && f.fixed {
			f.fixed = false
			f.back(event.CourseStepIdFixes, event.CourseStepIdCodeReview)
		}
	case stale:
		s.state, s.count, s.cut = d.was.state, d.was.count, d.was.cut
	}
}

// reviewHolds takes a unit's start back that never came about. One that took back the review before it gives that
// review's debt back too, where its stamp is back (a message not delivered).
func (f *Fold) reviewHolds(b begun) {
	d := &f.debt
	if b.debt != nil && f.steps[event.CourseStepIdCodeReview].state != event.CourseStatePending {
		old := *b.debt
		old.reviews, old.works, old.ids = slices.Concat(old.reviews, d.reviews), slices.Concat(old.works, d.works), d.ids
		*d = old
	}
	if b.work != 0 {
		d.works = slices.DeleteFunc(d.works, func(w debtWork) bool { return w.id == b.work })
	}
	f.reviewSettle()
}

// ReviewDebt is the further code review the cycle owes, with the findings of the review whose fixes it is for (cut:
// not all of them counted). stale: it owes one, or will with the next commit, which a command may make before it
// merges.
func (f *Fold) ReviewDebt() (count int, cut, stale bool) {
	d := &f.debt
	if d.paid || !d.arose && (!d.heavy || f.steps[event.CourseStepIdCodeReview].state != event.CourseStateDone) {
		return 0, false, false
	}
	return d.count, d.cut, true
}

// openReview is a code-review skill call not finished: in is the code-reviewer Agent call it runs in ("": the main
// thread's own), of what it reviews (reviewTarget), turn the turn it began in.
type openReview struct {
	tool, in, of string
	turn         int
}

// reviewTarget is what a code-review skill call reviews, from its args "[<level>] <worktree> <range> ...": the
// worktree, the first absolute path; "" when they name none.
func reviewTarget(args string) string {
	for _, w := range strings.Fields(args) {
		if w = strings.Trim(w, "\"'`,"); path.IsAbs(w) {
			return path.Clean(w)
		}
	}
	return ""
}

func (f *Fold) reviewOpen(tool string) bool {
	return slices.ContainsFunc(f.review.open, func(r openReview) bool { return r.tool == tool })
}

// reviewEnded ends an open code review with its skill call's result.
func (f *Fold) reviewEnded(at time.Time, p *event.ToolFinished) {
	same := func(r openReview) bool { return r.tool == p.ToolID }
	if p.Status != event.ToolStatusOk {
		f.reviewsGone(at, same)
		return
	}
	list, n, full := reviewFindings(p.Output)
	switch {
	case p.OutputTruncated:
		n = 0
	case !full:
		n = findings(p.Output)
	}
	f.passEnded(p.ToolID, at, n, p.OutputTruncated, list)
	r := &f.review
	f.debt.ends(p.ToolID, f.seq, debtReview{ok: true, read: full || p.OutputTruncated, count: n, cut: p.OutputTruncated})
	r.open = slices.DeleteFunc(r.open, same)
	r.count, r.cut = r.count+n, r.cut || p.OutputTruncated
	f.reviewRoundEnded(at)
}

// reviewsGone takes the open code reviews back that gone names: they failed or were stopped.
func (f *Fold) reviewsGone(at time.Time, gone func(openReview) bool) {
	n := len(f.review.open)
	f.review.open = slices.DeleteFunc(f.review.open, func(r openReview) bool {
		if !gone(r) {
			return false
		}
		f.passGone(r.tool)
		f.debt.ends(r.tool, f.seq, debtReview{})
		f.review.lost = append(f.review.lost, r.of)
		return true
	})
	if len(f.review.open) < n {
		f.reviewRoundEnded(at)
	}
}

// reviewRoundEnded ends the step once no review of the round is open. A round that lost a review leaves the
// earlier review's stamp as it was; its round still counts. So does one that leaves the debt open.
func (f *Fold) reviewRoundEnded(at time.Time) {
	r := f.review
	if len(r.open) > 0 {
		return
	}
	f.review = reviewRound{}
	s := f.steps[event.CourseStepIdCodeReview]
	defer f.reviewSettle()
	if len(r.lost) > 0 {
		rounds := s.rounds
		*s = r.was
		s.rounds = rounds
		if s.state == event.CourseStateRunning {
			s.state = event.CourseStatePending
		}
		return
	}
	f.debt.weigh(true)
	owed := f.debt.owed()
	if r.back && !owed {
		// Once per round of fixes, however often the review runs.
		f.fixed = false
		f.back(event.CourseStepIdFixes, event.CourseStepIdCodeReview)
	}
	f.finish(event.CourseStepIdCodeReview, at)
	s.count, s.cut = r.count, r.cut
	s.commit, f.gitMoved = "", true // HEAD from git (SawGit): the log's lags a turn behind
	if owed && r.was.state == event.CourseStateStale {
		next := *s
		*s = r.was
		s.rounds, f.debt.next = next.rounds, &next
	}
}

// reviewPass is a code review pass and the skill call it is.
type reviewPass struct {
	event.CoursePass
	tool string
}

// passBegan adds skill call tool's code review pass at level, begun at at.
func (f *Fold) passBegan(tool, level string, at time.Time) {
	f.rv.passes = append(f.rv.passes, reviewPass{event.CoursePass{Level: level, At: at}, tool})
	if n := len(f.rv.passes) - maxPasses; n > 0 {
		f.rv.passes = slices.Delete(f.rv.passes, 0, n)
	}
}

// passEnded ends tool's open pass with its count (0 when cut) and the findings read from the output.
func (f *Fold) passEnded(tool string, at time.Time, count int, cut bool, list []event.CourseFinding) {
	i := slices.IndexFunc(f.rv.passes, func(p reviewPass) bool { return p.tool == tool && p.End == nil })
	if i < 0 {
		return
	}
	p := &f.rv.passes[i]
	end := at
	p.End, p.Count, p.Cut = &end, count, cut
	if len(list) > maxFindings {
		list = list[:maxFindings]
	}
	p.Findings = list
}

// passGone takes tool's open pass back: its call failed or was stopped.
func (f *Fold) passGone(tool string) {
	f.rv.passes = slices.DeleteFunc(f.rv.passes, func(p reviewPass) bool { return p.tool == tool && p.End == nil })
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

// reviewsNewCycle forgets the old cycle's passes and what it owed; the objections stay when the plan check does
// (keepCheck).
func (f *Fold) reviewsNewCycle(keepCheck bool) {
	f.rv.passes, f.debt = nil, reviewDebt{}
	if !keepCheck {
		f.rv.objections, f.rv.answers, f.rv.sessions = nil, nil, nil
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

// Answers is which review session answered which of the cycle's check passes, with how many objections: none raised is
// an answer too, which Objections cannot tell from a reviewer that failed or was not asked (nil: none).
func (f *Fold) Answers() []event.CourseCheckAnswer { return slices.Clone(f.rv.answers) }

// Passes is the cycle's code review passes, in order (nil: none).
func (f *Fold) Passes() []event.CoursePass {
	if len(f.rv.passes) == 0 {
		return nil
	}
	out := make([]event.CoursePass, len(f.rv.passes))
	for i, p := range f.rv.passes {
		out[i] = p.CoursePass
		if out[i].End != nil {
			end := *out[i].End
			out[i].End = &end
		}
		out[i].Findings = slices.Clone(out[i].Findings)
	}
	return out
}
