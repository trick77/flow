package schedules

import (
	"context"
	"slices"
	"testing"
)

// started runs the schedule by hand and answers the sessions of the run, in the schedule's project order.
func (r *nameRig) started(scheduleID string) []string {
	r.t.Helper()
	var ids []string
	for _, tg := range r.again(scheduleID).Targets {
		ids = append(ids, *target(r.t, r.st, tg.ID).SessionID)
	}
	return ids
}

// titled asserts the titles of sessions, in order.
func (r *nameRig) titled(what string, ids []string, want ...string) {
	r.t.Helper()
	var got []string
	for _, id := range ids {
		var title string
		if err := r.st.DB.QueryRowContext(r.t.Context(), `SELECT title FROM sessions WHERE id = ?`, id).Scan(&title); err != nil {
			r.t.Fatal(err)
		}
		got = append(got, title)
	}
	if !slices.Equal(got, want) {
		r.t.Errorf("%s: titles %q, want %q", what, got, want)
	}
}

// retitles takes the title changes made since the last call.
func (r *nameRig) retitles() []string {
	r.fs.tmu.Lock()
	defer r.fs.tmu.Unlock()
	out := r.fs.retitled
	r.fs.retitled = nil
	return out
}

func (r *nameRig) exec(q string, args ...any) {
	r.t.Helper()
	if _, err := r.st.DB.ExecContext(r.t.Context(), q, args...); err != nil {
		r.t.Fatal(err)
	}
}

// The helper's name arrives after a run started with the prompt's first line: the run's sessions take it. One the
// owner renamed keeps its title, as do an archived one and another schedule's.
func TestTitles_followTheHelpersName(t *testing.T) {
	r := newNameRig(t)
	r.svc.Parallel = 10
	other := r.create("Other", "Sweep the logs")
	others := r.started(other.ID)
	sch := r.create("", "Check the deps")
	c := r.call(sch.ID, "Check the deps")
	old := r.started(sch.ID)
	for _, id := range old {
		r.endQuiet(Target{ID: "t", SessionID: &id}, "failed")
	}
	r.pass()
	r.exec(`UPDATE sessions SET archived_at = updated_at WHERE id = ?`, old[0])
	ids := r.started(sch.ID)
	r.titled("started with the first line", ids, "Check the deps", "Check the deps")
	r.exec(`UPDATE sessions SET title = 'Mine', title_source = 'owner' WHERE id = ?`, ids[1])
	r.retitles()
	c.answer <- namerAnswer{"Bump deps", true}
	if n := r.settled(); n != 0 {
		t.Fatalf("%d namer calls left", n)
	}
	r.titled("after the helper's name", ids, "Bump deps", "Mine")
	r.titled("the earlier run's sessions, one archived", old, "Check the deps", "Bump deps")
	r.titled("another schedule's", others, "Other", "Other")
	if got := r.retitles(); !slices.Equal(got, []string{ids[0] + "=Bump deps", old[1] + "=Bump deps"}) &&
		!slices.Equal(got, []string{old[1] + "=Bump deps", ids[0] + "=Bump deps"}) {
		t.Errorf("title changes %v", got)
	}
}

// The owner's edit of the name, and a name handed back to Flow, reach the sessions at once; an update that leaves
// the name as it is changes no title.
func TestTitles_followAnUpdate(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("Nightly deps", "Check the deps")
	ids := r.started(sch.ID)
	r.titled("started", ids, "Nightly deps", "Nightly deps")
	r.retitles()
	r.update(sch.ID, Patch{Name: ptr("Deps, nightly")})
	r.titled("after the owner's edit", ids, "Deps, nightly", "Deps, nightly")
	if got := r.retitles(); len(got) != 2 {
		t.Errorf("title changes %v, want one per session", got)
	}
	r.update(sch.ID, Patch{Enabled: ptr(false), Effort: ptr("high")})
	if got := r.retitles(); len(got) != 0 {
		t.Errorf("an update that keeps the name changed titles: %v", got)
	}
	// Handed back: the prompt's first line at once, the helper's name after it.
	r.update(sch.ID, Patch{Name: ptr("")})
	r.titled("after the name was handed back", ids, "Check the deps", "Check the deps")
	r.call(sch.ID, "Check the deps").answer <- namerAnswer{"Bump deps", true}
	if n := r.settled(); n != 0 {
		t.Fatalf("%d namer calls left", n)
	}
	r.titled("after the helper's name", ids, "Bump deps", "Bump deps")
	// A new prompt under a helper's name: the first line again, for the sessions too.
	r.update(sch.ID, Patch{Prompt: ptr("Sweep the logs")})
	r.titled("after a new prompt", ids, "Sweep the logs", "Sweep the logs")
	r.call(sch.ID, "Sweep the logs").answer <- namerAnswer{"", false}
	if n := r.settled(); n != 0 {
		t.Fatalf("%d namer calls left", n)
	}
}

// The helper's name lands while an update that leaves name and prompt alone is under way, after that update read
// the schedule: the update does not write the first line it read back over it, and nobody is asked again. Schedule
// and sessions end with the helper's name.
func TestTitles_updateOverlapsTheHelpersName(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("", "Check the deps")
	c := r.call(sch.ID, "Check the deps")
	ids := r.started(sch.ID)
	// The zone is read for the new interval, after the update read the schedule and before it saves.
	r.svc.Zone = func(context.Context) (string, error) {
		c.answer <- namerAnswer{"Bump deps", true}
		if n := r.settled(); n != 0 {
			t.Errorf("%d namer calls left", n)
		}
		return "Europe/Zurich", nil
	}
	in := input()
	got := r.update(sch.ID, Patch{Interval: &in.Interval, Template: &in.Template, Cron: ptr("0 10 * * *")})
	if got.Name != "Bump deps" || got.NameSource != SourceHelper || got.Cron != "0 10 * * *" {
		t.Errorf("after the update: %q by %q, cron %q", got.Name, got.NameSource, got.Cron)
	}
	r.titled("after the update", ids, "Bump deps", "Bump deps")
	if n := r.settled(); n != 0 {
		t.Errorf("the update asked the namer %d times for a name the helper wrote", n)
	}
}

// An update whose switch fails after the edit was stored: the new name is the schedule's all the same, so the
// sessions take it, the namer is asked and the page is told.
func TestTitles_updateFailsAfterTheSave(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("Nightly deps", "Check the deps")
	ids := r.started(sch.ID)
	r.exec(`CREATE TRIGGER no_switch BEFORE UPDATE OF enabled ON schedules
		BEGIN SELECT RAISE(FAIL, 'the switch is stuck'); END`)
	before := r.publishedTimes()
	if _, err := r.svc.Update(t.Context(), sch.ID, Patch{Name: ptr(""), Enabled: ptr(false)}); err == nil {
		t.Fatal("the update worked, want the switch's failure")
	}
	r.named("after the failed update", sch.ID, "Check the deps", SourcePrompt)
	r.titled("after the failed update", ids, "Check the deps", "Check the deps")
	if n := r.publishedTimes(); n <= before {
		t.Error("the stored edit was not published")
	}
	if t.Failed() {
		return // no namer call to wait for
	}
	r.call(sch.ID, "Check the deps").answer <- namerAnswer{"Bump deps", true}
	if n := r.settled(); n != 0 {
		t.Errorf("%d more namer calls", n)
	}
	r.titled("after the helper's name", ids, "Bump deps", "Bump deps")
}

// The helper's name lands while a run's first create is under way: the create read the old name, and the rename's
// own sync finds no session yet. The start brings the session up to the name once the create has answered.
func TestTitles_nameChangesWhileTheSessionIsCreated(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("", "Check the deps")
	c := r.call(sch.ID, "Check the deps")
	r.fs.creating = func() {
		r.fs.creating = nil
		c.answer <- namerAnswer{"Bump deps", true}
		if n := r.settled(); n != 0 {
			t.Errorf("%d namer calls left", n)
		}
		r.named("while the create runs", sch.ID, "Bump deps", SourceHelper)
		if got := r.retitles(); len(got) != 0 {
			t.Errorf("the rename's own sync changed %v: the session is not there yet", got)
		}
	}
	ids := r.started(sch.ID)
	if len(r.fs.starts) != 2 || r.fs.starts[0].Title != "Check the deps" || r.fs.starts[1].Title != "Bump deps" {
		t.Fatalf("created as %+v, want the first with the old name, the second with the new", r.fs.starts)
	}
	r.titled("after the start", ids, "Bump deps", "Bump deps")
	if got := r.retitles(); !slices.Equal(got, []string{ids[0] + "=Bump deps"}) {
		t.Errorf("title changes %v, want the first session's only", got)
	}
}

// A name stored whose sync never ran (Flow stopped in between): the next start of a run of the schedule brings every
// session of it up to the name.
func TestTitles_startCatchesUp(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("Nightly deps", "Check the deps")
	ids := r.started(sch.ID)
	for _, id := range ids {
		r.endQuiet(Target{ID: "t", SessionID: &id}, "failed")
	}
	r.pass()
	r.exec(`UPDATE schedules SET name = 'Deps, nightly' WHERE id = ?`, sch.ID)
	r.svc = r.service()
	next := r.started(sch.ID)
	r.titled("the sessions of both runs", append(ids, next...), "Deps, nightly", "Deps, nightly", "Deps, nightly",
		"Deps, nightly")
}
