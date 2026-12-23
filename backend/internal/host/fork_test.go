package host

import (
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/trick77/flow/internal/adapterkit"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/host/claude"
)

// forkSpec is the tests' spec of a build forked from spec session spec1.
func forkSpec() Spec {
	s := spec()
	s.Session.WorkIn, s.Session.SpecID, s.Session.ForkOf, s.Session.FromSpec = "spec1", "spec1", "spec1", true
	s.Worktrees = nil
	return s
}

// A fork's first message carries no plan to the agent (the plan is in the conversation it forked), but the note that
// the spec rules are off and the order to build, then the owner's text; the log keeps the spec beside the text, so the
// timeline shows the same card as for any build from a spec.
func TestFork_firstMessage(t *testing.T) {
	f := newFake()
	r := startCfg(t, Config{Spec: forkSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	if _, err := r.h.Command(sendSpec(t, "m1", "Mind the tests")); err != nil {
		t.Fatal(err)
	}
	m := nextSend(t, f)
	if strings.Contains(m.Text, approved.Plan) || m.Spec != nil || m.Text != forkText(approved, "Mind the tests") ||
		!strings.HasSuffix(m.Text, "The owner's message:\n\nMind the tests") {
		t.Errorf("adapter got %+v", m)
	}
	for _, want := range []string{"[Flow: ", "approved the plan above", "fork of the spec session \"Login\"",
		"no longer hold", "rebase onto the default branch",
		"`## Precondition` in the plan that is not met: change nothing", "Build it.]"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text lacks %q: %q", want, m.Text)
		}
	}
	u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 1), event.KindMessageUser)
	if u[0].Text != "Mind the tests" || u[0].Spec == nil || *u[0].Spec != *approved {
		t.Errorf("message.user %+v", u[0])
	}
	if got := forkText(&event.MessageSpec{SessionID: "spec1"}, ""); strings.Contains(got, "\n") ||
		!strings.HasSuffix(got, "Build it.]") || strings.Contains(got, "\"\"") {
		t.Errorf("no title, no text: %q", got)
	}
}

// An orchestrator forked from its spec session gets the same first message: the note and the owner's text, never the
// plan; the log keeps the spec beside the text.
func TestFork_orchestratorFirstMessage(t *testing.T) {
	sp := forkSpec()
	sp.Session.Role = claude.RoleOrchestrator
	f := newFake()
	r := startCfg(t, Config{Spec: sp, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	if _, err := r.h.Command(sendSpec(t, "m1", "Mind the tests")); err != nil {
		t.Fatal(err)
	}
	m := nextSend(t, f)
	if strings.Contains(m.Text, approved.Plan) || m.Spec != nil || m.Text != forkText(approved, "Mind the tests") ||
		!strings.HasSuffix(m.Text, "The owner's message:\n\nMind the tests") {
		t.Errorf("adapter got %+v", m)
	}
	u := payloads[event.UserMessage](t, r.waitKind(event.KindMessageUser, 1), event.KindMessageUser)
	if u[0].Text != "Mind the tests" || u[0].Spec == nil || *u[0].Spec != *approved {
		t.Errorf("message.user %+v", u[0])
	}
}

// A fork's first message carries the note whoever sent it: a peer's message gets it ahead of its own header, an
// owner's message without a spec gets it too; the message after it gets none.
func TestFork_firstMessageAnyOrigin(t *testing.T) {
	f := newFake()
	r := startCfg(t, Config{Spec: forkSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f})
	if _, err := r.h.Command(cmd(t, "m1", event.CmdMessageSend, event.MessageSend{MessageID: "m1", Text: "Status?",
		Origin: event.MessageOriginPeerSession, FromSession: "s9"})); err != nil {
		t.Fatal(err)
	}
	m := nextSend(t, f)
	peer := agentText(event.MessageSend{Text: "Status?", Origin: event.MessageOriginPeerSession, FromSession: "s9"},
		nil, false)
	if m.Text != forkNote("")+"\n\n"+peer {
		t.Errorf("peer's first message %q", m.Text)
	}
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 1)
	if _, err := r.h.Command(send(t, "m2", "Go on")); err != nil {
		t.Fatal(err)
	}
	if m := nextSend(t, f); m.Text != "Go on" {
		t.Errorf("second message %q", m.Text)
	}
	if got := agentText(event.MessageSend{Text: "Build", Origin: event.MessageOriginUser}, nil, true); got !=
		forkText(&event.MessageSpec{}, "Build") || !strings.Contains(got, "no longer hold here") {
		t.Errorf("owner's first message without a spec %q", got)
	}
}

// A fork's cache is cold once its last turn ended more than CacheLife ago by the host's clock; before any turn ended
// it is not.
func TestFork_agentStateCacheCold(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	f := newFake()
	r := startCfg(t, Config{Spec: forkSpec(), LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: f,
		Now: clock})
	advance(2 * adapterkit.CacheLife)
	if r.h.AgentState().CacheCold {
		t.Error("cold before any turn ended")
	}
	if _, err := r.h.Command(send(t, "m1", "Build")); err != nil {
		t.Fatal(err)
	}
	nextSend(t, f)
	endTurn(f, event.TurnOutcomeCompleted)
	r.waitKind(event.KindTurnEnded, 1)
	advance(adapterkit.CacheLife)
	if r.h.AgentState().CacheCold {
		t.Error("cold at exactly CacheLife")
	}
	advance(time.Second)
	if !r.h.AgentState().CacheCold {
		t.Error("warm past CacheLife")
	}
}

// A fork starts from what its spec session had spent (ForkBase): its own reported costs add to it, its own turns'
// model totals replace it once there are any.
func TestFork_agentStatePrior(t *testing.T) {
	sp := forkSpec()
	base := []event.ModelUsage{{Model: "claude-opus-5-5", InputTokens: 100, OutputTokens: 20}}
	sp.ForkBase = &Spent{CostUSD: 1.25, ModelTotals: base}
	r := startCfg(t, Config{Spec: sp, LogPath: filepath.Join(t.TempDir(), "events.jsonl"), Adapter: newFake()})
	got := r.h.AgentState()
	if got.Resume || got.PriorCostUSD != 1.25 || !reflect.DeepEqual(got.PriorModelUsage, base) {
		t.Errorf("first start %+v", got)
	}
}

// SpentIn counts as the host does for a resume: only turns ended after the provider_session notice.
func TestSpentIn(t *testing.T) {
	ev := func(kind event.EventKind, turn string, p any) event.Event {
		t.Helper()
		e, err := event.New("spec1", kind, time.Now(), p)
		if err != nil {
			t.Fatal(err)
		}
		e.Turn = turn
		return e
	}
	cost := func(c float64) *float64 { return &c }
	totals := []event.ModelUsage{{Model: "m", InputTokens: 5, OutputTokens: 1}}
	evs := []event.Event{
		ev(event.KindTurnEnded, "t-1", event.TurnEnded{Outcome: event.TurnOutcomeCompleted, CostUSD: cost(9)}),
		ev(event.KindNotice, "", event.Notice{Code: NoticeProviderSession, Level: event.NoticeLevelInfo}),
		ev(event.KindTurnEnded, "t-2", event.TurnEnded{Outcome: event.TurnOutcomeCompleted, CostUSD: cost(9)}),
		ev(event.KindNotice, "t-3", event.Notice{Code: NoticeProviderSession, Level: event.NoticeLevelInfo}),
		ev(event.KindTurnEnded, "t-3", event.TurnEnded{Outcome: event.TurnOutcomeCompleted, CostUSD: cost(0.5),
			ModelTotals: totals}),
		ev(event.KindTurnEnded, "t-4", event.TurnEnded{Outcome: event.TurnOutcomeCompleted, CostUSD: cost(0.25)}),
	}
	if got := SpentIn(evs); got.CostUSD != 0.75 || !reflect.DeepEqual(got.ModelTotals, totals) {
		t.Errorf("spent %+v", got)
	}
}
