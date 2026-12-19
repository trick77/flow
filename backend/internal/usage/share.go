package usage

import "github.com/trick77/flow/internal/metering"

// turnShares gives each of the turn's subagent rows its share of the turn's cost, keyed by the row's index in
// subs; nil is no share (a background call, a zero weight, an unpriced or free turn). The figures are estimates:
//
//  1. If the turn's model rows name models other than the start model, the subagents ran on those models: their
//     rows' costs are the pot, clamped to the turn's cost, split by token share.
//  2. Else the subagents ran on the start model: the pot is the turn's cost times the subagents' token share of
//     the turn's tokens (its model rows', else its own), clamped to the turn's cost, split by token share.
//  3. If any foreground subagent has no token count, the whole turn weights by duration instead: under rule 2 the
//     pot is the turn's cost times the subagents' share of the turn's duration, clamped to it.
//  4. A turn without a cost gives none. Background calls get none and count in no weight.
func turnShares(t metering.Turn, startModel string, models []metering.TurnModel, subs []metering.Subagent) []*float64 {
	out := make([]*float64, len(subs))
	if t.CostUSD == nil || *t.CostUSD <= 0 {
		return out
	}
	byDuration := false
	foreground := false
	for _, s := range subs {
		if s.Background {
			continue
		}
		foreground = true
		if s.Tokens == nil {
			byDuration = true
		}
	}
	if !foreground {
		return out
	}
	weights := make([]float64, len(subs))
	totalWeight := 0.0
	for i, s := range subs {
		if s.Background {
			continue
		}
		if byDuration {
			if s.DurationMs > 0 {
				weights[i] = float64(s.DurationMs)
			}
		} else if *s.Tokens > 0 {
			weights[i] = float64(*s.Tokens)
		}
		totalWeight += weights[i]
	}
	if totalWeight <= 0 {
		return out
	}
	cost := *t.CostUSD
	other, hasOther := 0.0, false
	for _, m := range models {
		if m.Model != startModel {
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
