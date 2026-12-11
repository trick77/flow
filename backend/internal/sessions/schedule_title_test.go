package sessions

import (
	"strings"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
)

// scheduleRows stores a schedule with one run and a target per id: what ties a session to its schedule.
func scheduleRows(t *testing.T, r *rig, scheduleID string, targets ...string) {
	t.Helper()
	db := r.svc.Store.(SQL).DB
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(t.Context(), q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO schedules (id, name, prompt, provider, model, interval_text, cron_template, cron, time_zone)
		VALUES (?, 'Nightly deps', 'p', 'claude', 'm', 'daily', '0 9 * * *', '0 9 * * *', 'UTC')`, scheduleID)
	exec(`INSERT INTO schedule_runs (id, schedule_id, slot_at, started_at)
		VALUES (?, ?, '2026-12-10T08:00:00.000Z', '2026-12-10T08:00:00.000Z')`, "run-"+scheduleID, scheduleID)
	for _, id := range targets {
		// Ended ones: a project has one open target of a schedule at most.
		exec(`INSERT INTO schedule_run_targets (id, run_id, schedule_id, project_id, project_name, status)
			VALUES (?, ?, ?, 'p1', 'demo', 'changed')`, id, "run-"+scheduleID, scheduleID)
	}
}

// A schedule's name given to its sessions: the live ones whose title is still the schedule's take it, title alone,
// and open browsers learn each as a rename. A session the owner renamed, an archived one, another schedule's and one
// no schedule started keep theirs; a name the sessions have already tells nobody.
func TestRetitleForSchedule(t *testing.T) {
	r := newRig(t)
	if err := r.svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	scheduleRows(t, r, "sc1", "t1", "t2", "t3")
	scheduleRows(t, r, "sc2", "u1")
	started := func(target string) string {
		t.Helper()
		id, err := r.svc.CreateForSchedule(t.Context(), scheduleStart(target))
		if err != nil {
			t.Fatal(err)
		}
		waitRow(t, r, id, func(se Session) bool {
			return se.Status == string(event.SessionStatusDone) && se.TurnStartedAt == nil
		})
		return id
	}
	follows, renamed, archived, other := started("t1"), started("t2"), started("t3"), started("u1")
	plain := newSession(t, r)
	if _, err := r.svc.Update(t.Context(), renamed, apitypes.SessionUpdate{Title: "Mine"}, Flags{}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Archive(t.Context(), archived); err != nil {
		t.Fatal(err)
	}
	before := row(t, r, follows)
	updates, unsub, _ := r.hub.Subscribe("")
	defer unsub()
	// retitled waits for the session.updated that gives follows the title; none before it may give any other session
	// a schedule's name.
	names := map[string]bool{"Bump deps": true, "Third": true}
	retitled := func(title string) {
		t.Helper()
		for {
			e := waittest.Recv(t, "the session.updated with the title "+title, updates)
			if e.Kind != apitypes.AppEventKindSessionUpdated || e.Session == nil {
				continue
			}
			if e.SessionID == follows && e.Session.Title == title {
				return
			}
			if names[e.Session.Title] {
				t.Errorf("session %s was told the title %q", e.SessionID, e.Session.Title)
			}
		}
	}
	if err := r.svc.RetitleForSchedule(t.Context(), "sc1", "  Bump deps "); err != nil {
		t.Fatal(err)
	}
	retitled("Bump deps")
	for id, want := range map[string]string{follows: "Bump deps", renamed: "Mine", archived: "Nightly deps",
		other: "Nightly deps", plain: "t"} {
		if got := row(t, r, id).Title; got != want {
			t.Errorf("session %s is titled %q, want %q", id, got, want)
		}
	}
	// The title alone: the name, the branch and who wrote the title stay.
	if got := row(t, r, follows); got.TitleSource != "parent" || got.Name != before.Name || got.Branch != before.Branch ||
		len(r.sb.api.Renames()) != 0 {
		t.Errorf("row %+v, branch renames %+v", got, r.sb.api.Renames())
	}
	// The same name again changes no row and tells nobody: the next event of follows is the next name's.
	if ids, err := r.svc.Store.ScheduleTitle(t.Context(), "sc1", "Bump deps"); err != nil || len(ids) != 0 {
		t.Errorf("the same name again changed %v, %v", ids, err)
	}
	if err := r.svc.RetitleForSchedule(t.Context(), "sc1", "Bump deps"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RetitleForSchedule(t.Context(), "sc1", "Third"); err != nil {
		t.Fatal(err)
	}
	for {
		e := waittest.Recv(t, "the session.updated with the third title", updates)
		if e.Kind != apitypes.AppEventKindSessionUpdated || e.Session == nil || e.SessionID != follows {
			continue
		}
		if e.Session.Title != "Third" {
			t.Errorf("an event of the session titled %q before the third title's", e.Session.Title)
		}
		break
	}
	// The owner's rename ends it for that session, whatever the schedule is named later.
	if _, err := r.svc.Update(t.Context(), follows, apitypes.SessionUpdate{Title: "Kept"}, Flags{}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RetitleForSchedule(t.Context(), "sc1", "Fourth"); err != nil {
		t.Fatal(err)
	}
	if got := row(t, r, follows); got.Title != "Kept" || got.TitleSource != "owner" {
		t.Errorf("after the owner's rename: %q by %q", got.Title, got.TitleSource)
	}
	// No title, no change.
	if err := r.svc.RetitleForSchedule(t.Context(), "sc2", " "); err == nil {
		t.Error("an empty name was taken")
	}
	if got := row(t, r, other).Title; got != "Nightly deps" {
		t.Errorf("after an empty name: %q", got)
	}
}

// A name longer than a title (80 characters against 80 bytes) is cut the same way at the session's creation and at
// every sync: the name the session was created with changes no title, another one gives its own cut.
func TestRetitleForSchedule_nameLongerThanATitle(t *testing.T) {
	r := newRig(t)
	scheduleRows(t, r, "sc1", "t1")
	name := strings.Repeat("ä", 79) + " b"
	in := scheduleStart("t1")
	in.Title = name
	id, err := r.svc.CreateForSchedule(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := row(t, r, id); got.Title != strings.Repeat("ä", 40) || got.TitleSource != "parent" {
		t.Fatalf("created as %q by %q", got.Title, got.TitleSource)
	}
	before := row(t, r, id).UpdatedAt
	if err := r.svc.RetitleForSchedule(t.Context(), "sc1", name); err != nil {
		t.Fatal(err)
	}
	if got := row(t, r, id); got.Title != strings.Repeat("ä", 40) || !got.UpdatedAt.Equal(before) {
		t.Errorf("the same name again: %q, row written %v", got.Title, !got.UpdatedAt.Equal(before))
	}
	if err := r.svc.RetitleForSchedule(t.Context(), "sc1", strings.Repeat("a", 79)+" "+strings.Repeat("ö", 9)); err != nil {
		t.Fatal(err)
	}
	if got := row(t, r, id).Title; got != strings.Repeat("a", 79) {
		t.Errorf("another long name: %q", got)
	}
}
