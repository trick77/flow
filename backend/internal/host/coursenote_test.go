package host

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/turnfacts"
	"github.com/trick77/ship/kit/waittest"
)

// A release made outside the session, found by its tag while the session rests: the next message tells the agent,
// once. The log keeps the owner's own text; a restart neither loses the note nor repeats it; a command carries none;
// after a compaction it goes again.
func TestCourseNote_aTagFoundBetweenTurns(t *testing.T) {
	s := spec()
	s.Session.Replay, s.Session.ProjectID = false, "p1"
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Ahead: 1})
	repos := newFakeRepos()
	repos.tip = "m1"
	f := newFake()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	r := startCfg(t, Config{Spec: s, LogPath: path, Adapter: f, Push: g.read, Repos: repos})
	r.waitKind(event.KindCourseUpdated, 1)

	told := func(evs []event.Event) []string {
		var out []string
		for _, p := range payloads[event.TurnStarted](t, evs, event.KindTurnStarted) {
			out = append(out, p.CourseNote)
		}
		return out
	}
	turn := func(f *fakeAdapter, id, text string) string {
		t.Helper()
		if _, err := r.h.Command(send(t, id, text)); err != nil {
			t.Fatal(err)
		}
		return nextSend(t, f).Text
	}

	// The session merges in its first turn; nobody releases.
	turn(f, "m1", "ship it")
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "m", Name: "Bash", Kind: event.ToolKindBash,
		Command: "gh pr merge 12 --rebase"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "m", Status: event.ToolStatusOk})
	r.waitKind(event.KindCoursePinned, 1)
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 1)

	// Someone else releases: the tag holds the merge.
	repos.set(func(r *fakeRepos) {
		r.tags = []turnfacts.Tag{{Name: "1.2.3", SHA: "t1"}}
		r.holds["m1>t1"] = true
	})
	r.h.tags.poke()
	r.waitKind(event.KindCourseTagged, 1)

	// The host restarts before the owner writes: what the agent was not told is in the log, not in memory.
	r.stop()
	f = newFake()
	r = startCfg(t, Config{Spec: s, LogPath: path, Adapter: f, Push: g.read, Repos: repos})

	const release = "released 1.2.3 (tag on origin, no release command of this session)"
	got := turn(f, "m2", "deployed?")
	if !strings.HasPrefix(got, "[Flow: where this session's work stands") || !strings.Contains(got, release) ||
		!strings.Contains(got, "#12 merged by rebase") || !strings.HasSuffix(got, "]\n\ndeployed?") {
		t.Fatalf("the agent got %q", got)
	}
	evs := r.waitKind(event.KindTurnStarted, 2)
	users := payloads[event.UserMessage](t, evs, event.KindMessageUser)
	if last := users[len(users)-1]; last.Text != "deployed?" {
		t.Fatalf("message.user %q", last.Text)
	}
	if n := told(evs); len(n) != 2 || !strings.Contains(n[1], release) || got != n[1]+"\n\ndeployed?" {
		t.Fatalf("turn.started notes %q", n)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 2)

	// Nothing changed: the next message is the owner's alone.
	if got := turn(f, "m3", "and now?"); got != "and now?" {
		t.Fatalf("the agent got %q", got)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 3)

	// A restart does not tell it again.
	r.stop()
	f = newFake()
	r = startCfg(t, Config{Spec: s, LogPath: path, Adapter: f, Push: g.read, Repos: repos})
	if got := turn(f, "m4", "still there?"); got != "still there?" {
		t.Fatalf("after a restart the agent got %q", got)
	}
	// The provider compacts the conversation: what it was told may be gone.
	f.out <- draft(event.KindNotice, event.Notice{Code: noticeCompacted, Level: event.NoticeLevelInfo})
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 4)

	// A command stays a command; the note waits for the next message.
	if got := turn(f, "m5", "/code-review high"); got != "/code-review high" {
		t.Fatalf("a command got %q", got)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 5)
	if got := turn(f, "m6", "go on"); !strings.Contains(got, release) || !strings.HasSuffix(got, "]\n\ngo on") {
		t.Fatalf("after a compaction the agent got %q", got)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 6)

	// /clear empties the provider's conversation: the message after it tells the course again.
	if got := turn(f, "m7", "/clear"); got != "/clear" {
		t.Fatalf("/clear got %q", got)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 7)
	if got := turn(f, "m8", "back"); !strings.Contains(got, release) {
		t.Fatalf("after /clear the agent got %q", got)
	}
	// That turn fails: its message may never have reached the provider, so the next one carries the note again. A
	// message that opens with Flow's line on who speaks keeps that line first.
	endTurn(f, event.TurnOutcomeError)
	r.waitKind(event.KindTurnEnded, 8)
	if _, err := r.h.Command(cmd(t, "m9", event.CmdMessageSend, event.MessageSend{MessageID: "m9", Text: "merge it",
		Origin: event.MessageOriginParentSession})); err != nil {
		t.Fatal(err)
	}
	if got := nextSend(t, f).Text; !strings.HasPrefix(got, fromParent+"\nmerge it\n\n[Flow: where") ||
		!strings.HasSuffix(got, release+"]") {
		t.Fatalf("a parent's message got %q", got)
	}
}

// A release made long after the session's last turn, when no clock reads origin any more: the message itself has the
// tags read, so the agent is told with it and not one message late.
func TestCourseNote_readsTheTagsAheadOfTheMessage(t *testing.T) {
	was := tagFreshWait
	tagFreshWait = 30 * time.Second // a busy machine; still well below tagReadWait, by which the fake tells the reads apart
	t.Cleanup(func() { tagFreshWait = was })
	s := spec()
	s.Session.Replay, s.Session.ProjectID = false, "p1"
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1", Pushed: "c1", Ahead: 1})
	repos := newFakeRepos()
	repos.tip = "m1"
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Push: g.read,
		Repos: repos})
	r.waitKind(event.KindCourseUpdated, 1)
	if _, err := r.h.Command(send(t, "m1", "ship it")); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	f.out <- draft(event.KindToolStarted, event.ToolStarted{ToolID: "m", Name: "Bash", Kind: event.ToolKindBash,
		Command: "gh pr merge 12 --rebase"})
	f.out <- draft(event.KindToolFinished, event.ToolFinished{ToolID: "m", Status: event.ToolStatusOk})
	r.waitKind(event.KindCoursePinned, 1)
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 1)
	// The merge waits for its tag. The turn's end has the watch read once more, at any time from here on.
	waittest.For(t, "the watch read origin's tags", func() bool { _, listed := repos.counts(); return listed >= 1 })
	if n := count(r.events(), event.KindCourseTagged); n != 0 {
		t.Fatalf("tagged %d times with no tag on origin", n)
	}
	// Flow's retry of a message already applied is a duplicate: it does not read origin first.
	ahead := func() (n int) { repos.set(func(r *fakeRepos) { n = r.ahead }); return n }
	before := ahead()
	if dup, err := r.h.Command(send(t, "m1", "ship it")); err != nil || !dup {
		t.Fatalf("retry: duplicate %v, %v", dup, err)
	}
	if after := ahead(); after != before {
		t.Errorf("a duplicate read origin's tags: %d lists, %d before", after, before)
	}
	// A new message does, while the merge still waits.
	if _, err := r.h.Command(send(t, "m2", "not yet?")); err != nil {
		t.Fatal(err)
	}
	if after := ahead(); after != before+1 {
		t.Errorf("a new message read origin's tags: %d lists, %d before", after, before)
	}
	nextSend(t, f)
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 2)
	repos.set(func(r *fakeRepos) {
		r.tags = []turnfacts.Tag{{Name: "1.2.3", SHA: "t1"}}
		r.holds["m1>t1"] = true
	})
	if _, err := r.h.Command(send(t, "m3", "released?")); err != nil {
		t.Fatal(err)
	}
	if got := nextSend(t, f).Text; !strings.Contains(got, "released 1.2.3 (tag on origin") {
		t.Fatalf("the agent got %q", got)
	}
}

// A session with nothing established gets no note: the first message is the owner's text.
func TestCourseNote_noneForAnEmptyCourse(t *testing.T) {
	s := spec()
	s.Session.Replay, s.Session.ProjectID = false, "p1"
	g := &fakeGit{}
	g.set(turnfacts.PushState{Head: "c1"})
	f := newFake()
	r := startCfg(t, Config{Spec: s, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f, Push: g.read})
	r.waitKind(event.KindCourseUpdated, 1)
	if _, err := r.h.Command(send(t, "m1", "go")); err != nil {
		t.Fatal(err)
	}
	if got := nextSend(t, f).Text; got != "go" {
		t.Fatalf("the agent got %q", got)
	}
	if n := payloads[event.TurnStarted](t, r.waitKind(event.KindTurnStarted, 1), event.KindTurnStarted); n[0].CourseNote != "" {
		t.Fatalf("turn.started note %q", n[0].CourseNote)
	}
}
