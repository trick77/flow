package schedules

import (
	"context"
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

// A schedule saved without a name has the prompt's first line at once, and the helper's name once it answers,
// cleaned as a name is.
func TestName_helperWritesIt(t *testing.T) {
	r := newNameRig(t)
	sch := r.create(" ", "Check the deps\nand bump what is behind.")
	if sch.Name != "Check the deps" || sch.NameSource != SourcePrompt {
		t.Errorf("created as %q by %q", sch.Name, sch.NameSource)
	}
	c := r.call(sch.ID, "Check the deps\nand bump what is behind.")
	r.advance(time.Minute)
	c.answer <- namerAnswer{"  Bump\tstale  deps\nbecause", true}
	if n := r.settled(); n != 0 {
		t.Errorf("%d more namer calls", n)
	}
	r.named("after the answer", sch.ID, "Bump stale deps", SourceHelper)
}

// The owner's name is the owner's: nobody is asked.
func TestName_ownersNameAsksNobody(t *testing.T) {
	r := newNameRig(t)
	sch := r.create("Nightly deps", "Check the deps")
	r.update(sch.ID, Patch{Prompt: ptr("Check them again")})
	if n := r.settled(); n != 0 {
		t.Errorf("%d namer calls for an owner's name", n)
	}
	r.named("edited", sch.ID, "Nightly deps", SourceOwner)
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
