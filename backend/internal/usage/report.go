package usage

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/chats"
	"github.com/trick77/flow/internal/helper"
	"github.com/trick77/flow/internal/httpapi"
	"github.com/trick77/flow/internal/metering"
	"github.com/trick77/flow/internal/store"
)

// defaultDays is the window a request without days asks for.
const defaultDays = 30

// defaultZone is used when the owner profile names no zone or one this host cannot load.
const defaultZone = "Europe/Zurich"

// Zone reads the time zone the owner profile sets; empty means none.
type Zone interface {
	TimeZone(ctx context.Context) (string, error)
}

// GetUsage implements httpapi.Usage: the window's days are 7, 30 or 90.
func (a *API) GetUsage(w http.ResponseWriter, r *http.Request) {
	days := defaultDays
	q := r.URL.Query()
	if q.Has("days") {
		switch q.Get("days") {
		case "7":
			days = 7
		case "30":
			days = 30
		case "90":
			days = 90
		default:
			httpapi.WriteError(w, apitypes.Invalid("days"))
			return
		}
	}
	out, err := a.Report(r.Context(), days)
	if err != nil {
		httpapi.WriteError(w, err)
		return
	}
	httpapi.WriteJSON(w, http.StatusOK, out)
}

// Report is what all sessions used in the last days calendar days: every row of the window [local midnight days-1
// days ago, local midnight tomorrow) added up.
func (a *API) Report(ctx context.Context, days int) (apitypes.UsageReport, error) {
	var none apitypes.UsageReport
	loc, err := a.location(ctx)
	if err != nil {
		return none, err
	}
	now := time.Now()
	if a.Now != nil {
		now = a.Now()
	}
	today := now.In(loc)
	from := dayStart(today.Year(), today.Month(), today.Day()-(days-1), loc)
	to := dayStart(today.Year(), today.Month(), today.Day()+1, loc)
	fromS, toS := store.Format(from.UTC()), store.Format(to.UTC())
	turns, err := a.Ledger.WindowTurns(ctx, fromS, toS)
	if err != nil {
		return none, err
	}
	models, err := a.Ledger.WindowTurnModels(ctx, fromS, toS)
	if err != nil {
		return none, err
	}
	helpers, err := a.Ledger.WindowHelpers(ctx, fromS, toS)
	if err != nil {
		return none, err
	}
	rows := windowRows(turns, models, helpers)
	// The status changes reach back idleCap: a wait begun before the window has used its cap there (timeOf).
	changes, err := a.Ledger.WindowStatusChanges(ctx, store.Format(from.Add(-idleCap).UTC()), toS)
	if err != nil {
		return none, err
	}
	started, err := a.Ledger.StartedSessions(ctx, fromS, toS)
	if err != nil {
		return none, err
	}
	facts, err := a.Ledger.SessionFacts(ctx, fromS, toS)
	if err != nil {
		return none, err
	}
	names, err := a.Ledger.ProjectNames(ctx, fromS, toS)
	if err != nil {
		return none, err
	}
	// The Flow chat has no project and no project row: its reserved id is the line its usage gets in the report,
	// named here (server-side: the UI holds no string for it).
	names[chats.UsageProject] = chats.UsageName
	titles, err := a.Ledger.ChatTitles(ctx)
	if err != nil {
		return none, err
	}
	return apitypes.UsageReport{
		From:     from,
		To:       to,
		Days:     days,
		TimeZone: loc.String(),
		Totals:   reportTotals(turns, rows),
		Models:   modelList(rows),
		Daily:    daysOf(rows, loc),
		Projects: projectsOf(rows, names),
		Roles:    rolesOf(rows, facts),
		Helpers:  helperTotals(helpers),
		Sessions: sessionsOf(rows, turns, facts, names, titles),
		Time:     timeOf(changes, turns, started, from, to, loc, facts, names, titles),
	}, nil
}

// location is the owner profile's zone, Europe/Zurich when it names none or an unloadable one. A read
// that fails is returned: a broken profile is no reason to report another zone.
func (a *API) location(ctx context.Context) (*time.Location, error) {
	zone := ""
	if a.Zone != nil {
		z, err := a.Zone.TimeZone(ctx)
		if err != nil {
			return nil, err
		}
		zone = z
	}
	if zone == "" {
		zone = defaultZone
	}
	loc, err := time.LoadLocation(zone)
	if err != nil || loc.String() == "Local" {
		loc, err = time.LoadLocation(defaultZone)
		if err != nil {
			return nil, err
		}
	}
	return loc, nil
}

// usageRow is one counted unit: a turn's model row (or the turn itself without rows) or a helper call.
type usageRow struct {
	sessionID string
	projectID string
	provider  string
	model     string
	at        time.Time
	usage     apitypes.TokenUsage
	cost      *float64
	turn      bool
	// parent says the turn's ledger row names a parent, which survives the parent's deletion.
	parent bool
}

// windowRows turns the reads into the one row set every figure is added up from.
func windowRows(turns []WindowTurn, models []metering.TurnModel, helpers []metering.HelperCall) []usageRow {
	byTurn := map[turnKey][]metering.TurnModel{}
	for _, m := range models {
		k := turnKey{m.SessionID, m.Seq}
		byTurn[k] = append(byTurn[k], m)
	}
	rows := []usageRow{}
	for _, t := range turns {
		own := byTurn[turnKey{t.SessionID, t.Seq}]
		if len(own) == 0 {
			rows = append(rows, usageRow{sessionID: t.SessionID, projectID: t.ProjectID, provider: t.Provider,
				model: t.Model, at: t.EndedAt, cost: t.CostUSD, turn: true, parent: t.ParentSessionID != nil,
				usage: apitypes.TokenUsage{InputTokens: t.InputTokens, OutputTokens: t.OutputTokens,
					CacheReadTokens: t.CacheReadTokens, CacheWriteTokens: t.CacheWriteTokens}})
			continue
		}
		first := len(rows)
		var sum apitypes.TokenUsage
		for _, m := range own {
			rows = append(rows, usageRow{sessionID: t.SessionID, projectID: t.ProjectID, provider: m.Provider,
				model: m.Model, at: t.EndedAt, usage: modelTokens(m), cost: m.CostUSD, turn: true,
				parent: t.ParentSessionID != nil})
			addTokens(&sum, modelTokens(m))
		}
		// The rows can be incomplete (turnTokens): what the turn's own figure has beyond them goes to its own model.
		rest := apitypes.TokenUsage{InputTokens: max(0, t.InputTokens-sum.InputTokens),
			OutputTokens:     max(0, t.OutputTokens-sum.OutputTokens),
			CacheReadTokens:  max(0, t.CacheReadTokens-sum.CacheReadTokens),
			CacheWriteTokens: max(0, t.CacheWriteTokens-sum.CacheWriteTokens)}
		if tokenTotal(rest) == 0 {
			continue
		}
		i := slices.IndexFunc(rows[first:], func(r usageRow) bool { return r.provider == t.Provider && r.model == t.Model })
		if i < 0 {
			i = len(rows) - first
			rows = append(rows, usageRow{sessionID: t.SessionID, projectID: t.ProjectID, provider: t.Provider,
				model: t.Model, at: t.EndedAt, turn: true, parent: t.ParentSessionID != nil})
		}
		addTokens(&rows[first+i].usage, rest)
	}
	for _, h := range helpers {
		row := usageRow{projectID: h.ProjectID, provider: h.Provider, model: h.Model, at: h.StartedAt,
			cost: h.CostUSD}
		if h.SessionID != nil {
			row.sessionID = *h.SessionID
		}
		// A reported cache lane means InputTokens is the uncached remainder; without one, InputTokens holds
		// the whole prompt or the prompt's own total does.
		row.usage.InputTokens = h.InputTokens
		if h.CacheReadTokens == nil && h.CacheWriteTokens == nil && h.PromptTokens != nil {
			row.usage.InputTokens = *h.PromptTokens
		}
		row.usage.OutputTokens = h.OutputTokens
		if h.CacheReadTokens != nil {
			row.usage.CacheReadTokens = *h.CacheReadTokens
		}
		if h.CacheWriteTokens != nil {
			row.usage.CacheWriteTokens = *h.CacheWriteTokens
		}
		rows = append(rows, row)
	}
	return rows
}

// reportTotals adds up all rows; turns and sessions count the ended turns.
func reportTotals(turns []WindowTurn, rows []usageRow) apitypes.UsageReportTotals {
	out := apitypes.UsageReportTotals{Turns: len(turns)}
	seen := map[string]bool{}
	for _, t := range turns {
		seen[t.SessionID] = true
	}
	out.Sessions = len(seen)
	for _, row := range rows {
		addTokens(&out.Usage, row.usage)
		out.CostUSD = addCost(out.CostUSD, row.cost)
	}
	return out
}

// modelSum is one model's tokens and cost over a set of rows.
type modelSum struct {
	provider string
	model    string
	turns    int
	usage    apitypes.TokenUsage
	cost     *float64
	// helper says some of the rows are helper calls. Without turns, all are: the name comes from llmwire, the
	// agent catalog lacks the model.
	helper bool
}

// modelSums groups rows by provider and model, highest cost first, absent last, then tokens, model, provider.
func modelSums(rows []usageRow) []modelSum {
	out := []modelSum{}
	for _, row := range rows {
		i := slices.IndexFunc(out, func(m modelSum) bool {
			return m.provider == row.provider && m.model == row.model
		})
		if i < 0 {
			i = len(out)
			out = append(out, modelSum{provider: row.provider, model: row.model})
		}
		if row.turn {
			out[i].turns++
		} else {
			out[i].helper = true
		}
		addTokens(&out[i].usage, row.usage)
		out[i].cost = addCost(out[i].cost, row.cost)
	}
	slices.SortFunc(out, compareModelSums)
	return out
}

func compareModelSums(x, y modelSum) int {
	return cmp.Or(compareUsage(x.cost, x.usage, y.cost, y.usage), cmp.Compare(x.model, y.model),
		cmp.Compare(x.provider, y.provider))
}

// compareUsage orders by cost descending, absent last, then by tokens descending.
func compareUsage(xCost *float64, xUsage apitypes.TokenUsage, yCost *float64, yUsage apitypes.TokenUsage) int {
	return cmp.Or(costDescending(xCost, yCost), cmp.Compare(tokenTotal(yUsage), tokenTotal(xUsage)))
}

// tokenTotal is all four token lanes added up.
func tokenTotal(u apitypes.TokenUsage) int64 {
	return u.InputTokens + u.OutputTokens + u.CacheReadTokens + u.CacheWriteTokens
}

// modelList is the models' share over all rows.
func modelList(rows []usageRow) []apitypes.UsageModel {
	sums := modelSums(rows)
	out := make([]apitypes.UsageModel, 0, len(sums))
	for _, m := range sums {
		u := apitypes.UsageModel{Provider: m.provider, Model: m.model, Turns: m.turns, Usage: m.usage,
			CostUSD: m.cost}
		// Agent models keep the catalog's names: llmwire's ("Claude Opus 5.5") would differ from the composer's.
		if m.helper && m.turns == 0 {
			u.Label = helper.Label(m.model)
		}
		out = append(out, u)
	}
	return out
}

// daysOf groups the rows by local calendar day, ascending.
func daysOf(rows []usageRow, loc *time.Location) []apitypes.UsageDay {
	type day struct {
		rows []usageRow
	}
	byDay := map[string]*day{}
	for _, row := range rows {
		d := row.at.In(loc).Format(time.DateOnly)
		if byDay[d] == nil {
			byDay[d] = &day{}
		}
		byDay[d].rows = append(byDay[d].rows, row)
	}
	out := make([]apitypes.UsageDay, 0, len(byDay))
	for d, x := range byDay {
		sums := modelSums(x.rows)
		models := make([]apitypes.UsageDayModel, 0, len(sums))
		for _, m := range sums {
			models = append(models, apitypes.UsageDayModel{Provider: m.provider, Model: m.model, Usage: m.usage,
				CostUSD: m.cost})
		}
		out = append(out, apitypes.UsageDay{Day: d, Models: models})
	}
	slices.SortFunc(out, func(x, y apitypes.UsageDay) int { return cmp.Compare(x.Day, y.Day) })
	return out
}

// usageSum is a set of rows' tokens and cost.
type usageSum struct {
	usage apitypes.TokenUsage
	cost  *float64
}

// projectSum is one project's share of the rows.
type projectSum struct {
	projectID string
	usageSum
}

// projectsOf groups the rows by project, highest cost first, absent last, then tokens, project id.
func projectsOf(rows []usageRow, names map[string]string) []apitypes.UsageProject {
	sums := []projectSum{}
	for _, row := range rows {
		i := slices.IndexFunc(sums, func(p projectSum) bool { return p.projectID == row.projectID })
		if i < 0 {
			i = len(sums)
			sums = append(sums, projectSum{projectID: row.projectID})
		}
		addTokens(&sums[i].usage, row.usage)
		sums[i].cost = addCost(sums[i].cost, row.cost)
	}
	slices.SortFunc(sums, func(x, y projectSum) int {
		return cmp.Or(compareUsage(x.cost, x.usage, y.cost, y.usage), cmp.Compare(x.projectID, y.projectID))
	})
	out := make([]apitypes.UsageProject, 0, len(sums))
	for _, p := range sums {
		out = append(out, apitypes.UsageProject{ProjectID: p.projectID, Name: names[p.projectID], Usage: p.usage,
			CostUSD: p.cost})
	}
	return out
}

// roleOrder is how the roles are listed.
var roleOrder = []apitypes.UsageRoleKind{
	apitypes.UsageRoleKindStandard, apitypes.UsageRoleKindOrchestrator, apitypes.UsageRoleKindImplementer,
	apitypes.UsageRoleKindPlanReviewer, apitypes.UsageRoleKindReviewer, apitypes.UsageRoleKindStarted,
	apitypes.UsageRoleKindDeleted,
}

// rolesOf groups the turn rows by the role of their session; helper rows are not a role.
func rolesOf(rows []usageRow, facts map[string]SessionFact) []apitypes.UsageRole {
	sums := map[apitypes.UsageRoleKind]*usageSum{}
	for _, row := range rows {
		if !row.turn {
			continue
		}
		fact, ok := facts[row.sessionID]
		role := roleOf(fact, ok, row.parent)
		if sums[role] == nil {
			sums[role] = &usageSum{}
		}
		addTokens(&sums[role].usage, row.usage)
		sums[role].cost = addCost(sums[role].cost, row.cost)
	}
	out := []apitypes.UsageRole{}
	for _, role := range roleOrder {
		if s, ok := sums[role]; ok {
			out = append(out, apitypes.UsageRole{Role: role, Usage: s.usage, CostUSD: s.cost})
		}
	}
	return out
}

// roleOf is a session's role, in the order the ledger tells them apart; no live row is deleted. The
// ledger's parent keeps a started session started after its parent's deletion nulled the live column.
func roleOf(f SessionFact, ok, ledgerParent bool) apitypes.UsageRoleKind {
	switch {
	case !ok:
		return apitypes.UsageRoleKindDeleted
	case f.Role == "orchestrator":
		return apitypes.UsageRoleKindOrchestrator
	case f.ReviewRole == "plan-reviewer":
		return apitypes.UsageRoleKindPlanReviewer
	case f.ReviewRole == "reviewer":
		return apitypes.UsageRoleKindReviewer
	case f.WorksIn != nil && f.ParentID != nil:
		// A build forked from its spec session works in that one's worktrees too, started by the owner: standard.
		return apitypes.UsageRoleKindImplementer
	case f.ParentID != nil || ledgerParent:
		return apitypes.UsageRoleKindStarted
	}
	return apitypes.UsageRoleKindStandard
}

// helperTotals adds the helper calls up: calls, their prompt and output tokens and known costs.
func helperTotals(helpers []metering.HelperCall) apitypes.UsageHelpers {
	out := apitypes.UsageHelpers{Calls: len(helpers)}
	for _, h := range helpers {
		in := h.InputTokens
		if h.PromptTokens != nil {
			in = *h.PromptTokens
		} else {
			// Without a prompt total the row's prompt side is the uncached input plus the cache lanes.
			if h.CacheReadTokens != nil {
				in += *h.CacheReadTokens
			}
			if h.CacheWriteTokens != nil {
				in += *h.CacheWriteTokens
			}
		}
		out.InputTokens += in
		out.OutputTokens += h.OutputTokens
		out.CostUSD = addCost(out.CostUSD, h.CostUSD)
	}
	return out
}

// sessionsOf groups the turn rows by session: its turns, tokens, cost and busiest model, highest cost first,
// absent last, then tokens, session id; the first eight. A chat's rows carry its title (titles, from the chats
// table) and stay unlinked (deleted): they name no session.
func sessionsOf(rows []usageRow, turns []WindowTurn, facts map[string]SessionFact,
	names map[string]string, titles map[string]string) []apitypes.UsageSessionRow {
	turnsOf := map[string]int{}
	for _, t := range turns {
		turnsOf[t.SessionID]++
	}
	rowsOf := map[string][]usageRow{}
	for _, row := range rows {
		if row.turn {
			rowsOf[row.sessionID] = append(rowsOf[row.sessionID], row)
		}
	}
	out := make([]apitypes.UsageSessionRow, 0, len(rowsOf))
	for id, own := range rowsOf {
		u := apitypes.UsageSessionRow{SessionID: id, ProjectID: own[0].projectID, Turns: turnsOf[id]}
		for _, row := range own {
			addTokens(&u.Usage, row.usage)
			u.CostUSD = addCost(u.CostUSD, row.cost)
		}
		if sums := modelSums(own); len(sums) > 0 {
			u.Model, u.Provider = sums[0].model, sums[0].provider
		}
		if fact, ok := facts[id]; ok {
			u.Title, u.Archived = fact.Title, fact.ArchivedAt != nil
		} else {
			// No session row: a deleted session, or a chat's (its row is in the chats table alone). The chat's own
			// title goes out; one whose row is gone keeps its line's name.
			u.Deleted = true
			switch {
			case titles[id] != "":
				u.Title = titles[id]
			case u.ProjectID == chats.UsageProject:
				u.Title = chats.UsageName
			}
		}
		u.ProjectName = names[u.ProjectID]
		out = append(out, u)
	}
	slices.SortFunc(out, func(x, y apitypes.UsageSessionRow) int {
		return cmp.Or(compareUsage(x.CostUSD, x.Usage, y.CostUSD, y.Usage), cmp.Compare(x.SessionID, y.SessionID))
	})
	return out[:min(len(out), 8)]
}
