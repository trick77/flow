package sessions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	kitmigrate "github.com/trick77/ship/kit/migrate"
	"github.com/trick77/ship/kit/sqlitex"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/flowdclient"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/flowdproto/flowdfake"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/sandboxes"
	"github.com/trick77/flow/internal/store"
)

// dropAnswers is a flowd whose DropSessionLog answers err without removing anything; every call is counted.
type dropAnswers struct {
	flowdproto.API
	err   error
	mu    *sync.Mutex
	calls *[]string
}

func (d dropAnswers) DropSessionLog(_ context.Context, id string, _ flowdproto.SessionHistory) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	*d.calls = append(*d.calls, id)
	return d.err
}

func newDropAnswers(api flowdproto.API, err error) dropAnswers {
	return dropAnswers{API: api, err: err, mu: &sync.Mutex{}, calls: &[]string{}}
}

func (d dropAnswers) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(*d.calls)
}

// With recaps on the archive never drops the log: the final pass reads it, still there, closes, and only then is
// the log dropped. A later pass and a sweep ask nothing more.
func TestLogDrop_afterTheFinalRecap(t *testing.T) {
	r, now, rc, lg := recapRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	lg.mu.Lock()
	lg.logs[id] = []event.Event{owner(t, 1, long(300)), agentText(t, 2, "done"), turnEnd(t, 3)}
	lg.mu.Unlock()
	if err := r.svc.Store.ApplyMirror(ctx, id, Mirror{LastSeq: 3, TurnEnded: true, At: *now}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if drops := r.sb.api.SessionLogDrops(); len(drops) != 0 {
		t.Fatalf("archive dropped the log with recaps on: %v", drops)
	}
	var atRead []string
	var readErr error
	rc.before = func() {
		_, readErr = r.sb.api.Session(ctx, id)
		atRead = r.sb.api.SessionLogDrops()
	}
	if n := recapPass(t, r); n != 1 {
		t.Fatalf("stored %d", n)
	}
	if readErr != nil || len(atRead) != 0 {
		t.Errorf("log at the final pass: %v, drops %v", readErr, atRead)
	}
	if se := row(t, r, id); !se.RecapClosed || !se.LogDropped ||
		!slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("closed %v, dropped %v, drops %v", se.RecapClosed, se.LogDropped, r.sb.api.SessionLogDrops())
	}
	recapPass(t, r)
	r.svc.Sweep(ctx, r.sb.api)
	if drops := r.sb.api.SessionLogDrops(); len(drops) != 1 {
		t.Errorf("asked again: %v", drops)
	}
	se := row(t, r, id)
	if se.Recap == "" {
		t.Error("recap gone with the log")
	}
	// The history file's head is what the row holds when the log goes, the final recap included.
	p, err := r.svc.Projects.Get(ctx, se.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	h, ok := r.sb.api.DroppedHistory(id)
	if !ok || h.Title != se.Title || h.Title == "" || h.Project != p.Name || h.Branch != se.Branch ||
		h.Recap != se.Recap || se.ArchivedAt == nil || !h.ArchivedAt.Equal(*se.ArchivedAt) {
		t.Errorf("history head %+v (%v), row %q %q %q %v, project %q", h, ok, se.Title, se.Branch, se.Recap,
			se.ArchivedAt, p.Name)
	}
}

// A child ended by its parent keeps its log while the parent keeps its own: neither its archive nor a sweep drops it,
// whatever its recap columns say. The parent's archive (recaps off: its log goes at once) takes it along, and the next
// sweep drops the child's log.
func TestLogDrop_child(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	par, ended, open := newSession(t, r), newSession(t, r), newSession(t, r)
	childOf(t, r, par, ended)
	childOf(t, r, par, open)
	archiveStarted(t, r, ended)
	if se := row(t, r, ended); se.LogDropped || len(r.sb.api.SessionLogDrops()) != 0 {
		t.Fatalf("child's archive: dropped %v, drops %v", se.LogDropped, r.sb.api.SessionLogDrops())
	}
	r.svc.Sweep(ctx, r.sb.api)
	if due, err := r.svc.Store.LogsDue(ctx, 10); err != nil || len(due) != 0 {
		t.Fatalf("due before the parent's archive: %v, %v", due, err)
	}
	if row(t, r, ended).LogDropped || len(r.sb.api.SessionLogDrops()) != 0 {
		t.Fatalf("sweep before the parent's archive: drops %v", r.sb.api.SessionLogDrops())
	}
	if err := r.svc.Archive(ctx, par); err != nil {
		t.Fatal(err)
	}
	if !row(t, r, par).LogDropped || row(t, r, open).ArchivedAt == nil {
		t.Fatalf("parent's archive: parent dropped %v, open child archived %v, drops %v", row(t, r, par).LogDropped,
			row(t, r, open).ArchivedAt != nil, r.sb.api.SessionLogDrops())
	}
	r.svc.Sweep(ctx, r.sb.api)
	drops := r.sb.api.SessionLogDrops()
	if !row(t, r, ended).LogDropped || !row(t, r, open).LogDropped || len(drops) != 3 || drops[0] != par {
		t.Errorf("sweep after the parent's archive: drops %v", drops)
	}
}

// With recaps on a parent archived with its final pass open still has its log: so do its children, through a sweep.
// Once the pass closed, a sweep drops the parent's log and the next one its children's.
func TestLogDrop_childRecapsOn(t *testing.T) {
	r := newRig(t)
	r.svc.Recaps = &fakeRecapper{}
	ctx := t.Context()
	par, child := newSession(t, r), newSession(t, r)
	childOf(t, r, par, child)
	if err := r.svc.Archive(ctx, par); err != nil {
		t.Fatal(err)
	}
	r.svc.Sweep(ctx, r.sb.api)
	if row(t, r, par).LogDropped || row(t, r, child).LogDropped || len(r.sb.api.SessionLogDrops()) != 0 {
		t.Fatalf("pass open: drops %v", r.sb.api.SessionLogDrops())
	}
	if err := r.svc.Store.CloseRecap(ctx, par); err != nil {
		t.Fatal(err)
	}
	r.svc.Sweep(ctx, r.sb.api)
	r.svc.Sweep(ctx, r.sb.api)
	if drops := r.sb.api.SessionLogDrops(); !row(t, r, child).LogDropped || !slices.Equal(drops, []string{par, child}) {
		t.Errorf("pass closed: drops %v", drops)
	}
}

// With recaps off the archive closes the final pass itself and drops the log at once.
func TestLogDrop_recapsOff(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(ctx, id); !se.RecapClosed || !se.LogDropped ||
		!slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("closed %v, dropped %v, drops %v", se.RecapClosed, se.LogDropped, r.sb.api.SessionLogDrops())
	}
}

// An archive made while the sandbox was stopped drops nothing until a sweep finished its cleanup, also when the final
// recap pass closes first; the sweep then drops the log.
func TestLogDrop_waitsForTheCleanup(t *testing.T) {
	r := newRig(t)
	r.svc.Recaps = &fakeRecapper{}
	ctx := t.Context()
	id := newSession(t, r)
	r.sb.warmErr = sandboxes.ErrNotWarm
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.sb.warmErr = nil
	// The pass reads the log, which holds no stage, and closes; the cleanup is still pending.
	if _, err := r.svc.RecapPass(ctx); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(ctx, id); !se.RecapClosed || !se.CleanupPending || se.LogDropped ||
		len(r.sb.api.SessionLogDrops()) != 0 {
		t.Fatalf("closed %v, pending %v, dropped %v, drops %v", se.RecapClosed, se.CleanupPending, se.LogDropped,
			r.sb.api.SessionLogDrops())
	}
	r.svc.Sweep(ctx, r.sb.api)
	if se, _ := r.svc.Store.Get(ctx, id); se.CleanupPending || !se.LogDropped ||
		!slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("pending %v, dropped %v, drops %v", se.CleanupPending, se.LogDropped, r.sb.api.SessionLogDrops())
	}
}

// flowd finding the archive not finished at the drop sets the row's cleanup pending again; the next sweep finishes
// the cleanup and then drops the log. Neither fails the archive.
func TestLogDrop_cleanupIncomplete(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	refuses := newDropAnswers(r.sb.api, fmt.Errorf("%w: claim held", flowdproto.ErrCleanupIncomplete))
	r.svc.Sandboxes = &fakeSandboxesAPI{api: refuses}
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if se, _ := r.svc.Store.Get(ctx, id); se.ArchivedAt == nil || !se.CleanupPending || se.LogDropped ||
		refuses.count() != 1 {
		t.Fatalf("archived %v, pending %v, dropped %v, calls %d", se.ArchivedAt != nil, se.CleanupPending,
			se.LogDropped, refuses.count())
	}
	r.svc.Sweep(ctx, r.sb.api)
	if se, _ := r.svc.Store.Get(ctx, id); se.CleanupPending || !se.LogDropped ||
		!slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("pending %v, dropped %v, drops %v", se.CleanupPending, se.LogDropped, r.sb.api.SessionLogDrops())
	}
}

// A flowd without the route, or any other failure that is no unfinished archive, stops the sweep's drops at the
// first row with one Warn; the rows stay due.
func TestLogDrop_unsupportedOrFailing(t *testing.T) {
	r := newRig(t)
	warns := &warnings{}
	ctx := t.Context()
	ids := []string{newSession(t, r), newSession(t, r)}
	for _, id := range ids {
		if err := r.svc.Archive(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	r.svc.Log = slog.New(warns)
	// Archived before the drop existed: due again.
	if _, err := r.svc.Store.(SQL).DB.ExecContext(ctx, `UPDATE sessions SET log_dropped = 0`); err != nil {
		t.Fatal(err)
	}
	for i, err := range []error{fmt.Errorf("%w: flowd has no route", flowdclient.ErrUnsupported),
		errors.New("flowd gone")} {
		api := newDropAnswers(r.sb.api, err)
		r.svc.Sweep(ctx, api)
		if api.count() != 1 || warns.count() != i+1 {
			t.Errorf("%v: %d calls, warnings %v", err, api.count(), warns.msgs)
		}
		due, err := r.svc.Store.LogsDue(ctx, 10)
		if err != nil || len(due) != 2 {
			t.Errorf("due %d %v", len(due), err)
		}
	}
}

// One sweep drops at most logDropBatch logs, longest archived first; the next takes the rest.
func TestLogDrop_batch(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	db := r.svc.Store.(SQL).DB
	n := logDropBatch + 2
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range n {
		id := fmt.Sprintf("s%03d", i)
		if err := r.svc.Store.Create(ctx, Session{ID: id, ProjectID: "p1", Name: id, Provider: "claude", Model: "m",
			Mode: "auto", Branch: "b-" + id}, nil); err != nil {
			t.Fatal(err)
		}
		// The newest first: the order is archived_at's, not the id's.
		if _, err := db.ExecContext(ctx, `UPDATE sessions SET archived_at = ?, recap_closed = 1 WHERE id = ?`,
			store.Format(base.Add(-time.Duration(i)*time.Hour)), id); err != nil {
			t.Fatal(err)
		}
	}
	r.svc.Sweep(ctx, r.sb.api)
	drops := r.sb.api.SessionLogDrops()
	if len(drops) != logDropBatch || drops[0] != fmt.Sprintf("s%03d", n-1) {
		t.Fatalf("first sweep: %d drops, first %v", len(drops), drops[:1])
	}
	if due, _ := r.svc.Store.LogsDue(ctx, 100); len(due) != 2 || due[0].ID != "s001" || due[1].ID != "s000" {
		t.Errorf("left due %v", due)
	}
	r.svc.Sweep(ctx, r.sb.api)
	if due, _ := r.svc.Store.LogsDue(ctx, 100); len(due) != 0 || len(r.sb.api.SessionLogDrops()) != n {
		t.Errorf("after the second sweep: due %d, drops %d", len(due), len(r.sb.api.SessionLogDrops()))
	}
}

// With recaps off a row whose final pass an earlier run left open keeps its log: no sweep drops it.
func TestLogDrop_openPassRecapsOff(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	id := newSession(t, r)
	if err := r.sb.api.StopSession(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Archive(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	r.svc.Sweep(ctx, r.sb.api)
	if se, _ := r.svc.Store.Get(ctx, id); se.LogDropped || se.RecapClosed || len(r.sb.api.SessionLogDrops()) != 0 {
		t.Errorf("dropped %v, closed %v, drops %v", se.LogDropped, se.RecapClosed, r.sb.api.SessionLogDrops())
	}
}

// A sweep and a final recap pass dropping the same row at once end in one marked row and no warning.
func TestLogDrop_twoAtOnce(t *testing.T) {
	r := newRig(t)
	warns := &warnings{}
	r.svc.Log = slog.New(warns)
	r.svc.Recaps = &fakeRecapper{}
	ctx := t.Context()
	id := newSession(t, r)
	if err := r.sb.api.StopSession(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.Archive(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.CloseRecap(ctx, id); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() { r.svc.dropLogs(ctx, r.sb.api) })
	wg.Go(func() { r.svc.dropLogOf(ctx, r.sb.api, id) })
	wg.Wait()
	if se, _ := r.svc.Store.Get(ctx, id); !se.LogDropped || warns.count() != 0 {
		t.Errorf("dropped %v, warnings %v", se.LogDropped, warns.msgs)
	}
}

// The periodic sweep runs for a log that is due though no cleanup is pending.
func TestSweepPending_logDue(t *testing.T) {
	r := newRig(t)
	r.svc.Recaps = &fakeRecapper{}
	ctx := t.Context()
	now := time.Now()
	r.svc.Now = func() time.Time { return now }
	id := newSession(t, r)
	if err := r.svc.Archive(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Store.CloseRecap(ctx, id); err != nil {
		t.Fatal(err)
	}
	r.svc.sweepPending(ctx) // starts the clock
	now = now.Add(SweepEvery)
	r.svc.sweepPending(ctx)
	if se, _ := r.svc.Store.Get(ctx, id); !se.LogDropped || !slices.Equal(r.sb.api.SessionLogDrops(), []string{id}) {
		t.Errorf("dropped %v, drops %v", se.LogDropped, r.sb.api.SessionLogDrops())
	}
}

// Rows archived before migration 0033 are due by the same rule: the next sweep drops the log of one whose final pass
// is closed (flowd knowing none counts as done), not of one whose pass is open nor of a live one; a second sweep asks
// nothing more.
func TestMigration0033_archivedRowsDue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "flow.db")
	db, err := sql.Open("sqlite3", sqlitex.DSN(path, "_txlock=immediate"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	names, err := fs.Glob(store.Migrations(), "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	before := fstest.MapFS{}
	for _, name := range names {
		if name < "0033" {
			data, err := fs.ReadFile(store.Migrations(), name)
			if err != nil {
				t.Fatal(err)
			}
			before[name] = &fstest.MapFile{Data: data}
		}
	}
	ctx := t.Context()
	if _, err := kitmigrate.Up(ctx, db, before,
		kitmigrate.Options{Dialect: kitmigrate.SQLite, Log: slog.New(slog.DiscardHandler)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO projects (id, name, dir) VALUES ('p1', 'demo', 'demo-p1')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"live", "closed", "open"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO sessions (id, project_id, name, title, provider, model, mode,
			branch) VALUES (?, 'p1', ?, ?, 'claude', 'm', 'auto', 'b')`, id, id, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET archived_at = ?, recap_closed = (id = 'closed')
		WHERE id != 'live'`, store.Format(time.Now())); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	migrated, err := store.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = migrated.Close() }()
	fake := flowdfake.New()
	svc := &Service{Store: SQL{DB: migrated}, Projects: projects.SQL{DB: migrated},
		Sandboxes: &fakeSandboxes{api: fake}, Log: slog.New(slog.DiscardHandler), Recaps: &fakeRecapper{}}
	svc.Sweep(ctx, fake)
	svc.Sweep(ctx, fake)
	if drops := fake.SessionLogDrops(); !slices.Equal(drops, []string{"closed"}) {
		t.Errorf("drops %v", drops)
	}
	for id, want := range map[string]bool{"live": false, "closed": true, "open": false} {
		if se, err := (SQL{DB: migrated}).Get(ctx, id); err != nil || se.LogDropped != want {
			t.Errorf("%s: dropped %v, want %v (%v)", id, se.LogDropped, want, err)
		}
	}
}
