package schedules

import (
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

// The owner's edit of the name, and the helper's name, reach the run's sessions.
func TestTitles_followTheName(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("Nightly deps", "Check the deps")
	ids := r.started(sch.ID)
	r.titled("started", ids, "Nightly deps", "Nightly deps")
	r.update(sch.ID, Patch{Name: ptr("")})
	r.titled("after the name was handed back", ids, "Check the deps", "Check the deps")
	r.call(sch.ID, "Check the deps").answer <- namerAnswer{"Bump deps", true}
	if n := r.settled(); n != 0 {
		t.Fatalf("%d namer calls left", n)
	}
	r.titled("after the helper's name", ids, "Bump deps", "Bump deps")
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
	if _, err := r.st.DB.ExecContext(t.Context(), `UPDATE schedules SET name = 'Deps, nightly' WHERE id = ?`, sch.ID); err != nil {
		t.Fatal(err)
	}
	r.svc = r.service()
	next := r.started(sch.ID)
	r.titled("the sessions of both runs", append(ids, next...), "Deps, nightly", "Deps, nightly", "Deps, nightly",
		"Deps, nightly")
}
