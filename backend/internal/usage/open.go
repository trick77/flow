package usage

import (
	"slices"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/toolkit/llmwire"
)

// openOf is what a session's running turn cost so far, estimated at list rate from its open work (rows by seq and
// idx); nil without any. Work on a model without a list rate has no cost and is left out of the sums.
func openOf(rows []metering.OpenWork, provider string) *apitypes.UsageOpen {
	if len(rows) == 0 {
		return nil
	}
	out := &apitypes.UsageOpen{Turn: rows[len(rows)-1].Turn, Own: []apitypes.UsageOwnCall{},
		Subagents: []apitypes.UsageOpenSubagent{}, Models: []apitypes.UsageOpenModel{}}
	rates := map[string]*llmwire.CostBlock{}
	for _, w := range rows {
		rate, ok := rates[w.Model]
		if !ok {
			rate = listRate(w.Model)
			rates[w.Model] = rate
		}
		cost := listCost(w, rate)
		out.CostUSD = addCost(out.CostUSD, cost)

		m := slices.IndexFunc(out.Models, func(m apitypes.UsageOpenModel) bool { return m.Model == w.Model })
		if m < 0 {
			m = len(out.Models)
			out.Models = append(out.Models, apitypes.UsageOpenModel{Provider: provider, Model: w.Model})
		}
		out.Models[m].CostUSD = addCost(out.Models[m].CostUSD, cost)

		if w.ParentTool == "" {
			out.Own = append(out.Own, apitypes.UsageOwnCall{At: w.At, Model: w.Model, CostUSD: cost})
			continue
		}
		s := slices.IndexFunc(out.Subagents, func(s apitypes.UsageOpenSubagent) bool { return s.ToolID == w.ParentTool })
		if s < 0 {
			s = len(out.Subagents)
			out.Subagents = append(out.Subagents, apitypes.UsageOpenSubagent{ToolID: w.ParentTool})
		}
		out.Subagents[s].CostUSD = addCost(out.Subagents[s].CostUSD, cost)
	}
	slices.SortStableFunc(out.Own, func(x, y apitypes.UsageOwnCall) int { return x.At.Compare(y.At) })
	return out
}

// listRate is the model's list rate: its own if llmwire prices it, else that of the newest release llmwire lists of its
// Claude family; nil when there is none.
func listRate(model string) *llmwire.CostBlock {
	ids := []string{model}
	if f := apitypes.ClaudeFamily(model); f != "" {
		ids = append(ids, apitypes.NewestRelease(f, llmwire.Default().Models()))
	}
	return firstRate(ids...)
}

// firstRate is the list rate of the first of ids llmwire prices in every lane; nil when there is none.
func firstRate(ids ...string) *llmwire.CostBlock {
	for _, id := range ids {
		if id == "" {
			continue
		}
		p, err := llmwire.Default().Lookup(id)
		if err != nil || p.Cost == nil {
			continue
		}
		if c := p.Cost; c.Input != nil && c.CacheRead != nil && c.CacheWrite != nil && c.Output != nil {
			return c
		}
	}
	return nil
}

// listCost prices the tokens at c, nano-USD per million tokens; nil without a rate. c has one cache write rate, the
// 5-minute cache's: the part written to the 1-hour cache is scaled up from it.
func listCost(w metering.OpenWork, c *llmwire.CostBlock) *float64 {
	if c == nil {
		return nil
	}
	write := float64(w.CacheWriteTokens-w.CacheWrite1hTokens) +
		float64(w.CacheWrite1hTokens)*cacheWrite1hRatio/cacheWriteRatio
	cost := (float64(w.InputTokens)*float64(*c.Input) + float64(w.OutputTokens)*float64(*c.Output) +
		float64(w.CacheReadTokens)*float64(*c.CacheRead) + write*float64(*c.CacheWrite)) / 1e15
	return &cost
}
