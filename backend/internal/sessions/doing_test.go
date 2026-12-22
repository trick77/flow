package sessions

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/flow/internal/event"
)

type fakeDoer struct {
	mu     sync.Mutex
	inputs []string
}

func (f *fakeDoer) Doing(_ context.Context, _, _, text string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.inputs = append(f.inputs, text)
	return fmt.Sprintf("Words %d", len(f.inputs)), true
}

func (f *fakeDoer) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.inputs)
}

func doingEvent(t *testing.T, kind event.EventKind, turn, parent string, p any) event.Event {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return event.Event{V: 1, TS: time.Now(), Kind: kind, Turn: turn, ParentTool: parent, Data: b}
}

// A running turn is summed up at once, then at most once a minute and only with new text; a subagent's own text does
// not count, the task handed to it does; the turn's end drops the words.
func TestDoing_throttledPerTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeDoer{}
		s := &Service{Doings: f}
		se := Session{ID: "s1", ProjectID: "p1"}
		text := func(turn, parent, x string) {
			s.doingSaw(se, doingEvent(t, event.KindAssistantText, turn, parent, event.AssistantText{Text: x}))
		}
		text("t1", "", "Looking at the guard.")
		synctest.Wait()
		if got := f.calls(); !slices.Equal(got, []string{"Looking at the guard."}) || s.words.doingOf("s1") != "Words 1" {
			t.Fatalf("first call %q, words %q", got, s.words.doingOf("s1"))
		}
		text("t1", "", "Found it.")
		text("t1", "tool-9", "a subagent's own text")
		s.doingSaw(se, doingEvent(t, event.KindToolStarted, "t1", "", event.ToolStarted{ToolID: "a", Name: "Agent",
			Kind: event.ToolKindSubagent, Description: "Map the merge paths"}))
		synctest.Wait()
		if n := len(f.calls()); n != 1 {
			t.Fatalf("%d calls within the minute", n)
		}
		time.Sleep(DoingEvery)
		synctest.Wait()
		want := "Found it.\n\nHanded to a helper: Map the merge paths"
		if got := f.calls(); len(got) != 2 || got[1] != want || s.words.doingOf("s1") != "Words 2" {
			t.Fatalf("calls %q, words %q", got, s.words.doingOf("s1"))
		}
		// Nothing new: no call, the timer could have fired.
		time.Sleep(3 * DoingEvery)
		synctest.Wait()
		if n := len(f.calls()); n != 2 {
			t.Fatalf("%d calls with nothing new", n)
		}
		// Text waiting for its minute when the turn ends: dropped with the words.
		text("t1", "", "More.")
		time.Sleep(DoingEvery / 2)
		text("t1", "", "Still more.")
		s.doingSaw(se, doingEvent(t, event.KindTurnEnded, "t1", "", event.TurnEnded{Outcome: event.TurnOutcomeCompleted}))
		time.Sleep(2 * DoingEvery)
		synctest.Wait()
		if n := len(f.calls()); n != 3 || s.words.doingOf("s1") != "" {
			t.Fatalf("after the turn: %d calls, words %q", n, s.words.doingOf("s1"))
		}
		// A new turn starts afresh.
		text("t2", "", "Next thing.")
		synctest.Wait()
		if got := f.calls(); len(got) != 4 || got[3] != "Next thing." || s.words.doingOf("s1") != "Words 4" {
			t.Fatalf("new turn %q, words %q", got, s.words.doingOf("s1"))
		}
	})
}

// Text a follower reads long after it was written is not summed up.
func TestDoing_oldTextIgnored(t *testing.T) {
	f := &fakeDoer{}
	s := &Service{Doings: f}
	e := doingEvent(t, event.KindAssistantText, "t1", "", event.AssistantText{Text: "Old."})
	e.TS = time.Now().Add(-time.Hour)
	s.doingSaw(Session{ID: "s1"}, e)
	s.titling.Wait()
	if len(f.calls()) != 0 || s.words.doingOf("s1") != "" {
		t.Fatal("old text summed up")
	}
}
