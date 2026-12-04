package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"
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

// keptTags is the tags of the kept notes, oldest first.
func (f *fixture) keptTags() []string {
	f.svc.mu.Lock()
	defer f.svc.mu.Unlock()
	var out []string
	for _, n := range f.svc.kept {
		out = append(out, n.Tag)
	}
	return out
}

// idle waits until the worker has nothing left to do.
func (f *fixture) idle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		f.svc.mu.Lock()
		busy := f.svc.working
		f.svc.mu.Unlock()
		if !busy {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker did not end")
		}
		time.Sleep(time.Millisecond)
	}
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

// A waiting note presence held back is kept and delivered once the last tab leaves (its report, at once) while
// Still holds; one whose Still is false is forgotten; a note without Still is dropped as before.
func TestDefer_deliveredWhenPresenceEnds(t *testing.T) {
	f := deferFixture(t)
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "waits", Tag: "a", Still: still(true)})
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "answered", Tag: "b", Still: still(false)})
	f.svc.Notify(Note{Kind: KindTurnDone, Title: "done", Tag: "c"})
	f.idle(t)
	if got := f.keptTags(); !slices.Equal(got, []string{"a", "b"}) || len(f.sentTitles(t)) != 0 {
		t.Fatalf("kept %v, sent %v", got, f.sentTitles(t))
	}
	f.svc.Presence.Mark("other", true)
	f.svc.Presence.Mark("other", false) // a tab is still in front: no look
	f.idle(t)
	if len(f.keptTags()) != 2 {
		t.Fatalf("kept %v after a tab left while another stays", f.keptTags())
	}
	f.svc.Presence.Mark("tab", false)
	f.idle(t)
	if got := f.sentTitles(t); !slices.Equal(got, []string{"waits", "waits"}) || len(f.keptTags()) != 0 {
		t.Errorf("sent %v, kept %v", got, f.keptTags())
	}
}

// A newer note of the same tag replaces the kept one, suppressed or delivered.
func TestDefer_newerNoteOfTheTagReplaces(t *testing.T) {
	f := deferFixture(t)
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "old", Tag: "a", Still: still(true)})
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "new", Tag: "a", Still: still(true)})
	f.idle(t)
	f.svc.mu.Lock()
	kept := slices.Clone(f.svc.kept)
	f.svc.mu.Unlock()
	if len(kept) != 1 || kept[0].Title != "new" {
		t.Fatalf("kept %+v", kept)
	}
	f.svc.Notify(Note{Kind: KindTurnDone, Title: "done", Tag: "a"}) // suppressed, not deferrable
	f.idle(t)
	if got := f.keptTags(); len(got) != 0 {
		t.Errorf("kept %v after a newer suppressed note", got)
	}

	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "old", Tag: "a", Still: still(true)})
	f.idle(t)
	f.clock.add(presenceTTL) // the tab stops counting without a report
	f.svc.Notify(Note{Kind: KindTurnDone, Title: "delivered", Tag: "a"})
	f.idle(t)
	if got := f.keptTags(); len(got) != 0 || !slices.Equal(f.sentTitles(t), []string{"delivered", "delivered"}) {
		t.Errorf("kept %v, sent %v", got, f.sentTitles(t))
	}
}

// The timer looks at the kept notes while a tab is present (they wait on) and after it stopped counting.
func TestDefer_timedRecheck(t *testing.T) {
	f := deferFixture(t)
	var asked atomic.Int32
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "waits", Tag: "a", Still: func(context.Context) bool {
		asked.Add(1)
		return true
	}})
	f.idle(t)
	f.svc.recheckKept() // still present: waits on, the timer armed again
	f.svc.mu.Lock()
	armed := f.svc.recheck != nil
	f.svc.RecheckEvery = time.Millisecond
	f.svc.recheck.Stop()
	f.svc.recheck = nil
	f.svc.armRecheckLocked()
	f.svc.mu.Unlock()
	if !armed || asked.Load() != 0 {
		t.Fatalf("armed %t, asked %d", armed, asked.Load())
	}
	f.clock.add(presenceTTL)
	deadline := time.Now().Add(5 * time.Second)
	for len(f.sentTitles(t)) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	f.idle(t)
	if got := f.sentTitles(t); !slices.Equal(got, []string{"waits", "waits"}) || asked.Load() != 1 {
		t.Errorf("sent %v, asked %d", got, asked.Load())
	}
}

// At most maxKept tags are kept: the oldest goes.
func TestDefer_bounded(t *testing.T) {
	f := deferFixture(t)
	for i := range maxKept + 1 {
		f.svc.Notify(Note{Kind: KindNeedsYou, Title: "t", Tag: fmt.Sprint(i), Still: still(true)})
	}
	f.idle(t)
	if got := f.keptTags(); len(got) != maxKept || got[0] != "1" || got[maxKept-1] != fmt.Sprint(maxKept) {
		t.Errorf("kept %v", got)
	}
}

// Wait drops the kept notes and the timer; a later end of presence sends nothing.
func TestDefer_waitDropsKept(t *testing.T) {
	f := deferFixture(t)
	f.svc.Notify(Note{Kind: KindNeedsYou, Title: "waits", Tag: "a", Still: still(true)})
	f.idle(t)
	if !f.svc.Wait(5 * time.Second) {
		t.Fatal("Wait")
	}
	f.svc.mu.Lock()
	kept, timer := len(f.svc.kept), f.svc.recheck
	f.svc.mu.Unlock()
	f.svc.Presence.Mark("tab", false)
	if kept != 0 || timer != nil || len(f.sentTitles(t)) != 0 {
		t.Errorf("kept %d, timer %v, sent %v", kept, timer, f.sentTitles(t))
	}
	f.svc.suppressed(Note{Tag: "b", Still: still(true)}) // a note suppressed during the wait is not kept
	if got := f.keptTags(); len(got) != 0 {
		t.Errorf("kept %v during the wait", got)
	}
}

// Go runs its function tracked by Wait; with push off or once Wait began it does not run.
func TestService_Go(t *testing.T) {
	f := newFixture(t)
	release := make(chan struct{})
	var ran atomic.Int32
	f.svc.Go(func() { <-release; ran.Add(1) })
	if f.svc.Wait(10 * time.Millisecond) {
		t.Error("Wait did not wait for Go's function")
	}
	close(release)
	if !f.svc.Wait(5*time.Second) || ran.Load() != 1 {
		t.Fatalf("ran %d", ran.Load())
	}
	f.svc.Go(func() { ran.Add(1) })
	(&Service{}).Go(func() { ran.Add(1) })
	if !f.svc.Wait(time.Second) || ran.Load() != 1 {
		t.Errorf("ran %d after Wait or with push off", ran.Load())
	}
}
