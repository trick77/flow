package egress

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "flow.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, p := range []string{"p1", "p2"} {
		if _, err := db.ExecContext(t.Context(), `INSERT INTO projects (id, name) VALUES (?, ?)`, p, "name-"+p); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

type svcRig struct {
	svc    *Service
	db     *sql.DB
	events chan apitypes.AppEvent
	mu     sync.Mutex
	now    time.Time
}

func (r *svcRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *svcRig) advance(d time.Duration) {
	r.mu.Lock()
	r.now = r.now.Add(d)
	r.mu.Unlock()
}

func newSvc(t *testing.T, mode Mode) *svcRig {
	t.Helper()
	r := &svcRig{db: openDB(t), events: make(chan apitypes.AppEvent, 64),
		now: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	r.svc = &Service{Store: SQL{DB: r.db}, Log: slog.New(slog.DiscardHandler), Now: r.clock,
		Publish: func(e apitypes.AppEvent) { r.events <- e },
		Names: func(_ context.Context, project, session string) (string, string) {
			return "name-" + project, "title-" + session
		}}
	if err := r.svc.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if mode != ModeOff {
		if err := r.svc.SetMode(t.Context(), mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(r.svc.Close)
	return r
}

// hold runs Hold in the background; its verdict arrives on the channel.
func (r *svcRig) hold(ctx context.Context, host string, port int, o Origin, wait time.Duration) <-chan Verdict {
	out := make(chan Verdict, 1)
	go func() { out <- r.svc.Hold(ctx, host, port, o, wait) }()
	return out
}

func (r *svcRig) nextEvent(t *testing.T, kind apitypes.AppEventKind) apitypes.AppEvent {
	t.Helper()
	e := waittest.Recv(t, string(kind), r.events)
	if e.Kind != kind {
		t.Fatalf("event %+v, want %s", e, kind)
	}
	return e
}

// A rule put again replaces the verdict and keeps the first asker; the project's delete takes the rules it asked.
func TestSQL_rules(t *testing.T) {
	ctx := t.Context()
	db := openDB(t)
	s := SQL{DB: db}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	a, err := s.PutRule(ctx, RuleRow{Pattern: "a.example", Verdict: Allow, ProjectID: "p1", SessionID: "s1",
		CreatedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	// Answered from a question over a rule by hand: the first asker kept, asked from then on.
	b, err := s.PutRule(ctx, RuleRow{Pattern: "a.example", Verdict: Deny, ProjectID: "p2", Asked: true,
		CreatedAt: t0.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if a.Asked || b.ID != a.ID || b.Verdict != Deny || b.ProjectID != "p1" || b.SessionID != "s1" || !b.Asked {
		t.Errorf("replaced %+v, first %+v", b, a)
	}
	if _, err := s.PutRule(ctx, RuleRow{Pattern: "*.c.example", Verdict: Allow, ProjectID: "p2",
		CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if err := (projects.SQL{DB: db}).Delete(ctx, "p2"); err != nil {
		t.Fatal(err)
	}
	if rules, _ := s.Rules(ctx); len(rules) != 1 {
		t.Errorf("after the delete %+v", rules)
	}
}

func TestService_askOnceAnswerAlwaysLetsEveryWaiterThrough(t *testing.T) {
	r := newSvc(t, ModeAsk)
	o := Origin{SessionID: "s1", ProjectID: "p1"}
	first := r.hold(t.Context(), "a.example", 443, o, time.Hour)
	q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	if q == nil || q.Host != "a.example" || q.Port != 443 || q.ProjectName != "name-p1" {
		t.Fatalf("asked %+v", q)
	}
	// A second connection to the same host and port joins the question.
	second := r.hold(t.Context(), "a.example", 443, Origin{}, time.Hour)
	waittest.For(t, "two waiters", func() bool { return len(r.svc.Asks()) == 1 })
	if err := r.svc.Answer(t.Context(), q.ID, AnswerAlways); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []<-chan Verdict{first, second} {
		if v := waittest.Recv(t, "verdict", ch); v != Allow {
			t.Errorf("verdict %s, want allow", v)
		}
	}
	if e := r.nextEvent(t, apitypes.AppEventKindEgressSettled); e.EgressOutcome != apitypes.EgressOutcomeAllowed {
		t.Errorf("settled %+v", e)
	}
	rules := r.svc.RuleList()
	if len(rules) != 1 || rules[0].Pattern != "a.example" || rules[0].Port != 0 || rules[0].ProjectID != "p1" {
		t.Errorf("rules %+v", rules)
	}
	// The rule without a port covers port 80 too: no question.
	if v := r.svc.Hold(t.Context(), "a.example", 80, Origin{}, time.Hour); v != Allow || len(r.svc.Asks()) != 0 {
		t.Errorf("port 80: %s", v)
	}
}

// An unanswered hold is refused and its question stays; block on an odd port stores that port. No session named
// itself: the rule has no project but is marked asked, not by hand.
func TestService_unansweredIsRefusedQuestionStays(t *testing.T) {
	r := newSvc(t, ModeAsk)
	if v := r.svc.Hold(t.Context(), "b.example", 8443, Origin{}, time.Millisecond); v != Deny {
		t.Errorf("unanswered: %s", v)
	}
	q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	if asks := r.svc.Asks(); len(asks) != 1 || asks[0].ID != q.ID {
		t.Fatalf("question gone after the hold: %+v", asks)
	}
	if err := r.svc.Answer(t.Context(), q.ID, AnswerBlock); err != nil {
		t.Fatal(err)
	}
	if rules := r.svc.RuleList(); len(rules) != 1 || rules[0].Port != 8443 || rules[0].Verdict != Deny ||
		rules[0].ProjectID != "" || !rules[0].Asked {
		t.Errorf("rules %+v", rules)
	}
	if v := r.svc.Hold(t.Context(), "b.example", 8443, Origin{}, time.Hour); v != Deny {
		t.Errorf("blocked: %s", v)
	}
}

func TestService_hourAllowanceRunsOut(t *testing.T) {
	r := newSvc(t, ModeAsk)
	held := r.hold(t.Context(), "d.example", 443, Origin{}, time.Hour)
	q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	if err := r.svc.Answer(t.Context(), q.ID, AnswerHour); err != nil {
		t.Fatal(err)
	}
	if v := waittest.Recv(t, "verdict", held); v != Allow {
		t.Errorf("verdict %s", v)
	}
	if len(r.svc.RuleList()) != 0 {
		t.Error("an hour's allowance stored a rule")
	}
	r.advance(HourAllow)
	if v := Decide("d.example", 443, Origin{}, r.svc.Policy()); v != AskOwner {
		t.Errorf("after the hour: %s", v)
	}
}

// A rule by hand decides the open questions of its host; strict refuses the rest at once.
func TestService_changesSettleOpenQuestions(t *testing.T) {
	r := newSvc(t, ModeAsk)
	held := r.hold(t.Context(), "e.example", 443, Origin{}, time.Hour)
	r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	other := r.hold(t.Context(), "f.example", 443, Origin{}, time.Hour)
	r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: "E.Example.", Verdict: Allow}); err != nil {
		t.Fatal(err)
	}
	if v := waittest.Recv(t, "verdict", held); v != Allow {
		t.Errorf("verdict %s", v)
	}
	if err := r.svc.SetMode(t.Context(), ModeStrict); err != nil {
		t.Fatal(err)
	}
	if v := waittest.Recv(t, "verdict", other); v != Deny {
		t.Errorf("strict: %s", v)
	}
}

// What the store holds is the policy after a restart.
func TestService_loadReadsTheStore(t *testing.T) {
	db := openDB(t)
	s := SQL{DB: db}
	if err := s.SetMode(t.Context(), ModeStrict); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutRule(t.Context(), RuleRow{Pattern: "k.example", Verdict: Allow, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	svc := &Service{Store: s}
	if err := svc.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if v := Decide("k.example", 443, Origin{}, svc.Policy()); v != Allow {
		t.Errorf("k.example %s", v)
	}
	if v := Decide("l.example", 443, Origin{}, svc.Policy()); v != Deny {
		t.Errorf("l.example %s (strict)", v)
	}
}
