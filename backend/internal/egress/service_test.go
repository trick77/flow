package egress

import (
	"context"
	"database/sql"
	"errors"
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
	asked  chan Ask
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
	r := &svcRig{db: openDB(t), events: make(chan apitypes.AppEvent, 64), asked: make(chan Ask, 64),
		now: time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)}
	r.svc = &Service{Store: SQL{DB: r.db}, Log: slog.New(slog.DiscardHandler), Now: r.clock,
		Publish: func(e apitypes.AppEvent) { r.events <- e },
		Asked:   func(a Ask) { r.asked <- a },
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

func TestSQL_rules(t *testing.T) {
	ctx := t.Context()
	db := openDB(t)
	s := SQL{DB: db}
	if m, err := s.Mode(ctx); err != nil || m != ModeOff {
		t.Fatalf("default mode %q %v, want off", m, err)
	}
	if err := s.SetMode(ctx, ModeStrict); err != nil {
		t.Fatal(err)
	}
	if m, _ := s.Mode(ctx); m != ModeStrict {
		t.Errorf("mode %q", m)
	}
	t0 := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	a, err := s.PutRule(ctx, RuleRow{Pattern: "a.example", Verdict: Allow, ProjectID: "p1", SessionID: "s1",
		CreatedAt: t0})
	if err != nil {
		t.Fatal(err)
	}
	// The same pattern without a port again: one row (no port counts as one value), the verdict replaced, the first
	// asker kept.
	b, err := s.PutRule(ctx, RuleRow{Pattern: "a.example", Verdict: Deny, ProjectID: "p2", CreatedAt: t0.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != a.ID || b.Verdict != Deny || b.ProjectID != "p1" || b.SessionID != "s1" || !b.CreatedAt.Equal(t0) {
		t.Errorf("replaced %+v, first %+v", b, a)
	}
	if _, err := s.PutRule(ctx, RuleRow{Pattern: "a.example", Port: 8443, Verdict: Allow, CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PutRule(ctx, RuleRow{Pattern: "b.example", Verdict: Allow, ProjectID: "nope",
		CreatedAt: t0}); !errors.Is(err, ErrNoProject) {
		t.Errorf("unknown project: %v", err)
	}
	if _, err := s.PutRule(ctx, RuleRow{Pattern: "*.c.example", Verdict: Allow, ProjectID: "p2",
		CreatedAt: t0.Add(2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	rules, err := s.Rules(ctx)
	if err != nil || len(rules) != 3 || rules[0].Pattern != "*.c.example" {
		t.Fatalf("rules %+v %v", rules, err)
	}
	// The project's delete (the projects store's own, one transaction) takes the rules it asked first.
	if err := (projects.SQL{DB: db}).Delete(ctx, "p2"); err != nil {
		t.Fatal(err)
	}
	rules, _ = s.Rules(ctx)
	if len(rules) != 2 {
		t.Errorf("after the delete %+v", rules)
	}
	if err := s.DeleteRule(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRule(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

func TestService_askOnceAnswerAlwaysLetsEveryWaiterThrough(t *testing.T) {
	r := newSvc(t, ModeAsk)
	o := Origin{SessionID: "s1", ProjectID: "p1"}
	first := r.hold(t.Context(), "a.example", 443, o, time.Hour)
	e := r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	q := e.EgressAsk
	if q == nil || q.Host != "a.example" || q.Port != 443 || q.ProjectName != "name-p1" || q.SessionTitle != "title-s1" ||
		!q.ExpiresAt.Equal(q.AskedAt.Add(AskOpen)) {
		t.Fatalf("asked %+v", q)
	}
	if a := waittest.Recv(t, "asked hook", r.asked); a.ID != q.ID {
		t.Errorf("hook %+v", a)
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
	e = r.nextEvent(t, apitypes.AppEventKindEgressSettled)
	if e.EgressAskID != q.ID || e.EgressOutcome != apitypes.EgressOutcomeAllowed {
		t.Errorf("settled %+v", e)
	}
	rules := r.svc.RuleList()
	if len(rules) != 1 || rules[0].Pattern != "a.example" || rules[0].Port != 0 || rules[0].ProjectID != "p1" ||
		rules[0].SessionID != "s1" || rules[0].Verdict != Allow {
		t.Errorf("rules %+v", rules)
	}
	// The rule without a port covers port 80 too: no question.
	if v := r.svc.Hold(t.Context(), "a.example", 80, Origin{}, time.Hour); v != Allow {
		t.Errorf("port 80: %s", v)
	}
	if len(r.svc.Asks()) != 0 || len(r.asked) != 0 {
		t.Errorf("asked again: %+v", r.svc.Asks())
	}
}

func TestService_unansweredIsRefusedQuestionStaysThenExpires(t *testing.T) {
	r := newSvc(t, ModeAsk)
	if v := r.svc.Hold(t.Context(), "b.example", 8443, Origin{}, time.Millisecond); v != Deny {
		t.Errorf("unanswered: %s", v)
	}
	q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	if q.ProjectID != "" || q.ProjectName != "" {
		t.Errorf("no origin, named %+v", q)
	}
	if asks := r.svc.Asks(); len(asks) != 1 || asks[0].ID != q.ID {
		t.Fatalf("question gone after the hold: %+v", asks)
	}
	// Block on a port other than 443 and 80 stores that port: the next try is refused at once, not asked again.
	if err := r.svc.Answer(t.Context(), q.ID, AnswerBlock); err != nil {
		t.Fatal(err)
	}
	if e := r.nextEvent(t, apitypes.AppEventKindEgressSettled); e.EgressOutcome != apitypes.EgressOutcomeBlocked {
		t.Errorf("settled %+v", e)
	}
	if rules := r.svc.RuleList(); len(rules) != 1 || rules[0].Port != 8443 || rules[0].Verdict != Deny {
		t.Errorf("rules %+v", rules)
	}
	if v := r.svc.Hold(t.Context(), "b.example", 8443, Origin{}, time.Hour); v != Deny {
		t.Errorf("blocked: %s", v)
	}
	if err := r.svc.Answer(t.Context(), q.ID, AnswerAlways); !errors.Is(err, ErrNotFound) {
		t.Errorf("answer to a closed question: %v", err)
	}

	// A question nobody answers closes after Open.
	r.svc.Open = time.Millisecond
	r.svc.Hold(t.Context(), "c.example", 443, Origin{}, time.Nanosecond)
	// It may close before it was announced (then it never is): skip an asked.
	e := waittest.Recv(t, "event", r.events)
	if e.Kind == apitypes.AppEventKindEgressAsked {
		e = waittest.Recv(t, "event", r.events)
	}
	if e.Kind != apitypes.AppEventKindEgressSettled || e.EgressOutcome != apitypes.EgressOutcomeExpired {
		t.Errorf("expired %+v", e)
	}
	waittest.For(t, "question closed", func() bool { return len(r.svc.Asks()) == 0 })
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
	if v := Decide("d.example", 80, Origin{}, r.svc.Policy()); v != Allow {
		t.Errorf("port 80 within the hour: %s", v)
	}
	r.advance(HourAllow)
	if v := Decide("d.example", 443, Origin{}, r.svc.Policy()); v != AskOwner {
		t.Errorf("after the hour: %s", v)
	}
}

func TestService_changesSettleOpenQuestions(t *testing.T) {
	r := newSvc(t, ModeAsk)
	held443 := r.hold(t.Context(), "e.example", 443, Origin{}, time.Hour)
	r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	held80 := r.hold(t.Context(), "e.example", 80, Origin{}, time.Hour)
	r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	other := r.hold(t.Context(), "f.example", 443, Origin{}, time.Hour)
	r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	// A rule by hand for the host (spelled loosely) decides both ports' questions.
	rule, err := r.svc.Put(t.Context(), RuleRow{Pattern: "E.Example.", Verdict: Allow})
	if err != nil || rule.Pattern != "e.example" {
		t.Fatalf("put %+v %v", rule, err)
	}
	for _, ch := range []<-chan Verdict{held443, held80} {
		if v := waittest.Recv(t, "verdict", ch); v != Allow {
			t.Errorf("verdict %s", v)
		}
	}
	// Strict refuses the rest at once.
	if err := r.svc.SetMode(t.Context(), ModeStrict); err != nil {
		t.Fatal(err)
	}
	if v := waittest.Recv(t, "verdict", other); v != Deny {
		t.Errorf("strict: %s", v)
	}
	if v := r.svc.Hold(t.Context(), "g.example", 443, Origin{}, time.Hour); v != Deny {
		t.Errorf("strict hold: %s", v)
	}
	if err := r.svc.Remove(t.Context(), rule.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Remove(t.Context(), rule.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("second remove: %v", err)
	}
	if v := Decide("e.example", 443, Origin{}, r.svc.Policy()); v != Deny {
		t.Errorf("removed rule, strict: %s", v)
	}
	// Off lets an open question through.
	if err := r.svc.SetMode(t.Context(), ModeAsk); err != nil {
		t.Fatal(err)
	}
	waitOff := r.hold(t.Context(), "h.example", 443, Origin{}, time.Hour)
	waittest.For(t, "question", func() bool { return len(r.svc.Asks()) == 1 })
	if err := r.svc.SetMode(t.Context(), ModeOff); err != nil {
		t.Fatal(err)
	}
	if v := waittest.Recv(t, "verdict", waitOff); v != Unlisted {
		t.Errorf("off: %s", v)
	}
	if m, _ := (SQL{DB: r.db}).Mode(t.Context()); m != ModeOff || r.svc.Mode() != ModeOff {
		t.Errorf("mode stored %q, memory %q", m, r.svc.Mode())
	}
}

func TestService_answerForADeletedProjectStoresNoAsker(t *testing.T) {
	r := newSvc(t, ModeAsk)
	held := r.hold(t.Context(), "i.example", 443, Origin{ProjectID: "p2", SessionID: "s2"}, time.Hour)
	q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	if err := (projects.SQL{DB: r.db}).Delete(t.Context(), "p2"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Answer(t.Context(), q.ID, AnswerAlways); err != nil {
		t.Fatal(err)
	}
	waittest.Recv(t, "verdict", held)
	if rules := r.svc.RuleList(); len(rules) != 1 || rules[0].ProjectID != "" || rules[0].SessionID != "" {
		t.Errorf("rules %+v", rules)
	}
}

func TestService_refusals(t *testing.T) {
	r := newSvc(t, ModeAsk)
	ctx := t.Context()
	for _, c := range []struct {
		row   RuleRow
		field string
	}{
		{RuleRow{Pattern: "1.2.3.4", Verdict: Allow}, "verdict"},
		{RuleRow{Pattern: "1.2.3.0/24", Port: 443, Verdict: Deny}, "port"},
		{RuleRow{Pattern: "2001:db8::1", Verdict: Deny}, "pattern"},
		{RuleRow{Pattern: "2001:db8::/32", Verdict: Deny}, "pattern"},
		{RuleRow{Pattern: "1.2.3.0/33", Verdict: Deny}, "pattern"},
		{RuleRow{Pattern: "localhost", Verdict: Allow}, "pattern"},
		{RuleRow{Pattern: "a..example", Verdict: Allow}, "pattern"},
		{RuleRow{Pattern: "*.", Verdict: Allow}, "pattern"},
		{RuleRow{Pattern: "a.example", Port: 70000, Verdict: Allow}, "port"},
		{RuleRow{Pattern: "a.example", Verdict: "maybe"}, "verdict"},
	} {
		var inv ErrInvalid
		if _, err := r.svc.Put(ctx, c.row); !errors.As(err, &inv) || inv.Field != c.field || inv.Error() == "" {
			t.Errorf("%+v: %v, want field %s", c.row, err, c.field)
		}
	}
	var inv ErrInvalid
	if err := r.svc.SetMode(ctx, "sometimes"); !errors.As(err, &inv) || inv.Field != "mode" {
		t.Errorf("mode: %v", err)
	}
	if err := r.svc.Answer(ctx, "x", "maybe"); !errors.As(err, &inv) || inv.Field != "answer" {
		t.Errorf("answer: %v", err)
	}
	if err := r.svc.Answer(ctx, "x", AnswerAlways); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown question: %v", err)
	}
	// A client gone ends the hold, refused; the question stays for the owner.
	cctx, cancel := context.WithCancel(ctx)
	held := r.hold(cctx, "j.example", 443, Origin{}, time.Hour)
	r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	cancel()
	if v := waittest.Recv(t, "verdict", held); v != Deny {
		t.Errorf("client gone: %s", v)
	}
	if len(r.svc.Asks()) != 1 {
		t.Error("question gone with the client")
	}
	// Close refuses what is open.
	r.svc.Close()
	if e := r.nextEvent(t, apitypes.AppEventKindEgressSettled); e.EgressOutcome != apitypes.EgressOutcomeExpired {
		t.Errorf("close %+v", e)
	}
}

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
	if p := svc.Policy(); p.Mode != ModeOff || len(p.Rules) != 0 {
		t.Errorf("before Load %+v", p)
	}
	if err := svc.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	if v := Decide("k.example", 443, Origin{}, svc.Policy()); v != Allow {
		t.Errorf("k.example %s", v)
	}
	if v := Decide("l.example", 443, Origin{}, svc.Policy()); v != Deny {
		t.Errorf("l.example %s (strict)", v)
	}
	_ = db.Close()
	if err := svc.Load(t.Context()); err == nil {
		t.Error("load from a closed database")
	}
	if err := svc.Reload(t.Context()); err == nil {
		t.Error("reload from a closed database")
	}
}
