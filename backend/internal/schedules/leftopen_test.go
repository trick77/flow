package schedules

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/notify"
	"github.com/trick77/flow/internal/sessions"
)

// readCall is one reading of a report: the test answers it when it chooses.
type readCall struct {
	session, project, summary string
	answer                    chan readAnswer
}

type readAnswer struct {
	open bool
	err  error
}

// leftRig is a worker rig with a schedule in p1 whose run is open, and a decision model the test answers for.
type leftRig struct {
	*workerRig
	calls chan readCall
	tg    Target
}

func newLeftRig(t *testing.T) *leftRig {
	t.Helper()
	r := &leftRig{workerRig: newWorkerRig(t), calls: make(chan readCall, 16)}
	r.svc.LeftOpen = func(ctx context.Context, sessionID, projectID, summary string) (bool, float64, error) {
		c := readCall{session: sessionID, project: projectID, summary: summary, answer: make(chan readAnswer, 1)}
		r.calls <- c
		select {
		case a := <-c.answer:
			return a.open, 0.9, a.err
		case <-ctx.Done():
			return false, 0, ctx.Err()
		}
	}
	addSchedule(t, r.st, "sc1", "p1")
	r.pass()
	r.tg = r.of(r.runs("sc1")[0], "p1")
	return r
}

// call is the next reading, which has to be of the rig's session and the sentence.
func (r *leftRig) call(summary string) readCall {
	r.t.Helper()
	c := waittest.Recv(r.t, "a reading of the report", r.calls)
	if c.session != *r.tg.SessionID || c.project != "p1" || c.summary != summary {
		r.t.Fatalf("read %q of %s in %s", c.summary, c.session, c.project)
	}
	return c
}

// settled waits until the readings under way stored or dropped their answer.
func (r *leftRig) settled() {
	r.t.Helper()
	done := make(chan struct{})
	go func() { r.svc.working.Wait(); close(done) }()
	waittest.Done(r.t, "the readings", done)
}

// read reports the sentence as outcome and has the model answer.
func (r *leftRig) read(outcome, summary string, a readAnswer) {
	r.t.Helper()
	r.report(r.tg, outcome, summary)
	r.call(summary).answer <- a
	r.settled()
}

func (r *leftRig) unacknowledged() int {
	r.t.Helper()
	v, err := r.svc.Get(r.t.Context(), "sc1")
	if err != nil {
		r.t.Fatal(err)
	}
	return v.Unacknowledged
}

// A run that ended with nothing but left something undone is archived as any such run, and told: once, with a link to
// the schedule, and counted until its page was opened.
func TestLeftOpen_nothingIsTold(t *testing.T) {
	r := newLeftRig(t)
	r.read(OutcomeNothing, "The bump was blocked.", readAnswer{open: true})
	if n := r.unacknowledged(); n != 0 {
		t.Errorf("counted while it runs: %d", n)
	}
	r.endQuiet(r.tg, "done")
	r.pass()
	got := target(t, r.st, r.tg.ID)
	if got.Status != StatusNothing || !got.LeftOpen || !slices.Equal(r.fs.archived, []string{*r.tg.SessionID}) {
		t.Fatalf("target %+v, archived %v", got, r.fs.archived)
	}
	notes := r.sent()
	if len(notes) != 1 || notes[0].Kind != notify.KindTurnDone || notes[0].Body != "Left open: The bump was blocked." ||
		notes[0].URL != "/schedules/sc1" {
		t.Fatalf("notes %+v", notes)
	}
	if n := r.unacknowledged(); n != 1 {
		t.Errorf("unacknowledged %d, want 1", n)
	}
	if err := r.svc.Acknowledge(t.Context(), "sc1"); err != nil || r.unacknowledged() != 0 {
		t.Errorf("after the page was opened: %d, %v", r.unacknowledged(), err)
	}
	r.pass()
	if n := r.sent(); len(n) != 0 {
		t.Errorf("a later pass told again: %+v", n)
	}
}

// A changed run says in its one note that something stayed undone. Its session stays in the main list, unseen, unless a
// spec session took the matter on: then it is set aside and counts, as any changed run's.
func TestLeftOpen_changedIsToldOnce(t *testing.T) {
	for _, spec := range []bool{false, true} {
		r := newLeftRig(t)
		r.svc.MaxSpecs = 1
		if spec {
			if _, err := r.svc.ReserveSpec(t.Context(), r.tg.ID, "req", "Port it"); err != nil {
				t.Fatal(err)
			}
		}
		r.read(OutcomeChanged, "Released; the deploy was blocked.", readAnswer{open: true})
		r.endQuiet(r.tg, "done")
		r.pass()
		notes := r.sent()
		if len(notes) != 1 || notes[0].Body != "Left open: Released; the deploy was blocked." ||
			notes[0].URL != "/session/"+*r.tg.SessionID {
			t.Errorf("spec %t: notes %+v", spec, notes)
		}
		aside := 0
		if spec {
			aside = 1
		}
		if len(r.fs.settled) != aside || len(r.fs.seen) != aside || r.unacknowledged() != aside {
			t.Errorf("spec %t: settled %v, seen %v, unacknowledged %d", spec, r.fs.settled, r.fs.seen, r.unacknowledged())
		}
	}
}

// The next run puts the session away that stayed in the main list for what it left open: still unseen, the target counts
// from then on; one the owner has looked at is done with.
func TestLeftOpen_replacedUnseenCounts(t *testing.T) {
	for _, unseen := range []bool{true, false} {
		r := newLeftRig(t)
		r.read(OutcomeChanged, "The deploy was blocked.", readAnswer{open: true})
		r.endQuiet(r.tg, "done")
		r.pass()
		one := *r.tg.SessionID
		r.fs.set(one, func(st *sessions.RunState) { st.Unseen = unseen })
		r.tg = r.of(r.again("sc1"), "p1")
		r.read(OutcomeChanged, "All merged.", readAnswer{})
		r.endQuiet(r.tg, "done")
		r.pass()
		if got := r.archivedSessions(); len(got) != 1 || got[0] != one {
			t.Fatalf("archived %v, want %s", got, one)
		}
		want := 1 // the second run's own, set aside
		if unseen {
			want = 2
		}
		if got := r.unacknowledged(); got != want {
			t.Errorf("unseen %t: unacknowledged %d, want %d", unseen, got, want)
		}
	}
}

// A nothing that left something undone and whose session holds work after all becomes changed without a second note.
func TestLeftOpen_leftWorkIsToldOnce(t *testing.T) {
	r := newLeftRig(t)
	r.read(OutcomeNothing, "The push was blocked.", readAnswer{open: true})
	r.fs.archiveErr = lost(true)
	r.endQuiet(r.tg, "done")
	r.pass()
	if got := target(t, r.st, r.tg.ID); got.Status != StatusChanged || got.SetAside {
		t.Fatalf("target %+v", got)
	}
	if notes := r.sent(); len(notes) != 1 || len(r.fs.seen) != 0 {
		t.Errorf("notes %+v, seen %v", notes, r.fs.seen)
	}
}

// The page was opened between the end and the flip: the session that holds work after all is unseen in the main list.
func TestLeftOpen_flipStaysUnseen(t *testing.T) {
	r := newLeftRig(t)
	r.read(OutcomeNothing, "The push was blocked.", readAnswer{open: true})
	r.fs.archiveErr = lost(false)
	r.endQuiet(r.tg, "done")
	r.pass()
	if err := r.svc.Acknowledge(t.Context(), "sc1"); err != nil || r.unacknowledged() != 0 {
		t.Fatalf("acknowledged: %d, %v", r.unacknowledged(), err)
	}
	r.fs.archiveErr = lost(true)
	r.pass()
	if got := target(t, r.st, r.tg.ID); got.Status != StatusChanged || len(r.fs.settled)+len(r.fs.seen) != 0 {
		t.Errorf("target %+v, settled %v, seen %v", got, r.fs.settled, r.fs.seen)
	}
}

// A yes that lands while the run is being ended is told as the page shows it.
func TestLeftOpen_yesDuringTheEndIsTold(t *testing.T) {
	r := newLeftRig(t)
	r.report(r.tg, OutcomeNothing, "Blocked.")
	c := r.call("Blocked.")
	r.svc.Cost = func(ctx context.Context, _ string) (*float64, error) {
		if ok, err := r.st.LeftOpen(ctx, r.tg.ID, "Blocked."); err != nil || !ok {
			t.Errorf("stored %t, %v", ok, err)
		}
		return nil, nil
	}
	r.endQuiet(r.tg, "done")
	r.pass()
	if notes := r.sent(); len(notes) != 1 || r.unacknowledged() != 1 {
		t.Errorf("notes %+v, unacknowledged %d", notes, r.unacknowledged())
	}
	c.answer <- readAnswer{}
	r.settled()
}

// The same sentence reported again keeps what was read in it, and is not read again.
func TestLeftOpen_sameSentenceKeepsIt(t *testing.T) {
	r := newLeftRig(t)
	r.read(OutcomeNothing, "Blocked.", readAnswer{open: true})
	r.report(r.tg, OutcomeNothing, "Blocked.")
	r.settled()
	if !target(t, r.st, r.tg.ID).LeftOpen || len(r.calls) != 0 {
		t.Errorf("left open %t, %d more readings", target(t, r.st, r.tg.ID).LeftOpen, len(r.calls))
	}
}

// A no and a failed call leave the run as its agent reported it.
func TestLeftOpen_noAnswerChangesNothing(t *testing.T) {
	for name, a := range map[string]readAnswer{"no": {}, "failed": {open: true, err: errors.New("503")}} {
		t.Run(name, func(t *testing.T) {
			r := newLeftRig(t)
			r.read(OutcomeNothing, "All current.", a)
			r.endQuiet(r.tg, "done")
			r.pass()
			if got := target(t, r.st, r.tg.ID); got.LeftOpen || got.Status != StatusNothing || len(r.sent()) != 0 {
				t.Errorf("target %+v", got)
			}
		})
	}
}

// A later report replaces what was read in the one before, also when that reading is still under way.
func TestLeftOpen_laterReportWins(t *testing.T) {
	r := newLeftRig(t)
	r.read(OutcomeNothing, "Blocked.", readAnswer{open: true})
	r.report(r.tg, OutcomeNothing, "Blocked again.")
	second := r.call("Blocked again.")
	if target(t, r.st, r.tg.ID).LeftOpen {
		t.Error("the first sentence's reading outlived it")
	}
	r.report(r.tg, OutcomeChanged, "Got through.")
	r.call("Got through.").answer <- readAnswer{}
	second.answer <- readAnswer{open: true}
	r.settled()
	if got := target(t, r.st, r.tg.ID); got.LeftOpen || got.Summary != "Got through." {
		t.Errorf("target %+v", got)
	}
}

// Neither the report nor the run's end waits for the model; an answer after the end is dropped.
func TestLeftOpen_lateAnswerIsDropped(t *testing.T) {
	r := newLeftRig(t)
	r.report(r.tg, OutcomeNothing, "Blocked.")
	c := r.call("Blocked.")
	r.endQuiet(r.tg, "done")
	r.pass()
	if got := target(t, r.st, r.tg.ID); got.Status != StatusNothing {
		t.Fatalf("the run waited for the model: %+v", got)
	}
	c.answer <- readAnswer{open: true}
	r.settled()
	if target(t, r.st, r.tg.ID).LeftOpen || r.unacknowledged() != 0 || len(r.sent()) != 0 {
		t.Error("an answer after the end counted")
	}
}

// The owner put the session away while it ran: what it left undone is no news.
func TestLeftOpen_removedSessionTellsNobody(t *testing.T) {
	r := newLeftRig(t)
	r.read(OutcomeNothing, "Blocked.", readAnswer{open: true})
	r.fs.set(*r.tg.SessionID, func(st *sessions.RunState) { st.Archived = true })
	r.pass()
	if got := target(t, r.st, r.tg.ID); got.Status != StatusNothing || got.LeftOpen || r.unacknowledged() != 0 ||
		len(r.sent()) != 0 {
		t.Errorf("target %+v", got)
	}
}
