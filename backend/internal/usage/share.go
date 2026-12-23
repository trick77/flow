package usage

import (
	"slices"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/metering"
)

// turnShares gives each of the turn's subagent rows its share of the turn's cost, keyed by the row's index in
// subs; nil is no share (a background call, a zero weight, an unpriced or free turn). ranOn names the model an
// agent type runs on ("" for an unknown one); nil where none is known (sessions.Service.SubagentModels). Subagents on a
// known model other than the start model share what the turn's row of that model cost, by their tokens, never another
// model's: one pot over models priced apart gave a Sonnet search more than all of Sonnet had cost. Those known to run on
// the start model share its row alone, the others what is left (restShares).
func turnShares(t metering.Turn, startModel string, models []metering.TurnModel, subs []metering.Subagent,
	ranOn func(agentType, sessionModel string) string) []*float64 {
	out := make([]*float64, len(subs))
	if t.CostUSD == nil || *t.CostUSD <= 0 {
		return out
	}
	left := *t.CostUSD
	modelOf := func(s metering.Subagent) string {
		if ranOn == nil {
			return ""
		}
		return ranOn(s.AgentType, startModel)
	}
	// Two copies, each with the other's subagents set to background, which leaves them out of its split.
	rest, started := slices.Clone(subs), slices.Clone(subs)
	for i, s := range subs {
		if startModel != "" && apitypes.SameModel(startModel, modelOf(s)) {
			rest[i].Background = true
		} else {
			started[i].Background = true
		}
	}
	var restModels, startModels []metering.TurnModel
	for _, m := range models {
		if apitypes.SameModel(startModel, m.Model) {
			restModels, startModels = append(restModels, m), append(startModels, m)
			continue
		}
		mine := func(s metering.Subagent) bool { return !s.Background && apitypes.SameModel(modelOf(s), m.Model) }
		if !slices.ContainsFunc(subs, mine) {
			restModels = append(restModels, m)
			continue
		}
		pot := 0.0
		if m.CostUSD != nil {
			pot = min(max(*m.CostUSD, 0), left)
		}
		left -= pot
		weights, total := shareWeights(subs, mine)
		for i, s := range subs {
			if !mine(s) {
				continue
			}
			rest[i].Background = true
			if pot > 0 && weights[i] > 0 {
				share := pot * weights[i] / total
				out[i] = &share
			}
		}
	}
	take := func(cost float64, models []metering.TurnModel, subs []metering.Subagent) {
		t.CostUSD = &cost
		for i, share := range restShares(t, startModel, models, subs) {
			if share != nil {
				out[i] = share
				left = max(left-*share, 0)
			}
		}
	}
	take(left, restModels, rest)
	cost := left
	if len(startModels) > 0 && startModels[0].CostUSD != nil {
		cost = min(*startModels[0].CostUSD, left)
	}
	take(cost, startModels, started)
	return out
}

// Price ratios to a model's input price, from Anthropic's price list as of 2026-12-23. They only move the split between
// entries of one model, never a total: every pot is a cost the provider reported.
const (
	outputRatio       = 5
	cacheWriteRatio   = 1.25
	cacheWrite1hRatio = 2
	// otherReadRatio is the cache read ratio of a family cacheReadRatios does not list.
	otherReadRatio = 0.1
)

// cacheReadRatios are the cache read ratios by Claude family.
var cacheReadRatios = map[string]float64{
	apitypes.ModelFable:  0.025,
	apitypes.ModelOpus:   0.05,
	apitypes.ModelSonnet: 0.05,
}

// priceWeight is what the tokens cost in input tokens of their model; write1h is the part of write that went to the
// 1-hour cache.
func priceWeight(model string, input, output, read, write, write1h float64) float64 {
	readRatio, ok := cacheReadRatios[apitypes.ClaudeFamily(model)]
	if !ok {
		readRatio = otherReadRatio
	}
	return input + output*outputRatio + (write-write1h)*cacheWriteRatio + write1h*cacheWrite1hRatio + read*readRatio
}

func workWeight(w metering.TurnWork) float64 {
	return priceWeight(w.Model, float64(w.InputTokens), float64(w.OutputTokens), float64(w.CacheReadTokens),
		float64(w.CacheWriteTokens), float64(w.CacheWrite1hTokens))
}

// workShares splits a measured turn's cost over its work entries: the main thread's own calls, by time, and one share
// per subagent row, keyed by the row's index in subs (nil: none). Each model row's cost is a pot of its own, clamped to
// what the turn's cost leaves, which only the entries on that model share (potShares); without model rows the turn's
// cost is one pot over all entries. launched are the tool ids of all the session's subagent rows: an entry under a tool
// call that is none of them is a skill the main thread forked, an own call. A background subagent's part counts in the
// weights and is given to nobody, in the turn that launched it and in a later one it ran on into.
func workShares(t metering.Turn, models []metering.TurnModel, work []metering.TurnWork, subs []metering.Subagent,
	launched map[string]bool) (own []apitypes.UsageOwnCall, shares []*float64) {
	costs := make([]*float64, len(work))
	if t.CostUSD != nil && *t.CostUSD > 0 {
		left := *t.CostUSD
		if len(models) == 0 {
			all := make([]int, len(work))
			for i := range work {
				all[i] = i
			}
			potShares(left, nil, work, all, costs)
		}
		entries := make([][]int, len(models))
		for i, w := range work {
			if m := modelRow(models, w.Model); m >= 0 {
				entries[m] = append(entries[m], i)
			}
		}
		for i := range models {
			if models[i].CostUSD == nil {
				continue
			}
			pot := min(max(*models[i].CostUSD, 0), left)
			left -= pot
			potShares(pot, &models[i], work, entries[i], costs)
		}
	}
	shares = make([]*float64, len(subs))
	for i, w := range work {
		if w.ParentTool == "" || !launched[w.ParentTool] {
			own = append(own, apitypes.UsageOwnCall{At: w.At, Model: w.Model, CostUSD: costs[i]})
			continue
		}
		row := slices.IndexFunc(subs, func(s metering.Subagent) bool { return s.ToolID == w.ParentTool })
		if row >= 0 && !subs[row].Background {
			shares[row] = addCost(shares[row], costs[i])
		}
	}
	slices.SortStableFunc(own, func(x, y apitypes.UsageOwnCall) int { return x.At.Compare(y.At) })
	return own, shares
}

// modelRow is the index of the row an entry on model belongs to: the same id, else the first of the same family; -1:
// none.
func modelRow(models []metering.TurnModel, model string) int {
	if i := slices.IndexFunc(models, func(m metering.TurnModel) bool { return m.Model == model }); i >= 0 {
		return i
	}
	return slices.IndexFunc(models, func(m metering.TurnModel) bool { return apitypes.SameModel(model, m.Model) })
}

// potShares splits pot over the work entries (indexes into work), writing to costs: by price weight, and the entries
// whose calls the stream did not carry take, by how long they ran, what the model row's tokens weigh beyond the seen
// ones. With no such entry that part goes to nobody: a lost process's spend lands in the next reported turn, whose
// stream never showed those calls, and splitting the whole pot over the few it did show booked $30 on a merge step.
// Without a row nothing tells what is beyond the seen ones: they share the pot, an unseen one's cost stays nil.
func potShares(pot float64, row *metering.TurnModel, work []metering.TurnWork, entries []int, costs []*float64) {
	if pot <= 0 {
		return
	}
	var seen, unseenMs, write, write1h float64
	for _, i := range entries {
		if w := work[i]; w.UnseenMs > 0 {
			unseenMs += float64(w.UnseenMs)
		} else {
			seen += workWeight(w)
			write += float64(w.CacheWriteTokens)
			write1h += float64(w.CacheWrite1hTokens)
		}
	}
	rest := 0.0
	if row != nil {
		// The row does not say which cache its writes went to: the seen entries' mix stands in.
		rowWrite, rowWrite1h := float64(row.CacheWriteTokens), 0.0
		if write > 0 {
			rowWrite1h = rowWrite * write1h / write
		}
		rest = max(0, priceWeight(row.Model, float64(row.InputTokens), float64(row.OutputTokens),
			float64(row.CacheReadTokens), rowWrite, rowWrite1h)-seen)
	}
	total := seen + rest
	if total <= 0 {
		return
	}
	for _, i := range entries {
		share := pot * workWeight(work[i]) / total
		if work[i].UnseenMs > 0 {
			if row == nil {
				continue
			}
			share = pot * rest / total * float64(work[i].UnseenMs) / unseenMs
		}
		costs[i] = &share
	}
}

// shareWeights weights the subagents of takes by their tokens, or all of them by duration when one has no token count;
// 0 for the others. total is the weights' sum.
func shareWeights(subs []metering.Subagent, takes func(metering.Subagent) bool) (weights []float64, total float64) {
	byDuration := slices.ContainsFunc(subs, func(s metering.Subagent) bool { return takes(s) && s.Tokens == nil })
	weights = make([]float64, len(subs))
	for i, s := range subs {
		if !takes(s) {
			continue
		}
		w := s.DurationMs
		if !byDuration {
			w = *s.Tokens
		}
		weights[i] = float64(max(w, 0))
		total += weights[i]
	}
	return weights, total
}

// restShares splits a turn's cost over subagents without a model row of their own:
//
//  1. If the turn's model rows name models other than the start model, the subagents ran on those models: their
//     rows' costs are the pot, clamped to the turn's cost, split by token share.
//  2. Else the subagents ran on the start model: the pot is the turn's cost times the subagents' token share of
//     the turn's tokens (its model rows', else its own), clamped to the turn's cost, split by token share.
//  3. If any foreground subagent has no token count, the whole turn weights by duration instead: under rule 2 the
//     pot is the turn's cost times the subagents' share of the turn's duration, clamped to it.
//  4. A turn without a cost gives none. Background calls get none and count in no weight.
func restShares(t metering.Turn, startModel string, models []metering.TurnModel, subs []metering.Subagent) []*float64 {
	out := make([]*float64, len(subs))
	foreground := func(s metering.Subagent) bool { return !s.Background }
	byDuration := slices.ContainsFunc(subs, func(s metering.Subagent) bool { return !s.Background && s.Tokens == nil })
	weights, totalWeight := shareWeights(subs, foreground)
	if totalWeight <= 0 {
		return out
	}
	cost := *t.CostUSD
	other, hasOther := 0.0, false
	for _, m := range models {
		if !apitypes.SameModel(startModel, m.Model) {
			hasOther = true
			if m.CostUSD != nil {
				other += *m.CostUSD
			}
		}
	}
	pot := 0.0
	switch {
	case hasOther:
		pot = other
	case byDuration:
		if t.DurationMs > 0 {
			pot = cost * min(1, totalWeight/float64(t.DurationMs))
		}
	default:
		all := 0.0
		if len(models) > 0 {
			for _, m := range models {
				all += float64(m.InputTokens + m.OutputTokens + m.CacheReadTokens + m.CacheWriteTokens)
			}
		} else {
			all = float64(t.InputTokens + t.OutputTokens + t.CacheReadTokens + t.CacheWriteTokens)
		}
		if all > 0 {
			pot = cost * min(1, totalWeight/all)
		}
	}
	pot = min(max(pot, 0), cost)
	if pot <= 0 {
		return out
	}
	for i := range subs {
		if weights[i] <= 0 {
			continue
		}
		share := pot * weights[i] / totalWeight
		out[i] = &share
	}
	return out
}
