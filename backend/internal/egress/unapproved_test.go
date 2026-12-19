package egress

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/trick77/ship/kit/waittest"

	"github.com/trick77/flow/internal/apitypes"
)

// unRig is an API over a recorder on the rig's database; its egress.unseen events arrive on unseen.
type unRig struct {
	*svcRig
	a      *API
	rec    *Recorder
	unseen chan apitypes.AppEvent
}

func newUnRig(t *testing.T, mode Mode) *unRig {
	t.Helper()
	r := newSvc(t, mode)
	u := &unRig{svcRig: r, rec: &Recorder{Store: SQL{DB: r.db}, Log: slog.New(slog.DiscardHandler)},
		unseen: make(chan apitypes.AppEvent, 64)}
	u.a = &API{Service: r.svc, Now: r.clock, Pending: u.rec.Pending,
		Publish: func(e apitypes.AppEvent) { u.unseen <- e }}
	return u
}

// record has the recorder count a connection at d after the clock.
func (u *unRig) record(host string, port int, v Verdict, d time.Duration) {
	u.rec.Record(Entry{Host: host, Port: port, Verdict: v, At: u.clock().Add(d)})
}

func (u *unRig) flush(t *testing.T) {
	t.Helper()
	if err := u.rec.Flush(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (u *unRig) unapproved(t *testing.T) apitypes.EgressUnapproved {
	t.Helper()
	return decodeBody[apitypes.EgressUnapproved](t, call(t, u.a.GetEgressUnapproved, "GET", "/", "", nil))
}

func (u *unRig) count(t *testing.T) int {
	t.Helper()
	return decodeBody[apitypes.EgressUnseen](t, call(t, u.a.GetEgressUnseen, "GET", "/", "", nil)).Count
}

func (u *unRig) seen(t *testing.T, through time.Time) {
	t.Helper()
	b, _ := json.Marshal(apitypes.EgressSeen{Through: through})
	if rec := call(t, u.a.MarkEgressSeen, "POST", "/", string(b), nil); rec.Code != 204 {
		t.Fatalf("seen %d %s", rec.Code, rec.Body)
	}
}

// ask opens a question for host and answers it (empty: left open); the question's earlier refused try is logged.
func (u *unRig) ask(t *testing.T, host string, ans Answer, d time.Duration) {
	t.Helper()
	u.record(host, 443, Deny, d)
	held := u.hold(t.Context(), host, 443, Origin{}, time.Hour)
	q := u.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	if ans == "" {
		return
	}
	if err := u.svc.Answer(t.Context(), q.ID, ans); err != nil {
		t.Fatal(err)
	}
	waittest.Recv(t, "verdict", held)
	u.nextEvent(t, apitypes.AppEventKindEgressSettled)
}

func key(e apitypes.EgressLogEntry) string { return fmt.Sprintf("%s:%d", e.Host, e.Port) }

// Unapproved holds unlisted, refused and waiting, per host and port; every result a rule, an allowance or the
// built-in list decides stays out. Waiting first, then the most recent; firstSeen is the earliest row, the recorder's
// pending ones included, or the question's time.
func TestAPI_unapprovedResults(t *testing.T) {
	u := newUnRig(t, ModeAsk)
	t0 := u.clock()
	// Mode off, no rule: unlisted; on two ports, two entries. The earliest row is still pending.
	u.record("unlisted.example", 443, Unlisted, -time.Hour)
	u.record("unlisted.example", 22, Unlisted, -50*time.Minute)
	// Strict, no rule (or a question that ran out): refused.
	u.record("refused.example", 443, Deny, -40*time.Minute)
	u.record("203.0.113.5", 443, Deny, -30*time.Minute)
	u.record("intranet", 80, Deny, -20*time.Minute)
	u.record("rule.example", 443, Unlisted, -10*time.Minute)
	u.record("blockrule.example", 443, Unlisted, -10*time.Minute)
	u.record("github.com", 443, Allow, -10*time.Minute)
	u.flush(t)
	u.record("unlisted.example", 443, Unlisted, -3*time.Hour) // pending
	u.record("unlisted.example", 443, Unlisted, -5*time.Minute)
	for _, r := range []RuleRow{{Pattern: "rule.example", Verdict: Allow}, {Pattern: "blockrule.example", Verdict: Deny}} {
		if _, err := u.svc.Put(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	u.ask(t, "always.example", AnswerAlways, -time.Minute)
	u.ask(t, "hour.example", AnswerHour, -time.Minute)
	u.ask(t, "block.example", AnswerBlock, -time.Minute)
	u.advance(time.Second)
	u.hold(t.Context(), "wait.example", 443, Origin{ProjectID: "p1", SessionID: "s"}, time.Hour)
	u.nextEvent(t, apitypes.AppEventKindEgressAsked)

	got := u.unapproved(t)
	want := []struct {
		key      string
		result   apitypes.EgressResult
		ruleable bool
		first    time.Time
	}{
		{"wait.example:443", apitypes.EgressResultWaiting, true, t0.Add(time.Second)},
		{"unlisted.example:443", apitypes.EgressResultUnlisted, true, t0.Add(-3 * time.Hour)},
		{"intranet:80", apitypes.EgressResultRefused, false, t0.Add(-20 * time.Minute)},
		{"203.0.113.5:443", apitypes.EgressResultRefused, false, t0.Add(-30 * time.Minute)},
		{"refused.example:443", apitypes.EgressResultRefused, true, t0.Add(-40 * time.Minute)},
		{"unlisted.example:22", apitypes.EgressResultUnlisted, true, t0.Add(-50 * time.Minute)},
	}
	if len(got.Entries) != len(want) || got.Total != len(want) || got.Unseen != len(want) {
		t.Fatalf("unapproved %+v", got)
	}
	for i, w := range want {
		e := got.Entries[i]
		if key(e) != w.key || e.Result != w.result || e.Ruleable != w.ruleable || !e.FirstSeen.Equal(w.first) {
			t.Errorf("entry %d %s %s ruleable %v first %s, want %+v", i, key(e), e.Result, e.Ruleable, e.FirstSeen, w)
		}
	}
	if !got.Through.Equal(t0.Add(time.Second)) {
		t.Errorf("through %s, want the latest firstSeen", got.Through)
	}
	// The Recent list still holds what Unapproved leaves out.
	var recent []string
	for _, e := range decodeBody[[]apitypes.EgressLogEntry](t, call(t, u.a.ListEgressLog, "GET", "/", "", nil)) {
		recent = append(recent, key(e)+" "+string(e.Result))
	}
	for _, w := range []string{"rule.example:443 allowed", "always.example:443 allowed", "hour.example:443 allowed",
		"block.example:443 blocked", "blockrule.example:443 blocked", "github.com:443 builtin"} {
		if !slices.Contains(recent, w) {
			t.Errorf("recent %v lacks %s", recent, w)
		}
	}
}

// Beyond 500 the entries are cut, total and through are not.
func TestAPI_unapprovedCut(t *testing.T) {
	u := newUnRig(t, ModeOff)
	for i := range maxRecent + 3 {
		u.record(fmt.Sprintf("h%03d.example", i), 443, Unlisted, -time.Duration(i)*time.Second)
	}
	got := u.unapproved(t)
	if len(got.Entries) != maxRecent || got.Total != maxRecent+3 || got.Unseen != maxRecent+3 ||
		!got.Through.Equal(u.clock()) || got.Entries[0].Host != "h000.example" {
		t.Errorf("entries %d total %d unseen %d through %s", len(got.Entries), got.Total, got.Unseen, got.Through)
	}
}

// Without a mark every unapproved entry is unseen. Posting through marks what it covers on every device: a host
// first seen after it stays unseen, one seen before that keeps knocking does not come back, a through ahead of the
// clock counts as now, and the mark never moves back. A rule takes a host out.
func TestAPI_unseen(t *testing.T) {
	u := newUnRig(t, ModeOff)
	u.record("a.example", 443, Unlisted, -time.Hour)
	u.record("a.example", 22, Unlisted, -time.Hour)
	u.record("b.example", 443, Deny, -time.Minute)
	if n := u.count(t); n != 3 {
		t.Fatalf("no mark: %d", n)
	}
	got := u.unapproved(t)
	u.record("c.example", 443, Unlisted, time.Millisecond) // after the answer read
	u.seen(t, got.Through)
	if n := u.count(t); n != 1 {
		t.Errorf("after seen: %d, want c.example alone", n)
	}
	u.advance(time.Minute)
	u.record("a.example", 443, Unlisted, 0) // keeps knocking
	u.flush(t)
	if n := u.count(t); n != 1 {
		t.Errorf("a seen host knocking again: %d", n)
	}
	u.seen(t, u.clock().Add(time.Hour)) // ahead of the clock: now
	if n := u.count(t); n != 0 {
		t.Errorf("all seen: %d", n)
	}
	u.seen(t, got.Through) // back: kept
	u.advance(time.Minute)
	u.record("d.example", 443, Unlisted, 0)
	if n := u.count(t); n != 1 {
		t.Errorf("a new host after a future through: %d", n)
	}
	if at, ok, err := u.svc.Store.SeenAt(t.Context()); err != nil || !ok || !at.Equal(u.clock().Add(-time.Minute)) {
		t.Errorf("mark %s %v %v", at, ok, err)
	}
	// A rule takes it out of both.
	for _, r := range []RuleRow{{Pattern: "d.example", Verdict: Allow}, {Pattern: "b.example", Verdict: Deny}} {
		if _, err := u.svc.Put(t.Context(), r); err != nil {
			t.Fatal(err)
		}
	}
	if n := u.count(t); n != 0 {
		t.Errorf("after the rules: %d", n)
	}
	for _, e := range u.unapproved(t).Entries {
		if e.Host == "d.example" || e.Host == "b.example" {
			t.Errorf("still unapproved: %+v", e)
		}
	}
	if rec := call(t, u.a.MarkEgressSeen, "POST", "/", `{}`, nil); rec.Code != 400 {
		t.Errorf("no through: %d", rec.Code)
	}
}

// With nothing unapproved through is the mark, else the window's start: posted back it marks nothing.
func TestAPI_unapprovedThroughWhenEmpty(t *testing.T) {
	u := newUnRig(t, ModeOff)
	got := u.unapproved(t)
	if start, _ := time.Parse(time.DateOnly, u.a.since()); len(got.Entries) != 0 || !got.Through.Equal(start) {
		t.Fatalf("empty %+v", got)
	}
	u.seen(t, got.Through)
	u.record("a.example", 443, Unlisted, -time.Hour)
	if n := u.count(t); n != 1 {
		t.Errorf("unseen %d", n)
	}
	if again := u.unapproved(t); !again.Through.Equal(u.clock().Add(-time.Hour)) {
		t.Errorf("through %s", again.Through)
	}
}

// egress.unseen goes out when the count changes: a question asked and settled, a log write, a rule put and removed,
// the mode, the mark. A recount to the same count sends nothing.
func TestAPI_unseenEvents(t *testing.T) {
	u := newUnRig(t, ModeAsk)
	u.svc.Changed = u.a.Changed
	u.rec.Every, u.rec.Flushed = time.Millisecond, u.a.Changed
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go u.a.Run(ctx)
	go u.rec.Run(ctx)
	next := func(want int) {
		t.Helper()
		if e := waittest.Recv(t, "egress.unseen", u.unseen); e.Kind != apitypes.AppEventKindEgressUnseen ||
			e.EgressUnseen != want {
			t.Fatalf("event %+v, want %d", e, want)
		}
	}
	same := func() {
		t.Helper()
		if err := u.a.refreshUnseen(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	u.a.Changed()
	next(0)
	// A question.
	u.hold(t.Context(), "q.example", 443, Origin{}, time.Hour)
	q := u.nextEvent(t, apitypes.AppEventKindEgressAsked).EgressAsk
	next(1)
	same()
	// Settled for an hour: no rule, the settle alone.
	if err := u.svc.Answer(t.Context(), q.ID, AnswerHour); err != nil {
		t.Fatal(err)
	}
	u.nextEvent(t, apitypes.AppEventKindEgressSettled)
	next(0)
	same()
	// The recorder's write.
	u.record("x.example", 443, Unlisted, 0)
	next(1)
	same()
	// A rule, then its removal (the log stays: no Forget wired).
	rec := call(t, u.a.CreateEgressRule, "POST", "/", `{"pattern":"x.example","verdict":"allow"}`, nil)
	rule := decodeBody[apitypes.EgressRule](t, rec)
	next(0)
	same()
	if rec := call(t, u.a.DeleteEgressRule, "DELETE", "/", "", map[string]string{"ruleId": rule.ID}); rec.Code != 204 {
		t.Fatalf("delete %d", rec.Code)
	}
	next(1)
	same()
	// The mark.
	u.seen(t, u.clock())
	next(0)
	same()
	// The mode: strict refuses the open question at once.
	u.advance(time.Minute)
	u.hold(t.Context(), "m.example", 443, Origin{}, time.Hour)
	u.nextEvent(t, apitypes.AppEventKindEgressAsked)
	next(1)
	same()
	if rec := call(t, u.a.SetEgressMode, "PUT", "/", `{"mode":"strict"}`, nil); rec.Code != 200 {
		t.Fatalf("mode %d", rec.Code)
	}
	next(0)
}
