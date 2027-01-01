package egress

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/store/storetest"
)

func openDB(t *testing.T) *sql.DB {
	t.Helper()
	db := storetest.Open(t)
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

// genHost is a generated name's host under domain: a hash-like first label with i's hex in it (i below 256), so
// Group shares one *.domain pattern per domain.
func genHost(i int, domain string) string {
	return fmt.Sprintf("a0119a4fb6d6bb%02x64e70e569004.%s", i, domain)
}

// putFailStore is a RuleStore whose PutRule fails while fail is on: the one grouping attempt must count even when
// it fails.
type putFailStore struct {
	RuleStore
	fail bool
}

func (s *putFailStore) PutRule(ctx context.Context, r RuleRow, ended ...Allowance) (RuleRow, error) {
	if s.fail {
		return RuleRow{}, errors.New("store down")
	}
	return s.RuleStore.PutRule(ctx, r, ended...)
}

// reloadStore is a RuleStore whose rule reads fail while failing is on, and which runs wrote after each rule write.
type reloadStore struct {
	RuleStore
	failing atomic.Bool
	reads   atomic.Int32
	wrote   func()
}

func (s *reloadStore) Rules(ctx context.Context) ([]RuleRow, error) {
	s.reads.Add(1)
	if s.failing.Load() {
		return nil, errors.New("store down")
	}
	return s.RuleStore.Rules(ctx)
}

func (s *reloadStore) PutRule(ctx context.Context, r RuleRow, ended ...Allowance) (RuleRow, error) {
	defer s.wrote()
	return s.RuleStore.PutRule(ctx, r, ended...)
}

func (s *reloadStore) PutGlobalRule(ctx context.Context, r RuleRow, ended ...Allowance) (RuleRow, error) {
	defer s.wrote()
	return s.RuleStore.PutGlobalRule(ctx, r, ended...)
}

func (s *reloadStore) DeleteRule(ctx context.Context, id int64) error {
	defer s.wrote()
	return s.RuleStore.DeleteRule(ctx, id)
}

// A request gone right after its change was stored, or a rule gone from the store already: the policy is the store's
// all the same.
func TestService_changeIsReadBackWithoutTheRequest(t *testing.T) {
	const host = "a.example"
	for _, c := range []struct {
		name   string
		change func(ctx context.Context, r *svcRig, allow RuleRow) error
		err    error
		want   Verdict
	}{
		{"put", func(ctx context.Context, r *svcRig, _ RuleRow) error {
			_, err := r.svc.Put(ctx, RuleRow{Pattern: host, Verdict: Deny})
			return err
		}, nil, Deny},
		{"global allow", func(ctx context.Context, r *svcRig, _ RuleRow) error {
			_, err := r.svc.AllowGlobal(ctx, "b.example", 443)
			return err
		}, nil, Allow},
		{"remove", func(ctx context.Context, r *svcRig, allow RuleRow) error {
			return r.svc.Remove(ctx, allow.ID)
		}, nil, Deny},
		{"remove a rule already gone", func(ctx context.Context, r *svcRig, allow RuleRow) error {
			if err := (SQL{DB: r.db}).DeleteRule(ctx, allow.ID); err != nil {
				return err
			}
			return r.svc.Remove(ctx, allow.ID)
		}, ErrNotFound, Deny},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSvc(t, ModeStrict)
			allow, err := r.svc.Put(t.Context(), RuleRow{Pattern: host, Verdict: Allow})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.svc.Store = &reloadStore{RuleStore: SQL{DB: r.db}, wrote: cancel}
			if err := c.change(ctx, r, allow); !errors.Is(err, c.err) {
				t.Errorf("error %v, want %v", err, c.err)
			}
			stored, err := SQL{DB: r.db}.Rules(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if got := r.svc.RuleList(); !slices.Equal(got, stored) {
				t.Errorf("rules in memory %+v, stored %+v", got, stored)
			}
			if v := Decide(host, 443, r.svc.Policy()); v != c.want {
				t.Errorf("%s: %s, want %s", host, v, c.want)
			}
		})
	}
}

// A failed read back is tried again until one succeeds, each time it happens; a later change read back ends the
// tries, and so does Close.
func TestService_failedReloadIsRetried(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSvc(t, ModeOff)
		st := &reloadStore{RuleStore: SQL{DB: r.db}, wrote: func() {}}
		r.svc.Store = st
		put := func(host string, failing bool) {
			t.Helper()
			st.failing.Store(failing)
			if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: host, Verdict: Deny}); (err != nil) != failing {
				t.Fatalf("put %s: %v, want an error: %t", host, err, failing)
			}
		}
		decides := func(host string, want Verdict) {
			t.Helper()
			if v := Decide(host, 443, r.svc.Policy()); v != want {
				t.Errorf("%s: %s, want %s", host, v, want)
			}
		}
		// quiet lets an hour pass, in which no read may come.
		quiet := func(when string) {
			t.Helper()
			before := st.reads.Load()
			time.Sleep(time.Hour)
			synctest.Wait()
			if n := st.reads.Load() - before; n != 0 {
				t.Errorf("%s: %d more reads", when, n)
			}
		}
		for _, host := range []string{"a.example", "b.example"} {
			put(host, true)
			before := st.reads.Load()
			time.Sleep(time.Hour)
			synctest.Wait()
			if n := st.reads.Load() - before; n < 2 {
				t.Fatalf("%s: %d reads in an hour of failures, want it tried on", host, n)
			}
			decides(host, Unlisted)
			st.failing.Store(false)
			time.Sleep(reloadRetryMax)
			synctest.Wait()
			decides(host, Deny)
			quiet("after the retry succeeded")
		}
		put("c.example", true)
		put("d.example", false)
		decides("c.example", Deny)
		quiet("after a later change was read back")

		put("e.example", true)
		r.svc.Close()
		quiet("after Close")
		if _, err := r.svc.Put(t.Context(), RuleRow{Pattern: "f.example", Verdict: Deny}); err == nil {
			t.Fatal("the read back did not fail")
		}
		quiet("after a change past Close")
	})
}

// A request that ends right after its rule change is stored: the change still decides, open questions included.
func TestService_storedRuleHoldsWhenTheRequestEnds(t *testing.T) {
	const host = "a.example.com"
	r := newSvc(t, ModeAsk)
	held := r.hold(t.Context(), host, 443, Origin{}, time.Hour)
	r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	sql := r.svc.Store
	for _, step := range []struct {
		name   string
		change func(ctx context.Context) error
		want   Verdict
	}{
		{"put", func(ctx context.Context) error {
			_, err := r.svc.Put(ctx, RuleRow{Pattern: host, Verdict: Deny})
			return err
		}, Deny},
		{"allow global", func(ctx context.Context) error {
			_, err := r.svc.AllowGlobal(ctx, host, 443)
			return err
		}, Allow},
		{"remove", func(ctx context.Context) error {
			rules, err := sql.Rules(t.Context())
			if err != nil || len(rules) != 1 {
				t.Fatalf("stored rules %+v, %v; want one", rules, err)
			}
			return r.svc.Remove(ctx, rules[0].ID)
		}, AskOwner},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		r.svc.Store = &reloadStore{RuleStore: sql, wrote: cancel}
		if err := step.change(ctx); err != nil {
			t.Errorf("%s: %v", step.name, err)
		}
		if ctx.Err() == nil {
			t.Fatalf("%s: the request did not end at the write", step.name)
		}
		if v := Decide(host, 443, r.svc.Policy()); v != step.want {
			t.Errorf("%s: decides %s, want %s", step.name, v, step.want)
		}
		if step.name == "put" {
			if n := len(r.svc.Asks()); n != 0 {
				t.Fatalf("put: %d questions open, want it settled", n)
			}
			if v := waittest.Recv(t, "verdict", held); v != Deny {
				t.Errorf("held connection: %s", v)
			}
		}
	}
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

// AllowGlobal takes over a project's rule (deny included) as one of no project, which the project's delete leaves;
// Put keeps the first asker as before. Globs and addresses are refused.
func TestService_allowGlobalClearsTheOwner(t *testing.T) {
	ctx := t.Context()
	r := newSvc(t, ModeOff)
	if _, err := r.svc.Put(ctx, RuleRow{Pattern: "mcp.example.com", Verdict: Deny, ProjectID: "p2",
		SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	out, err := r.svc.AllowGlobal(ctx, "MCP.example.com", 443)
	if err != nil {
		t.Fatal(err)
	}
	if out.Verdict != Allow || out.ProjectID != "" || out.SessionID != "" || out.Port != 0 {
		t.Errorf("global rule = %+v", out)
	}
	kept, err := r.svc.Put(ctx, RuleRow{Pattern: "keep.example.com", Verdict: Allow, ProjectID: "p2"})
	if err != nil {
		t.Fatal(err)
	}
	if again, err := r.svc.Put(ctx, RuleRow{Pattern: "keep.example.com", Verdict: Allow}); err != nil ||
		again.ProjectID != kept.ProjectID {
		t.Errorf("Put again = %+v, %v; want project %q kept", again, err, kept.ProjectID)
	}
	if err := (projects.SQL{DB: r.db}).Delete(ctx, "p2"); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	if rules := r.svc.RuleList(); len(rules) != 1 || rules[0].Pattern != "mcp.example.com" {
		t.Errorf("rules after the project's delete = %+v", rules)
	}
	for _, p := range []string{"*.example.com", "mcp*.example.com", "10.0.0.1", "bad host"} {
		if _, err := r.svc.AllowGlobal(ctx, p, 443); err == nil {
			t.Errorf("AllowGlobal(%q) took it", p)
		}
	}
}

// A deny glob that covers the host on a port the allow names wins in Decide: AllowGlobal refuses, names the rule, and
// stores nothing. A deny of another port or another host does not count.
func TestService_allowGlobalRefusesACoveringDeny(t *testing.T) {
	ctx := t.Context()
	r := newSvc(t, ModeOff)
	for _, d := range []RuleRow{{Pattern: "*.corp.example", Verdict: Deny}, {Pattern: "mcp.other.example", Verdict: Deny},
		{Pattern: "*.web.example", Port: 8443, Verdict: Deny}, {Pattern: "api*.port.example", Port: 9000, Verdict: Deny}} {
		if _, err := r.svc.Put(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	before := len(r.svc.RuleList())
	for _, tc := range []struct {
		host string
		port int
		rule string
	}{{"mcp.corp.example", 443, "*.corp.example"}, {"mcp.corp.example", 8443, ""},
		{"api1.port.example", 9000, "api*.port.example"}, {"mcp.web.example", 443, ""}} {
		_, err := r.svc.AllowGlobal(ctx, tc.host, tc.port)
		var ie ErrInvalid
		switch {
		case tc.rule == "" && err != nil:
			t.Errorf("AllowGlobal(%s:%d) = %v, want stored", tc.host, tc.port, err)
		case tc.rule != "" && (!errors.As(err, &ie) || !strings.Contains(ie.Why, tc.rule)):
			t.Errorf("AllowGlobal(%s:%d) = %v, want invalid naming %s", tc.host, tc.port, err, tc.rule)
		}
	}
	if got := len(r.svc.RuleList()); got != before+2 {
		t.Errorf("%d rules, want the %d denies and the two allows not covered", got, before)
	}
	if v := Decide("mcp.corp.example", 443, r.svc.Policy()); v != Deny {
		t.Errorf("the covered host decides %s", v)
	}
}

func TestService_askOnceAnswerAlwaysLetsEveryWaiterThrough(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSvc(t, ModeAsk)
		o := Origin{SessionID: "s1", ProjectID: "p1"}
		first := r.hold(t.Context(), "a.example", 443, o, time.Hour)
		q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
		if q == nil || q.Host != "a.example" || q.Port != 443 || q.ProjectName != "name-p1" {
			t.Fatalf("asked %+v", q)
		}
		// A second connection to the same host and port joins the question; both wait when the answer comes.
		second := r.hold(t.Context(), "a.example", 443, Origin{}, time.Hour)
		synctest.Wait()
		if asks := r.svc.Asks(); len(asks) != 1 {
			t.Fatalf("open questions %+v, want one", asks)
		}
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
	})
}

// A label glob replaces the single-host rules of its verdict and port it matches; other ports, verdicts and hosts
// stay.
func TestService_globReplacesCoveredRules(t *testing.T) {
	r := newSvc(t, ModeOff)
	ctx := t.Context()
	for _, row := range []RuleRow{
		{Pattern: "res2.blob.example.net", Verdict: Allow, ProjectID: "p1", SessionID: "s1", Asked: true},
		{Pattern: "res31.blob.example.net", Verdict: Allow, ProjectID: "p2"},
		{Pattern: "res4.blob.example.net", Port: 8443, Verdict: Allow},
		{Pattern: "res5.blob.example.net", Verdict: Deny},
		{Pattern: "web6.blob.example.net", Verdict: Allow},
	} {
		if _, err := r.svc.Put(ctx, row); err != nil {
			t.Fatal(err)
		}
		r.advance(time.Minute)
	}
	g, err := r.svc.Put(ctx, RuleRow{Pattern: "res*.blob.example.net", Verdict: Allow})
	if err != nil {
		t.Fatal(err)
	}
	// Replaced rules of two projects: neither project's delete may take the glob.
	if g.ProjectID != "" || g.SessionID != "" || !g.Asked {
		t.Errorf("glob %+v, want no project, asked", g)
	}
	var left []string
	for _, row := range r.svc.RuleList() {
		left = append(left, row.Pattern)
	}
	if !slices.Equal(left, []string{"res*.blob.example.net", "web6.blob.example.net", "res5.blob.example.net",
		"res4.blob.example.net"}) {
		t.Errorf("rules %v", left)
	}
	if v := Decide("res99.blob.example.net", 443, r.svc.Policy()); v != Allow {
		t.Errorf("res99: %s", v)
	}
}

// A glob keeps a project only when every rule it replaces had it, the asking one's and the stored rule of its own
// pattern included; nothing covered, the stored rule keeps its first asker.
func TestWithOwner(t *testing.T) {
	p1 := RuleRow{ProjectID: "p1", SessionID: "s-old"}
	p1new := RuleRow{ProjectID: "p1", SessionID: "s-new"}
	hand := RuleRow{}
	for _, c := range []struct {
		name          string
		r             RuleRow
		stored        *RuleRow
		covered       []RuleRow
		project, sess string
	}{
		{"nothing replaced", RuleRow{ProjectID: "p2", SessionID: "s"}, nil, nil, "p2", "s"},
		{"one project, by hand", RuleRow{}, nil, []RuleRow{p1new, p1}, "p1", "s-old"},
		{"one project, a deny by hand", RuleRow{Verdict: Deny}, &p1, []RuleRow{p1new}, "", ""},
		{"one project, a deny asked", RuleRow{Verdict: Deny, Asked: true}, nil, []RuleRow{p1new}, "p1", "s-new"},
		{"one project, asked by it", RuleRow{ProjectID: "p1", SessionID: "s"}, nil, []RuleRow{p1}, "p1", "s"},
		{"asked by another", RuleRow{ProjectID: "p2", SessionID: "s"}, nil, []RuleRow{p1}, "", ""},
		{"a rule by hand among them", RuleRow{ProjectID: "p1", SessionID: "s"}, nil, []RuleRow{p1, hand}, "", ""},
		{"the stored rule agrees", RuleRow{},
			&RuleRow{ProjectID: "p1", SessionID: "s-old"},
			[]RuleRow{{ProjectID: "p1", SessionID: "s-new", CreatedAt: time.Now()}}, "p1", "s-old"},
		{"the stored rule disagrees", RuleRow{}, &RuleRow{ProjectID: "p1", SessionID: "s-old"},
			[]RuleRow{hand}, "", ""},
		{"the stored rule by hand", RuleRow{ProjectID: "p1", SessionID: "s"}, &hand,
			[]RuleRow{p1}, "", ""},
	} {
		got := withOwner(c.r, c.stored, c.covered)
		if got.ProjectID != c.project || got.SessionID != c.sess {
			t.Errorf("%s: %q %q", c.name, got.ProjectID, got.SessionID)
		}
	}
}

// A deny put by hand outlives the project whose rule it replaces, in place or as a pattern; one answered from a
// question keeps the project and goes with it.
func TestService_denyByHandOutlivesTheProject(t *testing.T) {
	ctx := t.Context()
	for _, c := range []struct {
		name   string
		before RuleRow
		deny   RuleRow
		stays  bool
	}{
		{"its allow turned", RuleRow{Pattern: "a.example", Verdict: Allow}, RuleRow{Pattern: "a.example"}, true},
		{"a pattern over its deny", RuleRow{Pattern: "a.b.example", Verdict: Deny}, RuleRow{Pattern: "*.b.example"}, true},
		{"its network", RuleRow{Pattern: "203.0.113.0/24", Verdict: Deny}, RuleRow{Pattern: "203.0.113.0/24"}, true},
		{"answered", RuleRow{Pattern: "a.example", Verdict: Allow}, RuleRow{Pattern: "a.example", Asked: true}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSvc(t, ModeOff)
			c.before.ProjectID, c.before.SessionID, c.deny.Verdict = "p1", "s1", Deny
			for _, row := range []RuleRow{c.before, c.deny} {
				if _, err := r.svc.Put(ctx, row); err != nil {
					t.Fatal(err)
				}
			}
			if err := (projects.SQL{DB: r.db}).Delete(ctx, "p1"); err != nil {
				t.Fatal(err)
			}
			if err := r.svc.Reload(ctx); err != nil {
				t.Fatal(err)
			}
			rules := r.svc.RuleList()
			if stays := len(rules) == 1 && rules[0].Pattern == c.deny.Pattern && rules[0].Verdict == Deny; stays != c.stays {
				t.Errorf("rules after the project's delete %+v, want the deny kept: %t", rules, c.stays)
			}
		})
	}
}

// Two open questions for sibling hosts suggest their glob; answering pattern stores it, which settles both.
func TestService_answerPattern(t *testing.T) {
	r := newSvc(t, ModeAsk)
	first := r.hold(t.Context(), "res2.blob.example.net", 443, Origin{SessionID: "s1", ProjectID: "p1"}, time.Hour)
	q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	if q.Pattern != "" {
		t.Errorf("alone: pattern %q", q.Pattern)
	}
	if err := r.svc.Answer(t.Context(), q.ID, AnswerPattern); err == nil {
		t.Error("pattern answered without a suggestion")
	}
	second := r.hold(t.Context(), "res31.blob.example.net", 443, Origin{}, time.Hour)
	if q2 := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk; q2.Pattern != "res*.blob.example.net" {
		t.Errorf("sibling: pattern %q", q2.Pattern)
	}
	// Read anew: the first question now has a sibling too.
	for _, a := range r.svc.Asks() {
		if a.Pattern != "res*.blob.example.net" {
			t.Errorf("ask %+v", a)
		}
	}
	if err := r.svc.Answer(t.Context(), q.ID, AnswerPattern); err != nil {
		t.Fatal(err)
	}
	for _, ch := range []<-chan Verdict{first, second} {
		if v := waittest.Recv(t, "verdict", ch); v != Allow {
			t.Errorf("verdict %s, want allow", v)
		}
	}
	rules := r.svc.RuleList()
	if len(rules) != 1 || rules[0].Pattern != "res*.blob.example.net" || rules[0].ProjectID != "p1" {
		t.Errorf("rules %+v", rules)
	}
	// The glob stored: a sibling asked later is decided by it.
	if v := r.svc.Hold(t.Context(), "res7.blob.example.net", 443, Origin{}, time.Hour); v != Allow {
		t.Errorf("res7: %s", v)
	}
	// An allowing rule for a sibling suggests the glob too; one for another port does not.
	for _, row := range []RuleRow{{Pattern: "web1.example.net", Verdict: Allow}, {Pattern: "cdn1.example.net",
		Port: 8443, Verdict: Allow}} {
		if _, err := r.svc.Put(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	r.hold(t.Context(), "web2.example.net", 443, Origin{}, time.Hour)
	r.hold(t.Context(), "cdn2.example.net", 443, Origin{}, time.Hour)
	waittest.For(t, "two questions", func() bool { return len(r.svc.Asks()) == 2 })
	got := map[string]string{}
	for _, a := range r.svc.Asks() {
		got[a.Host] = a.Pattern
	}
	if got["web2.example.net"] != "web*.example.net" || got["cdn2.example.net"] != "" {
		t.Errorf("suggestions %v", got)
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
	if v := Decide("d.example", 443, r.svc.Policy()); v != AskOwner {
		t.Errorf("after the hour: %s", v)
	}
}

// A deny ends the allowances it covers, in the store too: listed no longer, and its removal within the hour revives
// none. An allowance on a port it does not cover runs on.
func TestService_denyEndsCoveredAllowances(t *testing.T) {
	const host = "build1.x.example"
	for _, pattern := range []string{host, "*.x.example", "build*.x.example"} {
		t.Run(pattern, func(t *testing.T) {
			r := newSvc(t, ModeStrict)
			for _, port := range []int{443, 8443} {
				if _, err := r.svc.AllowHour(t.Context(), host, port); err != nil {
					t.Fatal(err)
				}
			}
			r.advance(time.Minute)
			deny, err := r.svc.Put(t.Context(), RuleRow{Pattern: pattern, Verdict: Deny})
			if err != nil {
				t.Fatal(err)
			}
			check := func(when string) {
				t.Helper()
				for _, a := range r.svc.Allowances() {
					if a.Running(r.clock()) != (a.Port == 8443) {
						t.Errorf("%s: %+v at %s", when, a, r.clock())
					}
				}
				if v := Decide(host, 443, r.svc.Policy()); v != Deny {
					t.Errorf("%s: 443 %s", when, v)
				}
				if v := Decide(host, 8443, r.svc.Policy()); v != Allow {
					t.Errorf("%s: 8443 %s", when, v)
				}
			}
			check("blocked")
			if err := r.svc.Remove(t.Context(), deny.ID); err != nil {
				t.Fatal(err)
			}
			check("unblocked")
			if err := r.svc.Load(t.Context()); err != nil {
				t.Fatal(err)
			}
			check("restarted")
		})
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

// heldModeStore is a RuleStore that holds the SetMode of mode hold back after its write until release closes.
type heldModeStore struct {
	RuleStore
	hold           Mode
	wrote, release chan struct{}
}

func (s *heldModeStore) SetMode(ctx context.Context, m Mode) error {
	err := s.RuleStore.SetMode(ctx, m)
	if m == s.hold {
		close(s.wrote)
		<-s.release
	}
	return err
}

// Two mode changes at once leave the same mode in the store and in force.
func TestService_concurrentModeChangesAgree(t *testing.T) {
	r := newSvc(t, ModeAsk)
	h := &heldModeStore{RuleStore: r.svc.Store, hold: ModeStrict, wrote: make(chan struct{}),
		release: make(chan struct{})}
	r.svc.Store = h
	set := func(m Mode) <-chan error {
		done := make(chan error, 1)
		go func() { done <- r.svc.SetMode(t.Context(), m) }()
		return done
	}
	first := set(ModeStrict)
	waittest.Done(t, "strict written", h.wrote)
	second := set(ModeOff)
	// The first goes on once the second is through, or cannot be before it.
	waittest.For(t, "the second change done or kept waiting", func() bool {
		if !r.svc.writeMu.TryLock() {
			return true
		}
		r.svc.writeMu.Unlock()
		return len(second) == 1
	})
	close(h.release)
	for _, done := range []<-chan error{first, second} {
		if err := waittest.Recv(t, "mode set", done); err != nil {
			t.Fatal(err)
		}
	}
	if stored, err := h.Mode(t.Context()); err != nil || stored != r.svc.Mode() {
		t.Errorf("stored mode %q, in force %q (%v)", stored, r.svc.Mode(), err)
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
	if v := Decide("k.example", 443, svc.Policy()); v != Allow {
		t.Errorf("k.example %s", v)
	}
	if v := Decide("l.example", 443, svc.Policy()); v != Deny {
		t.Errorf("l.example %s (strict)", v)
	}
}

// A generated name's question offers its *.domain pattern at once, no sibling needed.
func TestService_generatedPatternOfferedAtOnce(t *testing.T) {
	r := newSvc(t, ModeAsk)
	r.hold(t.Context(), genHost(0, "dns4.ipverse.net"), 443, Origin{}, time.Hour)
	q := r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	if q.Pattern != "*.ipverse.net" {
		t.Errorf("pattern %q, want *.ipverse.net", q.Pattern)
	}
}

// One push note per pattern and port while questions are open: the next oldest gets one when a question closes
// without a pattern.
func TestService_oneNotePerPattern(t *testing.T) {
	r := newSvc(t, ModeAsk)
	notes := make(chan Ask, 8)
	r.svc.Asked = func(a Ask) { notes <- a }
	var ids []string
	for i := range 20 {
		r.advance(time.Second)
		r.hold(t.Context(), genHost(i, "dns4.ipverse.net"), 443, Origin{}, time.Hour)
		ids = append(ids, r.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk.ID)
	}
	if a := waittest.Recv(t, "note", notes); a.Host != genHost(0, "dns4.ipverse.net") {
		t.Errorf("first note %+v", a)
	}
	select {
	case a := <-notes:
		t.Fatalf("a second note at once: %+v", a)
	default:
	}
	// The first answered with a single-host rule: the next oldest gets the note.
	if err := r.svc.Answer(t.Context(), ids[0], AnswerAlways); err != nil {
		t.Fatal(err)
	}
	if a := waittest.Recv(t, "note", notes); a.Host != genHost(1, "dns4.ipverse.net") {
		t.Errorf("next note %+v", a)
	}
	select {
	case a := <-notes:
		t.Fatalf("a third note: %+v", a)
	default:
	}
}

// An answer whose rule closes its host's other question too still gives the sibling that stays open its one note,
// whichever of the two was noted or closes first (map order: several rounds).
func TestService_answerClosingTwoNotesTheNext(t *testing.T) {
	const a, c = 1, 2
	for _, tc := range []struct {
		name   string
		asked  []hostPort // the first gets the note; host is a's or c's place
		answer int        // the port of a's answered question
	}{
		{"the noted one answered", []hostPort{{"a", 443}, {"a", 80}, {"c", 443}}, 443},
		{"the other one answered", []hostPort{{"a", 443}, {"c", 443}, {"a", 80}}, 80},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newSvc(t, ModeAsk)
				r.svc.Publish = nil
				notes := make(chan Ask, 8)
				r.svc.Asked = func(q Ask) { notes <- q }
				for round := range 10 {
					domain := fmt.Sprintf("ipverse%d.net", round)
					hosts := map[string]string{"a": genHost(a, domain), "c": genHost(c, domain)}
					for _, q := range tc.asked {
						r.advance(time.Second)
						r.hold(t.Context(), hosts[q.host], q.port, Origin{}, time.Hour)
						synctest.Wait()
					}
					if n := len(notes); n != 1 {
						t.Fatalf("%d notes for the questions, want 1", n)
					}
					<-notes
					asks := r.svc.Asks()
					i := slices.IndexFunc(asks, func(q Ask) bool { return q.Host == hosts["a"] && q.Port == tc.answer })
					if i < 0 {
						t.Fatalf("no question to answer in %+v", asks)
					}
					if err := r.svc.Answer(t.Context(), asks[i].ID, AnswerAlways); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
					if n := len(notes); n != 1 {
						t.Fatalf("round %d: %d notes after the answer, want 1", round, n)
					}
					if q := <-notes; q.Host != hosts["c"] {
						t.Errorf("round %d: note %+v, want %s", round, q, hosts["c"])
					}
				}
			})
		})
	}
}

// GroupStored groups the stored single-host allow rules of generated names into one *.domain rule once ever; a
// deny rule and named hosts stand, and a single-host rule stored later is never widened by itself.
func TestService_groupStored(t *testing.T) {
	ctx := t.Context()
	r := newSvc(t, ModeOff)
	for i := range 180 {
		if _, err := r.svc.Put(ctx, RuleRow{Pattern: genHost(i, "dns4.ipverse.net"), Verdict: Allow,
			ProjectID: "p1", SessionID: "s1"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []RuleRow{
		{Pattern: genHost(200, "dns6.ipverse.net"), Verdict: Deny},
		{Pattern: "web.example.com", Verdict: Allow},
		{Pattern: "node-1.example.com", Verdict: Allow},
	} {
		if _, err := r.svc.Put(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.svc.GroupStored(ctx); err != nil {
		t.Fatal(err)
	}
	rules := r.svc.RuleList()
	got := map[string]RuleRow{}
	for _, rule := range rules {
		got[rule.Pattern] = rule
	}
	if len(rules) != 4 || got["*.ipverse.net"].Port != 0 || got["*.ipverse.net"].Verdict != Allow ||
		got[genHost(200, "dns6.ipverse.net")].Verdict != Deny || got["web.example.com"].Verdict != Allow ||
		got["node-1.example.com"].Verdict != Allow {
		t.Fatalf("rules after the grouping %+v", rules)
	}
	// A second run changes nothing; a single-host rule stored after the first is never widened by itself.
	if err := r.svc.GroupStored(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.Put(ctx, RuleRow{Pattern: genHost(5, "gvt1.com"), Verdict: Allow}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.GroupStored(ctx); err != nil {
		t.Fatal(err)
	}
	if rules := r.svc.RuleList(); len(rules) != 5 {
		t.Fatalf("rules after the second run %+v", rules)
	}
	for _, rule := range r.svc.RuleList() {
		if rule.Pattern == "*.gvt1.com" {
			t.Errorf("a single-host rule stored after the grouping was widened: %+v", rule)
		}
	}
}

// A grouping whose Put fails counts as the one attempt: a later run groups nothing, so a deliberate single-host
// rule is never widened by a second try (the overview's merge keeps offering the group).
func TestService_groupStoredFailsOnce(t *testing.T) {
	ctx := t.Context()
	r := newSvc(t, ModeOff)
	fail := &putFailStore{RuleStore: SQL{DB: r.db}}
	svc := &Service{Store: fail, Log: slog.New(slog.DiscardHandler), Now: r.clock}
	if err := svc.Load(ctx); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := svc.Put(ctx, RuleRow{Pattern: genHost(i, "dns4.ipverse.net"), Verdict: Allow}); err != nil {
			t.Fatal(err)
		}
	}
	fail.fail = true
	if err := svc.GroupStored(ctx); err != nil {
		t.Fatalf("GroupStored: %v", err)
	}
	fail.fail = false
	if err := svc.GroupStored(ctx); err != nil {
		t.Fatalf("second GroupStored: %v", err)
	}
	for _, rule := range svc.RuleList() {
		if rule.Pattern == "*.ipverse.net" {
			t.Errorf("grouped after a failed attempt: %+v", rule)
		}
	}
	if n := len(svc.RuleList()); n != 3 {
		t.Errorf("%d rules, want the 3 single ones", n)
	}
}

// GroupStored groups only what repeats: one lone generated-looking rule stays as it is.
func TestService_groupStoredKeepsALoneRule(t *testing.T) {
	ctx := t.Context()
	r := newSvc(t, ModeOff)
	if _, err := r.svc.Put(ctx, RuleRow{Pattern: genHost(0, "dns4.ipverse.net"), Verdict: Allow,
		ProjectID: "p1", SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.GroupStored(ctx); err != nil {
		t.Fatal(err)
	}
	rules := r.svc.RuleList()
	if len(rules) != 1 || rules[0].Pattern != genHost(0, "dns4.ipverse.net") {
		t.Errorf("rules %+v, want the lone rule unchanged", rules)
	}
}

// Siblings inserted before either of their announcements ran still get one push note between them: the note and
// its mark are decided under one lock hold.
func TestService_concurrentSiblingsGetOneNote(t *testing.T) {
	const n = 20
	r := newSvc(t, ModeAsk)
	notes := make(chan Ask, 8)
	r.svc.Asked = func(a Ask) { notes <- a }
	// Names holds every announcement back until all the questions are inserted.
	release := make(chan struct{})
	started := make(chan struct{}, n)
	r.svc.Names = func(context.Context, string, string) (string, string) {
		started <- struct{}{}
		<-release
		return "loom", "Fix login"
	}
	for i := range n {
		r.hold(t.Context(), genHost(i, "dns4.ipverse.net"), 443, Origin{ProjectID: "p1"}, time.Hour)
	}
	for range n {
		waittest.Recv(t, "names started", started)
	}
	close(release)
	for range n {
		r.nextEvent(t, apitypes.AppEventKindEgressAsked)
	}
	waittest.Recv(t, "note", notes)
	select {
	case a := <-notes:
		t.Fatalf("a second note: %+v", a)
	default:
	}
}

// A question that expires passes the note mark on without a push note: N siblings running out one after another
// keep the one note their first question got.
func TestService_expiredPassesTheNoteOnWithoutAPush(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newSvc(t, ModeAsk)
		notes := make(chan Ask, 8)
		r.svc.Asked = func(a Ask) { notes <- a }
		r.svc.Open = 10 * time.Second
		for i := range 5 {
			r.hold(t.Context(), genHost(i, "dns4.ipverse.net"), 443, Origin{}, time.Hour)
			r.nextEvent(t, apitypes.AppEventKindEgressAsked)
		}
		waittest.Recv(t, "note", notes)
		time.Sleep(11 * time.Second) // their timers run out, one after another
		synctest.Wait()
		for range 5 {
			e := r.nextEvent(t, apitypes.AppEventKindEgressSettled)
			if e.EgressOutcome != apitypes.EgressOutcomeExpired {
				t.Errorf("settled %+v, want expired", e)
			}
		}
		select {
		case a := <-notes:
			t.Fatalf("a note for an expired question: %+v", a)
		default:
		}
	})
}

// A pattern that covers rules counts its own stored rule's project among the owners: they do not all agree, so
// the rule ends with no project — one project's delete (cascade) must not take what the owner by hand, another
// project or a central MCP server set up.
func TestService_putClearsAConflictingStoredOwner(t *testing.T) {
	ctx := t.Context()
	r := newSvc(t, ModeOff)
	if _, err := r.svc.Put(ctx, RuleRow{Pattern: "*.example.com", Verdict: Allow, ProjectID: "p1",
		SessionID: "s1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.AllowGlobal(ctx, "mcp.example.com", 443); err != nil {
		t.Fatal(err)
	}
	out, err := r.svc.Put(ctx, RuleRow{Pattern: "*.example.com", Verdict: Allow})
	if err != nil {
		t.Fatal(err)
	}
	rules := r.svc.RuleList()
	if out.ProjectID != "" || len(rules) != 1 || rules[0].Pattern != "*.example.com" ||
		rules[0].ProjectID != "" || rules[0].SessionID != "" {
		t.Errorf("out %+v, rules %+v; want the wildcard without a project", out, rules)
	}
}

// A wildcard stored without a project stays without one: the covered rules' project must not attach an owner.
func TestService_groupKeepsAGlobalWildcardGlobal(t *testing.T) {
	ctx := t.Context()
	r := newSvc(t, ModeOff)
	if _, err := r.svc.Put(ctx, RuleRow{Pattern: "*.ipverse.net", Verdict: Allow}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if _, err := r.svc.Put(ctx, RuleRow{Pattern: genHost(i, "dns4.ipverse.net"), Verdict: Allow,
			ProjectID: "p1", SessionID: "s1"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.svc.GroupStored(ctx); err != nil {
		t.Fatal(err)
	}
	rules := r.svc.RuleList()
	if len(rules) != 1 || rules[0].Pattern != "*.ipverse.net" || rules[0].ProjectID != "" ||
		rules[0].SessionID != "" {
		t.Errorf("rules %+v, want the wildcard without a project", rules)
	}
}
