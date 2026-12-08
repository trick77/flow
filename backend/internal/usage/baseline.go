package usage

import (
	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/sessions"
	"github.com/trick77/toolkit/llmwire"
)

// baselineModel is the model an orchestrator session's tokens are priced at for comparison.
const baselineModel = apitypes.ModelFable

// baseline is what the session's tokens and its started sessions' would have cost on baselineModel; nil for a
// standard session, while a cost is unreported, without a token, or without a list rate. The per-model rows price the
// figure: they count each token once, while a turn without rows adds nothing, so it errs low, never high.
func baseline(se sessions.Session, own apitypes.UsageTotals, models []apitypes.UsageModel,
	started []apitypes.UsageStarted) *apitypes.UsageBaseline {
	if se.Role != string(apitypes.SessionRoleOrchestrator) || own.UnreportedTurns > 0 {
		return nil
	}
	var tokens apitypes.TokenUsage
	for _, m := range models {
		addTokens(&tokens, m.Usage)
	}
	for _, s := range started {
		if s.Totals.UnreportedTurns > 0 {
			return nil
		}
		for _, m := range s.Models {
			addTokens(&tokens, m.Usage)
		}
	}
	if tokens.InputTokens == 0 && tokens.OutputTokens == 0 && tokens.CacheReadTokens == 0 &&
		tokens.CacheWriteTokens == 0 {
		return nil
	}
	p, err := llmwire.Default().Lookup(baselineModel)
	if err != nil || p.Cost == nil {
		return nil
	}
	c := p.Cost
	if c.Input == nil || c.CacheRead == nil || c.CacheWrite == nil || c.Output == nil {
		return nil
	}
	// The list rate: no tier and no window apply. Rates are nano-USD per million tokens.
	cost := float64(tokens.InputTokens)*float64(*c.Input)/1e15 +
		float64(tokens.CacheReadTokens)*float64(*c.CacheRead)/1e15 +
		float64(tokens.CacheWriteTokens)*float64(*c.CacheWrite)/1e15 +
		float64(tokens.OutputTokens)*float64(*c.Output)/1e15
	return &apitypes.UsageBaseline{Model: baselineModel, CostUSD: cost}
}
