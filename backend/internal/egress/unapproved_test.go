package egress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"testing/synctest"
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
	if !got.Through.Equal(u.clock().Add(-time.Millisecond)) {
		t.Errorf("through %s, want the read's time", got.Through)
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
		!got.Through.Equal(u.clock().Add(-time.Millisecond)) || got.Entries[0].Host != "h000.example" {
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

// firstSeen is the start of the host:port's latest run over the kept log: a host knocking every day keeps day 1's
// while the 7 days move past it, so seen once it stays seen. One silent for more than 7 days is new when it is back.
func TestAPI_firstSeenRun(t *testing.T) {
	u := newUnRig(t, ModeOff)
	day1 := u.clock()
	day := func(n int) {
		t.Helper()
		if n > 1 {
			u.advance(24 * time.Hour)
		}
		u.record("daily.example", 443, Unlisted, 0)
		u.flush(t)
	}
	u.record("back.example", 443, Unlisted, 0)
	day(1)
	day(2)
	day(3)
	u.seen(t, u.unapproved(t).Through)
	if n := u.count(t); n != 0 {
		t.Fatalf("seen on day 3: %d", n)
	}
	for n := 4; n <= 9; n++ {
		day(n)
		if c := u.count(t); c != 0 {
			t.Errorf("day %d: unseen %d", n, c)
		}
	}
	// back.example: silent since day 1, back on day 9.
	u.record("back.example", 443, Unlisted, time.Second)
	got := u.unapproved(t)
	first := map[string]time.Time{}
	for _, e := range got.Entries {
		first[e.Host] = e.FirstSeen
	}
	if !first["daily.example"].Equal(day1) || !first["back.example"].Equal(u.clock().Add(time.Second)) {
		t.Errorf("firstSeen %v, want daily.example %s", first, day1)
	}
	if got.Unseen != 1 || u.count(t) != 1 {
		t.Errorf("unseen %d, want back.example alone", got.Unseen)
	}
	if e := got.Entries[len(got.Entries)-1]; e.Host != "daily.example" || e.Count != 7 {
		t.Errorf("the 7 days count: %+v", e)
	}
}

// A question shown waiting and posted back stays seen when its refused row lands later than the question's time and
// the question runs out: the row starts where the connection came in (Entry.Since). A host recorded after the read
// stays unseen.
func TestAPI_throughCoversTheQuestion(t *testing.T) {
	u := newUnRig(t, ModeAsk)
	asked := u.clock()
	held := u.hold(t.Context(), "q.example", 443, Origin{}, time.Hour)
	u.nextEvent(t, apitypes.AppEventKindEgressAsked)
	u.advance(5 * time.Second)
	got := u.unapproved(t)
	if len(got.Entries) != 1 || got.Entries[0].Result != apitypes.EgressResultWaiting ||
		!got.Entries[0].FirstSeen.Equal(asked) {
		t.Fatalf("waiting %+v", got.Entries)
	}
	u.seen(t, got.Through)
	u.advance(20 * time.Second)
	u.rec.Record(Entry{Host: "q.example", Port: 443, Verdict: Deny, Since: asked, Decided: u.clock(), At: u.clock()})
	u.record("late.example", 443, Unlisted, 0)
	u.svc.Close() // the question runs out
	waittest.Recv(t, "verdict", held)
	u.flush(t)
	after := u.unapproved(t)
	if len(after.Entries) != 2 || after.Unseen != 1 || u.count(t) != 1 {
		t.Fatalf("after %+v", after)
	}
	for _, e := range after.Entries {
		if e.Host == "q.example" && (e.Result != apitypes.EgressResultRefused || !e.FirstSeen.Equal(asked)) {
			t.Errorf("refused %+v", e)
		}
	}
}

// A removed rule's hosts are forgotten before the count: the count published equals what GET says.
func TestAPI_unseenAfterRemove(t *testing.T) {
	u := newUnRig(t, ModeOff)
	u.svc.Forget = func(ctx context.Context, match func(string, int) bool, at time.Time) {
		if err := u.rec.Forget(ctx, match, at); err != nil {
			t.Error(err)
		}
	}
	// Counted right at the nudge, as Run would once it gets to it: a forget still to come would be missed.
	u.svc.Changed = func() {
		if err := u.a.refreshUnseen(t.Context()); err != nil {
			t.Error(err)
		}
	}
	u.record("x.example", 443, Allow, -time.Hour)
	u.flush(t)
	rule, err := u.svc.Put(t.Context(), RuleRow{Pattern: "x.example", Verdict: Allow})
	if err != nil {
		t.Fatal(err)
	}
	if e := waittest.Recv(t, "egress.unseen", u.unseen); e.EgressUnseen != 0 {
		t.Fatalf("with the rule %+v", e)
	}
	if err := u.svc.Remove(t.Context(), rule.ID); err != nil {
		t.Fatal(err)
	}
	got := u.unapproved(t)
	if got.Total != 0 || u.count(t) != 0 {
		t.Fatalf("after the removal %+v", got)
	}
	select {
	case e := <-u.unseen:
		t.Errorf("published %+v, GET says 0", e)
	default:
	}
}

// A preview host the proxy lets through as Flow's own is no unapproved host; Recent still lists it.
func TestAPI_previewHostNotUnapproved(t *testing.T) {
	u := newUnRig(t, ModeOff)
	const host = "preview-abc-3000.preview.example"
	u.a.Preview = func(h string) bool { return h == host }
	u.record(host, 443, Allow, -time.Minute)
	if got := u.unapproved(t); got.Total != 0 || got.Unseen != 0 || len(got.Entries) != 0 || u.count(t) != 0 {
		t.Errorf("unapproved %+v", got)
	}
	recent := decodeBody[[]apitypes.EgressLogEntry](t, call(t, u.a.ListEgressLog, "GET", "/", "", nil))
	if len(recent) != 1 || recent[0].Host != host {
		t.Errorf("recent %+v", recent)
	}
}

// A host whose allowance ended is not unapproved, on either port it covered, though Recent lists it; tried again it is
// back and new, first seen no earlier than the end, though the log's row of that day began before it.
func TestAPI_unapprovedAfterTheAllowance(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(t *testing.T, u *unRig, id string)
	}{
		{"ran out", func(_ *testing.T, u *unRig, _ string) { u.advance(HourAllow) }},
		{"ended", func(t *testing.T, u *unRig, id string) {
			u.advance(10 * time.Minute)
			if err := u.svc.EndAllowance(t.Context(), id); err != nil {
				t.Fatal(err)
			}
			if err := u.svc.EndAllowance(t.Context(), id); !errors.Is(err, ErrNotFound) {
				t.Errorf("ended again: %v", err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := newUnRig(t, ModeAsk)
			u.record("h.example", 443, Deny, -time.Minute)
			u.seen(t, u.unapproved(t).Through)
			al, err := u.svc.AllowHour(t.Context(), "h.example", 443)
			if err != nil {
				t.Fatal(err)
			}
			u.record("h.example", 443, Allow, time.Minute)
			u.record("h.example", 80, Allow, time.Minute)
			u.flush(t)
			c.end(t, u, al.ID())
			end := u.clock()
			if got := u.unapproved(t); got.Total != 0 || got.Unseen != 0 || u.count(t) != 0 {
				t.Errorf("after the end %+v", got)
			}
			if got := decodeBody[[]apitypes.EgressLogEntry](t, call(t, u.a.ListEgressLog, "GET", "/", "", nil)); len(got) != 2 {
				t.Errorf("recent %+v", got)
			}
			back := func(result apitypes.EgressResult, isNew bool) {
				t.Helper()
				got := u.unapproved(t)
				if len(got.Entries) != 1 {
					t.Fatalf("back: %+v", got)
				}
				e := got.Entries[0]
				if key(e) != "h.example:443" || e.Result != result || e.New != isNew || (got.Unseen == 1) != isNew ||
					e.FirstSeen.Before(end) {
					t.Errorf("back: unseen %d %+v, want %s new %v from %s on", got.Unseen, e, result, isNew, end)
				}
			}
			// Asked, no row of it logged yet.
			u.advance(5 * time.Minute)
			held := u.hold(t.Context(), "h.example", 443, Origin{}, time.Hour)
			u.nextEvent(t, apitypes.AppEventKindEgressAsked)
			back(apitypes.EgressResultWaiting, true)
			u.svc.Close()
			waittest.Recv(t, "verdict", held)
			u.record("h.example", 443, Deny, 0)
			u.flush(t)
			back(apitypes.EgressResultRefused, true)
			u.advance(time.Second)
			u.seen(t, u.clock())
			back(apitypes.EgressResultRefused, false)
		})
	}
}

// A restart keeps a running allowance and an ended one's effect; one row per host, gone RecentDays after its end.
func TestAPI_allowancesSurviveARestart(t *testing.T) {
	u := newUnRig(t, ModeOff)
	restart := func() {
		t.Helper()
		s := &Service{Store: SQL{DB: u.db}, Log: slog.New(slog.DiscardHandler), Now: u.clock}
		if err := s.Load(t.Context()); err != nil {
			t.Fatal(err)
		}
		u.svc, u.a.Service = s, s
	}
	allow := func(host string) Allowance {
		t.Helper()
		al, err := u.svc.AllowHour(t.Context(), host, 8443)
		if err != nil {
			t.Fatal(err)
		}
		return al
	}
	ended := allow("ended.example")
	u.advance(time.Minute)
	allow("running.example")
	u.record("ended.example", 8443, Allow, 0)
	u.flush(t)
	u.advance(time.Minute)
	if err := u.svc.EndAllowance(t.Context(), ended.ID()); err != nil {
		t.Fatal(err)
	}
	restart()
	for host, want := range map[string]Verdict{"running.example": Allow, "ended.example": Unlisted} {
		if v := Decide(host, 8443, u.svc.Policy()); v != want {
			t.Errorf("%s decides %s, want %s", host, v, want)
		}
	}
	if got := u.unapproved(t); got.Total != 0 {
		t.Errorf("unapproved %+v", got)
	}
	// Allowed anew, the ended one runs from now.
	allow("ended.example")
	restart()
	if got := u.svc.Allowances(); len(got) != 2 || got[0].Host != "ended.example" || !got[0].Since.Equal(u.clock()) ||
		!got[0].Until.Equal(u.clock().Add(HourAllow)) {
		t.Errorf("allowances %+v", got)
	}
	u.advance(HourAllow + RecentDays*24*time.Hour)
	restart()
	if got := u.svc.Allowances(); len(got) != 1 || got[0].Host != "ended.example" {
		t.Errorf("after %d days %+v", RecentDays, got)
	}
}

// Run counts again every unseenEvery with no event: an entry gone out of the 7 days drops the count, an allowance
// ended longer ago than that goes from the database.
func TestAPI_unseenTicker(t *testing.T) {
	u := newUnRig(t, ModeOff)
	if _, err := u.svc.AllowHour(t.Context(), "hour.example", 443); err != nil {
		t.Fatal(err)
	}
	u.record("a.example", 443, Unlisted, -time.Hour)
	u.flush(t)
	synctest.Test(t, func(t *testing.T) {
		go u.a.Run(t.Context())
		tick := func(want int) {
			t.Helper()
			time.Sleep(unseenEvery)
			synctest.Wait()
			select {
			case e := <-u.unseen:
				if e.Kind != apitypes.AppEventKindEgressUnseen || e.EgressUnseen != want {
					t.Fatalf("event %+v, want %d", e, want)
				}
			default:
				t.Fatalf("no egress.unseen, want %d", want)
			}
		}
		tick(1)
		u.advance(RecentDays * 24 * time.Hour)
		tick(0)
		stored := func() int {
			t.Helper()
			all, err := u.svc.Store.Allowances(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			return len(all)
		}
		if n := stored(); n != 1 {
			t.Errorf("%d allowances before the 7 days after the end", n)
		}
		u.advance(HourAllow + time.Minute)
		time.Sleep(unseenEvery)
		synctest.Wait()
		if n := stored(); n != 0 || len(u.svc.Allowances()) != 0 {
			t.Errorf("%d allowances left", n)
		}
	})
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
	// An allowance with no question, then the host tried after its end.
	al, err := u.svc.AllowHour(t.Context(), "x.example", 443)
	if err != nil {
		t.Fatal(err)
	}
	next(0)
	same()
	if err := u.svc.EndAllowance(t.Context(), al.ID()); err != nil {
		t.Fatal(err)
	}
	same()
	u.advance(time.Minute)
	u.record("x.example", 443, Unlisted, 0)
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

// A generated name's entry carries its *.domain pattern.
func TestAPI_unapprovedCarriesThePattern(t *testing.T) {
	u := newUnRig(t, ModeOff)
	gen := genHost(3, "dns4.ipverse.net")
	u.record(gen, 443, Unlisted, -time.Minute)
	u.record("plain.example", 443, Unlisted, -time.Minute)
	u.flush(t)
	patterns := map[string]string{}
	for _, e := range u.unapproved(t).Entries {
		patterns[e.Host] = e.Pattern
	}
	if patterns[gen] != "*.ipverse.net" || patterns["plain.example"] != "" {
		t.Errorf("patterns %v", patterns)
	}
}
