package sessions

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/projects"
)

// A pull request open on GitHub waits for the owner's merge. The course alone cannot say so: it learns of a merge from
// the session's own commands, so one merged or closed on GitHub, or by another session, would wait for good. So GitHub
// is asked, and only what it said lately counts: not known is not waiting. A refused merge and a failed release run
// have the same blind spot the other way round: they wait until GitHub says it is past them.

const (
	// pullEvery is how often GitHub is asked again; also at the end of every turn, about that session.
	pullEvery = time.Minute
	// pullRetry is how long a question that failed rests: a refused one (the hourly limit) must not be repeated every
	// round.
	pullRetry = 5 * time.Minute
	// pullStale is how long an answer holds while GitHub gives no newer one.
	pullStale = 10 * time.Minute
	// pullDoubt is how long the idle rule leaves a session whose pull requests GitHub gives no answer about: past an
	// outage, not for a repository nobody can read any more.
	pullDoubt = 24 * time.Hour
)

// pullAsk is one question to GitHub: about a pull request, or a release run (its page) that failed at a time.
type pullAsk struct {
	pull   apitypes.OpenPull
	run    string
	failed time.Time
}

// pullRead is GitHub's last answer: the pull request waits for a merge, or the release is past the failed run.
type pullRead struct {
	yes bool
	// done: closed, or released. It stays so, nobody asks again before the session's next turn.
	done bool
	at   time.Time // of the answer; zero: none yet
	next time.Time // not asked again before
	// failing is since when GitHub gives no answer; zero: it did last time.
	failing time.Time
}

// holds reports whether an answer came and still counts.
func (r pullRead) holds(now time.Time) bool {
	return !r.at.IsZero() && (r.done || now.Sub(r.at) <= pullStale)
}

// pullAsks is what a session at rest has to ask GitHub about.
type pullAsks struct {
	pulls   []apitypes.OpenPull // not merged by the session, as far as its course knows
	refused []apitypes.OpenPull // of the refused merges; nil also when one's pull request is not known
	runs    []pullAsk           // the failed releases'; nil also when one's run is not known
	stuck   string              // the steps refused and runs are of (stuckSteps)
}

// stuckSteps names a course's refused merges and failed releases as they stand: an answer about them says nothing of
// one refused or failed since.
func stuckSteps(c apitypes.Course) string {
	var out strings.Builder
	for _, st := range c.Steps {
		if st.State != apitypes.CourseStateRefused && st.State != apitypes.CourseStateFailed {
			continue
		}
		fmt.Fprintf(&out, "%s %s %d", st.ID, st.Repo, st.Round)
		if st.At != nil {
			out.WriteString(st.At.UTC().Format(time.RFC3339Nano))
		}
		out.WriteByte('\n')
	}
	return out.String()
}

// questions is every question of a, a pull request once.
func (a pullAsks) questions() []pullAsk {
	out := slices.Clone(a.runs)
	for _, p := range slices.Concat(a.pulls, a.refused) {
		if q := (pullAsk{pull: p}); !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	return out
}

// pullSays is what GitHub's answers make of a session.
type pullSays struct {
	open           []apitypes.OpenPull
	merge, release bool // Overtaken's
}

func (a pullSays) equal(b pullSays) bool {
	return slices.Equal(a.open, b.open) && a.merge == b.merge && a.release == b.release
}

// pullStore is what the pull poller reads of the sessions (Store holds it).
type pullStore interface {
	List(ctx context.Context, f ListFilter) ([]Session, error)
}

// pullRepos is what the pull poller reads of the projects (projects.Store holds it).
type pullRepos interface {
	Repo(ctx context.Context, id string) (projects.Repo, error)
}

// pullHooks are the questions GitHub answers (Service.PullState, Service.RunPast).
type pullHooks struct {
	state func(ctx context.Context, repo string, number int) (waits, closed bool, err error)
	past  func(ctx context.Context, run string, failed time.Time) (past, done bool, err error)
}

// set reports whether both are there: one missing, nothing is asked.
func (h pullHooks) set() bool { return h.state != nil && h.past != nil }

// pullPoller asks GitHub about the pull requests and release runs of the sessions at rest. Everything but its state is
// set once, on first use (Service.poller).
type pullPoller struct {
	wired sync.Once
	// hooks reads the service's fields at each call: they may be set after the poller was wired.
	hooks func() pullHooks
	store pullStore
	repos pullRepos
	log   *slog.Logger
	now   func() time.Time
	// workplace is the branch and the worktrees a session works in (Service.workplace).
	workplace func(ctx context.Context, se Session) (branch string, wts []Worktree, err error)
	// publish tells the browsers a session changed. Its summary asks setPulls: never called with mu held.
	publish func(ctx context.Context, id string)

	// running holds the loop GoPulls started (WaitPulls waits for it).
	running sync.WaitGroup

	pullWatch
}

// poller is the service's pull poller, wired from the service's fields on first use.
func (s *Service) poller() *pullPoller {
	w := &s.pulls
	w.wired.Do(func() {
		w.hooks = func() pullHooks { return pullHooks{s.PullState, s.RunPast} }
		w.store, w.repos, w.log, w.now = s.Store, s.Projects, s.Log, s.now
		w.workplace, w.publish = s.workplace, s.Publish
	})
	return w
}

// pullsAgain is the poller's again.
func (s *Service) pullsAgain(id string) { s.poller().again(id) }

// setPulls sets what the summary of a session at rest says from GitHub.
func (s *Service) setPulls(sum *apitypes.SessionSummary) { s.poller().setPulls(sum) }

// readPulls is the poller's readPulls.
func (s *Service) readPulls(ctx context.Context) error { return s.poller().readPulls(ctx) }

// pullKeeps is the poller's keeps.
func (s *Service) pullKeeps() []string { return s.poller().keeps() }

// RunPulls asks GitHub at once, every pullEvery and at each turn's end, until ctx ends.
func (s *Service) RunPulls(ctx context.Context) { s.poller().run(ctx) }

// GoPulls runs RunPulls in the background, held for WaitPulls.
func (s *Service) GoPulls(ctx context.Context) { s.pulls.running.Go(func() { s.RunPulls(ctx) }) }

// WaitPulls waits for the RunPulls that GoPulls started to return (after its ctx ended).
func (s *Service) WaitPulls() { s.pulls.running.Wait() }

// pullWatch is what the poller keeps, in memory only: a restart reads anew. As a perSession it forgets a session until
// the next round, which asks only about those not archived; read is by question and kept by the rounds alone.
type pullWatch struct {
	// round lets one read of them all run at a time.
	round sync.Mutex

	mu    sync.Mutex
	asked map[string]pullAsks // per session at rest; of one in a turn, from before it
	read  map[pullAsk]pullRead
	// fresh is the sessions whose turn ended since the last read: their answers are from before it.
	fresh map[string]bool
	// shown is, per session, what was last announced: an answer that went stale changes that too.
	shown map[string]pullSays
	kick  chan struct{}
}

// Forget implements perSession.
func (w *pullWatch) Forget(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.asked, id)
	delete(w.fresh, id)
	delete(w.shown, id)
}

// Holds implements perSession.
func (w *pullWatch) Holds(id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, asked := w.asked[id]
	_, fresh := w.fresh[id]
	_, shown := w.shown[id]
	return asked || fresh || shown
}

// IDs implements perSession.
func (w *pullWatch) IDs() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Concat(slices.Collect(maps.Keys(w.asked)), slices.Collect(maps.Keys(w.fresh)),
		slices.Collect(maps.Keys(w.shown)))
}

// kicked is the channel that wakes RunPulls.
func (w *pullWatch) kicked() chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.kick == nil {
		w.kick = make(chan struct{}, 1)
	}
	return w.kick
}

// says is what the answers that still count make of the session.
func (w *pullWatch) says(id string, now time.Time) pullSays {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.saysOf(w.asked[id], now)
}

// saysOf is says for what is asked. Callers hold mu.
func (w *pullWatch) saysOf(a pullAsks, now time.Time) pullSays {
	var out pullSays
	for _, p := range a.pulls {
		if r := w.read[pullAsk{pull: p}]; r.yes && r.holds(now) {
			out.open = append(out.open, p)
		}
	}
	out.merge = len(a.refused) > 0 && !slices.ContainsFunc(a.refused, func(p apitypes.OpenPull) bool {
		return !w.read[pullAsk{pull: p}].done
	})
	out.release = len(a.runs) > 0 && !slices.ContainsFunc(a.runs, func(q pullAsk) bool {
		r := w.read[q]
		return !r.yes || !r.holds(now)
	})
	return out
}

// again forgets which pull requests of a session are open and has GitHub asked at once: its turn ended and may
// have merged. What GitHub went past before stays so: forgotten too, each turn's end would call the owner for a moment.
func (w *pullPoller) again(id string) {
	now := w.now()
	w.mu.Lock()
	if a, ok := w.asked[id]; ok {
		a.pulls = nil
		w.asked[id], w.shown[id] = a, w.saysOf(a, now)
	}
	if w.fresh == nil {
		w.fresh = map[string]bool{}
	}
	w.fresh[id] = true
	w.mu.Unlock()
	select {
	case w.kicked() <- struct{}{}:
	default:
	}
}

// setPulls is Service.setPulls.
func (w *pullPoller) setPulls(sum *apitypes.SessionSummary) {
	if sum.Status != apitypes.SessionStatusDone || sum.Course == nil || sum.ArchivedAt != nil {
		return
	}
	says := w.says(sum.ID, w.now())
	// The course may know of a merge before GitHub is asked again.
	sum.OpenPulls = slices.DeleteFunc(says.open, func(p apitypes.OpenPull) bool {
		return slices.ContainsFunc(cyclePulls(*sum.Course), func(c apitypes.CoursePull) bool {
			return c.MergedAt != nil && c.Number == p.Number && (c.Repo == "" || c.Repo == p.Repo)
		})
	})
	w.mu.Lock()
	stuck := w.asked[sum.ID].stuck
	w.mu.Unlock()
	if (says.merge || says.release) && stuck == stuckSteps(*sum.Course) {
		sum.Overtaken = &apitypes.Overtaken{Merge: says.merge, Release: says.release}
	}
}

// cyclePulls is the pull requests of a course's cycle: one per repository when it names several, else its own.
func cyclePulls(c apitypes.Course) []apitypes.CoursePull {
	if len(c.Pulls) == 0 && c.Pull != nil {
		return []apitypes.CoursePull{*c.Pull}
	}
	return c.Pulls
}

// asksOf is what to ask GitHub about a session.
func (w *pullPoller) asksOf(ctx context.Context, se Session) (pullAsks, error) {
	var out pullAsks
	if se.Course == "" || se.ParentID != nil || se.SettledAt != nil || se.Status != string(event.SessionStatusDone) {
		return out, nil
	}
	var c apitypes.Course
	if json.Unmarshal([]byte(se.Course), &c) != nil {
		return out, nil //nolint:nilerr // a course Flow cannot read has nothing to ask about
	}
	cycle, err := w.cycleRefs(ctx, se, c)
	if err != nil {
		return out, err
	}
	out.pulls = c.Opened
	if len(c.Opened) == 0 { // a course from before it kept them
		for _, r := range cycle {
			out.pulls = append(out.pulls, r.ref)
		}
	}
	out.refused, out.runs, out.stuck = refusedPulls(c, cycle), failedRuns(c), stuckSteps(c)
	return out, nil
}

// cycleRef is a pull request of the cycle that the session has not merged, with its repository; step is the
// repository its merge step names ("": the only one).
type cycleRef struct {
	ref  apitypes.OpenPull
	step string
}

// cycleRefs is the cycle's pull requests the session has not merged; one whose repository is not known is left out.
func (w *pullPoller) cycleRefs(ctx context.Context, se Session, c apitypes.Course) ([]cycleRef, error) {
	var out []cycleRef
	for _, p := range cyclePulls(c) {
		if p.MergedAt != nil {
			continue
		}
		repo, err := w.pullRepo(ctx, se, c, p)
		if err != nil {
			return nil, err
		}
		if repo != "" {
			out = append(out, cycleRef{apitypes.OpenPull{Repo: repo, Number: p.Number}, p.Repo})
		}
	}
	return out, nil
}

// pullRepo is a pull request's repository, "" when not known. What the session created says it: the course puts one
// of a repository it does not hold in the first one's place. A course from before it kept those names none with one
// worktree, whose repository it is then.
func (w *pullPoller) pullRepo(ctx context.Context, se Session, c apitypes.Course, p apitypes.CoursePull) (
	string, error) {
	if len(c.Opened) > 0 {
		repo := ""
		for _, o := range c.Opened {
			if o.Number == p.Number && (p.Repo == "" || o.Repo == p.Repo) {
				repo = o.Repo
			}
		}
		return repo, nil
	}
	if p.Repo != "" {
		return p.Repo, nil
	}
	_, wts, err := w.workplace(ctx, se)
	if err != nil || len(wts) != 1 {
		return "", err
	}
	r, err := w.repos.Repo(ctx, wts[0].RepoID)
	return r.FullName, err
}

// refusedPulls is the pull request of each refused merge; nil when there is none, or one's is not known.
func refusedPulls(c apitypes.Course, cycle []cycleRef) []apitypes.OpenPull {
	var out []apitypes.OpenPull
	for _, st := range c.Steps {
		if st.ID != apitypes.CourseStepIdMerge || st.State != apitypes.CourseStateRefused {
			continue
		}
		i := slices.IndexFunc(cycle, func(r cycleRef) bool { return st.Repo == "" || r.step == st.Repo })
		if i < 0 {
			return nil
		}
		out = append(out, cycle[i].ref)
	}
	return out
}

// failedRuns is the run of each failed release; nil when there is none, or one's is not known.
func failedRuns(c apitypes.Course) []pullAsk {
	var out []pullAsk
	for _, st := range c.Steps {
		if st.ID != apitypes.CourseStepIdRelease || st.State != apitypes.CourseStateFailed {
			continue
		}
		rel := c.Release
		if i := slices.IndexFunc(c.Releases, func(r apitypes.CourseRelease) bool { return r.Repo == st.Repo }); i >= 0 {
			rel = &c.Releases[i]
		}
		if rel == nil || rel.Run == "" || st.At == nil {
			return nil
		}
		out = append(out, pullAsk{run: rel.Run, failed: st.At.UTC()})
	}
	return out
}

// askGitHub puts one question and is its answer; before is the last one, which holds on while GitHub gives none.
func (w *pullPoller) askGitHub(ctx context.Context, q pullAsk, before pullRead) pullRead {
	var r pullRead
	var err error
	if q.run != "" {
		r.yes, r.done, err = w.hooks().past(ctx, q.run, q.failed)
	} else {
		r.yes, r.done, err = w.hooks().state(ctx, q.pull.Repo, q.pull.Number)
	}
	now := w.now()
	if err != nil {
		w.log.Debug("asking GitHub", "repo", q.pull.Repo, "number", q.pull.Number, "workflow_run", q.run, logging.Err(err))
		before.next = now.Add(pullRetry)
		if before.failing.IsZero() {
			before.failing = now
		}
		return before
	}
	// Half of it: the next round comes pullEvery after this one began, not after this answer.
	r.at, r.next = now, now.Add(pullEvery/2)
	return r
}

// readPulls asks GitHub what is due about every session at rest and announces those it says something else of. A round
// that fails leaves the sessions whose turn ended to the next one.
func (w *pullPoller) readPulls(ctx context.Context) (err error) {
	if !w.hooks().set() {
		return nil
	}
	w.round.Lock()
	defer w.round.Unlock()
	w.mu.Lock()
	fresh, last, held := w.fresh, w.read, maps.Clone(w.asked)
	w.fresh = nil
	w.mu.Unlock()
	defer func() {
		if err == nil || len(fresh) == 0 {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		maps.Copy(fresh, w.fresh)
		w.fresh = fresh
	}()
	list, err := w.store.List(ctx, ListFilter{})
	if err != nil {
		return err
	}
	asked := map[string]pullAsks{}
	anew := map[pullAsk]bool{} // every question; true: a session that holds it had a turn since its answer
	read := map[pullAsk]pullRead{}
	for _, se := range list {
		if a, ok := held[se.ID]; ok && se.SettledAt == nil && se.Status != string(event.SessionStatusDone) {
			// In a turn: nothing to ask, but its end shows what GitHub went past before (again).
			asked[se.ID] = a
			for _, q := range a.questions() {
				if last[q].done {
					read[q] = last[q]
				}
			}
			continue
		}
		a, err := w.asksOf(ctx, se)
		if err != nil {
			return err
		}
		qs := a.questions()
		if len(qs) == 0 {
			continue
		}
		asked[se.ID] = a
		for _, q := range qs {
			anew[q] = anew[q] || fresh[se.ID]
		}
	}
	for q, again := range anew {
		before := last[q]
		if again && !before.done {
			before = pullRead{failing: before.failing}
		}
		if !again && (before.done || w.now().Before(before.next)) {
			read[q] = before
			continue
		}
		read[q] = w.askGitHub(ctx, q, before)
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	now := w.now()
	w.mu.Lock()
	before := w.shown
	for id := range w.fresh {
		// Its turn ended during this round, whose answers are from before that (again).
		if a, ok := asked[id]; ok {
			a.pulls = nil
			asked[id] = a
		}
	}
	w.asked, w.read, w.shown = asked, read, map[string]pullSays{}
	w.mu.Unlock()
	for _, se := range list {
		says := w.says(se.ID, now)
		if !says.equal(pullSays{}) {
			w.mu.Lock()
			w.shown[se.ID] = says
			w.mu.Unlock()
		}
		if !says.equal(before[se.ID]) {
			w.publish(ctx, se.ID)
		}
	}
	return nil
}

// run is RunPulls' loop.
func (w *pullPoller) run(ctx context.Context) {
	if !w.hooks().set() {
		return
	}
	t := time.NewTicker(pullEvery)
	defer t.Stop()
	for {
		if err := w.readPulls(ctx); err != nil && ctx.Err() == nil {
			w.log.Warn("reading the open pull requests", logging.Err(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-w.kicked():
		}
	}
}

// keeps is the sessions the idle rule leaves in the main list: a pull request of theirs is open, or GitHub has
// given no answer about one for less than pullDoubt.
func (w *pullPoller) keeps() []string {
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	var ids []string
	for id, a := range w.asked {
		if len(w.saysOf(a, now).open) > 0 || slices.ContainsFunc(a.pulls, func(p apitypes.OpenPull) bool {
			r := w.read[pullAsk{pull: p}]
			return !r.done && !r.failing.IsZero() && now.Sub(r.failing) <= pullDoubt
		}) {
			ids = append(ids, id)
		}
	}
	return ids
}
