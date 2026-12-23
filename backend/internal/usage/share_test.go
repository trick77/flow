package usage

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/trick77/flow/internal/metering"
)

func intp(v int64) *int64 { return &v }

func sameShares(t *testing.T, what string, got, want []*float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d shares, want %d", what, len(got), len(want))
	}
	for i := range want {
		switch {
		case got[i] == nil && want[i] == nil:
		case got[i] == nil || want[i] == nil:
			t.Errorf("%s[%d]: got %v, want %v", what, i, got[i], want[i])
		case math.Abs(*got[i]-*want[i]) > 1e-9:
			t.Errorf("%s[%d]: got %v, want %v", what, i, *got[i], *want[i])
		}
	}
}

func TestTurnShares(t *testing.T) {
	model := func(name string, tokens int64, cost *float64) metering.TurnModel {
		return metering.TurnModel{Model: name, InputTokens: tokens, CostUSD: cost}
	}
	sub := func(tokens *int64, duration int64) metering.Subagent {
		return metering.Subagent{Tokens: tokens, DurationMs: duration}
	}
	background := func(tokens *int64, duration int64) metering.Subagent {
		x := sub(tokens, duration)
		x.Background = true
		return x
	}
	cases := []struct {
		name   string
		turn   metering.Turn
		start  string
		models []metering.TurnModel
		subs   []metering.Subagent
		want   []*float64
	}{
		{
			name:  "rule 1: other model's cost split by tokens",
			turn:  metering.Turn{CostUSD: usd(1)},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, usd(0.7)), model("haiku", 500, usd(0.3)),
			},
			subs: []metering.Subagent{sub(intp(300), 10), sub(intp(100), 10)},
			want: []*float64{usd(0.225), usd(0.075)},
		},
		{
			name:  "rule 1: rows without a cost add nothing",
			turn:  metering.Turn{CostUSD: usd(1)},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, usd(0.5)), model("haiku", 500, nil), model("sonnet", 100, usd(0.2)),
			},
			subs: []metering.Subagent{sub(intp(1), 10), sub(intp(3), 10)},
			want: []*float64{usd(0.05), usd(0.15)},
		},
		{
			name:  "rule 1: pot clamped to the turn cost",
			turn:  metering.Turn{CostUSD: usd(0.5)},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, usd(0.2)), model("haiku", 500, usd(0.9)),
			},
			subs: []metering.Subagent{sub(intp(1), 10), sub(intp(1), 10)},
			want: []*float64{usd(0.25), usd(0.25)},
		},
		{
			name:  "rule 1: one missing token count weights the whole turn by duration",
			turn:  metering.Turn{CostUSD: usd(1)},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, usd(0.6)), model("haiku", 500, usd(0.4)),
			},
			subs: []metering.Subagent{sub(intp(500), 100), sub(nil, 300)},
			want: []*float64{usd(0.1), usd(0.3)},
		},
		{
			name:  "rule 2: subagents' token share of the turn's model rows",
			turn:  metering.Turn{CostUSD: usd(1)},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, usd(0.8)),
			},
			subs: []metering.Subagent{sub(intp(50), 10), sub(intp(150), 10)},
			want: []*float64{usd(0.05), usd(0.15)},
		},
		{
			name:  "rule 2: subagent tokens above the rows' clamp to the turn cost",
			turn:  metering.Turn{CostUSD: usd(1)},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 100, usd(1)),
			},
			subs: []metering.Subagent{sub(intp(300), 10), sub(intp(300), 10)},
			want: []*float64{usd(0.5), usd(0.5)},
		},
		{
			name: "rule 2: no model rows uses the turn's own tokens",
			turn: metering.Turn{CostUSD: usd(1), InputTokens: 100, OutputTokens: 100, CacheReadTokens: 100,
				CacheWriteTokens: 100},
			start: "opus",
			subs:  []metering.Subagent{sub(intp(100), 10), sub(intp(100), 10)},
			want:  []*float64{usd(0.25), usd(0.25)},
		},
		{
			name:  "rule 2: missing tokens use the duration share of the turn",
			turn:  metering.Turn{CostUSD: usd(1), DurationMs: 1000},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, usd(1)),
			},
			subs: []metering.Subagent{sub(intp(100), 100), sub(nil, 300)},
			want: []*float64{usd(0.1), usd(0.3)},
		},
		{
			name:  "rule 2: duration share clamped to the turn duration",
			turn:  metering.Turn{CostUSD: usd(1), DurationMs: 100},
			start: "opus",
			subs:  []metering.Subagent{sub(nil, 80), sub(nil, 80)},
			want:  []*float64{usd(0.5), usd(0.5)},
		},
		{
			name:  "rule 4: a turn without a cost gives none",
			turn:  metering.Turn{},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, nil), model("haiku", 500, usd(0.3)),
			},
			subs: []metering.Subagent{sub(intp(100), 10), sub(intp(200), 10)},
			want: []*float64{nil, nil},
		},
		{
			name:  "rule 4: a zero pot gives no cost",
			turn:  metering.Turn{CostUSD: usd(1)},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, usd(0.5)), model("haiku", 500, nil),
			},
			subs: []metering.Subagent{sub(intp(100), 10), sub(intp(200), 10)},
			want: []*float64{nil, nil},
		},
		{
			name:  "rule 4: zero total weight gives no cost",
			turn:  metering.Turn{CostUSD: usd(1), DurationMs: 1000},
			start: "opus",
			subs:  []metering.Subagent{sub(intp(0), 10), sub(intp(0), 10)},
			want:  []*float64{nil, nil},
		},
		{
			name:  "background calls get no share and no weight",
			turn:  metering.Turn{CostUSD: usd(1)},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, usd(0.6)), model("haiku", 500, usd(0.4)),
			},
			subs: []metering.Subagent{sub(intp(100), 100), background(intp(800), 900), sub(intp(300), 100)},
			want: []*float64{usd(0.1), nil, usd(0.3)},
		},
		{
			name:  "a background call without tokens does not switch to duration",
			turn:  metering.Turn{CostUSD: usd(1)},
			start: "opus",
			models: []metering.TurnModel{
				model("opus", 1000, usd(0.6)), model("haiku", 500, usd(0.4)),
			},
			subs: []metering.Subagent{sub(intp(100), 100), background(nil, 900), sub(intp(300), 100)},
			want: []*float64{usd(0.1), nil, usd(0.3)},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sameShares(t, "shares", turnShares(c.turn, c.start, c.models, c.subs, nil), c.want)
		})
	}
}

// Subagents whose model is known share that model's cost alone, whatever their tokens weigh beside another model's: the
// roles on a model add up to what the model cost.
func TestTurnShares_knownModels(t *testing.T) {
	model := func(name string, cost *float64) metering.TurnModel {
		return metering.TurnModel{Model: name, InputTokens: 1000, CostUSD: cost}
	}
	sub := func(agent string, tokens *int64, ms int64) metering.Subagent {
		return metering.Subagent{AgentType: agent, Tokens: tokens, DurationMs: ms}
	}
	known := map[string]string{"Explore": "sonnet", "code-reviewer": "opus", "acceptance-reviewer": "opus",
		"late": "gone"}
	ranOn := func(agentType, sessionModel string) string {
		if agentType == "Plan" {
			return sessionModel
		}
		return known[agentType]
	}
	turn := metering.Turn{CostUSD: usd(3.2), DurationMs: 1000}
	rows := []metering.TurnModel{model("fable", usd(1.8)), model("opus", usd(1.1)), model("sonnet", usd(0.2)),
		model("haiku", usd(0.1))}
	for _, c := range []struct {
		name string
		turn metering.Turn
		rows []metering.TurnModel
		subs []metering.Subagent
		want []*float64
	}{
		{"each its own model's, the helper model's row nobody's", turn, rows,
			[]metering.Subagent{sub("Explore", intp(900), 1), sub("code-reviewer", intp(800), 1),
				sub("acceptance-reviewer", intp(300), 1)},
			[]*float64{usd(0.2), usd(0.8), usd(0.3)}},
		{"an unknown one and one whose model has no row share what is left", turn, rows,
			[]metering.Subagent{sub("Explore", intp(900), 1), sub("other", intp(10), 1), sub("late", intp(30), 1)},
			[]*float64{usd(0.2), usd(1.2 / 4), usd(1.2 * 3 / 4)}},
		{"a missing count weights only its own model by duration", turn, rows,
			[]metering.Subagent{sub("Explore", intp(5), 1), sub("Explore", intp(15), 1),
				sub("code-reviewer", nil, 30), sub("acceptance-reviewer", intp(9), 80)},
			[]*float64{usd(0.05), usd(0.15), usd(0.3), usd(0.8)}},
		// Half of the start model's 1000 tokens: half of its 1.8, nothing of the helper model's row.
		{"one on the start model shares its row alone", turn, rows,
			[]metering.Subagent{sub("Plan", intp(500), 1), sub("Explore", intp(5), 1)},
			[]*float64{usd(0.9), usd(0.2)}},
		{"a row without a cost gives none", metering.Turn{CostUSD: usd(1)},
			[]metering.TurnModel{model("fable", usd(1)), model("sonnet", nil)},
			[]metering.Subagent{sub("Explore", intp(5), 1)}, []*float64{nil}},
		{"never more than the turn cost", metering.Turn{CostUSD: usd(0.5)},
			[]metering.TurnModel{model("opus", usd(0.4)), model("sonnet", usd(0.4))},
			[]metering.Subagent{sub("code-reviewer", intp(5), 1), sub("Explore", intp(5), 1)},
			[]*float64{usd(0.4), usd(0.1)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			sameShares(t, "shares", turnShares(c.turn, "fable", c.rows, c.subs, ranOn), c.want)
		})
	}
	// The session and its roles ask for aliases; the rows name the releases that ran. Same shares.
	t.Run("aliases against the releases the rows report", func(t *testing.T) {
		released := []metering.TurnModel{model("claude-fable-5-2", usd(1.8)), model("claude-opus-5-5", usd(1.1)),
			model("claude-sonnet-5-5", usd(0.2)), model("claude-haiku-5-5", usd(0.1))}
		sameShares(t, "roles", turnShares(turn, "fable", released,
			[]metering.Subagent{sub("Explore", intp(900), 1), sub("code-reviewer", intp(800), 1),
				sub("acceptance-reviewer", intp(300), 1)}, ranOn),
			[]*float64{usd(0.2), usd(0.8), usd(0.3)})
		sameShares(t, "start model", turnShares(turn, "fable", released,
			[]metering.Subagent{sub("Plan", intp(500), 1), sub("Explore", intp(5), 1)}, ranOn),
			[]*float64{usd(0.9), usd(0.2)})
	})
}

// A measured turn: each model's cost is split over the entries on it alone. Every case also holds per pot: with the
// other rows' costs taken away the shares never exceed the row's, and add up to it unless the case says otherwise.
func TestWorkShares(t *testing.T) {
	const fable, opus, haiku = "claude-fable-5-2", "claude-opus-5-5", "claude-haiku-5-5"
	row := func(model string, input int64, cost *float64) metering.TurnModel {
		return metering.TurnModel{Model: model, InputTokens: input, CostUSD: cost}
	}
	call := func(model, tool string, input int64) metering.TurnWork {
		return metering.TurnWork{Model: model, ParentTool: tool, InputTokens: input}
	}
	read := func(model string, tokens int64) metering.TurnWork {
		return metering.TurnWork{Model: model, CacheReadTokens: tokens}
	}
	unseen := func(model, tool string, ms int64) metering.TurnWork {
		return metering.TurnWork{Model: model, ParentTool: tool, UnseenMs: ms}
	}
	sub := metering.Subagent{ToolID: "a"}
	background := metering.Subagent{ToolID: "bg", Background: true}
	one := metering.Turn{CostUSD: usd(1)}
	for _, c := range []struct {
		name   string
		turn   metering.Turn
		models []metering.TurnModel
		work   []metering.TurnWork
		subs   []metering.Subagent
		// earlier is the tool id of a subagent another turn launched.
		earlier string
		own     []*float64
		want    []*float64
		// unallocated: a pot is not given out in full.
		unallocated bool
	}{
		{
			name: "own calls by weight", turn: one,
			models: []metering.TurnModel{row(opus, 1, usd(1))},
			// 100, 200 and 40 x 1.25 + 25 x 2 = 100.
			work: []metering.TurnWork{call(opus, "", 100), {Model: opus, OutputTokens: 40},
				{Model: opus, CacheWriteTokens: 65, CacheWrite1hTokens: 25}},
			own: []*float64{usd(0.25), usd(0.5), usd(0.25)},
		},
		{
			name: "cache reads weigh by family, within its own pot", turn: metering.Turn{CostUSD: usd(3)},
			models: []metering.TurnModel{row(fable, 1, usd(1)), row(opus, 1, usd(0.6)), row(haiku, 1, usd(0.5))},
			work: []metering.TurnWork{call(fable, "", 100), read(fable, 4000), call(opus, "", 100), read(opus, 4000),
				call(haiku, "", 100), read(haiku, 4000)},
			own: []*float64{usd(0.5), usd(0.5), usd(0.2), usd(0.4), usd(0.1), usd(0.4)},
		},
		{
			name: "a cheap model's tokens take nothing of the dear one's cost", turn: one,
			models: []metering.TurnModel{row(opus, 1, usd(0.9)), row(haiku, 1, usd(0.1))},
			work:   []metering.TurnWork{call(opus, "", 10), call(haiku, "", 1_000_000)},
			own:    []*float64{usd(0.9), usd(0.1)},
		},
		{
			name: "an alias finds its release's row, the same id first", turn: one,
			models: []metering.TurnModel{row("claude-opus-5-4", 1, usd(0.3)), row(opus, 1, usd(0.7))},
			work:   []metering.TurnWork{call("opus", "", 10), call(opus, "", 10)},
			own:    []*float64{usd(0.3), usd(0.7)},
		},
		{
			name: "a subagent's entries add up on its row", turn: one,
			models: []metering.TurnModel{row(opus, 1, usd(0.8)), row(haiku, 1, usd(0.2))},
			work: []metering.TurnWork{call(opus, "", 100), call(opus, "a", 100), call(opus, "a", 200),
				call(haiku, "a", 7)},
			subs: []metering.Subagent{sub, {ToolID: "idle"}},
			own:  []*float64{usd(0.2)},
			want: []*float64{usd(0.8), nil},
		},
		{
			name: "an unseen entry takes the rest", turn: one,
			models: []metering.TurnModel{row(opus, 1000, usd(1))},
			work:   []metering.TurnWork{call(opus, "", 300), call(opus, "a", 100), unseen(opus, "a", 10)},
			subs:   []metering.Subagent{sub},
			own:    []*float64{usd(0.3)},
			want:   []*float64{usd(0.7)},
		},
		{
			name: "two unseen by duration, the forked skill an own call", turn: one,
			models: []metering.TurnModel{row(opus, 1000, usd(1))},
			work:   []metering.TurnWork{call(opus, "", 400), unseen(opus, "a", 10), unseen(opus, "skill", 30)},
			subs:   []metering.Subagent{sub},
			own:    []*float64{usd(0.4), usd(0.45)},
			want:   []*float64{usd(0.15)},
		},
		{
			name: "the row's cache writes take the seen 1-hour share", turn: one,
			models: []metering.TurnModel{{Model: opus, CacheWriteTokens: 100, CostUSD: usd(1)}},
			work: []metering.TurnWork{{Model: opus, CacheWriteTokens: 50, CacheWrite1hTokens: 50},
				unseen(opus, "skill", 5)},
			own: []*float64{usd(0.5), usd(0.5)},
		},
		{
			name: "no cache write seen: the row's are 5-minute ones", turn: one,
			models: []metering.TurnModel{{Model: opus, InputTokens: 125, CacheWriteTokens: 100, CostUSD: usd(1)}},
			work:   []metering.TurnWork{call(opus, "", 125), unseen(opus, "skill", 5)},
			own:    []*float64{usd(0.5), usd(0.5)},
		},
		{
			name: "seen entries above the row leave no rest", turn: one,
			models: []metering.TurnModel{row(opus, 100, usd(1))},
			work:   []metering.TurnWork{call(opus, "", 400), unseen(opus, "a", 10)},
			subs:   []metering.Subagent{sub},
			own:    []*float64{usd(1)},
			want:   []*float64{usd(0)},
		},
		{
			name: "a background subagent's part stays unallocated", turn: one,
			models:      []metering.TurnModel{row(opus, 1, usd(1))},
			work:        []metering.TurnWork{call(opus, "", 100), call(opus, "bg", 300)},
			subs:        []metering.Subagent{background},
			own:         []*float64{usd(0.25)},
			want:        []*float64{nil},
			unallocated: true,
		},
		{
			name: "a subagent of an earlier turn that ran on: its part stays unallocated", turn: one,
			models:      []metering.TurnModel{row(opus, 1, usd(1))},
			work:        []metering.TurnWork{call(opus, "", 100), call(opus, "before", 300)},
			earlier:     "before",
			own:         []*float64{usd(0.25)},
			unallocated: true,
		},
		{
			name: "an entry whose model has no row gets nothing", turn: one,
			models: []metering.TurnModel{row(opus, 1, usd(0.6))},
			work:   []metering.TurnWork{call(opus, "", 100), call(haiku, "", 100)},
			own:    []*float64{usd(0.6), nil},
		},
		{
			name: "a row without a cost gives nothing", turn: one,
			models: []metering.TurnModel{row(opus, 1, usd(0.6)), row(haiku, 1, nil)},
			work:   []metering.TurnWork{call(opus, "", 100), call(haiku, "a", 100)},
			subs:   []metering.Subagent{sub},
			own:    []*float64{usd(0.6)},
			want:   []*float64{nil},
		},
		{
			name: "no model rows: the turn's cost over all entries", turn: one,
			work: []metering.TurnWork{call(opus, "", 100), call(haiku, "a", 300)},
			subs: []metering.Subagent{sub},
			own:  []*float64{usd(0.25)},
			want: []*float64{usd(0.75)},
		},
		{
			name: "no model rows: an unseen entry's cost is unknown", turn: one,
			work: []metering.TurnWork{call(opus, "", 100), unseen(opus, "skill", 5), call(opus, "", 300),
				unseen(opus, "a", 5)},
			subs: []metering.Subagent{sub},
			own:  []*float64{usd(0.25), nil, usd(0.75)},
			want: []*float64{nil},
		},
		{
			name: "a lost turn's spend in the row stays unallocated", turn: one,
			models:      []metering.TurnModel{row(opus, 40_000, usd(1))},
			work:        []metering.TurnWork{call(opus, "", 100), call(opus, "a", 300)},
			subs:        []metering.Subagent{sub},
			own:         []*float64{usd(0.0025)},
			want:        []*float64{usd(0.0075)},
			unallocated: true,
		},
		{
			name: "pots clamped to the turn's cost", turn: metering.Turn{CostUSD: usd(0.5)},
			models: []metering.TurnModel{row(opus, 1, usd(0.4)), row(haiku, 1, usd(0.4))},
			work:   []metering.TurnWork{call(opus, "", 100), call(haiku, "", 100)},
			own:    []*float64{usd(0.4), usd(0.1)},
		},
		{
			name:   "a turn without a cost gives none",
			models: []metering.TurnModel{row(opus, 1, usd(0.4))},
			work:   []metering.TurnWork{call(opus, "", 100)},
			own:    []*float64{nil},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			// Listed last to first: the own calls come back by time.
			work := make([]metering.TurnWork, len(c.work))
			for i, w := range c.work {
				w.At = t0.Add(time.Duration(i) * time.Second)
				work[len(work)-1-i] = w
			}
			launched := map[string]bool{c.earlier: true}
			for _, s := range c.subs {
				launched[s.ToolID] = true
			}
			own, shares := workShares(c.turn, c.models, work, c.subs, launched)
			var costs []*float64
			for i, o := range own {
				costs = append(costs, o.CostUSD)
				if i > 0 && !own[i-1].At.Before(o.At) {
					t.Errorf("own calls not by time: %+v", own)
				}
			}
			sameShares(t, "own", costs, c.own)
			sameShares(t, "subagents", shares, c.want)

			if c.turn.CostUSD == nil {
				return
			}
			for i, m := range c.models {
				if m.CostUSD == nil {
					continue
				}
				alone := slices.Clone(c.models)
				for j := range alone {
					if j != i {
						alone[j].CostUSD = nil
					}
				}
				own, shares := workShares(c.turn, alone, work, c.subs, launched)
				for _, o := range own {
					shares = append(shares, o.CostUSD)
				}
				sum, pot := 0.0, min(*m.CostUSD, *c.turn.CostUSD)
				for _, s := range shares {
					if s != nil {
						sum += *s
					}
				}
				if sum > pot+1e-9 || !c.unallocated && sum < pot-1e-9 || c.unallocated && sum > pot-1e-9 {
					t.Errorf("%s: shares sum %v of the pot %v", m.Model, sum, pot)
				}
			}
		})
	}
}

func TestTurnSharesClampAndSum(t *testing.T) {
	model := func(name string, tokens int64, cost *float64) metering.TurnModel {
		return metering.TurnModel{Model: name, InputTokens: tokens, CostUSD: cost}
	}
	for _, cost := range []float64{0.2, 1, 12.5} {
		for _, other := range []float64{0, 0.1, 3, 20} {
			for _, weights := range [][2]int64{{1, 1}, {1, 9}, {7, 3}} {
				subs := []metering.Subagent{{Tokens: intp(weights[0]), DurationMs: 10},
					{Tokens: intp(weights[1]), DurationMs: 20}}
				models := []metering.TurnModel{model("opus", 1000, usd(cost)), model("haiku", 100, usd(other))}
				turn := metering.Turn{CostUSD: usd(cost), DurationMs: 1000}
				shares := turnShares(turn, "opus", models, subs, nil)
				sum := 0.0
				for _, s := range shares {
					if s != nil {
						sum += *s
					}
				}
				if sum > cost+1e-9 {
					t.Errorf("cost %v other %v weights %v: shares sum %v exceed the turn cost", cost, other,
						weights, sum)
				}
				want := math.Min(other, cost)
				if math.Abs(sum-want) > 1e-9 {
					t.Errorf("cost %v other %v weights %v: shares sum %v, want the pot %v", cost, other,
						weights, sum, want)
				}
			}
		}
	}
	// Rule 2 never gives more than the turn cost either, even with mixed or missing tokens.
	for _, subs := range [][]metering.Subagent{
		{{Tokens: intp(1000), DurationMs: 10}, {Tokens: intp(1000), DurationMs: 10}},
		{{Tokens: intp(1000), DurationMs: 10}, {Tokens: nil, DurationMs: 10}},
		{{Tokens: nil, DurationMs: 400}, {Tokens: nil, DurationMs: 900}},
	} {
		cost := 0.7
		turn := metering.Turn{CostUSD: usd(cost), DurationMs: 100}
		models := []metering.TurnModel{model("opus", 100, usd(cost))}
		sum := 0.0
		for _, s := range turnShares(turn, "opus", models, subs, nil) {
			if s != nil {
				sum += *s
			}
		}
		if sum > cost+1e-9 {
			t.Errorf("rule 2 shares %v exceed the turn cost %v", sum, cost)
		}
	}
}
