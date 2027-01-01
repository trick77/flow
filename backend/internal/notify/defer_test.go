package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/profile"
)

// sentTitles is the title of every message the fake sender took, in order.
func (f *fixture) sentTitles(t *testing.T) []string {
	t.Helper()
	f.sender.mu.Lock()
	defer f.sender.mu.Unlock()
	var out []string
	for _, s := range f.sender.sent {
		var p payload
		if err := json.Unmarshal(s.msg.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p.Title)
	}
	return out
}

// kept is the kept notes, oldest first.
func (f *fixture) kept() []Note {
	f.svc.mu.Lock()
	defer f.svc.mu.Unlock()
	return slices.Clone(f.svc.kept)
}

// idle waits until the worker has nothing left to do.
func (f *fixture) idle(t *testing.T) {
	t.Helper()
	waittest.For(t, "the worker ended", func() bool {
		f.svc.mu.Lock()
		defer f.svc.mu.Unlock()
		return !f.svc.working
	})
}

// deferFixture is a fixture with a tab in front, presence wired to the service, and no timed re-check.
func deferFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.svc.RecheckEvery = time.Hour
	f.svc.Presence.Ended = f.svc.PresenceEnded
	f.svc.Presence.Mark("tab", true)
	return f
}

func still(v bool) func(context.Context) bool { return func(context.Context) bool { return v } }

// A waiting note presence held back is kept and delivered once the last tab leaves while Still holds; one whose
// Still is false is forgotten; a note without Still is dropped. A newer note of a tag replaces the kept one.
func TestDefer_deliveredWhenPresenceEnds(t *testing.T) {
	f := deferFixture(t)
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "old", Tag: "a", Still: still(true)})
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "waits", Tag: "a", Still: still(true)})
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "answered", Tag: "b", Still: still(false)})
	f.svc.Notify(Note{Kind: KindTurnDone, Title: "done", Tag: "c"})
	f.idle(t)
	if kept := f.kept(); len(kept) != 2 || kept[0].Title != "waits" || len(f.sentTitles(t)) != 0 {
		t.Fatalf("kept %+v, sent %v", kept, f.sentTitles(t))
	}
	f.svc.Presence.Mark("tab", false)
	f.idle(t)
	if got := f.sentTitles(t); !slices.Equal(got, []string{"waits", "waits"}) || len(f.kept()) != 0 {
		t.Errorf("sent %v, kept %+v", got, f.kept())
	}
}

// A stop with the tab still in front: nothing remembers a kept note after it, so each that still waits is sent, one
// presence holds back during the stop too; an answered one and a note without Still are not.
func TestDefer_sentAtTheStop(t *testing.T) {
	f := deferFixture(t)
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "waits", Tag: "a", Still: still(true)})
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "answered", Tag: "b", Still: still(false)})
	f.idle(t)
	// The worker is inside this note when the stop begins, with one more queued.
	reading, stopping := make(chan struct{}), make(chan struct{})
	read := f.svc.Profile
	var first sync.Once
	f.svc.Profile = func(ctx context.Context) (profile.Profile, error) {
		first.Do(func() { close(reading); <-stopping })
		return read(ctx)
	}
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "asked last", Tag: "c", Still: still(true)})
	f.svc.Notify(Note{Kind: KindTurnDone, Title: "done", Tag: "d"})
	waittest.Done(t, "the worker reads the profile", reading)
	f.svc.Wait(0)
	close(stopping)
	if !f.svc.Wait(waittest.HangGuard) {
		t.Fatal("the worker did not end")
	}
	got := f.sentTitles(t)
	slices.Sort(got)
	if want := []string{"asked last", "asked last", "waits", "waits"}; !slices.Equal(got, want) { // two browsers
		t.Errorf("sent %v, want %v", got, want)
	}
}

// At most maxKept tags are kept: the oldest goes.
func TestDefer_bounded(t *testing.T) {
	f := deferFixture(t)
	for i := range maxKept + 1 {
		f.svc.Notify(Note{Kind: KindNeedsYou, Title: "t", Tag: fmt.Sprint(i), Still: still(true)})
	}
	f.idle(t)
	if got := f.kept(); len(got) != maxKept || got[0].Tag != "1" {
		t.Errorf("kept %+v", got)
	}
}
