// Package metering is Flow's usage ledger (owner: metering area, docs/ownership.md): append-only rows in Flow's
// database, collected from the first real session so usage can be charted later without the sandbox logs, which
// can be deleted. The usage area reads them for one session (internal/usage).
//
// Two ways in. Recorder.Observe takes every event the session follower reads and writes turn starts and turns,
// status transitions, owner waits, permission requests and decisions, file-change counts, subagent calls, the
// commits a turn added, the pull requests a tool's result names, the subscription limit windows a Claude
// rate_limit_event or rate-limit notice reports (when they changed) and the counters below.
// The Record* methods take what the stream does not carry (helper-model calls, pull requests,
// rate-limit and other waits, restart and renewal counters); their owners call them. The package imports no area:
// every area can call it (sessions does, for its follower).
//
// Rules every row follows: inserted once, never updated; a stable id; UTC times, stream rows timed by the event's
// ts, never the clock; names, codes, counts and times only, never prompt, message, command, path or code content.
// Rows from the stream are unique by session and seq, so the follower handing an event on again after a Flow
// restart (it resumes from the last seq it recorded, and hands on before recording) adds nothing. A closing row
// reads its opening row from the ledger, bounded by its own seq; memory only carries a settings change to the
// next turn start and a task end's tokens to its subagent call's tool finish. The exception is a running turn's open
// work (metering_open_work): the session's next turn end deletes it, and so does the session's deletion.
//
// Turn counters from turn.ended: turn_error for every outcome error, class = errorCode ("unknown" when absent);
// provider_error for the provider-side ones among them, i.e. all classes except the limits the owner set
// (max_turns, budget, max_budget_usd, max_structured_output_retries) and the host's own (adapter, adapter_exited);
// turn_lost for outcome lost (the agent process died mid-turn), no class.
package metering

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/trick77/flow/internal/apitypes"
	"github.com/trick77/flow/internal/event"
	"github.com/trick77/flow/internal/store"
)

// Wait reasons.
const (
	WaitCheckQueue      = "check_queue"
	WaitOwnerApproval   = "owner_approval"
	WaitOwnerQuestion   = "owner_question"
	WaitOwnerPlan       = "owner_plan"
	WaitStartedSessions = "started_sessions"
)

// Helper-call outcomes.
const (
	HelperOK    = "ok"
	HelperError = "error"
)

// PullRequestOpened is the one pull-request action, a row the first time per session, repo and number.
const PullRequestOpened = "opened"

// Reliability counters (classes: see the package doc).
const (
	CounterTurnError     = "turn_error"
	CounterTurnLost      = "turn_lost"
	CounterProviderError = "provider_error"
	CounterPassthrough   = "passthrough"
	CounterUnknownKind   = "unknown_kind"
	CounterFlowRestart   = "flow_restart"
	// CounterRenewalFailure counts failed credential renewals.
	CounterRenewalFailure = "credential_renewal_failure"
)

var (
	waitReasons    = []string{WaitCheckQueue, WaitOwnerApproval, WaitOwnerQuestion, WaitOwnerPlan, WaitStartedSessions}
	helperOutcomes = []string{HelperOK, HelperError}
	counters       = []string{CounterTurnError, CounterTurnLost, CounterProviderError, CounterPassthrough,
		CounterUnknownKind, CounterFlowRestart, CounterRenewalFailure}
	// ownerWaits are the statuses in which a session waits for its owner.
	ownerWaits = map[string]string{string(event.SessionStatusApproval): WaitOwnerApproval,
		string(event.SessionStatusQuestion): WaitOwnerQuestion, string(event.SessionStatusPlan): WaitOwnerPlan}
	// notProvider are the error classes of a turn that are not the provider's: limits the owner set, the host's.
	notProvider = []string{"max_turns", "budget", "max_budget_usd", "max_structured_output_retries", "adapter",
		"adapter_exited"}
)

// ErrInvalid is a row the ledger refuses: an unknown enum value, a missing id or time.
var ErrInvalid = errors.New("metering: invalid row")

func invalid(what string) error { return fmt.Errorf("%w: %s", ErrInvalid, what) }

// Session is what the recorder needs of a followed session, as the sessions area's row has it.
type Session struct {
	ID        string
	ProjectID string
	ParentID  *string
	Provider  string
	// Model is the session's model as the follower read it: the last fallback for a turn's.
	Model string
	// Effort likewise ("" reads as default).
	Effort string
}

// Recorder writes the ledger. Create it with its Store.
type Recorder struct {
	Store Store
	// Now is the clock for rows recorded without a time; time.Now by default.
	Now func() time.Time

	mu sync.Mutex
	// live holds a session's provider, model and effort from session.started or session.settings until the next
	// turn starts with them: an entry lives between a settings change and a turn start, or until Forget.
	live map[string]modelRef
	// pending holds a subagent task end's tokens by session and tool id until its tool.finished writes the call's
	// row: the two can arrive in either order. A Flow restart in between loses it (the row keeps NULL tokens); the
	// turn's end drops what is left.
	pending map[string]map[string]int64
}

type modelRef struct{ provider, model, effort string }

func (r *Recorder) now() time.Time {
	if r.Now != nil {
		return r.Now().UTC()
	}
	return time.Now().UTC()
}

// Forget drops what the recorder remembers of a session; the follower calls it when it stops following one.
func (r *Recorder) Forget(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.live, sessionID)
	delete(r.pending, sessionID)
}

func (r *Recorder) rememberTokens(sessionID, toolID string, tokens int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending == nil {
		r.pending = map[string]map[string]int64{}
	}
	m := r.pending[sessionID]
	if m == nil {
		m = map[string]int64{}
		r.pending[sessionID] = m
	}
	m[toolID] = tokens
}

func (r *Recorder) peekTokens(sessionID, toolID string) *int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	tokens, ok := r.pending[sessionID][toolID]
	if !ok {
		return nil
	}
	return &tokens
}

func (r *Recorder) takeTokens(sessionID, toolID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	m := r.pending[sessionID]
	delete(m, toolID)
	if len(m) == 0 {
		delete(r.pending, sessionID)
	}
}

func (r *Recorder) dropTokens(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.pending, sessionID)
}

// Observe records what one event of a session's log adds to the ledger. It fails only when the ledger cannot be
// written; an event it cannot read is skipped, so one bad line never holds the follower up.
func (r *Recorder) Observe(ctx context.Context, se Session, e event.Event) error {
	if e.Seq <= 0 {
		return nil // ephemeral: not in the log, no position to be idempotent on
	}
	p, err := e.Payload()
	if errors.Is(err, event.ErrUnknownKind) {
		return r.counter(ctx, se, e, CounterUnknownKind, string(e.Kind))
	}
	if err != nil {
		return nil //nolint:nilerr // a newer major or a broken payload: skipped, see above
	}
	switch p := p.(type) {
	case *event.SessionStarted:
		r.setModel(se.ID, string(p.Provider), p.Model, string(p.Effort))
	case *event.SessionSettings:
		r.setModel(se.ID, "", p.Model, string(p.Effort))
	case *event.TurnStarted:
		return r.turnStart(ctx, se, e, p)
	case *event.SessionStatusChanged:
		return r.status(ctx, se, e, string(p.Status))
	case *event.PermissionRequested:
		return r.Store.RecordPermissionRequest(ctx, PermissionRequest{ID: store.NewID(), SessionID: se.ID,
			ProjectID: se.ProjectID, Seq: e.Seq, RequestID: p.RequestID, Tool: p.Tool, Kind: string(p.Kind),
			Mode: string(p.Mode), RequestedAt: e.TS})
	case *event.PermissionResolved:
		return r.decision(ctx, se, e, p)
	case *event.TurnWorkAdded:
		return r.openWork(ctx, se, e, p)
	case *event.TurnEnded:
		return r.turn(ctx, se, e, p)
	case *event.ToolStarted:
		if p.Kind != event.ToolKindSubagent {
			return nil
		}
		return r.Store.RecordSubagentStart(ctx, SubagentStart{ID: store.NewID(), SessionID: se.ID,
			ProjectID: se.ProjectID, Seq: e.Seq, Turn: e.Turn, ToolID: p.ToolID,
			AgentType: apitypes.CutBytes(p.AgentType, maxAgentType), Background: p.Background, At: e.TS})
	case *event.ToolFinished:
		return r.toolFinished(ctx, se, e, p)
	case *event.TaskEnded:
		return r.taskEnded(ctx, se, e, p)
	case *event.CommitsAdded:
		return r.Store.RecordCommits(ctx, Commits{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID,
			ParentSessionID: se.ParentID, Seq: e.Seq, Turn: e.Turn, Repo: p.Repo, Commits: int64(p.Count),
			Ahead: int64(p.Ahead), At: e.TS})
	case *event.FilesChanged:
		c := FileChange{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID, Seq: e.Seq, Turn: e.Turn,
			Repo: p.Repo, Files: int64(len(p.Files)), At: e.TS}
		if p.TotalFiles > 0 || p.Added > 0 || p.Removed > 0 {
			// The list is cut short when a turn changed very many files: the totals then also say what it does not.
			c.Files, c.LinesAdded, c.LinesRemoved = int64(p.TotalFiles), p.Added, p.Removed
			if c.Files == 0 {
				c.Files = int64(len(p.Files))
			}
		} else {
			for _, f := range p.Files {
				c.LinesAdded += int64(f.Added)
				c.LinesRemoved += int64(f.Removed)
			}
		}
		return r.Store.RecordFileChange(ctx, c)
	case *event.ProviderPassthrough:
		if err := r.counter(ctx, se, e, CounterPassthrough, p.Name); err != nil {
			return err
		}
		return r.limits(ctx, se, e, p)
	case *event.Notice:
		return r.limitNotice(ctx, se, e, p)
	case *event.GateStarted:
		// A shell call flowd's load admission held: the wait ends with its start. One that waited for its turn to land
		// is no check held for load.
		if p.WaitedMs <= 0 || p.Landing {
			return nil
		}
		seq := e.Seq
		return r.Store.RecordWait(ctx, Wait{ID: store.NewID(), SessionID: &se.ID, ProjectID: se.ProjectID,
			Reason: WaitCheckQueue, StartedAt: e.TS.Add(-time.Duration(p.WaitedMs) * time.Millisecond), EndedAt: e.TS,
			DurationMs: p.WaitedMs, Seq: &seq})
	}
	return nil
}

func (r *Recorder) setModel(id, provider, model, effort string) {
	if model == "" && effort == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.live == nil {
		r.live = map[string]modelRef{}
	}
	l := r.live[id]
	if model != "" {
		l.model = model
	}
	if effort != "" {
		l.effort = effort
	}
	if provider != "" {
		l.provider = provider
	}
	r.live[id] = l
}

// turnStart fixes the turn's provider, model and effort: the event's (the host stamps them, the effort default
// included), else a change since the last turn, else the last turn's, else the session row's, else default.
func (r *Recorder) turnStart(ctx context.Context, se Session, e event.Event, p *event.TurnStarted) error {
	r.mu.Lock()
	l := r.live[se.ID]
	r.mu.Unlock()
	prev, _, err := r.Store.LastTurnStart(ctx, se.ID, e.Seq)
	if err != nil {
		return err
	}
	s := TurnStart{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID, Seq: e.Seq, Turn: e.Turn,
		Provider: firstOf(string(p.Provider), l.provider, prev.Provider, se.Provider),
		Model:    firstOf(p.Model, l.model, prev.Model, se.Model),
		Effort:   firstOf(string(p.Effort), l.effort, prev.Effort, se.Effort, string(event.EffortDefault)), At: e.TS}
	if err := r.Store.RecordTurnStart(ctx, s); err != nil {
		return err
	}
	r.Forget(se.ID) // carried into the ledger: the next turn reads it there
	return nil
}

// maxClass bounds a counter's class: a provider's message name is short, and one that is not is cut.
const maxClass = 64

// class is s cut to maxClass bytes.
func class(s string) string { return apitypes.CutBytes(s, maxClass) }

// maxAgentType bounds a subagent's type: a name the agent uses, not a description. The event already carries it
// apart from the (possibly cut) input; the cut here is a second guard, the column's bound.
const maxAgentType = 100

// toolFinished closes a subagent call whose start the ledger holds in the same turn and is still open, and records a
// pull request the call's result names. The two are independent: a subagent call can open one, and so can any other
// tool.
func (r *Recorder) toolFinished(ctx context.Context, se Session, e event.Event, p *event.ToolFinished) error {
	start, ok, err := r.Store.SubagentStart(ctx, se.ID, p.ToolID, e.Turn, e.Seq)
	if err != nil {
		return err
	}
	if ok {
		dur := p.DurationMs
		if dur == 0 {
			// A durationMs of 0 (or absent) is the difference of the two event times. Those are the host's write
			// times, not the call's edges, so the fallback is approximate.
			dur = e.TS.Sub(start.At).Milliseconds()
		}
		if err := r.Store.RecordSubagent(ctx, Subagent{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID,
			ParentSessionID: se.ParentID, Seq: e.Seq, Turn: e.Turn, ToolID: p.ToolID, AgentType: start.AgentType,
			Background: start.Background, StartedAt: start.At, EndedAt: e.TS, DurationMs: dur,
			Tokens: r.peekTokens(se.ID, p.ToolID), Status: string(p.Status)}); err != nil {
			return err
		}
	}
	r.takeTokens(se.ID, p.ToolID)
	pr := p.Result
	if pr == nil || pr.PullRequest == nil || pr.PullRequest.Repo == "" || pr.PullRequest.Number <= 0 {
		return nil
	}
	seq := e.Seq
	return r.RecordPullRequest(ctx, PullRequest{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID,
		Repo: pr.PullRequest.Repo, Number: int64(pr.PullRequest.Number), Action: PullRequestOpened, Seq: &seq,
		At: e.TS})
}

// taskEnded gives a task end's tokens to the subagent call its parentTool names. When the call's finish is already
// in the ledger the row is updated in place; else the count waits for its tool.finished in memory.
func (r *Recorder) taskEnded(ctx context.Context, se Session, e event.Event, p *event.TaskEnded) error {
	if e.ParentTool == "" || p.Usage == nil || p.Usage.Tokens <= 0 {
		return nil
	}
	updated, err := r.Store.SetSubagentTokens(ctx, se.ID, e.ParentTool, p.Usage.Tokens)
	if err != nil {
		return err
	}
	if !updated {
		r.rememberTokens(se.ID, e.ParentTool, p.Usage.Tokens)
	}
	return nil
}

func (r *Recorder) counter(ctx context.Context, se Session, e event.Event, counter, cls string) error {
	seq := e.Seq
	return r.Store.RecordCounter(ctx, Counter{ID: store.NewID(), Counter: counter, Class: class(cls), SessionID: &se.ID,
		ProjectID: se.ProjectID, Seq: &seq, At: e.TS, Count: 1})
}

// limits records the subscription limit windows a Claude rate_limit_event reports. The ledger keeps a row only
// when a window changed (RecordLimit).
func (r *Recorder) limits(ctx context.Context, se Session, e event.Event, p *event.ProviderPassthrough) error {
	if p.Provider != event.ProviderClaude || p.Name != "rate_limit_event" || p.RawTruncated {
		return nil
	}
	for _, w := range claudeLimits(p.Raw) {
		if err := r.recordLimit(ctx, se, e, w); err != nil {
			return err
		}
	}
	return nil
}

// limitNotice records the limit window a Claude rate-limit notice reports: the adapter turns a check that warns or
// refuses into a notice, with the check passed through beside it when it carries other windows too. rate_limited without a rateLimitType is an assistant message that
// failed on a rate limit, no window. Params it cannot read are left out, never an error.
func (r *Recorder) limitNotice(ctx context.Context, se Session, e event.Event, p *event.Notice) error {
	if se.Provider != string(event.ProviderClaude) {
		return nil
	}
	status, ok := noticeStatus[p.Code]
	if !ok || p.Params["rateLimitType"] == "" {
		return nil
	}
	num := func(k string) *float64 {
		f, err := strconv.ParseFloat(p.Params[k], 64)
		if err != nil {
			return nil
		}
		return &f
	}
	util := num("utilization")
	if !usableUtilization(util) {
		util = nil
	}
	if util == nil && status == "allowed_warning" {
		// The warning names the threshold it passed when it carries no utilization (as the timeline reads it).
		if t := num("surpassedThreshold"); usableUtilization(t) {
			util = t
		}
	}
	return r.recordLimit(ctx, se, e, newLimit(p.Params["rateLimitType"], status, util, num("resetsAt")))
}

// noticeStatus is the check's status behind each rate-limit notice code.
var noticeStatus = map[string]string{"rate_limit_warning": "allowed_warning", "rate_limited": "rejected"}

func (r *Recorder) recordLimit(ctx context.Context, se Session, e event.Event, w limitWindow) error {
	seq := e.Seq
	return r.Store.RecordLimit(ctx, Limit{ID: store.NewID(), Provider: string(event.ProviderClaude),
		LimitType: w.limitType, Utilization: w.utilization, ResetsAt: w.resetsAt, Status: w.status,
		SessionID: &se.ID, Seq: &seq, At: e.TS})
}

// limitWindow is one limit window's state as a provider reported it.
type limitWindow struct {
	limitType   string
	utilization *float64
	resetsAt    *time.Time
	status      string
}

// maxUtilization bounds a believable utilization: a window can run past its limit, not by orders of magnitude.
const maxUtilization = 10

// maxEpoch is the first second of year 10000: a later reset time would not store as a sortable time.
const maxEpoch = 253402300800

// usableUtilization reports whether u is there and believable.
func usableUtilization(u *float64) bool {
	return u != nil && !math.IsNaN(*u) && *u >= 0 && *u <= maxUtilization
}

// newLimit is a window with its type and status cut to a class and a reset time (epoch seconds) kept only when it
// is a believable one; utilization is taken as given.
func newLimit(limitType, status string, utilization, resetsAt *float64) limitWindow {
	l := limitWindow{limitType: class(limitType), utilization: utilization, status: class(status)}
	if s := resetsAt; s != nil && *s > 0 && *s < maxEpoch {
		at := time.Unix(int64(*s), 0).UTC()
		l.resetsAt = &at
	}
	return l
}

// claudeLimits reads the limit windows out of a Claude SDK rate_limit_event, in limit type order. A check that warns
// or refuses arrives as a notice too, which records the window it names (limitNotice): that one is left out here, or
// two readings of it would take turns in the series. unifiedWindows is not in the SDK's types and may be absent: then
// the top-level window, when it names one and says something. Anything unreadable yields nothing.
func claudeLimits(raw json.RawMessage) []limitWindow {
	type window struct {
		Status      string   `json:"status"`
		ResetsAt    *float64 `json:"resetsAt"`
		Utilization *float64 `json:"utilization"`
	}
	var msg struct {
		Info *struct {
			window
			RateLimitType  string            `json:"rateLimitType"`
			UnifiedWindows map[string]window `json:"unifiedWindows"`
		} `json:"rate_limit_info"`
	}
	if err := json.Unmarshal(raw, &msg); err != nil || msg.Info == nil {
		return nil
	}
	read := func(limitType string, w window) (limitWindow, bool) {
		if limitType == "" || (w.Utilization != nil && !usableUtilization(w.Utilization)) {
			return limitWindow{}, false
		}
		return newLimit(limitType, w.Status, w.Utilization, w.ResetsAt), true
	}
	info := msg.Info
	if len(info.UnifiedWindows) == 0 {
		if info.Utilization == nil && info.Status == "allowed" {
			return nil
		}
		if l, ok := read(info.RateLimitType, info.window); ok {
			return []limitWindow{l}
		}
		return nil
	}
	noticed := info.Status == "allowed_warning" || info.Status == "rejected"
	var out []limitWindow
	for _, k := range slices.Sorted(maps.Keys(info.UnifiedWindows)) {
		if noticed && k == info.RateLimitType {
			continue
		}
		if l, ok := read(k, info.UnifiedWindows[k]); ok {
			out = append(out, l)
		}
	}
	return out
}

// status records a transition, and the owner wait it ends. The previous status comes from the ledger, not from
// memory, so a transition after a restart still knows what it ended.
func (r *Recorder) status(ctx context.Context, se Session, e event.Event, to string) error {
	prev, ok, err := r.Store.LastStatusChange(ctx, se.ID, e.Seq)
	if err != nil {
		return err
	}
	c := StatusChange{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID, Seq: e.Seq, ToStatus: to, At: e.TS}
	if ok {
		at := prev.At
		c.FromStatus, c.FromAt = prev.ToStatus, &at
	}
	if err := r.Store.RecordStatusChange(ctx, c); err != nil {
		return err
	}
	reason := ownerWaits[c.FromStatus]
	if !ok || reason == "" || c.FromStatus == to {
		return nil
	}
	seq := e.Seq
	return r.Store.RecordWait(ctx, Wait{ID: store.NewID(), SessionID: &se.ID, ProjectID: se.ProjectID, Reason: reason,
		StartedAt: prev.At, EndedAt: e.TS, DurationMs: e.TS.Sub(prev.At).Milliseconds(), Seq: &seq})
}

func (r *Recorder) decision(ctx context.Context, se Session, e event.Event, p *event.PermissionResolved) error {
	d := PermissionDecision{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID, Seq: e.Seq,
		RequestID: p.RequestID, Decision: string(p.Decision), DecidedAt: e.TS}
	req, ok, err := r.Store.PermissionRequest(ctx, se.ID, p.RequestID, e.Seq)
	if err != nil {
		return err
	}
	if ok {
		at, wait := req.RequestedAt, e.TS.Sub(req.RequestedAt).Milliseconds()
		d.Tool, d.Kind, d.RequestedAt, d.WaitMs = req.Tool, req.Kind, &at, &wait
	}
	return r.Store.RecordPermissionDecision(ctx, d)
}

func (r *Recorder) turn(ctx context.Context, se Session, e event.Event, p *event.TurnEnded) error {
	defer r.dropTokens(se.ID)
	start, started, err := r.Store.TurnStart(ctx, se.ID, e.Turn, e.Seq)
	if err != nil {
		return err
	}
	ended := e.TS
	if started && p.Outcome == event.TurnOutcomeLost {
		// Logged by the next host, maybe days later: the turn ended with its last event, which its duration reaches to.
		ended = start.At.Add(time.Duration(p.DurationMs) * time.Millisecond)
	}
	repos, err := r.Store.SessionRepos(ctx, se.ID)
	if err != nil {
		return err
	}
	t := Turn{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID, ParentSessionID: se.ParentID, Seq: e.Seq,
		Turn: e.Turn, Repos: repos, Provider: firstOf(string(p.Provider), start.Provider, se.Provider),
		Model:     firstOf(p.Model, start.Model, se.Model),
		Effort:    firstOf(start.Effort, se.Effort, string(event.EffortDefault)),
		StartedAt: ended.Add(-time.Duration(p.DurationMs) * time.Millisecond), EndedAt: ended, DurationMs: p.DurationMs,
		Outcome: string(p.Outcome), ErrorCode: p.ErrorCode, CostUSD: p.CostUSD}
	if p.Usage != nil {
		t.InputTokens, t.OutputTokens = p.Usage.InputTokens, p.Usage.OutputTokens
		t.CacheReadTokens, t.CacheWriteTokens = p.Usage.CacheReadTokens, p.Usage.CacheWriteTokens
	}
	if p.Context != nil {
		tokens := p.Context.Tokens
		t.ContextTokens = &tokens
		if limit := p.Context.Limit; limit > 0 {
			t.ContextLimit = &limit
		}
	}
	// The turn's row last: a reader that sees the turn without all its work and models would split its cost wrongly.
	if err := r.turnWork(ctx, se, e, p); err != nil {
		return err
	}
	if err := r.turnModels(ctx, se, e, t, p); err != nil {
		return err
	}
	if err := r.Store.RecordTurn(ctx, t); err != nil {
		return err
	}
	switch p.Outcome {
	case event.TurnOutcomeError:
		cls := firstOf(p.ErrorCode, "unknown")
		if err := r.counter(ctx, se, e, CounterTurnError, cls); err != nil {
			return err
		}
		if !slices.Contains(notProvider, cls) {
			return r.counter(ctx, se, e, CounterProviderError, cls)
		}
	case event.TurnOutcomeLost:
		if err := r.lostStatus(ctx, se, e, ended); err != nil {
			return err
		}
		return r.counter(ctx, se, e, CounterTurnLost, "")
	}
	return nil
}

// lostStatus ends the status a lost turn held where the turn ended: the host logs failed only at its restart, and the
// downtime between is neither work nor a wait for an approval. An open plan or question outlives the turn.
func (r *Recorder) lostStatus(ctx context.Context, se Session, e event.Event, ended time.Time) error {
	prev, ok, err := r.Store.LastStatusChange(ctx, se.ID, e.Seq)
	if err != nil || !ok || prev.ToStatus == string(event.SessionStatusPlan) ||
		prev.ToStatus == string(event.SessionStatusQuestion) {
		return err
	}
	if e.TS = ended; ended.Before(prev.At) { // the duration is cut to the millisecond
		e.TS = prev.At
	}
	return r.status(ctx, se, e, string(event.SessionStatusFailed))
}

// turnModels records one row per model that worked in the turn. Entries of the same model are summed into one row,
// never dropped: the rows are unique per model, so the insert would silence a second entry without a trace. No row
// when the event carries no breakdown: the ledger does not invent one from the turn's totals, which would bake a
// guess into an insert-only table, and metering_turns already holds them. A failing insert is returned like any
// other: the turn row is not there yet, and a re-read adds the model rows still missing, then the turn's.
func (r *Recorder) turnModels(ctx context.Context, se Session, e event.Event, t Turn, p *event.TurnEnded) error {
	rows := make([]TurnModel, 0, len(p.Models))
	at := map[string]int{}
	for _, m := range p.Models {
		if m.Model == "" {
			continue
		}
		i, ok := at[m.Model]
		if !ok {
			i = len(rows)
			at[m.Model] = i
			rows = append(rows, TurnModel{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID,
				ParentSessionID: se.ParentID, Seq: e.Seq, Turn: e.Turn, Provider: t.Provider, Model: m.Model,
				EndedAt: e.TS})
		}
		row := &rows[i]
		row.InputTokens += m.InputTokens
		row.OutputTokens += m.OutputTokens
		row.CacheReadTokens += m.CacheReadTokens
		row.CacheWriteTokens += m.CacheWriteTokens
		if m.CostUSD != nil {
			if row.CostUSD == nil {
				row.CostUSD = new(float64)
			}
			*row.CostUSD += *m.CostUSD
		}
	}
	for i := range rows {
		if err := r.Store.RecordTurnModel(ctx, rows[i]); err != nil {
			return err
		}
	}
	return nil
}

// openWork records what a running turn's turn.work adds, keyed as turnWork's rows are. One outside a turn, or of a
// turn already ended (a late report), is dropped: no turn end would replace it.
func (r *Recorder) openWork(ctx context.Context, se Session, e event.Event, p *event.TurnWorkAdded) error {
	if e.Turn == "" {
		return nil
	}
	ended, err := r.Store.TurnEnded(ctx, se.ID, e.Turn)
	if err != nil || ended {
		return err
	}
	rows := make([]OpenWork, 0, len(p.Work))
	for i, w := range p.Work {
		if w.Model == "" {
			continue
		}
		rows = append(rows, OpenWork{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID,
			ParentSessionID: se.ParentID, Seq: e.Seq, Idx: int64(i), Turn: e.Turn, At: w.At, Model: w.Model,
			ParentTool: w.ParentTool, InputTokens: w.InputTokens, OutputTokens: w.OutputTokens,
			CacheReadTokens: w.CacheReadTokens, CacheWriteTokens: w.CacheWriteTokens,
			CacheWrite1hTokens: w.CacheWrite1hTokens})
	}
	return r.Store.RecordOpenWork(ctx, rows...)
}

// turnWork records one row per entry of the turn's work, keyed by its place there: a skipped entry (no model) leaves
// a gap, so a re-read gives every other entry the same key. A failing write leaves none of them. It runs for a turn
// without work too: the same write drops the session's open work.
func (r *Recorder) turnWork(ctx context.Context, se Session, e event.Event, p *event.TurnEnded) error {
	rows := make([]TurnWork, 0, len(p.Work))
	for i, w := range p.Work {
		if w.Model == "" {
			continue
		}
		rows = append(rows, TurnWork{ID: store.NewID(), SessionID: se.ID, ProjectID: se.ProjectID,
			ParentSessionID: se.ParentID, Seq: e.Seq, Idx: int64(i), Turn: e.Turn, At: w.At, Model: w.Model,
			ParentTool: w.ParentTool, InputTokens: w.InputTokens, OutputTokens: w.OutputTokens,
			CacheReadTokens: w.CacheReadTokens, CacheWriteTokens: w.CacheWriteTokens,
			CacheWrite1hTokens: w.CacheWrite1hTokens, UnseenMs: w.UnseenMs, EndedAt: e.TS})
	}
	return r.Store.RecordTurnWork(ctx, se.ID, rows...)
}

func firstOf(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func (r *Recorder) id(id string) string {
	if id == "" {
		return store.NewID()
	}
	return id
}

// RecordWait records a wait that does not show in a session's log (owner: whoever holds the resource: the gate
// queue, sandboxes, the provider adapters, credentials). DurationMs defaults to EndedAt - StartedAt. Give ID a
// stable value to make a repeat a no-op.
func (r *Recorder) RecordWait(ctx context.Context, w Wait) error {
	if !slices.Contains(waitReasons, w.Reason) {
		return invalid("wait reason " + w.Reason)
	}
	if w.StartedAt.IsZero() || w.EndedAt.Before(w.StartedAt) {
		return invalid("wait times")
	}
	if w.DurationMs == 0 {
		w.DurationMs = w.EndedAt.Sub(w.StartedAt).Milliseconds()
	}
	w.ID = r.id(w.ID)
	return r.Store.RecordWait(ctx, w)
}

// RecordHelperCall records one helper-model call (owner: helper).
func (r *Recorder) RecordHelperCall(ctx context.Context, c HelperCall) error {
	if !slices.Contains(helperOutcomes, c.Outcome) {
		return invalid("helper outcome " + c.Outcome)
	}
	if c.Task == "" || c.Provider == "" || c.Model == "" || c.StartedAt.IsZero() {
		return invalid("helper task, provider, model or start")
	}
	c.ID = r.id(c.ID)
	return r.Store.RecordHelperCall(ctx, c)
}

// RecordPullRequest records a pull request a session opened, from the tool result that names it. It counts once per
// session, repo and number: a second one is dropped without error, so the count does not grow with every mention. At
// defaults to now.
func (r *Recorder) RecordPullRequest(ctx context.Context, p PullRequest) error {
	if p.Action != PullRequestOpened {
		return invalid("pull request action " + p.Action)
	}
	if p.SessionID == "" || p.Repo == "" || p.Number <= 0 {
		return invalid("pull request session, repo or number")
	}
	if p.At.IsZero() {
		p.At = r.now()
	}
	p.ID = r.id(p.ID)
	return r.Store.RecordPullRequest(ctx, p)
}

// RecordCounter records an occurrence of a reliability event outside a session's log (Flow restarts, credential
// renewal failures). Count defaults to 1, At to now.
func (r *Recorder) RecordCounter(ctx context.Context, c Counter) error {
	if !slices.Contains(counters, c.Counter) {
		return invalid("counter " + c.Counter)
	}
	c.Class = class(c.Class)
	if c.Count == 0 {
		c.Count = 1
	}
	if c.At.IsZero() {
		c.At = r.now()
	}
	c.ID = r.id(c.ID)
	return r.Store.RecordCounter(ctx, c)
}
