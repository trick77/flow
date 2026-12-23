package usage

import (
	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/toolkit/llmwire"
)

// baselineFamily is the family an orchestrator session's tokens are priced at for comparison: its newest release the
// session's rows report (what ran), else the newest llmwire lists (a session that ran no Fable), since llmwire prices
// releases, not Claude Code's alias.
const baselineFamily = apitypes.ModelFable

// baselineRate is the release of baselineFamily the rows are priced at and its list rate: the newest the rows report
// if llmwire prices it (a release newer than llmwire's list has none yet), else the newest llmwire prices; "" and nil
// when there is none.
func baselineRate(rows []metering.TurnModel) (string, *llmwire.CostBlock) {
	ran := make([]string, 0, len(rows))
	for _, m := range rows {
		ran = append(ran, m.Model)
	}
	return firstRate(apitypes.NewestRelease(baselineFamily, ran),
		apitypes.NewestRelease(baselineFamily, llmwire.Default().Models()))
}

// firstRate is the first of ids llmwire prices in every lane and its list rate; "" and nil when there is none.
func firstRate(ids ...string) (string, *llmwire.CostBlock) {
	for _, id := range ids {
		if id == "" {
			continue
		}
		p, err := llmwire.Default().Lookup(id)
		if err != nil || p.Cost == nil {
			continue
		}
		if c := p.Cost; c.Input != nil && c.CacheRead != nil && c.CacheWrite != nil && c.Output != nil {
			return id, c
		}
	}
	return "", nil
}

// baseline compares, for the session and the ones it started, the model rows of every turn whose rows all carry a
// cost: their tokens at baselineModel's list rate against what those rows cost. Both sides come from the same rows,
// which count each token once: when a row-less turn's tokens show up in the next turn's rows, so does their cost.
// nil for a standard session, without a comparable turn, or without a list rate.
func baseline(se sessions.Session, turns []metering.Turn, rows []metering.TurnModel) *apitypes.UsageBaseline {
	if se.Role != string(apitypes.SessionRoleOrchestrator) {
		return nil
	}
	priced := map[turnKey]bool{}
	for _, m := range rows {
		k := turnKey{m.SessionID, m.Seq}
		ok, seen := priced[k]
		priced[k] = (ok || !seen) && m.CostUSD != nil
	}
	var tokens apitypes.TokenUsage
	var compared float64
	for _, m := range rows {
		if priced[turnKey{m.SessionID, m.Seq}] {
			addTokens(&tokens, modelTokens(m))
			compared += *m.CostUSD
		}
	}
	// Left out: a turn with a row without a cost, or one that reported a cost but no rows (the first after a resume
	// with no earlier usage known). A turn with neither cost nor rows (cut short, ended by the host) is not: its
	// tokens, if any, come with the next turn's rows, and an OpenCode turn that named no model did no work.
	skipped := 0
	for _, t := range turns {
		ok, hasRows := priced[turnKey{t.SessionID, t.Seq}]
		if (hasRows && !ok) || (!hasRows && t.CostUSD != nil && *t.CostUSD > 0) {
			skipped++
		}
	}
	if tokens == (apitypes.TokenUsage{}) {
		return nil
	}
	model, c := baselineRate(rows)
	if c == nil {
		return nil
	}
	// The list rate: no tier and no window apply. Rates are nano-USD per million tokens.
	cost := float64(tokens.InputTokens)*float64(*c.Input)/1e15 +
		float64(tokens.CacheReadTokens)*float64(*c.CacheRead)/1e15 +
		float64(tokens.CacheWriteTokens)*float64(*c.CacheWrite)/1e15 +
		float64(tokens.OutputTokens)*float64(*c.Output)/1e15
	return &apitypes.UsageBaseline{Model: model, CostUSD: cost, ComparedCostUSD: compared,
		SkippedTurns: skipped}
}
