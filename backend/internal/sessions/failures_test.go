package sessions

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/logtest"
)

// errDown is what a broken store or flowd answers with; its text is looked for in the log line.
var errDown = errors.New("no answer: down for the test")

// brokenStore is a session store whose methods named in fail answer errDown and write nothing.
type brokenStore struct {
	Store
	fail map[string]bool
	// lostID, when set, is the only session Get fails for.
	lostID string
}

// breakStore has r's store fail in methods from now on.
func breakStore(r *rig, methods ...string) *brokenStore {
	b := &brokenStore{Store: r.svc.Store, fail: map[string]bool{}}
	for _, m := range methods {
		b.fail[m] = true
	}
	r.svc.Store = b
	return b
}

func (b *brokenStore) err(method string) error {
	if b.fail[method] {
		return errDown
	}
	return nil
}

func (b *brokenStore) Get(ctx context.Context, id string) (Session, error) {
	if b.fail["Get"] && (b.lostID == "" || b.lostID == id) {
		return Session{}, errDown
	}
	return b.Store.Get(ctx, id)
}

func (b *brokenStore) List(ctx context.Context, f ListFilter) ([]Session, error) {
	if err := b.err("List"); err != nil {
		return nil, err
	}
	return b.Store.List(ctx, f)
}

func (b *brokenStore) RevisionsDue(ctx context.Context) ([]Session, error) {
	if err := b.err("RevisionsDue"); err != nil {
		return nil, err
	}
	return b.Store.RevisionsDue(ctx)
}

func (b *brokenStore) RevisionSent(ctx context.Context, id string, at time.Time) error {
	if err := b.err("RevisionSent"); err != nil {
		return err
	}
	return b.Store.RevisionSent(ctx, id, at)
}

func (b *brokenStore) Update(ctx context.Context, id string, p Patch) error {
	if err := b.err("Update"); err != nil {
		return err
	}
	return b.Store.Update(ctx, id, p)
}

func (b *brokenStore) HelperTitle(ctx context.Context, id, title string) (bool, error) {
	if err := b.err("HelperTitle"); err != nil {
		return false, err
	}
	return b.Store.HelperTitle(ctx, id, title)
}

func (b *brokenStore) EndTitlePending(ctx context.Context, id string) (bool, error) {
	if err := b.err("EndTitlePending"); err != nil {
		return false, err
	}
	return b.Store.EndTitlePending(ctx, id)
}

func (b *brokenStore) ApplyMirror(ctx context.Context, id string, m Mirror) error {
	if err := b.err("ApplyMirror"); err != nil {
		return err
	}
	return b.Store.ApplyMirror(ctx, id, m)
}

func (b *brokenStore) Unreported(ctx context.Context) ([]Session, error) {
	if err := b.err("Unreported"); err != nil {
		return nil, err
	}
	return b.Store.Unreported(ctx)
}

func (b *brokenStore) StuckReviews(ctx context.Context) ([]Session, error) {
	if err := b.err("StuckReviews"); err != nil {
		return nil, err
	}
	return b.Store.StuckReviews(ctx)
}

func (b *brokenStore) MarkReported(ctx context.Context, id string, seq int64) error {
	if err := b.err("MarkReported"); err != nil {
		return err
	}
	return b.Store.MarkReported(ctx, id, seq)
}

func (b *brokenStore) AddDeploy(ctx context.Context, sessionID string, d OwnDeploy) error {
	if err := b.err("AddDeploy"); err != nil {
		return err
	}
	return b.Store.AddDeploy(ctx, sessionID, d)
}

func (b *brokenStore) Deploys(ctx context.Context, sessionID string) ([]OwnDeploy, error) {
	if err := b.err("Deploys"); err != nil {
		return nil, err
	}
	return b.Store.Deploys(ctx, sessionID)
}

func (b *brokenStore) DropDeploys(ctx context.Context, sessionID string) error {
	if err := b.err("DropDeploys"); err != nil {
		return err
	}
	return b.Store.DropDeploys(ctx, sessionID)
}

func (b *brokenStore) DropRequest(ctx context.Context, id string) error {
	if err := b.err("DropRequest"); err != nil {
		return err
	}
	return b.Store.DropRequest(ctx, id)
}

func (b *brokenStore) RequestsSince(ctx context.Context, from string, since time.Time) (int, error) {
	if err := b.err("RequestsSince"); err != nil {
		return 0, err
	}
	return b.Store.RequestsSince(ctx, from, since)
}

func (b *brokenStore) StartRequest(ctx context.Context, id string, seq int64) error {
	if err := b.err("StartRequest"); err != nil {
		return err
	}
	return b.Store.StartRequest(ctx, id, seq)
}

func (b *brokenStore) FailRequestsTo(ctx context.Context, to, reply string) (int, error) {
	if err := b.err("FailRequestsTo"); err != nil {
		return 0, err
	}
	return b.Store.FailRequestsTo(ctx, to, reply)
}

func (b *brokenStore) StaleRequests(ctx context.Context, before time.Time) ([]Request, error) {
	if err := b.err("StaleRequests"); err != nil {
		return nil, err
	}
	return b.Store.StaleRequests(ctx, before)
}

func (b *brokenStore) RequestsDue(ctx context.Context) ([]Request, error) {
	if err := b.err("RequestsDue"); err != nil {
		return nil, err
	}
	return b.Store.RequestsDue(ctx)
}

func (b *brokenStore) MarkSeen(ctx context.Context, id string, seq int64) error {
	if err := b.err("MarkSeen"); err != nil {
		return err
	}
	return b.Store.MarkSeen(ctx, id, seq)
}

func (b *brokenStore) OwnerAsked(ctx context.Context, id string, seq int64) error {
	if err := b.err("OwnerAsked"); err != nil {
		return err
	}
	return b.Store.OwnerAsked(ctx, id, seq)
}

func (b *brokenStore) SettleIdle(ctx context.Context, before, now time.Time, keep []string) ([]string, error) {
	if err := b.err("SettleIdle"); err != nil {
		return nil, err
	}
	return b.Store.SettleIdle(ctx, before, now, keep)
}

func (b *brokenStore) End(ctx context.Context, id string) error {
	if err := b.err("End"); err != nil {
		return err
	}
	return b.Store.End(ctx, id)
}

func (b *brokenStore) CloseRecap(ctx context.Context, id string) error {
	if err := b.err("CloseRecap"); err != nil {
		return err
	}
	return b.Store.CloseRecap(ctx, id)
}

func (b *brokenStore) CleanedUp(ctx context.Context, id string) error {
	if err := b.err("CleanedUp"); err != nil {
		return err
	}
	return b.Store.CleanedUp(ctx, id)
}

func (b *brokenStore) CleanupAgain(ctx context.Context, id string) error {
	if err := b.err("CleanupAgain"); err != nil {
		return err
	}
	return b.Store.CleanupAgain(ctx, id)
}

func (b *brokenStore) LogsDue(ctx context.Context, limit int, recapsOff bool) ([]Session, error) {
	if err := b.err("LogsDue"); err != nil {
		return nil, err
	}
	return b.Store.LogsDue(ctx, limit, recapsOff)
}

func (b *brokenStore) LogDropped(ctx context.Context, id string) error {
	if err := b.err("LogDropped"); err != nil {
		return err
	}
	return b.Store.LogDropped(ctx, id)
}

func (b *brokenStore) Delete(ctx context.Context, id string) error {
	if err := b.err("Delete"); err != nil {
		return err
	}
	return b.Store.Delete(ctx, id)
}

func (b *brokenStore) RecapDue(ctx context.Context, quietBefore, pendingBefore time.Time) ([]Session, error) {
	if err := b.err("RecapDue"); err != nil {
		return nil, err
	}
	return b.Store.RecapDue(ctx, quietBefore, pendingBefore)
}

func (b *brokenStore) Worktrees(ctx context.Context, id string) ([]Worktree, error) {
	if err := b.err("Worktrees"); err != nil {
		return nil, err
	}
	return b.Store.Worktrees(ctx, id)
}

func (b *brokenStore) SetBranches(ctx context.Context, id, branch string, byPath map[string]string) (bool, error) {
	if err := b.err("SetBranches"); err != nil {
		return false, err
	}
	return b.Store.SetBranches(ctx, id, branch, byPath)
}

func (b *brokenStore) Branches(ctx context.Context, projectID string) ([]string, error) {
	if err := b.err("Branches"); err != nil {
		return nil, err
	}
	return b.Store.Branches(ctx, projectID)
}

func (b *brokenStore) DropPendingSettings(ctx context.Context, id, cmdID string) error {
	if err := b.err("DropPendingSettings"); err != nil {
		return err
	}
	return b.Store.DropPendingSettings(ctx, id, cmdID)
}

// brokenAPI is a flowd whose calls named in fail are answered with their error and do nothing.
type brokenAPI struct {
	flowdproto.API
	fail map[string]error
	// refuse is the only command kind Command fails for ("": every one).
	refuse event.CommandKind
	// state, when set, changes what Session answers.
	state func(*flowdproto.SessionState)
	// calls counts the failed calls by name.
	calls map[string]int
}

// breakAPI has r's flowd fail in calls from now on, with errDown wrapped in as when that is not nil.
func breakAPI(r *rig, as error, calls ...string) *brokenAPI {
	err := errDown
	if as != nil {
		err = fmt.Errorf("%w: %w", as, errDown)
	}
	b := &brokenAPI{API: r.sb.api, fail: map[string]error{}, calls: map[string]int{}}
	for _, c := range calls {
		b.fail[c] = err
	}
	r.svc.Sandboxes = &fakeSandboxesAPI{api: b}
	return b
}

func (b *brokenAPI) err(call string) error {
	if err := b.fail[call]; err != nil {
		b.calls[call]++
		return err
	}
	return nil
}

func (b *brokenAPI) Hello(ctx context.Context) (flowdproto.Hello, error) {
	if err := b.err("Hello"); err != nil {
		return flowdproto.Hello{}, err
	}
	return b.API.Hello(ctx)
}

func (b *brokenAPI) EnsureSession(ctx context.Context, s flowdproto.SessionSpec) (flowdproto.SessionState, error) {
	if err := b.err("EnsureSession"); err != nil {
		return flowdproto.SessionState{}, err
	}
	return b.API.EnsureSession(ctx, s)
}

func (b *brokenAPI) Session(ctx context.Context, id string) (flowdproto.SessionState, error) {
	if err := b.err("Session"); err != nil {
		return flowdproto.SessionState{}, err
	}
	st, err := b.API.Session(ctx, id)
	if b.state != nil {
		b.state(&st)
	}
	return st, err
}

func (b *brokenAPI) StopSession(ctx context.Context, id string, remove bool) error {
	if err := b.err("StopSession"); err != nil {
		return err
	}
	return b.API.StopSession(ctx, id, remove)
}

func (b *brokenAPI) RenameBranch(ctx context.Context, id string, n flowdproto.BranchRename) (
	flowdproto.BranchRenamed, error) {
	if err := b.err("RenameBranch"); err != nil {
		return flowdproto.BranchRenamed{}, err
	}
	return b.API.RenameBranch(ctx, id, n)
}

func (b *brokenAPI) DropSessionLog(ctx context.Context, id string, h flowdproto.SessionHistory) error {
	if err := b.err("DropSessionLog"); err != nil {
		return err
	}
	return b.API.DropSessionLog(ctx, id, h)
}

func (b *brokenAPI) Command(ctx context.Context, c event.Command) (flowdproto.CommandResult, error) {
	if b.refuse == "" || b.refuse == c.Kind {
		if err := b.err("Command"); err != nil {
			return flowdproto.CommandResult{}, err
		}
	}
	return b.API.Command(ctx, c)
}

func (b *brokenAPI) Events(ctx context.Context, id string, after int64) iter.Seq2[event.Event, error] {
	if err := b.err("Events"); err != nil {
		return func(yield func(event.Event, error) bool) { yield(event.Event{}, err) }
	}
	return b.API.Events(ctx, id, after)
}

// failure is a call that fails on the way: run sets it up, makes it and checks what state it leaves; the log then
// holds one line of level and msg with the attributes run returns, its err being errDown unless they name another.
type failure struct {
	name  string
	level slog.Level
	msg   string
	run   func(t *testing.T, r *rig) []string
}

func testFailures(t *testing.T, cases []failure) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel() // each case migrates a database of its own, seconds under -race
			r := newRig(t)
			log, lines := logtest.New()
			r.svc.Log = log
			kv := tc.run(t, r)
			if !slices.Contains(kv, "err") {
				kv = append(kv, "err", errDown.Error())
			}
			lines.Want(t, tc.level, tc.msg, kv...)
		})
	}
}

// archivedRow is a session whose host is gone and whose row is archived, its log due to be dropped.
func archivedRow(t *testing.T, r *rig) string {
	t.Helper()
	id := newSession(t, r)
	if err := errors.Join(r.sb.api.StopSession(t.Context(), id, true), r.svc.Store.Archive(t.Context(), id, false),
		r.svc.Store.CloseRecap(t.Context(), id)); err != nil {
		t.Fatal(err)
	}
	return id
}

// setMirror writes a row's state as the mirror does.
func setMirror(t *testing.T, r *rig, id string, m Mirror) {
	t.Helper()
	if err := r.svc.Store.ApplyMirror(t.Context(), id, m); err != nil {
		t.Fatal(err)
	}
}

// An archive goes through whatever fails beside it; what did not get done stays marked as due.
func TestFailures_archive(t *testing.T) {
	isArchived := func(t *testing.T, r *rig, id string) Session {
		t.Helper()
		se := row(t, r, id)
		if se.ArchivedAt == nil {
			t.Error("not archived")
		}
		return se
	}
	testFailures(t, []failure{
		{"open plan's host does not start", slog.LevelWarn,
			"starting a host to close an archived session's plan or question: left open in its log",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				api := breakAPI(r, nil, "EnsureSession")
				api.state = func(st *flowdproto.SessionState) {
					st.Status, st.Unit = event.SessionStatusPlan, flowdproto.UnitInactive
				}
				if err := r.svc.Archive(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				if se := isArchived(t, r, id); se.Status != "done" || se.WaitingFor != "" {
					t.Errorf("status %s, waiting for %q", se.Status, se.WaitingFor)
				}
				return []string{"session", id}
			}},
		{"leftovers after the loss check", slog.LevelWarn,
			"archived session's cleanup incomplete, retried at the next sandbox start",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				r.svc.Sandboxes = &fakeSandboxesAPI{api: removeFails{API: r.sb.api,
					err: flowdproto.ErrCleanupIncomplete}}
				if err := r.svc.ArchiveUnlessLoss(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				if !isArchived(t, r, id).CleanupPending {
					t.Error("the cleanup is not pending")
				}
				return []string{"session", id, "err", flowdproto.ErrCleanupIncomplete.Error()}
			}},
		{"requests to it stay open", slog.LevelWarn, "answering the messages to an archived session",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakStore(r, "FailRequestsTo")
				if err := r.svc.Archive(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				isArchived(t, r, id)
				return []string{"session", id}
			}},
		{"recap not closed keeps the log", slog.LevelWarn, "closing an archived session's recap",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakStore(r, "CloseRecap")
				if err := r.svc.Archive(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				if se := isArchived(t, r, id); se.RecapClosed || se.LogDropped {
					t.Errorf("recap closed %v, log dropped %v", se.RecapClosed, se.LogDropped)
				}
				return []string{"session", id}
			}},
		{"plan stays on the row", slog.LevelWarn, "closing an archived session's plan on its row",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				setMirror(t, r, id, Mirror{Status: "plan"})
				breakStore(r, "ApplyMirror")
				if err := r.svc.Archive(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				if se := isArchived(t, r, id); se.Status != "plan" {
					t.Errorf("status %s", se.Status)
				}
				return []string{"session", id}
			}},
		{"own deploys not forgotten", slog.LevelWarn, "forgetting a session's own runs",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakStore(r, "DropDeploys")
				if err := r.svc.Archive(t.Context(), id); err != nil {
					t.Fatal(err)
				}
				isArchived(t, r, id)
				return []string{"part", "deploy", "session", id}
			}},
		{"an ended session's requests stay open", slog.LevelWarn, "answering the messages to an ended session",
			func(t *testing.T, r *rig) []string {
				r2, _ := reportRows(t, "kid")
				r.svc.Store, r.svc.Projects = r2.svc.Store, r2.svc.Projects
				breakStore(r, "FailRequestsTo")
				if err := r.svc.endLocked(t.Context(), "kid"); err != nil {
					t.Fatal(err)
				}
				if !over(row(t, r, "kid")) {
					t.Error("not ended")
				}
				return []string{"session", "kid"}
			}},
	})
}

// A sweep goes on past what fails and leaves the rows due for the next one.
func TestFailures_sweep(t *testing.T) {
	due := func(t *testing.T, r *rig, id string) {
		t.Helper()
		if se := row(t, r, id); se.LogDropped || se.CleanupPending {
			t.Errorf("log dropped %v, cleanup pending %v", se.LogDropped, se.CleanupPending)
		}
	}
	const dropping = "dropping an archived session's log"
	testFailures(t, []failure{
		{"list unreadable, logs still dropped", slog.LevelWarn, "archived sessions to clean up",
			func(t *testing.T, r *rig) []string {
				id := archivedRow(t, r)
				breakStore(r, "List")
				r.svc.Sweep(t.Context(), r.sb.api)
				if !row(t, r, id).LogDropped {
					t.Error("the log due was not dropped")
				}
				return nil
			}},
		{"cleanup not recorded", slog.LevelWarn, "cleaning up an archived session",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				if err := r.svc.Store.Archive(t.Context(), id, true); err != nil {
					t.Fatal(err)
				}
				breakStore(r, "CleanedUp")
				r.svc.Sweep(t.Context(), r.sb.api)
				if !row(t, r, id).CleanupPending {
					t.Error("the cleanup is no longer pending")
				}
				return []string{"session", id}
			}},
		{"logs due unreadable", slog.LevelWarn, "archived sessions whose log is due",
			func(t *testing.T, r *rig) []string {
				id := archivedRow(t, r)
				breakStore(r, "LogsDue")
				r.svc.Sweep(t.Context(), r.sb.api)
				due(t, r, id)
				return nil
			}},
		{"first drop fails, the rest waits", slog.LevelWarn,
			"dropping archived sessions' logs, the rest waits for the next sweep",
			func(t *testing.T, r *rig) []string {
				ids := []string{archivedRow(t, r), archivedRow(t, r)}
				api := breakAPI(r, nil, "DropSessionLog")
				r.svc.Sweep(t.Context(), api)
				if n := api.calls["DropSessionLog"]; n != 1 {
					t.Errorf("%d drops tried, want 1", n)
				}
				for _, id := range ids {
					due(t, r, id)
				}
				return []string{"left", "2"}
			}},
		{"row unreadable", slog.LevelWarn, dropping, func(t *testing.T, r *rig) []string {
			id := archivedRow(t, r)
			b := breakStore(r, "Get")
			r.svc.dropLogOf(t.Context(), r.sb.api, id)
			b.fail["Get"] = false
			due(t, r, id)
			return []string{"session", id}
		}},
		{"flowd refuses", slog.LevelWarn, dropping, func(t *testing.T, r *rig) []string {
			id := archivedRow(t, r)
			r.svc.dropLogOf(t.Context(), breakAPI(r, nil, "DropSessionLog"), id)
			due(t, r, id)
			return []string{"session", id}
		}},
		{"drop not recorded", slog.LevelWarn, dropping, func(t *testing.T, r *rig) []string {
			id := archivedRow(t, r)
			breakStore(r, "LogDropped")
			r.svc.dropLogOf(t.Context(), r.sb.api, id)
			due(t, r, id)
			return []string{"session", id}
		}},
		{"unfinished archive not recorded", slog.LevelWarn, dropping, func(t *testing.T, r *rig) []string {
			id := newSession(t, r) // its host runs: flowd refuses the drop
			if err := errors.Join(r.svc.Store.Archive(t.Context(), id, false),
				r.svc.Store.CloseRecap(t.Context(), id)); err != nil {
				t.Fatal(err)
			}
			breakStore(r, "CleanupAgain")
			r.svc.dropLogOf(t.Context(), r.sb.api, id)
			due(t, r, id)
			return []string{"session", id}
		}},
	})
}

// A branch that cannot be renamed keeps its name on the rows.
func TestFailures_renameBranch(t *testing.T) {
	const title = "A better name"
	kept := func(t *testing.T, r *rig, id string) {
		t.Helper()
		if se := row(t, r, id); se.Branch != "flow/"+se.Name {
			t.Errorf("branch %s", se.Branch)
		}
	}
	testFailures(t, []failure{
		{"branches unreadable", slog.LevelWarn, "renaming the session branch: reading the project's branches",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakStore(r, "Branches")
				r.svc.renameBranch(t.Context(), id, title)
				kept(t, r, id)
				return []string{"session", id}
			}},
		{"sandbox away", slog.LevelWarn, "renaming the session branch: sandbox", func(t *testing.T, r *rig) []string {
			id := newSession(t, r)
			r.sb.warmErr = errDown
			r.svc.renameBranch(t.Context(), id, title)
			kept(t, r, id)
			return []string{"session", id}
		}},
		{"flowd fails", slog.LevelWarn, "renaming the session branch", func(t *testing.T, r *rig) []string {
			id := newSession(t, r)
			breakAPI(r, nil, "RenameBranch")
			r.svc.renameBranch(t.Context(), id, title)
			kept(t, r, id)
			return []string{"session", id, "to", "flow/a-better-name"}
		}},
		{"worktrees unreadable", slog.LevelWarn, "reading the worktrees of a renamed session branch",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakStore(r, "Worktrees")
				r.svc.renameBranch(t.Context(), id, title)
				kept(t, r, id)
				return []string{"session", id}
			}},
		{"rows not written", slog.LevelError, "storing the renamed session branch: the rows keep the old one",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				breakStore(r, "SetBranches")
				r.svc.renameBranch(t.Context(), id, title)
				kept(t, r, id)
				return []string{"session", id, "to", "flow/a-better-name"}
			}},
		{"flowd's rename not taken over", slog.LevelWarn, "storing the session branch flowd renamed",
			func(t *testing.T, r *rig) []string {
				id := newSession(t, r)
				wts, err := r.svc.Store.Worktrees(t.Context(), id)
				if err != nil || len(wts) != 1 {
					t.Fatal(wts, err)
				}
				breakStore(r, "SetBranches")
				r.svc.recordWorktrees(t.Context(), id, []flowdproto.WorktreeState{{Path: wts[0].Path,
					Branch: "flow/a-better-name", RenamedFrom: wts[0].Branch}})
				kept(t, r, id)
				return []string{"session", id}
			}},
	})
}

// A helper title that cannot be stored leaves the derived one, whatever its pending state does.
func TestFailures_helperTitle(t *testing.T) {
	testFailures(t, []failure{
		{"title not stored", slog.LevelWarn, "storing the helper title", func(t *testing.T, r *rig) []string {
			breakStore(r, "HelperTitle")
			r.svc.Titles = &fakeTitler{title: "Better", ok: true}
			s := createWithMessage(t, r, "Fix the thing")
			r.svc.titling.Wait()
			if se := row(t, r, s.Summary.ID); se.Title != "Fix the thing" || se.TitlePending {
				t.Errorf("title %q, pending %v", se.Title, se.TitlePending)
			}
			return []string{"session", s.Summary.ID}
		}},
		{"pending state not ended", slog.LevelWarn, "ending the pending title", func(t *testing.T, r *rig) []string {
			breakStore(r, "EndTitlePending")
			r.svc.Titles = &fakeTitler{}
			s := createWithMessage(t, r, "Fix the thing")
			r.svc.titling.Wait()
			if se := row(t, r, s.Summary.ID); se.Title != "Fix the thing" || !se.TitlePending {
				t.Errorf("title %q, pending %v", se.Title, se.TitlePending)
			}
			return []string{"session", s.Summary.ID}
		}},
	})
}
