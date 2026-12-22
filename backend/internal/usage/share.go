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
