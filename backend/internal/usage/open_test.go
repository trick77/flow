package usage

import (
	"math"
	"testing"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/toolkit/llmwire"
)

// noRate is a model llmwire lists neither itself nor a family of.
const noRate = "claude-unknown-1"

// observe hands an event of the session's turn to a recorder, as its follower does.
func (r *rig) observe(t *testing.T, id string, parent *string, turn string, seq int64, kind event.EventKind,
	payload any) {
	t.Helper()
	e, err := event.New(id, kind, t0.Add(time.Duration(seq)*time.Minute), payload)
	if err != nil {
		t.Fatal(err)
	}
	e.Seq, e.Turn = seq, turn
	rec := &metering.Recorder{Store: r.meter}
	if err := rec.Observe(t.Context(), metering.Session{ID: id, ProjectID: "p1", ParentID: parent, Provider: "claude"},
		e); err != nil {
		t.Fatal(err)
	}
}

// launch starts a subagent call in the session's turn t1.
func (r *rig) launch(t *testing.T, id string, parent *string, seq int64, tool string) {
	t.Helper()
	r.observe(t, id, parent, "t1", seq, event.KindToolStarted,
		event.ToolStarted{ToolID: tool, Name: "Agent", Kind: event.ToolKindSubagent})
}

// pricedModel is a Claude release llmwire prices, with its rate.
func pricedModel(t *testing.T) (string, *llmwire.CostBlock) {
	t.Helper()
	for _, id := range llmwire.Default().Models() {
		if apitypes.ClaudeFamily(id) == "" {
			continue
		}
		if _, c := firstRate(id); c != nil {
			return id, c
		}
	}
	t.Fatal("llmwire prices no Claude model")
	return "", nil
}

func nearUSD(t *testing.T, what string, got *float64, want float64) {
	t.Helper()
	if got == nil || math.Abs(*got-want) > 1e-9 {
		t.Errorf("%s: got %v, want %v", what, got, want)
	}
}

func TestUsage_open(t *testing.T) {
	r := newRig(t)
	r.session(t, "s1", "claude", "api_key")
	if u := r.get(t, "s1"); u.Open != nil {
		t.Fatalf("open without work: %+v", u.Open)
	}
	model, c := pricedModel(t)
	const m = 1_000_000
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	r.launch(t, "s1", nil, 1, "sub-1")
	r.launch(t, "s1", nil, 2, "sub-2")
	r.observe(t, "s1", nil, "t1", 3, event.KindTurnWork, event.TurnWorkAdded{Work: []event.TurnWork{
		{At: at(5), Model: model, OutputTokens: m},
		{At: at(6), Model: model, ParentTool: "sub-1", InputTokens: m},
		{At: at(7), Model: noRate, ParentTool: "sub-2", InputTokens: m},
	}})
	r.observe(t, "s1", nil, "t1", 4, event.KindTurnWork, event.TurnWorkAdded{Work: []event.TurnWork{
		{At: at(1), Model: model, InputTokens: m, CacheReadTokens: 2 * m, CacheWriteTokens: 3 * m, CacheWrite1hTokens: m},
		{At: at(8), Model: model, ParentTool: "sub-1", InputTokens: 2 * m},
		{At: at(9), Model: noRate, InputTokens: m},
	}})

	// A million tokens cost the rate, in nano-USD; a 1-hour write is 1.6 (2 / 1.25) times the 5-minute one.
	in, read, write, out := float64(*c.Input)/1e9, float64(*c.CacheRead)/1e9, float64(*c.CacheWrite)/1e9,
		float64(*c.Output)/1e9
	early := in + 2*read + 2*write + 1.6*write
	total := early + out + 3*in
	u := r.get(t, "s1")
	o := u.Open
	if o == nil || o.Turn != "t1" || len(o.Own) != 3 || len(o.Subagents) != 2 || len(o.Models) != 2 {
		t.Fatalf("open %+v", o)
	}
	nearUSD(t, "total", o.CostUSD, total)
	nearUSD(t, "earliest own call", o.Own[0].CostUSD, early)
	nearUSD(t, "second own call", o.Own[1].CostUSD, out)
	if !o.Own[0].At.Equal(at(1)) || !o.Own[1].At.Equal(at(5)) || o.Own[0].Model != model {
		t.Errorf("own calls %+v", o.Own)
	}
	same(t, "own call without a rate", o.Own[2], apitypes.UsageOwnCall{At: at(9), Model: noRate})
	if o.Subagents[0].ToolID != "sub-1" {
		t.Errorf("first subagent %+v", o.Subagents[0])
	}
	nearUSD(t, "subagent", o.Subagents[0].CostUSD, 3*in)
	same(t, "subagent without a rate", o.Subagents[1], apitypes.UsageOpenSubagent{ToolID: "sub-2"})
	if o.Models[0].Provider != "claude" || o.Models[0].Model != model {
		t.Errorf("first model %+v", o.Models[0])
	}
	nearUSD(t, "model", o.Models[0].CostUSD, total)
	same(t, "model without a rate", o.Models[1], apitypes.UsageOpenModel{Provider: "claude", Model: noRate})
	same(t, "totals while it runs", u.Totals, apitypes.UsageTotals{})

	r.observe(t, "s1", nil, "t1", 5, event.KindTurnEnded, event.TurnEnded{Outcome: event.TurnOutcomeCompleted,
		DurationMs: 1000, CostUSD: usd(0.5)})
	want := apitypes.UsageTotals{Turns: 1, DurationMs: 1000, CostUSD: usd(0.5)}
	for _, when := range []string{"ended", "late work"} {
		u = r.get(t, "s1")
		if u.Open != nil {
			t.Errorf("%s: open %+v, want none", when, u.Open)
		}
		same(t, when+": totals", u.Totals, want)
		r.observe(t, "s1", nil, "t1", 6, event.KindTurnWork, event.TurnWorkAdded{Work: []event.TurnWork{
			{At: at(10), Model: model, InputTokens: m}}})
	}
}

// A release llmwire does not list yet is priced as the newest it lists of the family; a model of no family is not.
func TestListRate(t *testing.T) {
	model, _ := pricedModel(t)
	family := apitypes.ClaudeFamily(model)
	_, newest := firstRate(apitypes.NewestRelease(family, llmwire.Default().Models()))
	if newest == nil {
		t.Fatalf("no rate for the newest %s", family)
	}
	if got := listRate("claude-" + family + "-99"); got == nil || *got.Input != *newest.Input {
		t.Errorf("unlisted release: %+v, want %+v", got, newest)
	}
	for _, id := range []string{noRate, "someone/else"} {
		if got := listRate(id); got != nil {
			t.Errorf("%s: %+v, want no rate", id, got)
		}
	}
}

// Started and linked sessions carry their open work, one still in its first turn too; a deleted one's is gone.
func TestUsage_openOfOthers(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"build", "spec", "child", "ended", "gone"} {
		r.session(t, id, "claude", "api_key")
	}
	r.exec(t, `UPDATE sessions SET kind = 'spec' WHERE id = 'spec'`)
	r.exec(t, `UPDATE sessions SET spec_id = 'spec' WHERE id = 'build'`)
	model, c := pricedModel(t)
	build := "build"
	r.turn(t, metering.Turn{SessionID: "ended", ParentSessionID: &build, Seq: 1, Turn: "t0", Provider: "claude",
		StartedAt: t0.Add(-time.Hour), CostUSD: usd(1)})
	work := event.TurnWorkAdded{Work: []event.TurnWork{{At: t0, Model: model, InputTokens: 1_000_000}}}
	r.observe(t, "spec", nil, "t1", 2, event.KindTurnWork, work)
	for _, id := range []string{"child", "ended", "gone"} {
		r.observe(t, id, &build, "t1", 2, event.KindTurnWork, work)
	}
	r.exec(t, `DELETE FROM sessions WHERE id = 'gone'`)

	cost := float64(*c.Input) / 1e9
	check := func(what string, got []apitypes.UsageStarted, ids ...string) {
		t.Helper()
		if len(got) != len(ids) {
			t.Fatalf("%s: %+v, want %v", what, got, ids)
		}
		for i, s := range got {
			if s.SessionID != ids[i] || s.Provider != "claude" || s.Title != "Title "+ids[i] ||
				s.Model != "session-model" || s.Open == nil || s.Open.Turn != "t1" {
				t.Errorf("%s %d: %+v, want %s with open work", what, i, s, ids[i])
				continue
			}
			nearUSD(t, what+" "+ids[i], s.Open.CostUSD, cost)
		}
	}
	u := r.get(t, "build")
	check("started", u.Started, "ended", "child")
	same(t, "totals of a first turn", u.Started[1].Totals, apitypes.UsageTotals{})
	check("linked", u.Linked, "spec")
	if u.Linked[0].Link != apitypes.UsageLinkSpec {
		t.Errorf("link %q", u.Linked[0].Link)
	}
	if u.Open != nil {
		t.Errorf("the session's own open: %+v", u.Open)
	}
	// The spec reaches the build's started sessions through the group.
	r.turn(t, metering.Turn{SessionID: "build", Seq: 1, Turn: "t1", Provider: "claude", CostUSD: usd(1)})
	linked := r.get(t, "spec").Linked
	if len(linked) != 3 || linked[0].SessionID != "build" || linked[0].Open != nil {
		t.Fatalf("linked of the spec: %+v", linked)
	}
	check("the build's started", linked[1:], "ended", "child")
}

// Work under a call that launched no subagent, a forked skill, is the main thread's own, as the ended turn counts it;
// a subagent still running is one, in a started session too.
func TestUsage_openForkedSkill(t *testing.T) {
	r := newRig(t)
	model, c := pricedModel(t)
	parent := "s1"
	work := event.TurnWorkAdded{Work: []event.TurnWork{
		{At: t0, Model: model, ParentTool: "skill", InputTokens: 1_000_000},
		{At: t0, Model: model, ParentTool: "sub", InputTokens: 2_000_000},
	}}
	r.session(t, "s1", "claude", "api_key")
	r.session(t, "child", "claude", "api_key")
	// Another session's call of the same id says nothing here.
	r.session(t, "other", "claude", "api_key")
	r.launch(t, "other", nil, 1, "skill")
	for id, of := range map[string]*string{"s1": nil, "child": &parent} {
		r.observe(t, id, of, "t1", 1, event.KindToolStarted,
			event.ToolStarted{ToolID: "skill", Name: "Skill", Kind: event.ToolKindOther})
		r.launch(t, id, of, 2, "sub")
		r.observe(t, id, of, "t1", 3, event.KindTurnWork, work)
	}
	in := float64(*c.Input) / 1e9
	check := func(what string, o *apitypes.UsageOpen) {
		t.Helper()
		if o == nil || len(o.Own) != 1 || len(o.Subagents) != 1 || o.Subagents[0].ToolID != "sub" {
			t.Fatalf("%s: open %+v", what, o)
		}
		nearUSD(t, what+": own", o.Own[0].CostUSD, in)
		nearUSD(t, what+": subagent", o.Subagents[0].CostUSD, 2*in)
	}
	u := r.get(t, "s1")
	check("own session", u.Open)
	if len(u.Started) != 1 {
		t.Fatalf("started %+v", u.Started)
	}
	check("started", u.Started[0].Open)
}

// An archived session's cut-off turn is no running one: neither it, nor its parent, nor its group shows open work.
func TestUsage_openArchived(t *testing.T) {
	r := newRig(t)
	for _, id := range []string{"build", "spec", "first", "ended"} {
		r.session(t, id, "claude", "api_key")
	}
	r.exec(t, `UPDATE sessions SET kind = 'spec' WHERE id = 'spec'`)
	r.exec(t, `UPDATE sessions SET spec_id = 'spec' WHERE id = 'build'`)
	model, _ := pricedModel(t)
	build := "build"
	for id, parent := range map[string]*string{"spec": nil, "ended": &build} {
		r.turn(t, metering.Turn{SessionID: id, ParentSessionID: parent, Seq: 1, Turn: "t0", Provider: "claude",
			CostUSD: usd(1)})
	}
	work := event.TurnWorkAdded{Work: []event.TurnWork{{At: t0, Model: model, InputTokens: 1_000_000}}}
	for id, parent := range map[string]*string{"spec": nil, "first": &build, "ended": &build} {
		r.observe(t, id, parent, "t1", 2, event.KindTurnWork, work)
	}
	if u := r.get(t, "build"); len(u.Started) != 2 || len(u.Linked) != 1 || u.Linked[0].Open == nil {
		t.Fatalf("before: started %+v, linked %+v", u.Started, u.Linked)
	}
	r.exec(t, `UPDATE sessions SET archived_at = '2026-12-02T00:00:00.000Z' WHERE id != 'build'`)

	u := r.get(t, "build")
	// The one never past its first turn is not listed.
	if len(u.Started) != 1 || u.Started[0].SessionID != "ended" || len(u.Linked) != 1 {
		t.Fatalf("started %+v, linked %+v", u.Started, u.Linked)
	}
	for _, s := range append(u.Started, u.Linked...) {
		if !s.Archived || s.Open != nil {
			t.Errorf("%s: archived %v, open %+v", s.SessionID, s.Archived, s.Open)
		}
		same(t, s.SessionID+": cost", s.Totals.CostUSD, usd(1))
	}
	if own := r.get(t, "spec"); own.Open != nil {
		t.Errorf("its own usage: open %+v", own.Open)
	}
}
