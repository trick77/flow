package schedules

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"
)

// namerCall is one call of the fake namer: the test answers it when it chooses.
type namerCall struct {
	id, prompt string
	answer     chan namerAnswer
}

type namerAnswer struct {
	name string
	ok   bool
}

// fakeNamer hands each call to the test and holds it until the test answers or the call's context ends.
type fakeNamer struct{ calls chan namerCall }

func (f *fakeNamer) name(ctx context.Context, id, prompt string) (string, bool) {
	c := namerCall{id: id, prompt: prompt, answer: make(chan namerAnswer, 1)}
	f.calls <- c
	select {
	case a := <-c.answer:
		return a.name, a.ok
	case <-ctx.Done():
		return "", false
	}
}

type nameRig struct {
	*workerRig
	namer *fakeNamer
}

func newNameRig(t *testing.T) *nameRig {
	t.Helper()
	r := &nameRig{workerRig: newWorkerRig(t), namer: &fakeNamer{calls: make(chan namerCall, 16)}}
	r.svc.Namer = r.namer.name
	return r
}

// call is the namer's next call, which has to be for the schedule and the prompt.
func (r *nameRig) call(id, prompt string) namerCall {
	r.t.Helper()
	c := waittest.Recv(r.t, "a call of the namer", r.namer.calls)
	if c.id != id || c.prompt != prompt {
		r.t.Fatalf("the namer was asked for %q of %s, want %q of %s", c.prompt, c.id, prompt, id)
	}
	return c
}

// settled waits for every namer call under way to have stored or dropped its answer, then says how many calls
// nobody took: the calls an operation made that should have made none.
func (r *nameRig) settled() int {
	r.t.Helper()
	done := make(chan struct{})
	go func() { r.svc.working.Wait(); close(done) }()
	waittest.Done(r.t, "the namer's calls", done)
	return len(r.namer.calls)
}

func (r *nameRig) create(name, prompt string) Schedule {
	r.t.Helper()
	in := input()
	in.Name, in.Prompt = name, prompt
	v, err := r.svc.Create(r.t.Context(), in)
	if err != nil {
		r.t.Fatal(err)
	}
	return v.Schedule
}

func (r *nameRig) update(id string, p Patch) Schedule {
	r.t.Helper()
	v, err := r.svc.Update(r.t.Context(), id, p)
	if err != nil {
		r.t.Fatal(err)
	}
	return v.Schedule
}

// named asserts the stored name and who wrote it.
func (r *nameRig) named(what, id, name, source string) {
	r.t.Helper()
	if got := get(r.t, r.st, id); got.Name != name || got.NameSource != source {
		r.t.Errorf("%s: name %q by %q, want %q by %q", what, got.Name, got.NameSource, name, source)
	}
}

func (r *nameRig) publishedTimes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.published)
}

// helperNamed is a schedule the helper named "Bump deps" from the prompt "Check the deps".
func (r *nameRig) helperNamed() Schedule {
	r.t.Helper()
	sch := r.create("", "Check the deps")
	r.call(sch.ID, "Check the deps").answer <- namerAnswer{"Bump deps", true}
	if n := r.settled(); n != 0 {
		r.t.Fatalf("%d namer calls left", n)
	}
	r.named("named by the helper", sch.ID, "Bump deps", SourceHelper)
	return get(r.t, r.st, sch.ID)
}

// A schedule saved without a name has the prompt's first line at once, and the helper's name once it answers,
// cleaned as a name is and published.
func TestName_helperWritesIt(t *testing.T) {
	r := newNameRig(t)
	sch := r.create(" ", "Check the deps\nand bump what is behind.")
	if sch.Name != "Check the deps" || sch.NameSource != SourcePrompt {
		t.Errorf("created as %q by %q", sch.Name, sch.NameSource)
	}
	c := r.call(sch.ID, "Check the deps\nand bump what is behind.")
	if n := r.publishedTimes(); n != 1 {
		t.Errorf("published %d times before the helper answered", n)
	}
	r.advance(time.Minute)
	c.answer <- namerAnswer{"  Bump\tstale  deps\nbecause", true}
	if n := r.settled(); n != 0 {
		t.Errorf("%d more namer calls", n)
	}
	r.named("after the answer", sch.ID, "Bump stale deps", SourceHelper)
	if got := get(t, r.st, sch.ID); !got.UpdatedAt.Equal(t0.Add(time.Minute)) {
		t.Errorf("updated_at %v, want the rename's time", got.UpdatedAt)
	}
	r.mu.Lock()
	published := slices.Clone(r.published)
	r.mu.Unlock()
	if !slices.Equal(published, []string{sch.ID, sch.ID}) {
		t.Errorf("published %v, want the create and the rename", published)
	}
}

// The owner's name is the owner's: nobody is asked, on the rig whose namer the other tests see called.
func TestName_ownersNameAsksNobody(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("Nightly deps", "Check the deps")
	if n := r.settled(); n != 0 {
		t.Errorf("%d namer calls for an owner's name", n)
	}
	r.named("created with a name", sch.ID, "Nightly deps", SourceOwner)
	// Nor by an edit that leaves the name alone.
	r.update(sch.ID, Patch{Prompt: ptr("Check them again"), Enabled: ptr(false)})
	if n := r.settled(); n != 0 {
		t.Errorf("%d namer calls for an edit of an owner-named schedule", n)
	}
	r.named("edited", sch.ID, "Nightly deps", SourceOwner)
}

// An answer for a prompt that was edited meanwhile is dropped: the name would be the old prompt's.
func TestName_answerAfterThePromptChanged(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("", "Check the deps")
	first := r.call(sch.ID, "Check the deps")
	if got := r.update(sch.ID, Patch{Prompt: ptr("Sweep the logs")}); got.Name != "Sweep the logs" ||
		got.NameSource != SourcePrompt {
		t.Errorf("after the edit: %q by %q", got.Name, got.NameSource)
	}
	second := r.call(sch.ID, "Sweep the logs")
	first.answer <- namerAnswer{"Bump deps", true}
	second.answer <- namerAnswer{"", false}
	if n := r.settled(); n != 0 {
		t.Errorf("%d more namer calls", n)
	}
	r.named("after the stale answer", sch.ID, "Sweep the logs", SourcePrompt)
	if n := r.publishedTimes(); n != 2 {
		t.Errorf("published %d times, want the create and the edit", n)
	}
}

// An answer that comes after the owner typed a name is dropped.
func TestName_answerAfterTheOwnerNamedIt(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("", "Check the deps")
	c := r.call(sch.ID, "Check the deps")
	r.update(sch.ID, Patch{Name: ptr(" Mine ")})
	c.answer <- namerAnswer{"Bump deps", true}
	if n := r.settled(); n != 0 {
		t.Errorf("%d more namer calls", n)
	}
	r.named("after the late answer", sch.ID, "Mine", SourceOwner)
}

// No helper model, no answer, or one with nothing to read in it: the prompt's first line stays.
func TestName_derivedStays(t *testing.T) {
	r := newNameRig(t)
	r.svc.Namer = nil
	sch := r.create("", "Check the deps")
	r.named("no namer", sch.ID, "Check the deps", SourcePrompt)
	if n := r.settled(); n != 0 {
		t.Errorf("%d namer calls without a namer", n)
	}
	for what, a := range map[string]namerAnswer{
		"no answer":       {"Bump deps", false},
		"nothing to read": {"\x00\t \n", true},
	} {
		r := newNameRig(t)
		sch := r.create("", "Check the deps")
		r.call(sch.ID, "Check the deps").answer <- a
		if n := r.settled(); n != 0 {
			t.Errorf("%s: %d more namer calls", what, n)
		}
		r.named(what, sch.ID, "Check the deps", SourcePrompt)
		if n := r.publishedTimes(); n != 1 {
			t.Errorf("%s: published %d times", what, n)
		}
	}
}

// old stores a schedule from before the name's source was recorded.
func (r *nameRig) old(id, name, prompt string) {
	r.t.Helper()
	if err := r.st.Create(r.t.Context(), Schedule{ID: id, Name: name, Prompt: prompt, ProjectIDs: []string{"p1"},
		Provider: "claude", Model: "opus", Mode: "auto", IntervalText: "every day", CronTemplate: "~ 7~22 * * *",
		Cron: "0 9 * * *", TimeZone: "Europe/Zurich", Enabled: true, NextRunAt: ptr(t0.Add(time.Hour)),
		CreatedAt: t0.Add(-time.Hour)}); err != nil {
		r.t.Fatal(err)
	}
	r.named("stored", id, name, "")
}

// A schedule from before the source was recorded tells by its name: the prompt's first line is written again by
// any update, a pause too; another name is the owner's and stays.
func TestName_updateOfAnOldSchedule(t *testing.T) {
	r := newNameRig(t)
	r.old("derived", "Check the deps", "Check the deps\nall of them")
	if got := r.update("derived", Patch{Enabled: ptr(false)}); got.Name != "Check the deps" ||
		got.NameSource != SourcePrompt || got.Enabled {
		t.Errorf("paused: %q by %q, enabled %v", got.Name, got.NameSource, got.Enabled)
	}
	r.call("derived", "Check the deps\nall of them").answer <- namerAnswer{"Bump deps", true}
	if n := r.settled(); n != 0 {
		t.Errorf("%d more namer calls", n)
	}
	r.named("an old derived name", "derived", "Bump deps", SourceHelper)

	r.old("typed", "Nightly", "Check the deps")
	if got := r.update("typed", Patch{Effort: ptr("high")}); got.Name != "Nightly" || got.NameSource != SourceOwner {
		t.Errorf("an old typed name: %q by %q", got.Name, got.NameSource)
	}
	if n := r.settled(); n != 0 {
		t.Errorf("%d namer calls for an old typed name", n)
	}
}

// The helper's name stands while its prompt does: a pause, or an empty name on a schedule Flow names already, asks
// for nothing. A new prompt is named again.
func TestName_updateOfAHelperNamedSchedule(t *testing.T) {
	r := newNameRig(t)
	sch := r.helperNamed()
	for what, p := range map[string]Patch{
		"a pause":            {Enabled: ptr(false)},
		"the same prompt":    {Prompt: ptr(" Check the deps ")},
		"an empty name":      {Name: ptr("")},
		"a resume, an edit":  {Enabled: ptr(true), Effort: ptr("high")},
		"a blank name again": {Name: ptr("  "), ProjectIDs: []string{"p3"}},
	} {
		if got := r.update(sch.ID, p); got.Name != "Bump deps" || got.NameSource != SourceHelper {
			t.Errorf("%s: %q by %q", what, got.Name, got.NameSource)
		}
		if n := r.settled(); n != 0 {
			t.Fatalf("%s: %d namer calls", what, n)
		}
	}
	if got := r.update(sch.ID, Patch{Prompt: ptr("Sweep the logs")}); got.Name != "Sweep the logs" ||
		got.NameSource != SourcePrompt {
		t.Errorf("a new prompt: %q by %q", got.Name, got.NameSource)
	}
	r.call(sch.ID, "Sweep the logs").answer <- namerAnswer{"Log sweep", true}
	if n := r.settled(); n != 0 {
		t.Errorf("%d more namer calls", n)
	}
	r.named("the new prompt's name", sch.ID, "Log sweep", SourceHelper)
}

// An empty name hands an owner's name back to Flow: the prompt's first line, then the helper's.
func TestName_emptyNameIsAutomaticAgain(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("Nightly deps", "Check the deps")
	if got := r.update(sch.ID, Patch{Name: ptr("")}); got.Name != "Check the deps" || got.NameSource != SourcePrompt {
		t.Errorf("handed back: %q by %q", got.Name, got.NameSource)
	}
	r.call(sch.ID, "Check the deps").answer <- namerAnswer{"Bump deps", true}
	if n := r.settled(); n != 0 {
		t.Errorf("%d more namer calls", n)
	}
	r.named("named again", sch.ID, "Bump deps", SourceHelper)
	// And a typed one takes it back.
	if got := r.update(sch.ID, Patch{Name: ptr("Mine")}); got.Name != "Mine" || got.NameSource != SourceOwner {
		t.Errorf("typed again: %q by %q", got.Name, got.NameSource)
	}
	if n := r.settled(); n != 0 {
		t.Errorf("%d namer calls for a typed name", n)
	}
}

// Shutdown ends a call under way: WaitSchedules returns, nothing is stored, and no call starts after it.
func TestName_shutdown(t *testing.T) {
	r := newNameRig(t)
	base, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.svc.Base = base
	sch := r.create("", "Check the deps")
	r.call(sch.ID, "Check the deps")
	cancel()
	done := make(chan struct{})
	go func() { r.svc.WaitSchedules(); close(done) }()
	waittest.Done(t, "WaitSchedules with a namer call under way", done)
	r.named("after shutdown", sch.ID, "Check the deps", SourcePrompt)
	late := r.create("", "Sweep the logs")
	if n := r.settled(); n != 0 {
		t.Errorf("%d namer calls after the wait began", n)
	}
	r.named("created while shutting down", late.ID, "Sweep the logs", SourcePrompt)
}
