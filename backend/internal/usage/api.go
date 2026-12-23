// Package usage answers what a session used, from the usage ledger internal/metering writes: httpapi.Usage. It only
// reads, and never the session's log, so a stopped sandbox or a dropped log changes nothing. Owner: usage area
// (docs/ownership.md).
package usage

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/sessions"
)

// maxTail is the most turns the tail parameter may ask for.
const maxTail = 1000

// Ledger is the read side of the usage ledger this area needs.
type Ledger interface {
	// Turns are the session's ended turns, in seq order.
	Turns(ctx context.Context, sessionID string) ([]metering.Turn, error)
	// TurnModels are the models of the session's turns, by seq and model.
	TurnModels(ctx context.Context, sessionID string) ([]metering.TurnModel, error)
	// TurnStartModels are the model each of the session's turns started on, by turn id.
	TurnStartModels(ctx context.Context, sessionID string) (map[string]string, error)
	// TurnWork are the measured model calls of the session's turns, by seq and idx.
	TurnWork(ctx context.Context, sessionID string) ([]metering.TurnWork, error)
	// OpenWork are the measured model calls of the session's running turn, by seq and idx. Read it after the turns: a
	// turn that ends in between is then missing from one answer instead of counted twice. ParentTool is empty for a call
	// that launched no subagent too.
	OpenWork(ctx context.Context, sessionID string) ([]metering.OpenWork, error)
	// StartedOpenWork is OpenWork of the sessions parentID started, by session, seq and idx.
	StartedOpenWork(ctx context.Context, parentID string) ([]metering.OpenWork, error)
	// Subagents are the session's finished subagent calls, in seq order.
	Subagents(ctx context.Context, sessionID string) ([]metering.Subagent, error)
	// Helpers adds up the backend's own model calls for the session: in is the prompts with their cache, cost is nil
	// when none is known.
	Helpers(ctx context.Context, sessionID string) (calls int, in, out int64, cost *float64, err error)
	// StartedTurns are the ended turns of the sessions parentID started, by session and seq.
	StartedTurns(ctx context.Context, parentID string) ([]metering.Turn, error)
	// StartedTurnModels are the models of those turns, by session, seq and model.
	StartedTurnModels(ctx context.Context, parentID string) ([]metering.TurnModel, error)
	// Group is the build session buildID with the spec it was started from (spec_id) and the specs revising it
	// (revision_of), archived ones too, oldest first; a row the build no longer names is left out.
	Group(ctx context.Context, buildID string) ([]GroupMember, error)
	// BuildOf is the oldest build session started from specID (spec_id), archived ones too; "": none.
	BuildOf(ctx context.Context, specID string) (string, error)
	// WindowTurns are the turns that ended in the half-open window, by end.
	WindowTurns(ctx context.Context, from, to string) ([]WindowTurn, error)
	// WindowTurnModels are the model rows of those turns, matched by session and seq.
	WindowTurnModels(ctx context.Context, from, to string) ([]metering.TurnModel, error)
	// WindowHelpers are the helper calls that started in the half-open window.
	WindowHelpers(ctx context.Context, from, to string) ([]metering.HelperCall, error)
	// WindowStatusChanges are the status changes whose held interval overlaps the half-open window, by session
	// and seq.
	WindowStatusChanges(ctx context.Context, from, to string) ([]metering.StatusChange, error)
	// StartedSessions are the sessions with a status change in the half-open window that some ledger turn, at any
	// time, names a parent for: started sessions, also after the parent's deletion nulled the live column.
	StartedSessions(ctx context.Context, from, to string) (map[string]bool, error)
	// SessionFacts are the live session rows of the window's turns and status changes; a missing one was deleted.
	SessionFacts(ctx context.Context, from, to string) (map[string]SessionFact, error)
	// ChatTitles are the chat rows' titles by chat id (the Flow chat, which has no session row); a missing one
	// was removed with its sandbox cleanup.
	ChatTitles(ctx context.Context) (map[string]string, error)
	// ProjectNames are the names of the window's projects; a missing one was deleted.
	ProjectNames(ctx context.Context, from, to string) (map[string]string, error)
	// LatestLimits are the last row of each subscription limit series (provider and limit type).
	LatestLimits(ctx context.Context) ([]metering.Limit, error)
	// LimitHistory are the limit rows at or after from that carry a utilization, by at.
	LimitHistory(ctx context.Context, from string) ([]metering.Limit, error)
}

// API implements httpapi.Usage.
type API struct {
	Sessions *sessions.Service
	Ledger   Ledger
	// Now is the clock the window ends at; nil is time.Now.
	Now func() time.Time
	// Zone reads the owner profile's time zone; nil is Europe/Zurich.
	Zone Zone
}

var _ httpapi.Usage = (*API)(nil)

// answer is SessionUsage whose turns, when asked for, are there even when empty: the generated field's omitempty
// would drop them.
type answer struct {
	apitypes.SessionUsage
	Turns []apitypes.UsageTurn `json:"turns,omitzero"`
}

// GetSessionUsage implements httpapi.Usage.
func (a *API) GetSessionUsage(w http.ResponseWriter, r *http.Request) {
	withTurns, tail := false, 0
	q := r.URL.Query()
	if q.Has("turns") {
		switch q.Get("turns") {
		case "true":
			withTurns = true
		case "false":
		default:
			httpapi.WriteError(w, apitypes.Invalid("turns"))
			return
		}
	}
	if q.Has("tail") {
		n, err := strconv.Atoi(q.Get("tail"))
		if err != nil || n < 1 || n > maxTail || !withTurns {
			httpapi.WriteError(w, apitypes.Invalid("tail"))
			return
		}
		tail = n
	}
	se, ok := a.Sessions.FromRequest(w, r)
	if !ok {
		return
	}
	out, err := a.usage(r.Context(), se, withTurns, tail)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// usage lists the turns only withTurns, the last tail of them (0: all); everything else covers all turns.
func (a *API) usage(ctx context.Context, se sessions.Session, withTurns bool, tail int) (answer, error) {
	var none answer
	turns, err := a.Ledger.Turns(ctx, se.ID)
	if err != nil {
		return none, err
	}
	models, err := a.Ledger.TurnModels(ctx, se.ID)
	if err != nil {
		return none, err
	}
	partial := dropUnpriced(turns, models)
	calls, in, out, cost, err := a.Ledger.Helpers(ctx, se.ID)
	if err != nil {
		return none, err
	}
	startedTurns, err := a.Ledger.StartedTurns(ctx, se.ID)
	if err != nil {
		return none, err
	}
	startedModels, err := a.Ledger.StartedTurnModels(ctx, se.ID)
	if err != nil {
		return none, err
	}
	open, err := a.Ledger.OpenWork(ctx, se.ID)
	if err != nil {
		return none, err
	}
	startedOpen, err := a.Ledger.StartedOpenWork(ctx, se.ID)
	if err != nil {
		return none, err
	}
	if se.ArchivedAt != nil {
		open = nil // a turn cut off with its sandbox: nothing runs, its rows wait for an end that never comes
	}
	started, err := a.started(ctx, startedTurns, startedModels, startedOpen)
	if err != nil {
		return none, err
	}
	linked, err := a.linked(ctx, se)
	if err != nil {
		return none, err
	}
	ans := answer{SessionUsage: apitypes.SessionUsage{
		SessionID: se.ID, Provider: se.Provider,
		Composition: se.Composition,
		AsOf:        latestEnd(turns, startedTurns),
		Totals:      totals(turns, tokensByTurn(models), partial),
		Models:      byModel(models),
		Open:        openOf(open, se.Provider),
		Helpers:     apitypes.UsageHelpers{Calls: calls, InputTokens: in, OutputTokens: out, CostUSD: cost},
		Started:     started,
		Linked:      linked,
	}}
	ans.Baseline = baseline(se, slices.Concat(turns, startedTurns), slices.Concat(models, startedModels))
	if withTurns {
		listed := turns
		if tail > 0 {
			listed = turns[max(0, len(turns)-tail):]
		}
		subagents, err := a.Ledger.Subagents(ctx, se.ID)
		if err != nil {
			return none, err
		}
		starts, err := a.Ledger.TurnStartModels(ctx, se.ID)
		if err != nil {
			return none, err
		}
		work, err := a.Ledger.TurnWork(ctx, se.ID)
		if err != nil {
			return none, err
		}
		ans.Turns = turnList(listed, models, work, subagents, starts, a.Sessions.SubagentModels(se))
	}
	return ans, nil
}

// latestEnd is the latest turn end over the given turns; nil when there is none.
func latestEnd(groups ...[]metering.Turn) *time.Time {
	var latest time.Time
	for _, ts := range groups {
		for _, t := range ts {
			if !t.EndedAt.IsZero() && (latest.IsZero() || t.EndedAt.After(latest)) {
				latest = t.EndedAt
			}
		}
	}
	if latest.IsZero() {
		return nil
	}
	return &latest
}

// linked lists the other sessions of se's spec and build group (Ledger.Group), then the sessions they started, each
// part as started orders it. The group's build is se, the one a revision revises, or the oldest started from a spec
// (Ledger.BuildOf, archived too: BuiltBy leaves out a build archived alone, whose own view still counts the spec); a
// spec not built has none.
func (a *API) linked(ctx context.Context, se sessions.Session) ([]apitypes.UsageStarted, error) {
	build := &se.ID
	if se.Kind == string(apitypes.SessionKindSpec) {
		build = se.RevisionOf
		if build == nil {
			id, err := a.Ledger.BuildOf(ctx, se.ID)
			if err != nil {
				return nil, err
			}
			if id != "" {
				build = &id
			}
		}
	}
	if build == nil {
		return []apitypes.UsageStarted{}, nil
	}
	members, err := a.Ledger.Group(ctx, *build)
	if err != nil {
		return nil, err
	}
	link := map[string]apitypes.UsageLink{}
	var turns, startedTurns []metering.Turn
	var models, startedModels []metering.TurnModel
	var open, startedOpen []metering.OpenWork
	for _, m := range members {
		if m.ID == se.ID {
			continue
		}
		link[m.ID] = apitypes.UsageLink(m.Link)
		for _, read := range []struct {
			turns  func(context.Context, string) ([]metering.Turn, error)
			models func(context.Context, string) ([]metering.TurnModel, error)
			open   func(context.Context, string) ([]metering.OpenWork, error)
			t      *[]metering.Turn
			m      *[]metering.TurnModel
			o      *[]metering.OpenWork
		}{
			{a.Ledger.Turns, a.Ledger.TurnModels, a.Ledger.OpenWork, &turns, &models, &open},
			{a.Ledger.StartedTurns, a.Ledger.StartedTurnModels, a.Ledger.StartedOpenWork, &startedTurns, &startedModels,
				&startedOpen},
		} {
			t, err := read.turns(ctx, m.ID)
			if err != nil {
				return nil, err
			}
			ms, err := read.models(ctx, m.ID)
			if err != nil {
				return nil, err
			}
			o, err := read.open(ctx, m.ID)
			if err != nil {
				return nil, err
			}
			*read.t, *read.m, *read.o = append(*read.t, t...), append(*read.m, ms...), append(*read.o, o...)
		}
	}
	own, err := a.started(ctx, turns, models, open)
	if err != nil {
		return nil, err
	}
	for i := range own {
		own[i].Link = link[own[i].SessionID]
	}
	theirs, err := a.started(ctx, startedTurns, startedModels, startedOpen)
	if err != nil {
		return nil, err
	}
	return append(own, theirs...), nil
}

// turnKey names a turn across sessions.
type turnKey struct {
	session string
	seq     int64
}

// dropUnpriced takes the cost off the turns whose provider knew none: OpenCode ends such a turn with a cost of 0 and
// leaves the models' costs out (docs/events.md). A turn without a model did no work: its 0 is real. It returns the
// OpenCode turns only some of whose models have a cost: theirs is a lower bound.
func dropUnpriced(turns []metering.Turn, models []metering.TurnModel) (partial map[turnKey]bool) {
	priced, unpriced := map[turnKey]bool{}, map[turnKey]bool{}
	for _, m := range models {
		k := turnKey{m.SessionID, m.Seq}
		if m.CostUSD != nil {
			priced[k] = true
		} else {
			unpriced[k] = true
		}
	}
	partial = map[turnKey]bool{}
	for i := range turns {
		t := &turns[i]
		k := turnKey{t.SessionID, t.Seq}
		if t.Provider != "opencode" || !unpriced[k] {
			continue
		}
		if priced[k] {
			partial[k] = true
		} else if t.CostUSD != nil && *t.CostUSD == 0 {
			t.CostUSD = nil
		}
	}
	return partial
}

// started lists the sessions a session started as the ledger knows them (StartedTurns, StartedTurnModels,
// StartedOpenWork): one whose row is gone still counts, one in its first turn is listed by its open work. An archived
// one runs nothing: its open work, of a turn cut off with its sandbox, neither counts nor lists it.
func (a *API) started(ctx context.Context, turns []metering.Turn, models []metering.TurnModel,
	open []metering.OpenWork) ([]apitypes.UsageStarted, error) {
	partial := dropUnpriced(turns, models)
	tokens := tokensByTurn(models)
	turnsOf, modelsOf := map[string][]metering.Turn{}, map[string][]metering.TurnModel{}
	for _, t := range turns {
		turnsOf[t.SessionID] = append(turnsOf[t.SessionID], t)
	}
	for _, m := range models {
		modelsOf[m.SessionID] = append(modelsOf[m.SessionID], m)
	}
	openOn := map[string][]metering.OpenWork{}
	for _, w := range open {
		openOn[w.SessionID] = append(openOn[w.SessionID], w)
		if _, ok := turnsOf[w.SessionID]; !ok {
			turnsOf[w.SessionID] = nil // no ended turn yet
		}
	}
	out := []apitypes.UsageStarted{}
	first := map[string]time.Time{}
	for id, own := range turnsOf {
		u := apitypes.UsageStarted{SessionID: id, Totals: totals(own, tokens, partial), Models: byModel(modelsOf[id])}
		if len(own) > 0 {
			u.Provider, first[id] = own[len(own)-1].Provider, own[0].StartedAt
		} else {
			first[id] = openOn[id][0].At
		}
		se, err := a.Sessions.Store.Get(ctx, id)
		switch {
		case err == nil:
			if u.Provider == "" {
				u.Provider = se.Provider
			}
			u.Title, u.Model, u.Archived = se.Title, se.Model, se.ArchivedAt != nil
			u.ReviewRole = apitypes.ReviewRole(se.ReviewRole)
			if se.WorksIn != nil {
				u.WorksIn = *se.WorksIn
			}
		case !errors.Is(err, sessions.ErrNotFound):
			return nil, err
		case len(own) == 0:
			continue // deleted since the read, and its open work with it
		}
		if u.Archived && len(own) == 0 {
			continue
		}
		if !u.Archived {
			u.Open = openOf(openOn[id], u.Provider)
		}
		out = append(out, u)
	}
	slices.SortFunc(out, func(x, y apitypes.UsageStarted) int {
		return cmp.Or(first[x.SessionID].Compare(first[y.SessionID]), cmp.Compare(x.SessionID, y.SessionID))
	})
	return out, nil
}

// totals adds the turns up; tokens are their model rows' (tokensByTurn), partial the ones whose cost was reported only
// in part.
func totals(turns []metering.Turn, tokens map[turnKey]apitypes.TokenUsage, partial map[turnKey]bool) apitypes.UsageTotals {
	out := apitypes.UsageTotals{Turns: len(turns)}
	for _, t := range turns {
		if t.CostUSD == nil || partial[turnKey{t.SessionID, t.Seq}] {
			out.UnreportedTurns++
		}
		out.DurationMs += t.DurationMs
		addTokens(&out.Usage, turnTokens(t, tokens))
		out.CostUSD = addCost(out.CostUSD, t.CostUSD)
	}
	return out
}

// byModel groups the rows by provider and model, highest cost first, those without a cost last.
func byModel(rows []metering.TurnModel) []apitypes.UsageModel {
	out := []apitypes.UsageModel{}
	for _, m := range rows {
		i := slices.IndexFunc(out, func(u apitypes.UsageModel) bool {
			return u.Provider == m.Provider && u.Model == m.Model
		})
		if i < 0 {
			i = len(out)
			out = append(out, apitypes.UsageModel{Provider: m.Provider, Model: m.Model})
		}
		u := &out[i]
		u.Turns++
		addTokens(&u.Usage, modelTokens(m))
		u.CostUSD = addCost(u.CostUSD, m.CostUSD)
	}
	slices.SortFunc(out, func(x, y apitypes.UsageModel) int {
		return cmp.Or(costDescending(x.CostUSD, y.CostUSD), cmp.Compare(x.Model, y.Model),
			cmp.Compare(x.Provider, y.Provider))
	})
	return out
}

func costDescending(x, y *float64) int {
	switch {
	case x == nil && y == nil:
		return 0
	case x == nil:
		return 1
	case y == nil:
		return -1
	}
	return cmp.Compare(*y, *x)
}

// turnList gives each turn its model and work rows, by seq (all come from its turn.ended), and its subagent calls, by
// turn id (a call's seq is its own tool.finished); a call without one belongs to none. A turn with work rows was
// measured: its cost is split by them (workShares), any other's by estimate (turnShares).
func turnList(turns []metering.Turn, models []metering.TurnModel, work []metering.TurnWork,
	subagents []metering.Subagent, starts map[string]string,
	ranOn func(agentType, sessionModel string) string) []apitypes.UsageTurn {
	workOf := map[int64][]metering.TurnWork{}
	for _, w := range work {
		workOf[w.Seq] = append(workOf[w.Seq], w)
	}
	modelsOf, rowsOf := map[int64][]apitypes.UsageTurnModel{}, map[int64][]metering.TurnModel{}
	for _, m := range models {
		modelsOf[m.Seq] = append(modelsOf[m.Seq], apitypes.UsageTurnModel{Model: m.Model, Usage: modelTokens(m),
			CostUSD: m.CostUSD})
		rowsOf[m.Seq] = append(rowsOf[m.Seq], m)
	}
	subagentsOf, launched := map[string][]metering.Subagent{}, map[string]bool{}
	for _, x := range subagents {
		launched[x.ToolID] = true
		if x.Turn == "" {
			continue
		}
		subagentsOf[x.Turn] = append(subagentsOf[x.Turn], x)
	}
	tokens := tokensByTurn(models)
	out := []apitypes.UsageTurn{}
	for _, t := range turns {
		subs := subagentsOf[t.Turn]
		var own []apitypes.UsageOwnCall
		var shares []*float64
		if measured := workOf[t.Seq]; len(measured) > 0 {
			own, shares = workShares(t, rowsOf[t.Seq], measured, subs, launched)
		} else {
			startModel := starts[t.Turn]
			if startModel == "" {
				startModel = t.Model
			}
			shares = turnShares(t, startModel, rowsOf[t.Seq], subs, ranOn)
		}
		listed := make([]apitypes.UsageSubagent, 0, len(subs))
		for i, x := range subs {
			u := apitypes.UsageSubagent{ToolID: x.ToolID, AgentType: x.AgentType, Background: x.Background,
				StartedAt: x.StartedAt, DurationMs: x.DurationMs, Status: x.Status}
			if x.Tokens != nil {
				u.Tokens = *x.Tokens
			}
			if shares[i] != nil {
				u.CostUSD = shares[i]
			}
			listed = append(listed, u)
		}
		u := apitypes.UsageTurn{Seq: t.Seq, Turn: t.Turn, StartedAt: t.StartedAt, EndedAt: t.EndedAt,
			DurationMs: t.DurationMs, Outcome: t.Outcome, ErrorCode: t.ErrorCode, Provider: t.Provider, Model: t.Model,
			Effort: t.Effort, Usage: turnTokens(t, tokens), CostUSD: t.CostUSD,
			Models: modelsOf[t.Seq], Subagents: listed, Own: own}
		if t.ContextTokens != nil {
			u.Context = &apitypes.UsageContext{Tokens: *t.ContextTokens}
			if t.ContextLimit != nil {
				u.Context.Limit = *t.ContextLimit
			}
		}
		if u.Models == nil {
			u.Models = []apitypes.UsageTurnModel{}
		}
		out = append(out, u)
	}
	return out
}

// tokensByTurn adds up each turn's model rows; a turn without one is not in it.
func tokensByTurn(models []metering.TurnModel) map[turnKey]apitypes.TokenUsage {
	out := map[turnKey]apitypes.TokenUsage{}
	for _, m := range models {
		k := turnKey{m.SessionID, m.Seq}
		sum := out[k]
		addTokens(&sum, modelTokens(m))
		out[k] = sum
	}
	return out
}

// turnTokens is per kind the larger of the turn's model rows (byTurn, from tokensByTurn) and its own usage. The rows
// cover subagents, a Claude turn's own usage does not; but they can be incomplete (written one by one after the turn's
// row; a counter the SDK recounted downward yields no growth), so they never lower the figure. A turn has no rows when
// it is the first after a resume when no baseline was known or it did not fit, an interrupted Claude turn with an empty
// modelUsage, an OpenCode turn that names no model, or read before they are written.
//
// Known: after a Claude turn that ended without model usage the next turn's rows span both, so the earlier one's
// main-loop tokens count twice; the ledger cannot tell that turn from the first one after a resume.
func turnTokens(t metering.Turn, byTurn map[turnKey]apitypes.TokenUsage) apitypes.TokenUsage {
	rows := byTurn[turnKey{t.SessionID, t.Seq}]
	return apitypes.TokenUsage{InputTokens: max(rows.InputTokens, t.InputTokens),
		OutputTokens:     max(rows.OutputTokens, t.OutputTokens),
		CacheReadTokens:  max(rows.CacheReadTokens, t.CacheReadTokens),
		CacheWriteTokens: max(rows.CacheWriteTokens, t.CacheWriteTokens)}
}

func modelTokens(m metering.TurnModel) apitypes.TokenUsage {
	return apitypes.TokenUsage{InputTokens: m.InputTokens, OutputTokens: m.OutputTokens,
		CacheReadTokens: m.CacheReadTokens, CacheWriteTokens: m.CacheWriteTokens}
}

func addTokens(sum *apitypes.TokenUsage, u apitypes.TokenUsage) {
	sum.InputTokens += u.InputTokens
	sum.OutputTokens += u.OutputTokens
	sum.CacheReadTokens += u.CacheReadTokens
	sum.CacheWriteTokens += u.CacheWriteTokens
}

// addCost is sum plus c; nil (not reported) adds nothing and stays nil while nothing is reported.
func addCost(sum, c *float64) *float64 {
	if c == nil {
		return sum
	}
	total := *c
	if sum != nil {
		total += *sum
	}
	return &total
}
