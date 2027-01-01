package signals

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/runs"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/flow/internal/store"
	"github.com/trick77/flow/internal/store/storetest"
)

// fakeSessions stands in for the sessions area: a session is a row (the targets' foreign key) and a RunState the
// test sets.
type fakeSessions struct {
	st SQL

	mu     sync.Mutex
	states map[string]*sessions.RunState
	starts []sessions.SignalStart
	// createErr fails every create; created runs once the session is there and before the create answers.
	createErr error
	created   func(id string)
	// archiveErr, when set, is ArchiveUnlessLossIf's answer; archiveCalls counts its calls.
	archiveErr   error
	archiveCalls int
	archived     []string
	seen         []string
	settled      []string
	endReviews   []string
	// facts is what SignalFacts answers of every session.
	facts sessions.SignalFacts
}

func (f *fakeSessions) CreateForSignal(ctx context.Context, in sessions.SignalStart) (string, error) {
	f.mu.Lock()
	if f.createErr != nil {
		defer f.mu.Unlock()
		return "", f.createErr
	}
	id := "s-" + in.TargetID
	if _, ok := f.states[id]; !ok {
		if _, err := f.st.DB.ExecContext(ctx, `INSERT INTO sessions (id, project_id, name, title, title_source,
			provider, model, mode, branch, signal_target_id) VALUES (?, ?, ?, ?, 'parent', 'claude', 'm', 'auto', 'b', ?)`,
			id, in.ProjectID, id, in.Title, in.TargetID); err != nil {
			defer f.mu.Unlock()
			return "", err
		}
		f.states[id] = &sessions.RunState{Status: "working", TurnOpen: true, ScheduledKnown: true,
			SignalTargetID: &in.TargetID}
		f.starts = append(f.starts, in)
	}
	created := f.created
	f.mu.Unlock()
	// As the real create: the session's follower runs before the create has answered.
	if created != nil {
		created(id)
	}
	return id, nil
}

func (f *fakeSessions) SignalModel() string { return "claude-opus-5-5" }

func (f *fakeSessions) EndReviews(_ context.Context, sessionID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endReviews = append(f.endReviews, sessionID)
}

func (f *fakeSessions) SignalFacts(context.Context, string) (sessions.SignalFacts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.facts, nil
}

func (f *fakeSessions) RunState(_ context.Context, id string) (sessions.RunState, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.states[id]
	if !ok {
		return sessions.RunState{}, sessions.ErrNotFound
	}
	return *st, nil
}

func (f *fakeSessions) RecoverScheduled(context.Context, string) {}

func (f *fakeSessions) MarkAllSeen(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, id)
	return nil
}

func (f *fakeSessions) SettleIf(_ context.Context, id string, may func(sessions.RunState) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, ok := f.states[id]
	if !ok {
		return apitypes.Fail(apitypes.ErrorCodeNotFound, "")
	}
	if !may(*st) {
		return sessions.ErrKept
	}
	f.settled = append(f.settled, id)
	return nil
}

func (f *fakeSessions) ArchiveUnlessLossIf(_ context.Context, id string, may func(sessions.RunState) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archiveCalls++
	if !may(*f.states[id]) {
		return sessions.ErrKept
	}
	if f.archiveErr != nil {
		return f.archiveErr
	}
	f.states[id].Archived = true
	f.archived = append(f.archived, id)
	return nil
}

// set changes a session's state.
func (f *fakeSessions) set(id string, fn func(*sessions.RunState)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f.states[id])
}

// lost is what an archive whose check reached the sandbox and found work answers.
func lost(reachable bool) error {
	return &apitypes.Error{Code: apitypes.ErrorCodeWorkWouldBeLost,
		ArchiveCheck: &apitypes.ArchiveCheck{Reachable: reachable}}
}

type workerRig struct {
	t   *testing.T
	st  SQL
	fs  *fakeSessions
	svc *Service

	mu      sync.Mutex
	notes   []notify.Note
	events  []string
	removed []string
}

// newWorkerRig is a service on a fresh database with the projects p1 (toolkit, ship), p2 (alpha, and toolkit again:
// the older p1 holds it) and p3 (a scratch project without repositories), its clock at now inside a synctest group.
// The service reads the clock, so time goes on with time.Sleep.
func newWorkerRig(t *testing.T) *workerRig {
	t.Helper()
	st := newStore(t)
	r := &workerRig{t: t, st: st, fs: &fakeSessions{st: st, states: map[string]*sessions.RunState{}}}
	r.svc = &Service{Store: st, Sessions: r.fs, Projects: projects.SQL{DB: st.DB},
		Cost: func(context.Context, string) (*float64, error) { return ptr(0.25), nil },
		Notify: func(n notify.Note) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.notes = append(r.notes, n)
		},
		Publish: func(id string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.events = append(r.events, id)
		},
		Removed: func(id string) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.removed = append(r.removed, id)
		},
		Now: time.Now, Log: slog.New(slog.DiscardHandler)}
	return r
}

func ptr[T any](v T) *T { return &v }

// newStore is a store on a fresh database with the projects and repositories the tests push findings of.
func newStore(t *testing.T) SQL {
	t.Helper()
	db := storetest.Open(t)
	s := SQL{DB: db}
	now := time.Now()
	for _, p := range []struct{ id, name, kind string }{
		{"p1", "project p1", "standard"}, {"p2", "project p2", "standard"}, {"p3", "project p3", "scratch"},
	} {
		at := store.Format(now.Add(-3 * time.Hour))
		switch p.id {
		case "p2":
			at = store.Format(now.Add(-2 * time.Hour))
		case "p3":
			at = store.Format(now.Add(-time.Hour))
		}
		if _, err := db.ExecContext(t.Context(), `INSERT INTO projects (id, name, dir, kind, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?)`, p.id, p.name, p.id, p.kind, at, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range []struct{ id, project, name string }{
		{"r1", "p1", "trick77/toolkit"}, {"r2", "p1", "trick77/ship"},
		{"r3", "p2", "dev/alpha"}, {"r4", "p2", "trick77/toolkit"},
	} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO project_repos (id, project_id, full_name,
			default_branch, position) VALUES (?, ?, ?, 'master', 0)`, r.id, r.project, r.name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO mcp_servers (id, name, url, created_at, updated_at)
		VALUES ('m1', 'radar', 'https://mcp.example/radar', ?, ?)`, store.Format(now), store.Format(now)); err != nil {
		t.Fatal(err)
	}
	return s
}

// finding is one finding of a push as Radar sends it.
func finding(repo, vuln string) apitypes.RadarFinding {
	return apitypes.RadarFinding{Repo: repo, Image: "img", ProductID: "p", VulnID: vuln, Level: "now",
		Triggers: []string{"kev"}, Ecosystem: "npm", Package: "pkg", Version: "1.0.0", FixedIn: "1.0.1",
		Running: "1.0.0", URL: "https://radar/" + vuln}
}

// push is one delivery of the findings.
func (r *workerRig) push(key string, findings ...apitypes.RadarFinding) {
	r.t.Helper()
	if err := r.svc.Ingest(r.t.Context(), key, []byte(`{"schema":1}`), apitypes.RadarPush{Schema: 1,
		Findings: findings}); err != nil {
		r.t.Fatal(err)
	}
}

// pass is one look of the worker.
func (r *workerRig) pass() {
	r.t.Helper()
	if err := r.svc.pass(r.t.Context()); err != nil {
		r.t.Fatalf("pass: %v", err)
	}
}

// advance moves the clock on.
func (r *workerRig) advance(d time.Duration) {
	r.t.Helper()
	time.Sleep(d)
	synctest.Wait()
}

// sent takes the notes sent since the last call.
func (r *workerRig) sent() []notify.Note {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.notes
	r.notes = nil
	return out
}

// published takes the ids published since the last call.
func (r *workerRig) published() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.events
	r.events = nil
	return out
}

// targets are every signal of the repository, oldest push first (the spelling of the push it came in does not
// matter).
func (r *workerRig) targets(repo string) []Target {
	r.t.Helper()
	list, err := r.st.Targets(r.t.Context(), FilterAll)
	if err != nil {
		r.t.Fatal(err)
	}
	slices.Reverse(list)
	return slices.DeleteFunc(list, func(t Target) bool { return !strings.EqualFold(t.Repo, repo) })
}

// only is the one signal of the repository.
func (r *workerRig) only(repo string) Target {
	r.t.Helper()
	list := r.targets(repo)
	if len(list) != 1 {
		r.t.Fatalf("%d signals of %s, want 1", len(list), repo)
	}
	return list[0]
}

func (r *workerRig) target(id string) Target {
	r.t.Helper()
	t, err := r.st.Target(r.t.Context(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return t
}

// findings are the findings of a target, by vulnerability id.
func (r *workerRig) findings(id string) []Finding {
	r.t.Helper()
	byTarget, err := r.st.Findings(r.t.Context(), []string{id})
	if err != nil {
		r.t.Fatal(err)
	}
	return byTarget[id]
}

// end has the session of a target finish its turn at the clock's time, as status.
func (r *workerRig) end(t Target, status string) {
	r.t.Helper()
	if t.SessionID == nil {
		r.t.Fatalf("signal %s has no session", t.ID)
	}
	at := time.Now()
	r.fs.set(*t.SessionID, func(st *sessions.RunState) {
		st.Status, st.StatusAt, st.TurnOpen, st.Waiting = status, at, false, false
	})
}

// endQuiet is end with the done wait over.
func (r *workerRig) endQuiet(t Target, status string) {
	r.t.Helper()
	r.end(t, status)
	r.advance(runs.DoneQuiet)
}

func (r *workerRig) report(t Target, outcome, summary string) {
	r.t.Helper()
	if err := r.svc.Report(r.t.Context(), *t.SessionID, outcome, summary); err != nil {
		r.t.Fatal(err)
	}
}

// Every end of a run tells the owner: what the agent reported of a changed one, why a failed or unreported one
// failed. Nothing is not told. The session of a changed run is set aside and seen, a nothing one archived and seen.
func TestPass_changed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		if err := r.st.SetShip(t.Context(), "p1", true); err != nil {
			t.Fatal(err)
		}
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.pass()
		one := r.only("trick77/toolkit")
		if one.Status != StatusRunning || one.SessionID == nil || !one.Ship {
			t.Fatalf("started as %+v", one)
		}
		r.report(one, OutcomeChanged, "Merged the fix.")
		r.svc.Deployed(t.Context(), *one.SessionID)
		r.advance(time.Minute)
		r.endQuiet(one, "done")
		r.pass()
		got := r.target(one.ID)
		if got.Status != StatusChanged || got.DeployedAt == nil || got.CostUSD == nil ||
			got.DurationMs == nil || got.FinishedAt == nil {
			t.Fatalf("ended as %+v", got)
		}
		if notes := r.sent(); len(notes) != 1 || notes[0].Kind != notify.KindTurnDone ||
			notes[0].Body != "Merged the fix." || notes[0].URL != "/session/"+*one.SessionID {
			t.Fatalf("notes %+v, want the done note with the sentence", notes)
		}
		if !slices.Equal(r.fs.settled, []string{*one.SessionID}) || len(r.fs.archived) != 0 ||
			!slices.Contains(r.fs.seen, *one.SessionID) {
			t.Errorf("settled %v, archived %v, seen %v", r.fs.settled, r.fs.archived, r.fs.seen)
		}
		if !slices.Equal(r.fs.endReviews, []string{*one.SessionID}) {
			t.Errorf("reviews ended of %v", r.fs.endReviews)
		}
		// Nothing left to do: a later pass tells nothing again.
		r.pass()
		if n := r.sent(); len(n) != 0 {
			t.Errorf("a later pass sent %d notes", len(n))
		}
	})
}

// Under the project's standing word a merge without the deploy Flow saw counts as failed, whatever the agent says;
// the owner is told why.
func TestPass_changedWithoutDeploy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		if err := r.st.SetShip(t.Context(), "p1", true); err != nil {
			t.Fatal(err)
		}
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.pass()
		one := r.only("trick77/toolkit")
		r.report(one, OutcomeChanged, "Merged and deployed.")
		r.endQuiet(one, "done")
		r.pass()
		got := r.target(one.ID)
		if got.Status != StatusFailed || got.Error != CodeNotDeployed {
			t.Fatalf("ended as %+v, want %s %q", got, StatusFailed, CodeNotDeployed)
		}
		if notes := r.sent(); len(notes) != 1 || notes[0].Kind != notify.KindTurnFailed ||
			notes[0].Body != "The signal run failed: merged, not deployed" {
			t.Fatalf("notes %+v", notes)
		}
	})
}

// A run that reports nothing has its session archived and seen, and nobody is told.
func TestPass_nothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.pass()
		one := r.only("trick77/toolkit")
		r.report(one, OutcomeNothing, "Already fixed.")
		r.endQuiet(one, "done")
		r.pass()
		if got := r.target(one.ID); got.Status != StatusNothing {
			t.Fatalf("ended as %+v", got)
		}
		if !slices.Equal(r.fs.archived, []string{*one.SessionID}) || !slices.Contains(r.fs.seen, *one.SessionID) {
			t.Errorf("archived %v, seen %v", r.fs.archived, r.fs.seen)
		}
		if notes := r.sent(); len(notes) != 0 {
			t.Errorf("notes %+v, want none", notes)
		}
	})
}

// A run that ends without a report is unreported, counts on Signals and tells the owner why.
func TestPass_unreported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.pass()
		one := r.only("trick77/toolkit")
		r.endQuiet(one, "done")
		r.pass()
		got := r.target(one.ID)
		if got.Status != StatusUnreported || got.Error != "" {
			t.Fatalf("ended as %+v", got)
		}
		if notes := r.sent(); len(notes) != 1 || notes[0].Kind != notify.KindTurnFailed ||
			notes[0].Body != "The signal run failed: ended without a report" {
			t.Fatalf("notes %+v", notes)
		}
		if d := r.signal(t, one.ID); !d.Signal.Attention {
			t.Error("an unreported run does not count on Signals")
		}
	})
}

// A failed session fails its target with the turn's code; a session the owner took away ends it unreported as
// session_removed, without a note.
func TestPass_sessionFailedAndGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.svc.Parallel = 2
		r.push("k1", finding("trick77/toolkit", "CVE-1"), finding("trick77/ship", "CVE-2"))
		r.pass()
		toolkit, ship := r.only("trick77/toolkit"), r.only("trick77/ship")
		r.report(toolkit, OutcomeChanged, "Merged.")
		r.endQuiet(toolkit, "failed")
		r.fs.mu.Lock()
		delete(r.fs.states, *ship.SessionID)
		r.fs.mu.Unlock()
		r.pass()
		if got := r.target(toolkit.ID); got.Status != StatusFailed || got.Error != CodeSessionFailed {
			t.Fatalf("failed session: %+v", got)
		}
		if got := r.target(ship.ID); got.Status != StatusUnreported || got.Error != CodeSessionRemoved {
			t.Fatalf("removed session: %+v", got)
		}
		if notes := r.sent(); len(notes) != 1 || notes[0].Kind != notify.KindTurnFailed {
			t.Errorf("notes %+v, want the failed one alone", notes)
		}
	})
}

// A run that works past RunMax counts as failed and is left alone.
func TestPass_timeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.pass()
		one := r.only("trick77/toolkit")
		r.advance(DefaultRunMax)
		r.pass()
		got := r.target(one.ID)
		if got.Status != StatusFailed || got.Error != CodeTimeout {
			t.Fatalf("ended as %+v, want %s %q", got, StatusFailed, CodeTimeout)
		}
		if notes := r.sent(); len(notes) != 1 || notes[0].Kind != notify.KindTurnFailed {
			t.Fatalf("notes %+v", notes)
		}
		if len(r.fs.archived) != 0 {
			t.Error("the stuck session was touched")
		}
	})
}

// A session that waits for the owner holds no slot: a third target starts beside the two that run.
func TestPass_waitingHoldsNoSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"), finding("trick77/ship", "CVE-2"),
			finding("dev/alpha", "CVE-3"))
		r.pass()
		toolkit, ship, alpha := r.only("trick77/toolkit"), r.only("trick77/ship"), r.only("dev/alpha")
		if toolkit.Status != StatusRunning || ship.Status != StatusRunning || alpha.Status != StatusPending {
			t.Fatalf("after the first pass: %s %s %s", toolkit.Status, ship.Status, alpha.Status)
		}
		r.fs.set(*toolkit.SessionID, func(st *sessions.RunState) { st.Status, st.Waiting = "question", true })
		r.pass()
		if got := r.target(alpha.ID); got.Status != StatusRunning {
			t.Fatalf("with one waiting: %+v", got)
		}
		if len(r.fs.starts) != 3 {
			t.Errorf("%d sessions started, want 3", len(r.fs.starts))
		}
	})
}

// endsMeanwhile runs read after each read of a session's facts, before the caller has them.
type endsMeanwhile struct {
	*fakeSessions
	read func(id string)
}

func (f endsMeanwhile) SignalFacts(ctx context.Context, id string) (sessions.SignalFacts, error) {
	out, err := f.fakeSessions.SignalFacts(ctx, id)
	f.read(id)
	return out, err
}

// A target that ends while the pass reads its progress leaves no shown state behind, and one that goes on keeps its.
func TestPass_endedTargetLeavesNoShownState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"), finding("dev/alpha", "CVE-2"))
		r.pass()
		one, two := r.only("trick77/toolkit"), r.only("dev/alpha")
		r.svc.Sessions = endsMeanwhile{r.fs, func(id string) {
			if id == *one.SessionID {
				r.fs.set(id, func(st *sessions.RunState) { st.Status, st.TurnOpen = "failed", false })
				r.svc.SessionEnded(t.Context(), id, true, "provider_error")
			}
		}}
		r.pass()
		if got := r.target(one.ID); got.Status != StatusFailed {
			t.Fatalf("the target did not end: %+v", got)
		}
		r.svc.mu.Lock()
		defer r.svc.mu.Unlock()
		if _, ok := r.svc.shown[two.ID]; !ok || len(r.svc.shown) != 1 {
			t.Errorf("shown state of %v, want the running target %s alone", r.svc.shown, two.ID)
		}
	})
}

// A failed run's finalize ends the plan review sessions of its session too.
func TestFinalize_endsReviews(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.pass()
		one := r.only("trick77/toolkit")
		r.endQuiet(one, "failed")
		r.pass()
		if got := r.target(one.ID); got.Status != StatusFailed {
			t.Fatalf("ended as %s, want %s", got.Status, StatusFailed)
		}
		if !slices.Equal(r.fs.endReviews, []string{*one.SessionID}) {
			t.Errorf("reviews ended of %v, want %s", r.fs.endReviews, *one.SessionID)
		}
	})
}

// Active tells Flow's auto-update whether a signal works now: a target waiting for its session or holding its slot
// says yes, one whose session waits on the owner and no target at all say no.
func TestActive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		active := func(want bool) {
			t.Helper()
			got, err := r.svc.Active(t.Context())
			if err != nil || got != want {
				t.Errorf("Active = %t, %v; want %t", got, err, want)
			}
		}
		active(false)
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		active(true) // a pending target waits for its session
		r.pass()
		active(true) // its session runs and holds the slot
		one := r.only("trick77/toolkit")
		r.fs.set(*one.SessionID, func(st *sessions.RunState) { st.Waiting = true })
		active(false) // the session waits for the owner, its slot free
	})
}

// signal is one signal as the page shows it.
func (r *workerRig) signal(t *testing.T, id string) apitypes.SignalDetail {
	t.Helper()
	d, err := r.svc.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// The session a target starts gets the title and the prompt the signals make of its findings, and only its
// repository.
func TestStart_titleAndPrompt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.push("k1", finding("trick77/toolkit", "CVE-1"), finding("trick77/toolkit", "CVE-2"))
		r.push("k2", finding("Trick77/Toolkit", "CVE-3"))
		r.pass()
		if len(r.fs.starts) != 1 {
			t.Fatalf("%d sessions started", len(r.fs.starts))
		}
		in := r.fs.starts[0]
		if in.ProjectID != "p1" || in.RepoID != "r1" || in.Title != "Radar: trick77/toolkit CVE-1 +2" {
			t.Errorf("started as %+v", in)
		}
		if !strings.Contains(in.Prompt, "trick77/toolkit") || !strings.Contains(in.Prompt, "CVE-3") ||
			!strings.Contains(in.Prompt, "(directory `toolkit`)") {
			t.Errorf("prompt %q", in.Prompt)
		}
		if got := r.only("trick77/toolkit"); got.ProjectName != "project p1" {
			t.Errorf("target's project name %q", got.ProjectName)
		}
	})
}

// A finding whose push arrives while the session is being created missed the prompt and waits in a follow-up of its
// own: the prompt never carries it and no finding is lost. Both targets are published.
func TestStart_followUpForLateFindings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		r.fs.created = func(string) { r.push("k2", finding("trick77/toolkit", "CVE-2")) }
		r.push("k1", finding("trick77/toolkit", "CVE-1"))
		r.published()
		r.pass()
		all := r.targets("trick77/toolkit")
		if len(all) != 2 {
			t.Fatalf("%d targets, want the started one and its follow-up", len(all))
		}
		started, follow := all[0], all[1]
		if started.Status != StatusRunning || follow.Status != StatusPending ||
			(follow.ProjectID == nil || *follow.ProjectID != *started.ProjectID) {
			t.Fatalf("started %+v, follow-up %+v", started, follow)
		}
		if got := r.findings(started.ID); len(got) != 1 || got[0].VulnID != "CVE-1" {
			t.Errorf("findings of the started target %+v, want the prompt's one", got)
		}
		if got := r.findings(follow.ID); len(got) != 1 || got[0].VulnID != "CVE-2" {
			t.Errorf("findings of the follow-up %+v, want the late one", got)
		}
		if in := r.fs.starts[0]; !strings.Contains(in.Prompt, "CVE-1") || strings.Contains(in.Prompt, "CVE-2") {
			t.Errorf("the prompt carried the late finding: %q", in.Prompt)
		}
		if got := r.published(); !slices.Contains(got, started.ID) || !slices.Contains(got, follow.ID) {
			t.Errorf("published %v, want both targets", got)
		}
		// The follow-up starts when the run ended, with the late finding alone.
		r.report(started, OutcomeNothing, "Nothing to do.")
		r.endQuiet(started, "done")
		r.pass()
		if len(r.fs.starts) != 2 || r.target(follow.ID).Status != StatusRunning {
			t.Errorf("%d starts, follow-up %+v", len(r.fs.starts), r.target(follow.ID))
		}
	})
}

// A finding that joins a target whose session has its prompt already goes to a follow-up too when the start was cut off
// before the target ran, and when the first turn ended before the create answered.
func TestStart_followUpWhenTheStartDidNotFinish(t *testing.T) {
	for name, start := range map[string]func(*testing.T, *workerRig){
		"start cut off after the create": func(t *testing.T, r *workerRig) {
			if _, err := r.st.DB.ExecContext(t.Context(), `CREATE TRIGGER stop BEFORE UPDATE OF status ON signal_targets
				WHEN new.status = 'running' BEGIN SELECT RAISE(ABORT, 'Flow stops here'); END`); err != nil {
				t.Fatal(err)
			}
			if err := r.svc.pass(t.Context()); err == nil {
				t.Fatal("the start was not cut off")
			}
			if _, err := r.st.DB.ExecContext(t.Context(), `DROP TRIGGER stop`); err != nil {
				t.Fatal(err)
			}
			r.push("k2", finding("trick77/toolkit", "CVE-3"))
			r.pass()
		},
		"first turn over before the create answered": func(t *testing.T, r *workerRig) {
			r.fs.created = func(id string) {
				r.fs.created = nil
				r.push("k2", finding("trick77/toolkit", "CVE-3"))
				r.fs.set(id, func(st *sessions.RunState) { st.Status, st.TurnOpen = "failed", false })
				r.svc.SessionEnded(t.Context(), id, true, "provider_error")
			}
			r.pass()
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newWorkerRig(t)
				r.push("k1", finding("trick77/toolkit", "CVE-1"), finding("trick77/toolkit", "CVE-2"))
				start(t, r)
				all := r.targets("trick77/toolkit")
				if len(all) != 2 {
					t.Fatalf("%d targets, want the started one and its follow-up", len(all))
				}
				if got := r.findings(all[0].ID); len(got) != 2 || got[0].VulnID != "CVE-1" || got[1].VulnID != "CVE-2" {
					t.Errorf("findings of the started target %+v, want the prompt's two", got)
				}
				if got := r.findings(all[1].ID); len(got) != 1 || got[0].VulnID != "CVE-3" {
					t.Errorf("findings of the follow-up %+v, want the late one", got)
				}
				if got := r.published(); !slices.Contains(got, all[1].ID) {
					t.Errorf("published %v, want the follow-up", got)
				}
			})
		})
	}
}

// More findings than a message holds go out over several runs, one after the other: every prompt is one a session
// takes, and every finding is in exactly one.
func TestStart_splitsWhatNoMessageHolds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWorkerRig(t)
		var all []apitypes.RadarFinding
		for i := range 300 {
			f := finding("trick77/toolkit", "CVE-"+strconv.Itoa(i))
			f.URL = "https://radar/" + strings.Repeat("a", 1900)
			all = append(all, f)
		}
		r.push("k1", all...)
		const want = 3
		for range want {
			r.pass()
			last := r.targets("trick77/toolkit")
			i := slices.IndexFunc(last, func(tg Target) bool { return tg.Status == StatusRunning })
			if i < 0 {
				t.Fatalf("nothing runs after %d starts: %+v", len(r.fs.starts), last)
			}
			r.report(last[i], OutcomeNothing, "All fixed already.")
			r.endQuiet(last[i], "done")
		}
		r.pass()
		if len(r.fs.starts) != want {
			t.Fatalf("%d sessions started, want %d", len(r.fs.starts), want)
		}
		in := map[string]int{}
		for i, s := range r.fs.starts {
			if field, ok := sessions.ValidMessage(sessions.SignalClientID(s.TargetID), s.Prompt); !ok {
				t.Errorf("start %d: no session takes its prompt (%s, %d bytes)", i, field, len(s.Prompt))
			}
			for _, f := range all {
				in[f.VulnID] += strings.Count(s.Prompt, "| "+f.VulnID+" |")
			}
		}
		for _, f := range all {
			if in[f.VulnID] != 1 {
				t.Errorf("%s is in %d prompts, want 1", f.VulnID, in[f.VulnID])
			}
		}
	})
}

// What the work behind a report of nothing says the run really did: under the project's standing word without the
// deploy Flow saw it is `failed` "reported nothing, left work" (counting for attention), with that word and its
// deploy or without the word it is `changed`.
func TestArchive_flipFollowsTheWork(t *testing.T) {
	for _, tc := range []struct {
		name           string
		ship, deployed bool
		status, code   string
		attention      bool
	}{
		{"standing word, no deploy", true, false, StatusFailed, CodeLeftWork, true},
		{"standing word, deployed", true, true, StatusChanged, "", false},
		{"no standing word", false, false, StatusChanged, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newWorkerRig(t)
				if tc.ship {
					if err := r.st.SetShip(t.Context(), "p1", true); err != nil {
						t.Fatal(err)
					}
				}
				r.push("k1", finding("trick77/toolkit", "CVE-1"))
				r.pass()
				one := r.only("trick77/toolkit")
				if tc.deployed {
					r.svc.Deployed(t.Context(), *one.SessionID)
				}
				r.report(one, OutcomeNothing, "Nothing to do.")
				r.fs.archiveErr = lost(true) // the archive check finds work: the report was wrong
				r.endQuiet(one, "done")
				r.pass()
				got := r.target(one.ID)
				if got.Status != tc.status || got.Error != tc.code || got.ArchivePending {
					t.Fatalf("flipped to %+v, want %s %q", got, tc.status, tc.code)
				}
				notes := r.sent()
				want := notify.KindTurnDone
				if tc.status == StatusFailed {
					want = notify.KindTurnFailed
				}
				if len(notes) != 1 || notes[0].Kind != want {
					t.Fatalf("notes %+v, want one of %s", notes, want)
				}
				d := r.signal(t, one.ID)
				if d.Signal.Attention != tc.attention {
					t.Errorf("attention %t, want %t (%+v)", d.Signal.Attention, tc.attention, d.Signal)
				}
				if tc.status == StatusChanged {
					if !slices.Equal(r.fs.settled, []string{*one.SessionID}) {
						t.Errorf("settled %v", r.fs.settled)
					}
				} else if len(r.fs.settled) != 0 {
					t.Errorf("settled %v, want a failed run left in the main list", r.fs.settled)
				}
			})
		})
	}
}
