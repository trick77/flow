package chattools

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/trick77/ship/kit/logging"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/archivesearch"
	"github.com/trick77/flow/internal/chats"
	"github.com/trick77/flow/internal/control"
	"github.com/trick77/flow/internal/flowdproto"
	"github.com/trick77/flow/internal/layout"
	"github.com/trick77/flow/internal/projects"
	"github.com/trick77/flow/internal/redact"
)

const (
	// callTimeout bounds one tool's reads: flowd holds the chat.tool caller 30 s and answers within that hold, so
	// the reply must come before it runs out, with the way there and back on top.
	callTimeout = 15 * time.Second
	// harnessTimeout bounds the harness list alone in flow_status: the upstream check behind it can be slow, and a
	// slow one leaves the rest of the answer time to come.
	harnessTimeout = 5 * time.Second
	// maxText is the longest answer text. Claude Code stored a 54.6 KB answer in a file instead of showing it to the
	// model, so the cap stays under that. The lines the reply rides allow far more (the control reply body flowd
	// accepts, event.MaxLine, is the narrowest at 1 MiB), the JSON string escaping included.
	maxText = 40 << 10
	// fitShifts is how often the fit loop halves the caps; past it every cap has long reached zero.
	fitShifts = 16
)

// The answer lists' caps, halved by the fit loop while an answer is too long.
const (
	sessionCap     = 50
	scheduleCap    = 50
	runCap         = 20
	runsPerSch     = 5
	testCap        = 50
	recentCap      = 50
	askCap         = 50
	harnessCap     = 8
	logDefaultLine = 50
	logMaxLine     = 200
	// limitHistoryCap is the most utilization points of one limit: the ledger keeps every change the providers
	// reported with no minimum gap, a busy week runs to hundreds of KB; 100 points still draw the week.
	limitHistoryCap = 100
	// dayCap is the most days of the usage report's daily rows: its longest window, so only the byte budget sheds.
	dayCap = 30
	// historyCap is the most hits of search_history, historyRecapMax the bytes of each one's recap.
	historyCap      = 8
	historyRecapMax = 300
)

// What search_history says in place of hits.
const (
	historyGrep    = "grep each project's .history/INDEX.md instead."
	historyOff     = "The search is off or unreachable: " + historyGrep
	historyNoQuery = "Needs a `query`: what the sessions looked for were about. Without one, " + historyGrep
	historyNone    = "No archived session found, or none searchable yet: " + historyGrep
)

// Chats finds the calling chat (chats.SQL); a removed or unknown chat is chats.ErrNotFound.
type Chats interface {
	Get(ctx context.Context, id string) (chats.Chat, error)
}

// System is the system area's reads (*system.API).
type System interface {
	Status(ctx context.Context) apitypes.SystemStatus
	History(ctx context.Context, rng string) (apitypes.SystemHistory, error)
	Operations(ctx context.Context, rng string) (apitypes.SystemOperations, error)
}

// Sandbox is the sandbox manager's reads (*sandboxes.Manager).
type Sandbox interface {
	Describe(ctx context.Context) apitypes.Sandbox
	SetupLogTail(ctx context.Context, tail int) (apitypes.SetupLog, error)
}

// Journal reads the sandbox's journal (*sandboxes.API).
type Journal interface {
	Journal(ctx context.Context, unit string, lines int, since time.Time) (apitypes.Journal, error)
}

// Harnesses is the harness list (*harnesses.API).
type Harnesses interface {
	List(ctx context.Context) ([]apitypes.Harness, error)
}

// Usage is the usage area's reads (*usage.API).
type Usage interface {
	Report(ctx context.Context, days int) (apitypes.UsageReport, error)
	Limits(ctx context.Context) (apitypes.UsageLimits, error)
}

// Sessions is the session list (*sessions.API).
type Sessions interface {
	List(ctx context.Context, projectID string, archived bool) (apitypes.SessionList, error)
}

// Schedules is the schedules area's reads (*schedules.API).
type Schedules interface {
	List(ctx context.Context) (apitypes.ScheduleList, error)
	Runs(ctx context.Context, scheduleID string, limit int) (apitypes.ScheduleRunList, error)
}

// Checks reads the flaky tests (*checks.Service).
type Checks interface {
	Flaky(ctx context.Context, projectID string) ([]apitypes.FlakyTest, error)
}

// Egress is the egress area's reads (*egress.API).
type Egress interface {
	Overview(ctx context.Context) (apitypes.EgressOverview, error)
	Rules(ctx context.Context) ([]apitypes.EgressRule, error)
	Recent(ctx context.Context) ([]apitypes.EgressLogEntry, error)
	Asks(ctx context.Context) []apitypes.EgressAsk
}

// Projects lists the projects for the project argument and the per-project grouping, and one project's repositories
// for a proposed session (projects.SQL).
type Projects interface {
	List(ctx context.Context) ([]projects.Project, error)
	Repos(ctx context.Context, projectID string) ([]projects.Repo, error)
}

// Archive finds archived sessions by meaning (*archivesearch.Service); projectID "" is every project.
type Archive interface {
	Search(ctx context.Context, query, projectID string, limit int) (archivesearch.Result, error)
}

// Service decides the chat's tool calls on the areas' reads; every field names the area that answers one kind of
// question. It only reads, but for propose_action's one write: a proposal stored for the owner to apply
// (chats.Service.Apply), never the action itself, a session's start included.
type Service struct {
	// Proposals keeps propose_action's proposals; Ideas resolves its idea ids, Projects a proposed session's
	// repositories.
	Proposals Proposals
	Ideas     Ideas
	// Now is the clock of idleDays and settledDays, time.Now by default.
	Now       func() time.Time
	Chats     Chats
	System    System
	Sandbox   Sandbox
	Journal   Journal
	Harnesses Harnesses
	Usage     Usage
	Sessions  Sessions
	Schedules Schedules
	Checks    Checks
	Egress    Egress
	Projects  Projects
	// Archive is search_history's search; nil: off, the answer says where to grep instead.
	Archive Archive
	// Log takes a search that failed, which the answer only calls unreachable; slog.Default by default.
	Log *slog.Logger
}

// ControlHandlers is the control request this area decides, for the control loop (internal/control). A chat's id names
// no session row, so Decide checks the caller itself.
func (s *Service) ControlHandlers() map[flowdproto.ControlKind]control.Handler {
	return map[flowdproto.ControlKind]control.Handler{
		flowdproto.ControlChatTool: func(ctx context.Context, r flowdproto.ControlRequest) (any, func(bool), error) {
			out, err := s.Decide(ctx, r)
			return out, nil, err
		},
	}
}

// Decide answers one chat.tool request with flowdproto.ChatToolReply{Text}, the tool's answer as compact JSON, or the
// error the control reply reports. Only a chat with an answer being produced may call: flowd identifies the caller
// from its session's MCP token and nothing binds the call further, which is right for tools that only read the
// owner's own data or propose what only the owner applies.
func (s *Service) Decide(ctx context.Context, r flowdproto.ControlRequest) (any, error) {
	c, err := s.Chats.Get(ctx, r.Session)
	if errors.Is(err, chats.ErrNotFound) {
		return nil, apitypes.Fail(apitypes.ErrorCodeForbidden, "only a live Flow chat may call this tool")
	}
	if err != nil {
		return nil, err
	}
	if !c.Running {
		return nil, apitypes.Fail(apitypes.ErrorCodeForbidden,
			"the chat has no answer under way: its tools work only while one is being produced")
	}
	var in flowdproto.ChatTool
	if err := json.Unmarshal(r.Data, &in); err != nil {
		return nil, apitypes.Invalid("data")
	}
	args := in.Args
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage("{}")
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(args, &m); err != nil {
		return nil, apitypes.Invalid("args")
	}
	tctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	text, err := s.text(tctx, c.ID, in.Tool, m)
	if err != nil {
		return nil, err
	}
	return flowdproto.ChatToolReply{Text: text}, nil
}

// text is one tool's answer as compact JSON; chatID is the calling chat's.
func (s *Service) text(ctx context.Context, chatID, tool string, args map[string]json.RawMessage) (string, error) {
	switch tool {
	case "propose_action":
		return s.proposeAction(ctx, chatID, args)
	case "flow_status":
		return s.flowStatus(ctx, args)
	case "system_load":
		return s.systemLoad(ctx, args)
	case "usage_costs":
		return s.usageCosts(ctx, args)
	case "list_activity":
		return s.listActivity(ctx, args)
	case "search_history":
		return s.searchHistory(ctx, args)
	case "sandbox_log":
		return s.sandboxLog(ctx, args)
	case "schedules":
		return s.scheduleList(ctx, args)
	case "flaky_tests":
		return s.flakyTests(ctx, args)
	case "egress":
		return s.egressRead(ctx, args)
	}
	return "", apitypes.Invalid("tool")
}

// flowStatus is the server's and the sandbox's state now, with the harness versions against the newest upstream.
func (s *Service) flowStatus(ctx context.Context, args map[string]json.RawMessage) (string, error) {
	if err := decodeArgs(args, nil, &struct{}{}); err != nil {
		return "", err
	}
	status, sandbox := s.System.Status(ctx), s.Sandbox.Describe(ctx)
	hctx, cancel := context.WithTimeout(ctx, harnessTimeout)
	harnesses, herr := s.Harnesses.List(hctx)
	cancel()
	return fit(func(shift int) any {
		out := map[string]any{"system": status, "sandbox": sandbox}
		if herr != nil {
			out["harnessesError"] = "the harness versions could not be read"
			return out
		}
		kept, omitted := cut(harnesses, harnessCap, shift, false)
		out["harnesses"] = kept
		if omitted > 0 {
			out["harnessesOmitted"] = omitted
		}
		return out
	})
}

// systemLoad is the live load, or the window's history (1h) with its operations (24h, 7d).
func (s *Service) systemLoad(ctx context.Context, args map[string]json.RawMessage) (string, error) {
	var in struct {
		Range string `json:"range"`
	}
	if err := decodeArgs(args, []string{"range"}, &in); err != nil {
		return "", err
	}
	if in.Range == "" {
		status := s.System.Status(ctx)
		return fit(func(int) any { return map[string]any{"system": status} })
	}
	if in.Range != "1h" && in.Range != "24h" && in.Range != "7d" {
		return "", apitypes.Invalid("range")
	}
	history, err := s.System.History(ctx, in.Range)
	if err != nil {
		return "", err
	}
	var ops *apitypes.SystemOperations
	if in.Range != "1h" {
		o, err := s.System.Operations(ctx, in.Range)
		if err != nil {
			return "", err
		}
		ops = &o
	}
	return fit(func(shift int) any {
		// The points are one continuous window: too long, it gets coarser, its stepSeconds telling how coarse. Cut
		// like a list, it would answer for its newest part only.
		out := map[string]any{"history": coarser(history, shift)}
		if ops != nil {
			out["operations"] = *ops
		}
		return out
	})
}

// coarser is h with its bucket length doubled shift times, the same window drawn with fewer points. The buckets are
// counted from the window's start, so the first one never begins before it.
func coarser(h apitypes.SystemHistory, shift int) apitypes.SystemHistory {
	if shift == 0 || len(h.Points) == 0 {
		return h
	}
	step := max(h.StepSeconds, 1) << shift
	from := h.From.Unix()
	bucket := func(p apitypes.SystemPoint) int64 { return (p.At.Unix() - from) / int64(step) }
	points := []apitypes.SystemPoint{}
	for i := 0; i < len(h.Points); {
		b, j := bucket(h.Points[i]), i+1
		for j < len(h.Points) && bucket(h.Points[j]) == b {
			j++
		}
		p := mergePoints(h.Points[i:j])
		p.At = time.Unix(from+b*int64(step), 0).UTC()
		points = append(points, p)
		i = j
	}
	h.StepSeconds, h.Points = step, points
	return h
}

// mergePoints is the buckets ps, oldest first and at least one, as one: the mean of their means (a point does not
// tell how many samples it holds), their highest maxima, the last one's limits. A process count of 0 is unknown and
// stays out of the mean.
func mergePoints(ps []apitypes.SystemPoint) apitypes.SystemPoint {
	out := ps[len(ps)-1]
	var cpu, mem, procs float64
	known := 0
	for _, p := range ps {
		cpu += p.CPUAvg
		mem += float64(p.MemAvg)
		if p.ProcessesAvg > 0 {
			procs += float64(p.ProcessesAvg)
			known++
		}
		out.CPUMax = max(out.CPUMax, p.CPUMax)
		out.MemMax = max(out.MemMax, p.MemMax)
		out.ProcessesMax = max(out.ProcessesMax, p.ProcessesMax)
	}
	n := float64(len(ps))
	out.CPUAvg, out.MemAvg = cpu/n, int64(math.Round(mem/n))
	if known > 0 {
		out.ProcessesAvg = int(math.Round(procs / float64(known)))
	}
	return out
}

// usageCosts is the usage report of the window with the providers' subscription limits.
func (s *Service) usageCosts(ctx context.Context, args map[string]json.RawMessage) (string, error) {
	var in struct {
		Range string `json:"range"`
	}
	if err := decodeArgs(args, []string{"range"}, &in); err != nil {
		return "", err
	}
	var days int
	switch in.Range {
	case "24h":
		days = 1
	case "", "7d":
		days = 7
	case "30d":
		days = 30
	default:
		return "", apitypes.Invalid("range")
	}
	report, err := s.Usage.Report(ctx, days)
	if err != nil {
		return "", err
	}
	limits, err := s.Usage.Limits(ctx)
	if err != nil {
		return "", err
	}
	return fit(func(shift int) any {
		view := limits
		// The utilization history runs oldest first: the newest are the ones to keep. Its points are reports of
		// several limits, not buckets of one window: nothing to merge.
		view.History, _ = cut(limits.History, limitHistoryCap, shift, true)
		// The days run oldest first too and go whole, so a day kept has all its models. One halving behind the
		// history: the costs are what was asked for.
		costs := report
		costs.Daily, _ = cut(report.Daily, dayCap, max(0, shift-1), true)
		out := map[string]any{"report": costs, "limits": view}
		if omitted := len(limits.History) - len(view.History); omitted > 0 {
			out["historyOmitted"] = omitted
		}
		if omitted := len(report.Daily) - len(costs.Daily); omitted > 0 {
			out["daysOmitted"] = omitted
		}
		return out
	})
}

// listActivity is the sessions not archived, grouped per project, busiest first.
func (s *Service) listActivity(ctx context.Context, args map[string]json.RawMessage) (string, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := decodeArgs(args, []string{"project"}, &in); err != nil {
		return "", err
	}
	list, err := s.projectsOf(ctx, in.Project)
	if err != nil {
		return "", err
	}
	id := ""
	names := map[string]string{}
	for _, p := range list {
		names[p.ID] = p.Name
	}
	if in.Project != "" {
		id = list[0].ID
	}
	sessions, err := s.Sessions.List(ctx, id, false)
	if err != nil {
		return "", err
	}
	items := slices.Clone(sessions.Items)
	// Ended ones last: they must not push a live session past the cap.
	ended := func(se apitypes.SessionSummary) int {
		if se.EndedAt != nil {
			return 1
		}
		return 0
	}
	slices.SortFunc(items, func(x, y apitypes.SessionSummary) int {
		return cmp.Or(ended(x)-ended(y), y.LastActivityAt.Compare(x.LastActivityAt), cmp.Compare(x.ID, y.ID))
	})
	type group struct {
		Project  map[string]string         `json:"project"`
		Sessions []apitypes.SessionSummary `json:"sessions"`
	}
	return fit(func(shift int) any {
		kept, omitted := cut(items, sessionCap, shift, false)
		groups := []group{}
		at := map[string]int{}
		for _, se := range kept {
			i, ok := at[se.ProjectID]
			if !ok {
				i = len(groups)
				at[se.ProjectID] = i
				groups = append(groups, group{Project: map[string]string{"id": se.ProjectID,
					"name": names[se.ProjectID]}, Sessions: []apitypes.SessionSummary{}})
			}
			groups[i].Sessions = append(groups[i].Sessions, se)
		}
		out := map[string]any{"projects": groups}
		if omitted > 0 {
			out["sessionsOmitted"] = omitted
		}
		return out
	})
}

// historyHit is a hit of search_history.
type historyHit struct {
	Project    string    `json:"project"`
	Session    string    `json:"session"`
	Title      string    `json:"title"`
	Branch     string    `json:"branch,omitempty"`
	ArchivedAt time.Time `json:"archivedAt"`
	Recap      string    `json:"recap,omitempty"`
	// Thread is the pattern its thread file matches, if one was kept (archivesearch.Hit.InHistory); empty while the
	// thread is not in .history yet.
	Thread string `json:"thread,omitempty"`
}

// searchHistory is the archived sessions closest in meaning to the query, best first, of every project or the one
// named. No query, a search that is off and one that fails are notes saying where to grep instead, never an error.
func (s *Service) searchHistory(ctx context.Context, args map[string]json.RawMessage) (string, error) {
	var in struct {
		Query   string `json:"query"`
		Project string `json:"project"`
	}
	if err := decodeArgs(args, []string{"query", "project"}, &in); err != nil {
		return "", err
	}
	list, err := s.projectsOf(ctx, in.Project)
	if err != nil {
		return "", err
	}
	id := ""
	if in.Project != "" {
		id = list[0].ID
	}
	dirs := map[string]string{}
	for _, p := range list {
		dirs[p.ID] = p.Dir
	}
	var res archivesearch.Result
	note := ""
	switch {
	case strings.TrimSpace(in.Query) == "":
		note = historyNoQuery
	case s.Archive == nil:
		note = historyOff
	default:
		res, err = s.Archive.Search(ctx, in.Query, id, historyCap)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		switch {
		case err != nil:
			if !errors.Is(err, archivesearch.ErrOff) {
				cmp.Or(s.Log, slog.Default()).Warn("searching archived sessions for a chat", logging.Err(err))
			}
			note = historyOff
		case len(res.Hits) == 0:
			note = historyNone
		}
	}
	hits := make([]historyHit, 0, len(res.Hits))
	for _, h := range res.Hits {
		hit := historyHit{Project: h.Project, Session: h.SessionID, Title: h.Title, Branch: h.Branch,
			ArchivedAt: h.ArchivedAt, Recap: apitypes.CutBytes(h.Recap, historyRecapMax)}
		if h.InHistory {
			hit.Thread = "*-" + h.SessionID + ".md"
			if dir := dirs[h.ProjectID]; dir != "" {
				hit.Thread = layout.HistoryDir(dir) + "/" + hit.Thread
			}
		}
		hits = append(hits, hit)
	}
	return fit(func(shift int) any {
		kept, omitted := cut(hits, historyCap, shift, false)
		out := map[string]any{"sessions": kept}
		if omitted > 0 {
			out["sessionsOmitted"] = omitted
		}
		if res.Pending > 0 {
			out["pending"] = res.Pending
		}
		if note != "" {
			out["note"] = note
		}
		return out
	})
}

// sandboxLog is the tail of the sandbox's setup log or of flowd's own journal.
func (s *Service) sandboxLog(ctx context.Context, args map[string]json.RawMessage) (string, error) {
	var in struct {
		Source string `json:"source"`
		Lines  int    `json:"lines"`
	}
	if err := decodeArgs(args, []string{"source", "lines"}, &in); err != nil {
		return "", err
	}
	lines := logDefaultLine
	if _, ok := args["lines"]; ok {
		if in.Lines < 1 || in.Lines > logMaxLine {
			return "", apitypes.Invalid("lines")
		}
		lines = in.Lines
	}
	// Every line is redacted here whatever its source redacted already: the setup log is redacted only for a token
	// reader, and this answer goes to an agent.
	switch in.Source {
	case "setup":
		log, err := s.Sandbox.SetupLogTail(ctx, lines)
		if err != nil {
			return "", err
		}
		for i := range log.Lines {
			log.Lines[i].Text = redact.String(log.Lines[i].Text)
		}
		return fit(func(shift int) any {
			view := log
			view.Lines, _ = cut(log.Lines, lines, shift, true)
			omitted := len(log.Lines) - len(view.Lines)
			out := map[string]any{"setupLog": view}
			if omitted > 0 {
				out["omitted"] = omitted
			}
			return out
		})
	case "journal":
		j, err := s.Journal.Journal(ctx, "flowd", lines, time.Time{})
		if err != nil {
			return "", err
		}
		text := make([]string, len(j.Lines))
		for i, l := range j.Lines {
			text[i] = redact.String(l)
		}
		return fit(func(shift int) any {
			kept, _ := cut(text, lines, shift, true)
			out := map[string]any{"journal": apitypes.Journal{Lines: kept}}
			if omitted := len(text) - len(kept); omitted > 0 {
				out["omitted"] = omitted
			}
			return out
		})
	}
	return "", apitypes.Invalid("source")
}

// scheduleList is every schedule with its last runs.
func (s *Service) scheduleList(ctx context.Context, args map[string]json.RawMessage) (string, error) {
	if err := decodeArgs(args, nil, &struct{}{}); err != nil {
		return "", err
	}
	list, err := s.Schedules.List(ctx)
	if err != nil {
		return "", err
	}
	type entry struct {
		Schedule apitypes.Schedule      `json:"schedule"`
		Runs     []apitypes.ScheduleRun `json:"runs"`
	}
	entries := make([]entry, 0, len(list.Items))
	for _, v := range list.Items {
		runs, err := s.Schedules.Runs(ctx, v.ID, runsPerSch)
		if err != nil {
			return "", err
		}
		entries = append(entries, entry{Schedule: v, Runs: runs.Items})
	}
	all := []apitypes.ScheduleRun{}
	for _, e := range entries {
		all = append(all, e.Runs...)
	}
	// The runs of every schedule together decide by age which stay: the newest first.
	slices.SortFunc(all, func(x, y apitypes.ScheduleRun) int {
		return cmp.Or(y.StartedAt.Compare(x.StartedAt), cmp.Compare(x.ID, y.ID))
	})
	return fit(func(shift int) any {
		keptRuns, _ := cut(all, runCap, shift, false)
		stay := map[string]bool{}
		for _, r := range keptRuns {
			stay[r.ID] = true
		}
		// The schedules run oldest first; the newest are the ones to keep.
		kept, schedulesOmitted := cut(entries, scheduleCap, shift, true)
		shown := []entry{}
		shownRuns := 0
		for _, e := range kept {
			runs := []apitypes.ScheduleRun{}
			for _, r := range e.Runs {
				if stay[r.ID] {
					runs = append(runs, r)
				}
			}
			shown = append(shown, entry{Schedule: e.Schedule, Runs: runs})
			shownRuns += len(runs)
		}
		out := map[string]any{"schedules": shown}
		if schedulesOmitted > 0 {
			out["schedulesOmitted"] = schedulesOmitted
		}
		if omitted := len(all) - shownRuns; omitted > 0 {
			out["runsOmitted"] = omitted
		}
		return out
	})
}

// flakyTests is the flaky tests per project; a project without any is left out.
func (s *Service) flakyTests(ctx context.Context, args map[string]json.RawMessage) (string, error) {
	var in struct {
		Project string `json:"project"`
	}
	if err := decodeArgs(args, []string{"project"}, &in); err != nil {
		return "", err
	}
	list, err := s.projectsOf(ctx, in.Project)
	if err != nil {
		return "", err
	}
	type row struct {
		project map[string]string
		test    apitypes.FlakyTest
	}
	rows := []row{}
	for _, p := range list {
		tests, err := s.Checks.Flaky(ctx, p.ID)
		if err != nil {
			return "", err
		}
		for _, t := range tests {
			rows = append(rows, row{project: map[string]string{"id": p.ID, "name": p.Name}, test: t})
		}
	}
	type group struct {
		Project map[string]string    `json:"project"`
		Tests   []apitypes.FlakyTest `json:"tests"`
	}
	return fit(func(shift int) any {
		// The tests are ordered by how flaky they are: the first are the ones to keep.
		kept, omitted := cut(rows, testCap, shift, false)
		groups := []group{}
		at := map[string]int{}
		for _, r := range kept {
			i, ok := at[r.project["id"]]
			if !ok {
				i = len(groups)
				at[r.project["id"]] = i
				groups = append(groups, group{Project: r.project, Tests: []apitypes.FlakyTest{}})
			}
			groups[i].Tests = append(groups[i].Tests, r.test)
		}
		out := map[string]any{"projects": groups}
		if omitted > 0 {
			out["testsOmitted"] = omitted
		}
		return out
	})
}

// egressRead is the egress state: the overview, the recent log, the open questions and how many rules there are.
func (s *Service) egressRead(ctx context.Context, args map[string]json.RawMessage) (string, error) {
	if err := decodeArgs(args, nil, &struct{}{}); err != nil {
		return "", err
	}
	o, err := s.Egress.Overview(ctx)
	if err != nil {
		return "", err
	}
	rules, err := s.Egress.Rules(ctx)
	if err != nil {
		return "", err
	}
	recent, err := s.Egress.Recent(ctx)
	if err != nil {
		return "", err
	}
	asks := s.Egress.Asks(ctx)
	// What a sandbox asked for can quote a token in a URL, a host or a helper model's sentence about it: masked
	// before any reader sees it.
	safeRecent := make([]apitypes.EgressLogEntry, len(recent))
	for i, e := range recent {
		e.Host, e.Description = redact.String(e.Host), redact.String(e.Description)
		safeRecent[i] = e
	}
	safeAsks := make([]apitypes.EgressAsk, len(asks))
	for i, q := range asks {
		q.Host, q.ProjectName, q.SessionTitle = redact.String(q.Host), redact.String(q.ProjectName),
			redact.String(q.SessionTitle)
		q.Pattern, q.Description = redact.String(q.Pattern), redact.String(q.Description)
		safeAsks[i] = q
	}
	// The tool promises the hosts it blocked recently and a week's log is mostly hosts that were let through: the
	// refused and the open questions come first before the cap takes its entries (stable, so each group keeps the
	// log's own order).
	flagged, rest := []apitypes.EgressLogEntry{}, []apitypes.EgressLogEntry{}
	for _, e := range safeRecent {
		if e.Result == apitypes.EgressResultBlocked || e.Result == apitypes.EgressResultRefused ||
			e.Result == apitypes.EgressResultWaiting {
			flagged = append(flagged, e)
		} else {
			rest = append(rest, e)
		}
	}
	ordered := append(flagged, rest...)
	return fit(func(shift int) any {
		// The log's head is what the tool promises, then by last seen. The questions are the oldest first: the
		// newest are the ones to keep.
		keptRecent, recentOmitted := cut(ordered, recentCap, shift, false)
		keptAsks, _ := cut(safeAsks, askCap, shift, true)
		out := map[string]any{"overview": o, "recent": keptRecent, "asks": keptAsks, "rules": len(rules)}
		if recentOmitted > 0 {
			out["recentOmitted"] = recentOmitted
		}
		if omitted := len(safeAsks) - len(keptAsks); omitted > 0 {
			out["asksOmitted"] = omitted
		}
		return out
	})
}

// projectsOf resolves the project argument (a project's id or name, exact) to the projects it names: that one, or
// all of them. An argument no project has is not found.
func (s *Service) projectsOf(ctx context.Context, ask string) ([]projects.Project, error) {
	all, err := s.Projects.List(ctx)
	if err != nil {
		return nil, err
	}
	if ask == "" {
		return all, nil
	}
	for _, p := range all {
		if p.ID == ask || p.Name == ask {
			return []projects.Project{p}, nil
		}
	}
	return nil, apitypes.Fail(apitypes.ErrorCodeNotFound, "no project "+ask)
}

// decodeArgs fills dst with the tool's arguments and refuses anything else: a field the tool has no use for is
// invalid_request naming it, and so is a value of the wrong shape where the shape is named.
func decodeArgs(args map[string]json.RawMessage, names []string, dst any) error {
	for k := range args {
		if !slices.Contains(names, k) {
			return apitypes.Invalid(k)
		}
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return apitypes.Invalid("args")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		var shape *json.UnmarshalTypeError
		if errors.As(err, &shape) && shape.Field != "" {
			return apitypes.Invalid(shape.Field)
		}
		return apitypes.Invalid("args")
	}
	return nil
}

// cut caps a list at the entries that stay, with how many it left out: the first of a list ranked by importance, the
// newest (the last ones) of a list that runs oldest first. shift halves the cap, one fit retry at a time.
func cut[T any](list []T, keep, shift int, newest bool) ([]T, int) {
	if len(list) == 0 {
		return make([]T, 0), 0
	}
	n := min(keep>>shift, len(list))
	if newest {
		return list[len(list)-n:], len(list) - n
	}
	return list[:n], len(list) - n
}

// fit is build's answer as compact JSON under maxText: at every retry the caps shift halves, so a long answer sheds
// entries and its omitted counters say how many went. A list shorter than half its cap sheds nothing at the first
// halvings, so the loop runs until the text fits or every cap has reached zero (shift past fitShifts). A continuous
// window halves its resolution instead (coarser). Nothing is ever cut mid-value: an answer that sheds every entry and
// still does not fit goes out whole.
func fit(build func(shift int) any) (string, error) {
	for shift := 0; ; shift++ {
		raw, err := json.Marshal(build(shift))
		if err != nil {
			return "", err
		}
		if len(raw) <= maxText || shift >= fitShifts {
			return string(raw), nil
		}
	}
}
