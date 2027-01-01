package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/course"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/host/claude"
	"github.com/trick77/flow/internal/hostproto"
	"github.com/trick77/flow/internal/turnfacts"
)

// The course of a session (internal/course): the host folds every event it logs or recovers, keeps what git says
// about the worktrees, writes course.updated when a stamp changes and answers the merge guard's course_check and the
// spec guard's plan_check. An orchestrator session and a spec session have one with steps of their own (courseOn), an
// owner's own session one of shape ship without a guard (shipOn). Any other, a replay or a session another one
// started, has none: its log never carries a course event.

// PushReader reads a worktree's HEAD, remote-tracking ref, pre-push hook and commits ahead of base (turnfacts.Push);
// nil reads no git, as Config.Facts nil runs none.
type PushReader func(ctx context.Context, dir, base string) (turnfacts.PushState, error)

// courseGitWait bounds one read of every worktree's push state: the guard holds the agent's command meanwhile.
var courseGitWait = 5 * time.Second

// pushFor is the host's push reader: none for a replay session, git for every other.
func pushFor(spec Spec) PushReader {
	if spec.Session.Replay {
		return nil
	}
	return turnfacts.Push
}

// courseOn reports whether the session keeps a course with steps of its own, a merge guard and a tag watch: an
// orchestrator session's host does, and a spec session's (its plan and mock part only).
func courseOn(spec Spec) bool {
	return spec.Session.Role == claude.RoleOrchestrator || spec.Session.Spec
}

// shipOn reports whether the session keeps a course of shape ship (course.NewShip): an owner's session without a
// course of its own, not a replay; one another session started is shown inside its parent's row. Its course has no
// guard and no override: only its gate, merge, release and deploy, for the sidebar.
func shipOn(spec Spec) bool {
	s := spec.Session
	return !courseOn(spec) && !s.Replay && s.ParentID == ""
}

// deployAsks reports whether the session's deploy hook asks this host first (op deploy_check): it is offered the deploy
// tool and keeps a course with a release step.
func deployAsks(spec Spec) bool {
	s := spec.Session
	return s.Deploy && !s.Spec && !s.Replay && (courseOn(spec) || shipOn(spec))
}

// newCourse is the session's empty course, in its shape: a spec session's ends at the plan check, an orchestrator's
// from an approved spec begins with it, a session without a course of its own keeps ship's (a build forked from its
// spec session too). A session logged before FromSpec existed has no flag: the shape it had.
func newCourse(spec Spec) *course.Fold {
	f := shapedCourse(spec)
	// A spec session is offered the deploy tool for its prompt cache alone, and Flow refuses the call.
	s := spec.Session
	f.Deployable = s.Deploy && s.DeployTarget && s.ParentID == "" && !f.Spec()
	return f
}

// shapedCourse is newCourse's empty course in its shape, with the models of the session's subagents.
func shapedCourse(spec Spec) *course.Fold {
	var f *course.Fold
	switch {
	case !courseOn(spec):
		return course.NewShip()
	case spec.Session.Spec && spec.Session.Role != claude.RoleOrchestrator:
		f = course.NewSpec()
	case spec.Session.FromSpec:
		f = course.NewFromSpec()
	default:
		f = course.New()
	}
	// The orchestrator's subagents run in the session's process, on its provider.
	agent := func(name string) course.Model {
		i := slices.IndexFunc(spec.Session.Agents, func(a flowdproto.AgentSpec) bool { return a.Name == name })
		if i < 0 {
			return course.Model{}
		}
		return course.Model{Provider: spec.Session.Provider, Model: spec.Session.Agents[i].Model}
	}
	f.PlanReviewer, f.Implementer = agent("plan-reviewer"), agent("implementer")
	f.AcceptanceReviewer, f.CodeReviewer = agent(claude.AcceptanceReviewer), agent(claude.CodeReviewer)
	return f
}

// reposFor is the host's git for the course's repositories, with the reader of their risk: none for a replay session.
func reposFor(spec Spec) turnfacts.RepoGit {
	if spec.Session.Replay {
		return nil
	}
	return &riskRepos{RepoGit: turnfacts.Repos{}, read: turnfacts.Risk, wait: courseRiskWait}
}

// RiskReader reads what the diff of a worktree's HEAD against its fork point from base holds (turnfacts.Risk).
type RiskReader func(ctx context.Context, dir, base string) (*event.CourseRisk, error)

// courseRiskWait is riskRepos.wait outside of tests.
const courseRiskWait = 5 * time.Second

// riskRepos is a Config.Repos that also reads a worktree's risk, and remembers it per directory for the commits it was
// read at.
type riskRepos struct {
	turnfacts.RepoGit
	read RiskReader
	wait time.Duration // bounds one directory's read

	mu   sync.Mutex
	seen map[string]riskSeen // by directory
}

// riskSeen is a risk as read with HEAD and the base at these commits; nil when HEAD had nothing of its own.
type riskSeen struct {
	head, base string
	risk       *event.CourseRisk
}

// risk is the risk of dir at head: the one remembered while neither HEAD nor the commit base names moved, else, with
// fresh, a new read. nil without an error: none is known for head.
func (r *riskRepos) risk(ctx context.Context, dir, base, head string, fresh bool) (*event.CourseRisk, error) {
	ctx, cancel := context.WithTimeout(ctx, r.wait)
	defer cancel()
	tip, at, err := turnfacts.RiskKey(ctx, dir, base)
	if err != nil || tip != head {
		return nil, err
	}
	r.mu.Lock()
	s, ok := r.seen[dir]
	r.mu.Unlock()
	if ok && s.head == head && s.base == at {
		return s.risk, nil
	}
	if !fresh {
		return nil, nil
	}
	risk, err := r.read(ctx, dir, base)
	if err != nil {
		return nil, err
	}
	// A commit or a fetch during the read: the answer may be the new state's.
	if tip, now, err := turnfacts.RiskKey(ctx, dir, base); err != nil || tip != head || now != at {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.seen == nil {
		r.seen = map[string]riskSeen{}
	}
	r.seen[dir] = riskSeen{head: head, base: at, risk: risk}
	return risk, nil
}

// keep forgets the directories git no longer lists.
func (r *riskRepos) keep(git []course.Git) {
	r.mu.Lock()
	defer r.mu.Unlock()
	maps.DeleteFunc(r.seen, func(dir string, _ riskSeen) bool {
		return !slices.ContainsFunc(git, func(g course.Git) bool { return g.Dir == dir })
	})
}

// courseRisk puts the risk of each worktree with commits of its own into git, as readGit read it from wts. A read that
// fails leaves it out until the next one; nothing else in git changes. The merge guard passes fresh false: it waits
// for no diff and takes what is remembered. Called without mu.
func (h *Host) courseRisk(git []course.Git, wts []event.WorktreeAdded, fresh bool) {
	repos, ok := h.cfg.Repos.(*riskRepos)
	if !ok || git == nil {
		return
	}
	if fresh {
		repos.keep(git)
	}
	for i := range git {
		g := &git[i]
		j := slices.IndexFunc(wts, func(w event.WorktreeAdded) bool { return w.Path == g.Dir })
		if g.Ahead == 0 || g.Head == "" || j < 0 {
			continue
		}
		risk, err := repos.risk(h.jobsCtx, g.Dir, wts[j].BaseRef, g.Head, fresh)
		if err != nil {
			if h.jobsCtx.Err() == nil {
				h.courseLog().Warn("risk not read", "repo", g.Repo, logging.Err(err))
			}
			continue
		}
		g.Risk = risk
	}
}

// courseLog is the log of the course's reads.
func (h *Host) courseLog() *slog.Logger { return h.cfg.Log.With("area", "course") }

// courseApply folds one event; course.updated is the fold's own output and changes nothing. A repository the
// event's command names below the session directory is looked for first (courseDiscover). Callers hold mu (or run
// before the host serves, during recovery).
func (h *Host) courseApply(e event.Event) {
	if h.course == nil {
		return
	}
	if e.Kind == event.KindCourseUpdated {
		h.courseLast = bytes.Clone(h.secrets.MaskFields(e.Data, idKey))
		return
	}
	h.courseDiscover(e)
	h.sawSpec(e)
	h.course.Apply(e)
}

// courseDiscover reads what the fold cannot from the log alone: whether a worktree's repository releases itself, and
// which repository a directory a shell command names below the session directory is (a clone of the session's own).
// Read again on every start: a clone gone since counts for the first repository. During recovery at once; once the
// host serves, off mu (discoverRun): the event is folded before the answer, a later one counts with it. Callers
// hold mu.
func (h *Host) courseDiscover(e event.Event) {
	if h.cfg.Repos == nil || h.course.Spec() {
		return // a spec session's course has no repository steps
	}
	var jobs []discoverJob
	switch e.Kind {
	case event.KindWorktreeAdded:
		p, err := e.Payload()
		wt, ok := p.(*event.WorktreeAdded)
		if err != nil || !ok || wt.Repo == "" || wt.Path == "" {
			return
		}
		h.discoverWorktree(wt)
		return
	case event.KindCourseRepo:
		p, err := e.Payload()
		c, ok := p.(*event.CourseRepo)
		if err != nil || !ok || c.Repo == "" || c.Path == "" {
			return
		}
		h.tops[c.Path] = true
		if _, ok := h.repoDirs[c.Repo]; !ok {
			h.repoDirs[c.Repo] = [2]string{c.Path, c.Default}
		}
		if !slices.ContainsFunc(h.clones, func(w event.WorktreeAdded) bool { return w.Path == c.Path }) {
			h.clones = append(h.clones, event.WorktreeAdded{Repo: c.Repo, Path: c.Path, BaseRef: "origin/" + c.Default})
		}
		jobs = append(jobs, discoverJob{dir: c.Path, repo: c.Repo, def: c.Default})
	case event.KindToolStarted, event.KindToolFinished:
		if !h.courseLive {
			return // a clone found is in the log (course.repo): a restart reads the same
		}
		for _, d := range h.course.Dirs(e) {
			if !h.asked[d] {
				h.asked[d] = true
				jobs = append(jobs, discoverJob{dir: d})
			}
		}
	}
	h.discoverJobs(jobs)
}

// discoverWorktree records a worktree's repository directory and queues its self-release read: a logged
// worktree.added, or a fork's shared worktrees (which log none). Callers hold mu.
func (h *Host) discoverWorktree(wt *event.WorktreeAdded) {
	if h.cfg.Repos == nil || h.course.Spec() || wt.Repo == "" || wt.Path == "" {
		return
	}
	def, _ := strings.CutPrefix(wt.BaseRef, "origin/")
	h.repoDirs[wt.Repo] = [2]string{wt.Path, def}
	h.discoverJobs([]discoverJob{{dir: wt.Path, repo: wt.Repo, def: def}})
}

// discoverJobs runs the jobs at once before the host serves, else queues them off mu. Callers hold mu.
func (h *Host) discoverJobs(jobs []discoverJob) {
	if len(jobs) == 0 {
		return
	}
	if !h.courseLive {
		h.discoverApply(h.discoverRead(h.discoverRoots(), h.knownTops(), jobs))
		return
	}
	h.discoverQ = append(h.discoverQ, jobs...)
	if !h.discovering {
		h.discovering = true
		go h.discoverRun()
	}
}

// discoverJob is a read for the course: the repository a directory lies in, or (repo set) whether a repository's
// CI releases it.
type discoverJob struct{ dir, repo, def string }

// discovered is a job's answer. ok: the directory's repository was identified; final: no answer will differ (not a
// deadline's), the directory is not asked again.
type discovered struct {
	job          discoverJob
	top          string
	id           turnfacts.RepoID
	ok, final    bool
	self, selfOK bool
}

// discoverRun reads the queued jobs off mu, applies their answers under it, and goes on while jobs came meanwhile.
func (h *Host) discoverRun() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for len(h.discoverQ) > 0 && !h.stopped && h.course != nil {
		jobs, roots, tops := h.discoverQ, h.discoverRoots(), h.knownTops()
		h.discoverQ = nil
		h.mu.Unlock()
		res := h.discoverRead(roots, tops, jobs)
		h.mu.Lock()
		if h.stopped || h.course == nil {
			break
		}
		if h.discoverApply(res) {
			h.courseWrite()
			h.courseReadGit() // the clone found joins the git reads
			h.courseTags()
		}
	}
	h.discoverQ = nil
	h.discovering = false
}

// discoverRoots are the directories below which the session's own clones lie: each worktree's parent (factSource: a
// fork's are the spec session's). Callers hold mu.
func (h *Host) discoverRoots() []string {
	var roots []string
	for _, wt := range h.factSource() {
		roots = append(roots, filepath.Dir(filepath.Clean(wt.Path)))
	}
	return roots
}

// knownTops are the toplevels looked at already. Callers hold mu.
func (h *Host) knownTops() map[string]bool { return maps.Clone(h.tops) }

// discoverRead runs the jobs' git, without mu.
func (h *Host) discoverRead(roots []string, tops map[string]bool, jobs []discoverJob) []discovered {
	var out []discovered
	for _, j := range jobs {
		if h.jobsCtx.Err() != nil {
			break
		}
		d := discovered{job: j}
		if j.repo == "" {
			d.top = gitTop(roots, j.dir)
			if d.top == "" || tops[d.top] {
				// No repository there yet (the command may clone it): asked again with the call's end or the next.
				d.final = d.top != ""
				out = append(out, d)
				continue
			}
			ctx, cancel := context.WithTimeout(h.jobsCtx, courseGitWait)
			id, err := h.cfg.Repos.Identify(ctx, d.top)
			d.final = err == nil || ctx.Err() == nil // no repository with an origin: not asked again
			cancel()
			if err != nil {
				out = append(out, d)
				continue
			}
			d.id, d.ok = id, true
			tops[d.top] = true
			out = append(out, d) // its workflows are read once it is logged (course.repo)
			continue
		}
		ctx, cancel := context.WithTimeout(h.jobsCtx, courseGitWait)
		self, err := h.cfg.Repos.SelfRelease(ctx, j.dir, j.def)
		cancel()
		if err != nil {
			h.courseLog().Warn("workflows not read", "dir", j.dir, logging.Err(err))
		}
		d.self, d.selfOK = self, err == nil
		out = append(out, d)
	}
	return out
}

// discoverApply hands the fold what the jobs found; true when it learned something. Callers hold mu.
func (h *Host) discoverApply(res []discovered) bool {
	learned := false
	for _, d := range res {
		j := d.job
		if j.repo != "" {
			if d.selfOK {
				h.course.SelfRelease(j.repo, d.self)
				learned = true
			}
			continue
		}
		if !d.ok {
			if d.final && d.top != "" {
				h.tops[d.top] = true
			} else if !d.final {
				delete(h.asked, j.dir) // a deadline: asked again with its next command
			}
			continue
		}
		if h.tops[d.top] {
			continue
		}
		// Logged, so a restart folds the clone where this run did; its fold (courseDiscover) takes it in.
		h.append(event.KindCourseRepo, "", event.CourseRepo{Path: d.top, Repo: d.id.Repo, Default: d.id.Default})
	}
	return learned
}

// gitTop is the directory at or above dir, still below one of roots, that holds .git; "" when none.
func gitTop(roots []string, dir string) string {
	for p := filepath.Clean(dir); ; p = filepath.Dir(p) {
		if !slices.ContainsFunc(roots, func(r string) bool { return strings.HasPrefix(p, r+string(filepath.Separator)) }) {
			return ""
		}
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return p
		}
	}
}

// gitDirs are the directories whose push state the course reads: the worktrees, then the clones found. A
// course reads the turn facts' worktrees (factSource): for a build forked from its spec session, which has none of
// its own, that session's.
func (h *Host) gitDirs() []event.WorktreeAdded {
	wts := h.worktrees
	if h.course != nil {
		wts = h.factSource()
	}
	return append(slices.Clone(wts), h.clones...)
}

// courseTags hands the tag watch the repositories waiting for a tag now. Callers hold mu.
func (h *Host) courseTags() {
	if h.tags == nil || h.course == nil {
		return
	}
	waiting := map[string]tagWait{}
	for _, a := range h.course.AwaitingTag() {
		d, ok := h.repoDirs[a.Repo]
		switch {
		case !ok:
		case a.Pin != "":
			waiting[a.Repo] = tagWait{dir: d[0], def: d[1], merged: a.Merged, pin: a.Pin, self: a.Self}
		case h.courseLive && !a.Merged.Before(h.liveSince):
			h.coursePin(a, d[0], d[1]) // a merge of this run: never a fresh tip for one the log holds unpinned
		}
	}
	h.tags.await(waiting)
	h.tags.awaitRuns(h.course.AwaitingRun(), h.course.FailedRun())
}

// courseRan logs what a read of a dispatched release's run found, when it changes the release's step.
func (h *Host) courseRan(run, conclusion string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.course == nil || h.stopped || !h.course.RunTells(run, conclusion) {
		return
	}
	h.append(event.KindCourseRun, "", event.CourseRun{Run: run, Conclusion: conclusion})
}

// coursePin reads origin's default branch right after a merge, off mu, and logs it as course.pinned. A read that
// fails is tried again with the next event. Callers hold mu.
func (h *Host) coursePin(a course.Awaiting, dir, def string) {
	key := a.Repo + "\x00" + a.Merged.String()
	if h.pinning[key] {
		return
	}
	h.pinning[key] = true
	go func() {
		ctx, cancel := context.WithTimeout(h.jobsCtx, tagReadWait)
		tip, err := h.cfg.Repos.Tip(ctx, dir, def)
		cancel()
		h.mu.Lock()
		defer h.mu.Unlock()
		if err != nil || tip == "" {
			if h.jobsCtx.Err() == nil {
				h.courseLog().Warn("origin's tip not read", "repo", a.Repo, logging.Err(err))
			}
			delete(h.pinning, key)
			return
		}
		if h.course == nil || h.stopped || !slices.ContainsFunc(h.course.AwaitingTag(), func(w course.Awaiting) bool {
			return w.Repo == a.Repo && w.Merged.Equal(a.Merged) && w.Pin == ""
		}) {
			return
		}
		h.append(event.KindCoursePinned, "", event.CoursePinned{Repo: a.Repo, Commit: tip})
	}()
}

// courseTagged logs a tag the watch found holding a repository's pinned merge (merged: when it ended), while that
// merge still waits for one: a later merge is not in the tag.
func (h *Host) courseTagged(repo, tag string, merged time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.course == nil || h.stopped || !slices.ContainsFunc(h.course.AwaitingTag(), func(w course.Awaiting) bool {
		return w.Repo == repo && w.Pin != "" && w.Merged.Equal(merged)
	}) {
		return
	}
	h.append(event.KindCourseTagged, "", event.CourseTagged{Repo: repo, Tag: tag})
}

// noticeCompacted is the Claude sidecar's notice that the provider compacted the conversation: what the agent was
// told before it may be gone. The OpenCode adapter reports no compaction.
const noticeCompacted = "context_compacted"

// clears reports whether an owner's text is the command that empties the provider's conversation.
func clears(text string) bool {
	cmd, _, _ := strings.Cut(strings.TrimSpace(text), " ")
	return cmd == "/clear"
}

// courseNow is the course as it stands, the payload of course.updated. Callers hold mu; h.course is not nil.
func (h *Host) courseNow() event.CourseUpdated {
	return event.CourseUpdated{Steps: h.course.Steps(h.courseGit), Backs: h.course.Backs(h.courseGit),
		Head: h.course.Head(h.courseGit), Spans: h.course.Spans(), Units: h.course.Units(), Mocks: h.course.Mocks(),
		Objections: h.course.Objections(), Answers: h.course.Answers(), Passes: h.course.Passes(), Acceptance: h.course.Acceptance(),
		GateLine: h.course.GateLine(h.courseGit),
		Pull:     h.course.Pull(), Release: h.course.Release(), Pulls: h.course.Pulls(), Releases: h.course.Releases(),
		Opened: h.course.Opened(), Earlier: h.course.Earlier(), Ship: h.course.Ship(), Work: h.course.Work(h.courseGit),
		Deploy: h.course.Deploy(), Go: h.course.Go(), Decisions: h.course.Decisions(), Deployable: h.deployable()}
}

// deployable reports whether the agent is offered the deploy tool (adapter.go's condition), its project has a target
// on a deploy server (SessionSpec.DeployTarget, as Flow read it for this host's start) and its course has a deploy
// step (newCourse). Callers hold mu.
func (h *Host) deployable() bool {
	return h.course != nil && h.course.Deployable
}

// courseNote is the course the agent is told ahead of a turn's message whose text for the agent is text: what
// course.Note makes of it, when that differs from what the agent was told last. The agent answers from its own
// context otherwise, and the host closes steps the agent never saw close (a tag found on origin between two turns).
// It goes ahead of the newest message only, so everything the provider cached before it still holds; a command (a
// text beginning with "/") takes none, as the provider would no longer read it as one. Callers hold mu.
func (h *Host) courseNote(text string) string {
	if h.course == nil || h.stopped || strings.HasPrefix(text, "/") {
		return ""
	}
	n := course.Note(h.courseNow(), h.course.MainRepo())
	if n == h.courseTold {
		return ""
	}
	return n
}

// courseWrite logs course.updated when the steps differ from the last one logged, both as the log has them: masked,
// or a course that quotes a secret would be logged again on every start. Callers hold mu.
func (h *Host) courseWrite() {
	if h.course == nil || h.stopped {
		return
	}
	c := h.courseNow()
	b, err := json.Marshal(c)
	if err != nil {
		return
	}
	if b = h.secrets.MaskFields(b, idKey); bytes.Equal(b, h.courseLast) {
		return
	}
	h.courseLast = b
	h.append(event.KindCourseUpdated, "", c)
}

// courseMoved logs course.moved when git, as last read, has the go's repository's HEAD off the go's head before its
// merge (course.GoMoved); its fold ends the go. Callers hold mu.
func (h *Host) courseMoved() {
	if h.course == nil || h.stopped {
		return
	}
	if m, ok := h.course.GoMoved(h.courseGit); ok {
		h.append(event.KindCourseMoved, "", m)
	}
}

// courseAfter is what a logged event means for the course beyond its fold: a new stamp to log, and git to read again
// when the event may have moved HEAD or the remote-tracking ref. Callers hold mu.
func (h *Host) courseAfter(e event.Event) {
	if h.course == nil || e.Kind == event.KindCourseUpdated {
		return
	}
	// A go just taken is held against git as last read: the owner may have sent it for a HEAD git has left already.
	if e.Kind == event.KindMessageUser {
		h.courseMoved()
	}
	switch e.Kind {
	case event.KindCommitsAdded, event.KindWorktreeAdded, event.KindCourseOverridden:
		h.courseReadGit()
	case event.KindTurnEnded:
		// A ship course runs no units whose end would read: a subagent's push or anything git did in the turn shows
		// at its end.
		if moved := h.course.GitMoved(); moved || h.course.Ship() {
			h.courseReadGit()
		}
	default:
		if h.course.GitMoved() { // a push, a merge, a unit's end, a review waiting for its commit
			h.courseReadGit()
		}
	}
	h.courseWrite()
	h.courseTags()
	if e.Kind == event.KindTurnEnded && h.tags != nil {
		h.tags.poke()
	}
}

// courseReadGit reads the worktrees' push state and risk off the lock and logs the course again with both. One read at
// a time; a trigger while one runs reads again after it, and so does a merge guard that read git meanwhile: this
// read's push state may be the older one by the time its risk is there. Callers hold mu.
func (h *Host) courseReadGit() {
	if h.course == nil || h.course.Spec() || h.cfg.Push == nil || h.stopped {
		return
	}
	if h.courseReading {
		h.courseAgain = true
		return
	}
	h.courseReading = true
	wts, before := h.gitDirs(), h.courseGit
	go func() {
		for {
			began := time.Now()
			git := h.readGit(wts)
			h.courseRisk(git, wts, true)
			h.mu.Lock()
			overtaken := !sameRead(before, h.courseGit)
			switch {
			case h.course == nil || overtaken:
			case git != nil:
				h.courseGit = git
				h.course.SawGit(git, began)
				h.courseMoved()
			case len(wts) > 0:
				h.course.GitUnread()
			}
			h.courseWrite()
			again := (h.courseAgain || overtaken) && !h.stopped
			h.courseAgain = false
			wts, before = h.gitDirs(), h.courseGit
			if !again {
				h.courseReading = false
				h.mu.Unlock()
				return
			}
			h.mu.Unlock()
		}
	}()
}

// sameRead reports whether a and b are one read of git: its very slice, not an equal one.
func sameRead(a, b []course.Git) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// readGit reads every worktree's push state, bounded by courseGitWait in all. A worktree whose directory is gone
// (removed, its repo dropped) has nothing to merge and is left out; nil when any other read failed: the course keeps
// what it had, and the guard refuses rather than judge on old git.
func (h *Host) readGit(wts []event.WorktreeAdded) []course.Git {
	if h.cfg.Push == nil || len(wts) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(h.jobsCtx, courseGitWait)
	defer cancel()
	out := make([]course.Git, 0, len(wts))
	for _, wt := range wts {
		s, err := h.cfg.Push(ctx, wt.Path, wt.BaseRef)
		if err != nil {
			if _, serr := os.Stat(wt.Path); errors.Is(serr, fs.ErrNotExist) {
				continue
			}
			h.courseLog().Warn("git not read", "repo", wt.Repo, logging.Err(err))
			return nil
		}
		out = append(out, course.Git{Repo: wt.Repo, Dir: wt.Path, Branch: s.Branch, Head: s.Head, Pushed: s.Pushed,
			Hook: s.Hook, Gated: s.Gated, Ran: s.Ran, Ahead: s.Ahead})
	}
	return out
}

// PlanCheck answers the spec guard's ExitPlanMode hook (op plan_check): whether a plan reviewer session call ended in the
// course's current cycle, whatever its outcome (course.Fold.PlanChecked), every event logged so far folded. false ok: no course (a session without
// one, or the host stopping); the hook then denies as it does when the host does not answer.
func (h *Host) PlanCheck() (hostproto.PlanFact, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.course == nil {
		return hostproto.PlanFact{}, false
	}
	return hostproto.PlanFact{Checked: h.course.PlanChecked()}, true
}

// deployCheckWait bounds DeployCheck's reads of GitHub and origin, under the hook's own deadline (sidecar's
// GUARD_DEADLINE_MS).
const deployCheckWait = 25 * time.Second

// DeployCheck answers the deploy hook (op deploy_check): whether d deploys a release this session made. The course
// names the release runs the session dispatched for that target's image (course.Fold.OwnReleases); GitHub says whether
// one succeeded, origin whether the version's tag is on the very commit it ran on. Read now, off mu: the course's own
// stamps may come from a tag alone, while the run still builds or after it failed.
func (h *Host) DeployCheck(ctx context.Context, d hostproto.DeployCheck) bool {
	version := strings.TrimPrefix(d.Version, "v")
	if h.cfg.Repos == nil || version == "" {
		return false
	}
	type release struct{ run, dir string }
	var releases []release
	h.mu.Lock()
	if h.course != nil && !h.stopped {
		for _, r := range h.course.OwnReleases(d.Server, d.Project, d.Service) {
			if dir, ok := h.repoDirs[r.Repo]; ok {
				releases = append(releases, release{r.Run, dir[0]})
			}
		}
	}
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, deployCheckWait)
	defer cancel()
	for _, r := range releases {
		run, err := h.cfg.Repos.Run(ctx, r.run)
		if err != nil {
			h.courseLog().Warn("release run not read for a deploy", "workflow_run", r.run, logging.Err(err))
			continue
		}
		if !run.Ended || run.Conclusion != course.RunSuccess || run.Head == "" {
			continue
		}
		tags, err := h.cfg.Repos.Tags(ctx, r.dir)
		if err != nil {
			h.courseLog().Warn("origin's tags not read for a deploy", "workflow_run", r.run, logging.Err(err))
			continue
		}
		// The run's version is the one version tag on its commit; with several, one may be another session's run's.
		tags = slices.DeleteFunc(tags, func(t turnfacts.Tag) bool { return t.SHA != run.Head || !course.IsVersion(t.Name) })
		if len(tags) == 1 && strings.TrimPrefix(tags[0].Name, "v") == version {
			return true
		}
	}
	return false
}

// CourseCheckIn is the merge guard: whether the agent may run command, started in cwd ("": unknown), now. A command
// that merges nothing, a session without a course, a spec session (no review or gate in its course) and a ship
// course (no guard) pass at once; a merge reads git fresh and is refused while a stamp is missing for HEAD, logging course.refused: the session's code review, the gate
// of the repository it merges in. The owner's override for HEAD lets it through. A merge or push that names a clone git
// did not identify in time, or a directory of the session with no repository yet, is refused too, logging nothing.
func (h *Host) CourseCheckIn(command, cwd string) hostproto.CourseVerdict {
	h.mu.Lock()
	if h.course == nil || h.course.Spec() || h.course.Ship() {
		h.mu.Unlock()
		return hostproto.CourseVerdict{}
	}
	// A bare push (git push) merges or not by the branch checked out, so git is read for it too.
	merges := func() bool {
		m, merge := course.Merging(command, h.course.Defaults)
		return merge || m.Bare
	}
	// The directories a merge or any push names, read now: a clone the background read has not answered for yet counts
	// too, and its default branch may be one no known repository has, so it is asked before the push is taken for none.
	var jobs []discoverJob
	var acting []string
	if h.cfg.Repos != nil {
		var dirs []string
		if dirs, acting = h.course.CommandDirs(command, cwd); len(acting) > 0 || merges() {
			for _, d := range dirs {
				jobs = append(jobs, discoverJob{dir: d})
			}
		}
	}
	if len(jobs) > 0 {
		roots, tops := h.discoverRoots(), h.knownTops()
		h.mu.Unlock()
		res := h.discoverRead(roots, tops, jobs)
		h.mu.Lock()
		if h.course == nil {
			h.mu.Unlock()
			return hostproto.CourseVerdict{Deny: true, Reason: "Flow's session host is stopping; run the command again."}
		}
		h.discoverApply(res)
		// Not identified within the deadline, here or by the background read meanwhile: judged now, the merge would
		// count as the first repository's. A clone that has no owner/name origin is final and does not end here.
		if i := slices.IndexFunc(res, func(d discovered) bool {
			return !d.ok && !d.final && d.top != "" && !h.tops[d.top]
		}); i >= 0 {
			h.mu.Unlock()
			return hostproto.CourseVerdict{Deny: true, Reason: "Flow's merge guard could not read git in " + res[i].top +
				" just now, so it does not know which repository that is. Run the command again."}
		}
		// None there yet: the line itself may make it, and which branch of it is the default shows only then.
		if i := slices.IndexFunc(res, func(d discovered) bool {
			return d.top == "" && slices.Contains(acting, d.job.dir)
		}); i >= 0 {
			h.mu.Unlock()
			return hostproto.CourseVerdict{Deny: true, Reason: "Flow's merge guard found no repository in " +
				res[i].job.dir + ", so it cannot judge a push or merge there. Clone or create it first, then push in a " +
				"second command."}
		}
	}
	if !merges() {
		h.mu.Unlock()
		return hostproto.CourseVerdict{}
	}
	wts := h.gitDirs()
	h.mu.Unlock()

	began := time.Now()
	git := h.readGit(wts)
	h.courseRisk(git, wts, false)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.course == nil { // closed meanwhile: the host goes, so does its agent
		return hostproto.CourseVerdict{Deny: true, Reason: "Flow's session host is stopping; run the command again."}
	}
	if git == nil && h.cfg.Push != nil && len(wts) > 0 {
		// What git said before may be a commit behind: a merge is judged on HEAD as it is, or not at all.
		return hostproto.CourseVerdict{Deny: true,
			Reason: "Flow's merge guard could not read git in the session's worktrees just now. Run the command again."}
	}
	if git != nil {
		h.courseGit = git
		h.course.SawGit(git, began)
		// Logged before the merge runs: a go for another HEAD than the one this merge takes ends here, whatever the
		// verdict.
		h.courseMoved()
	}
	v := h.course.CheckIn(command, cwd, h.courseGit)
	if len(v.Missing) == 0 {
		h.courseWrite()
		return hostproto.CourseVerdict{}
	}
	h.append(event.KindCourseRefused, "", event.CourseRefused{Command: command, Missing: v.Missing, Head: v.Head,
		Repo: v.Repo})
	// The gate holds on every worktree with commits of its own whose HEAD is not pushed: name those, not head (the
	// first such worktree, which may be pushed), so the agent pushes the branch that lacks it. Only the repository the
	// command merges in, when the guard knew it.
	// One of them with a gate (ship.yaml) but no hook, whatever the others' hooks: pushing it runs nothing, the hook is
	// what is missing. One pushed with no gate run on record: pushing again moves nothing and runs no gate.
	var unpushed, unrun []string
	noHook := false
	for _, g := range h.courseGit {
		if g.Ahead == 0 || g.Head == "" || (v.Repo != "" && g.Repo != v.Repo) {
			continue
		}
		noHook = noHook || g.Gated && !g.Hook
		if g.Hook && g.Pushed != g.Head {
			unpushed = append(unpushed, short(g.Head)+" of "+g.Repo)
		}
		if g.Hook && g.Pushed == g.Head && g.Gated && !g.Ran {
			unrun = append(unrun, short(g.Head)+" of "+g.Repo)
		}
	}
	return hostproto.CourseVerdict{Deny: true,
		Reason: refusal(v.Missing, v.Head, unpushed, unrun, noHook, h.course.ReviewDebt(), command)}
}

// refusal is the sentence the agent gets for a refused command: what is missing, what to do about it, and that the
// owner decides otherwise. unpushed are the HEADs ("<sha> of <repo>") the gate waits on, empty when git did not say:
// a merge in one repo may be held by another one's gate. unrun, named alike, are the ones pushed with no gate run on
// record. noHook: the repository has a gate but no pre-push hook runs it, so a push alone does not pass it. debt: a code
// review ran, a further one is owed for its fixes (nil: none is).
func refusal(missing []event.CourseStepId, head string, unpushed, unrun []string, noHook bool, debt *course.ReviewDebt,
	command string) string {
	m, _ := course.Merging(command, nil)
	var parts []string
	for _, id := range missing {
		switch id {
		case event.CourseStepIdCodeReview:
			if debt == nil {
				parts = append(parts, "no code review ran on this build (run the code review first)")
				break
			}
			had := fmt.Sprintf("the code review had %d findings", debt.Count)
			if debt.Cut {
				had = "the code review's output was cut"
			}
			// One that named no worktree has no path to tell.
			still := strings.Join(slices.DeleteFunc(slices.Clone(debt.Missing), func(p string) bool { return p == "" }), ", ")
			if still != "" {
				still = ", still missing for: " + still
			}
			parts = append(parts, had+" and its fixes were not reviewed (once all fixes are done, run one more code "+
				"review of the whole diff at level medium"+still+")")
		case event.CourseStepIdGate:
			if m.NoVerify {
				parts = append(parts, "git push --no-verify skips the pre-push gate (push without it)")
			} else if noHook {
				parts = append(parts, "the repository has a gate (ship.yaml) but no pre-push hook: run `make hooks` "+
					"(no Makefile: `go run github.com/trick77/ship@master hooks`), then push")
			} else {
				if len(unpushed) > 0 || len(unrun) == 0 {
					on := short(head)
					if len(unpushed) > 0 {
						on = strings.Join(unpushed, ", HEAD ")
					}
					parts = append(parts, "the gate has not passed on HEAD "+on+
						" (push that branch: the pre-push hook runs it)")
				}
				if len(unrun) > 0 {
					parts = append(parts, turnfacts.NoGateRun(strings.Join(unrun, ", HEAD ")))
				}
			}
		}
	}
	// A bare push of a feature branch lands here when the guard could not tell the branch.
	hint := ""
	if m.Bare {
		hint = ". The push names no branch and counts as one to the default branch; pushing another one, name it " +
			"(git push origin <branch>)"
	}
	return "Flow's merge guard stopped this command: " + strings.Join(parts, "; ") + hint +
		". Do what is missing and run it again, or tell the owner: they can let this commit through in Flow."
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
