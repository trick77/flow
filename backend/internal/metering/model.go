package metering

import "time"

// TurnStart is a turn as it started: the provider, model and effort it runs on, fixed then so a change during the
// turn does not move it.
//
// Table: metering_turn_starts
type TurnStart struct {
	ID        string
	SessionID string
	ProjectID string
	Seq       int64
	Turn      string
	Provider  string
	Model     string
	// Effort is the effort Flow asked for (default: the agent's own), not one the agent may have lowered it to.
	Effort     string
	At         time.Time
	RecordedAt time.Time
}

// Turn is one ended turn of a session: who ran it on what, how long, and what it used.
//
// Table: metering_turns
type Turn struct {
	ID              string
	SessionID       string
	ProjectID       string
	ParentSessionID *string
	// Seq is the turn.ended event's position in the session's log.
	Seq  int64
	Turn string
	// Repos are the session's repositories (owner/name) when the turn ended.
	Repos    []string
	Provider string
	// Model is the model used for this turn, not the session's current one.
	Model string
	// Effort is the turn's effort as it started (TurnStart.Effort).
	Effort           string
	StartedAt        time.Time
	EndedAt          time.Time
	DurationMs       int64
	Outcome          string
	ErrorCode        string
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	// ContextTokens is the context window's fill as the turn ended, nil when the provider reported none.
	ContextTokens *int64
	// ContextLimit is the limit ContextTokens was measured against, nil when the provider reported none.
	ContextLimit *int64
	// CostUSD is the cost as the provider reported it, nil when it reported none.
	CostUSD    *float64
	RecordedAt time.Time
}

// TurnModel is one model's share of a turn, as turn.ended.models lists it: its tokens and, when the provider
// reports one, its cost. The turn's own totals stay in Turn and need not equal the sum of these rows.
//
// Table: metering_turn_models
type TurnModel struct {
	ID              string
	SessionID       string
	ProjectID       string
	ParentSessionID *string
	// Seq is the turn.ended event's position in the session's log.
	Seq      int64
	Turn     string
	Provider string
	// Model is the model as turn.ended.model names models: Claude's model id, OpenCode's <providerID>/<modelID>.
	Model            string
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	// CostUSD is this model's share of the turn's cost as the provider reported it, nil when it reported none.
	CostUSD    *float64
	EndedAt    time.Time
	RecordedAt time.Time
}

// TurnWork is one entry of turn.ended.work: a model call of the main thread, or all calls under one top-level tool
// call on one model added up. It splits a turn's reported cost over time and subagents and may be incomplete; the
// totals stay in Turn and TurnModel.
//
// Table: metering_turn_work
type TurnWork struct {
	ID              string
	SessionID       string
	ProjectID       string
	ParentSessionID *string
	// Seq is the turn.ended event's position in the session's log.
	Seq int64
	// Idx is the entry's place in the event's work, from 0.
	Idx  int64
	Turn string
	// At is when the call's first frame arrived (an added-up entry: its first call's).
	At    time.Time
	Model string
	// ParentTool is the top-level tool call the work ran under, empty for the main thread's own call.
	ParentTool       string
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	// CacheWrite1hTokens is the part of CacheWriteTokens written to the 1-hour cache.
	CacheWrite1hTokens int64
	// UnseenMs above 0 marks a task whose model calls the stream did not carry: how long it ran. Its tokens are 0.
	UnseenMs   int64
	EndedAt    time.Time
	RecordedAt time.Time
}

// OpenWork is one entry of a running turn's turn.work events, for an estimate of what the turn cost so far. The
// session's next turn end deletes it: the turn's own rows replace it.
//
// Table: metering_open_work
type OpenWork struct {
	ID              string
	SessionID       string
	ProjectID       string
	ParentSessionID *string
	// Seq is the turn.work event's position in the session's log.
	Seq int64
	// Idx is the entry's place in the event's work, from 0.
	Idx  int64
	Turn string
	// At is when the call's first frame arrived (an added-up entry: its first call's).
	At    time.Time
	Model string
	// ParentTool is the top-level tool call the work ran under, empty for the main thread's own call.
	ParentTool       string
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	// CacheWrite1hTokens is the part of CacheWriteTokens written to the 1-hour cache.
	CacheWrite1hTokens int64
	RecordedAt         time.Time
}

// StatusChange is one session status transition: FromStatus held from FromAt until At.
//
// Table: metering_status_changes
type StatusChange struct {
	ID         string
	SessionID  string
	ProjectID  string
	Seq        int64
	FromStatus string
	FromAt     *time.Time
	ToStatus   string
	At         time.Time
	RecordedAt time.Time
}

// Wait is a bottleneck: something waited for a resource from StartedAt to EndedAt.
//
// Table: metering_waits
type Wait struct {
	ID         string
	SessionID  *string
	ProjectID  string
	Reason     string
	StartedAt  time.Time
	EndedAt    time.Time
	DurationMs int64
	// Resource is what was waited on: a repo for the check queue, a sandbox, a provider, a credential kind.
	Resource string
	// Position, HolderSessionID and HolderRepo describe a check-queue wait: the place when queued and what held
	// the slot.
	Position        *int64
	HolderSessionID *string
	HolderRepo      string
	// Seq is the event that ended the wait, for waits read from a session's log.
	Seq        *int64
	RecordedAt time.Time
}

// HelperCall is one of the backend's own model calls (titles, branch names, summaries, commit and PR text).
//
// Table: metering_helper_calls
type HelperCall struct {
	ID         string
	Task       string
	SessionID  *string
	ProjectID  string
	Provider   string
	Model      string
	StartedAt  time.Time
	DurationMs int64
	// PromptTokens is llmwire's prompt total (Usage.Input.Total), cache included: reported by the endpoint on the
	// OpenAI shape, the sum of the three input lanes on Messages. Nil = no prompt count reported.
	PromptTokens *int64
	// InputTokens is the prompt's uncached remainder as llmwire derives it. Where the endpoint counts the cache
	// inside its prompt total, it adds up to that total with CacheReadTokens and CacheWriteTokens. With NULL cache
	// lanes it holds the whole reported prompt: every row from before migration 0032, and endpoints that report no
	// breakdown. 0 with a nil PromptTokens is unknown, not free.
	InputTokens  int64
	OutputTokens int64
	// Cache and reasoning lanes: nil = the endpoint did not report the lane.
	CacheReadTokens  *int64
	CacheWriteTokens *int64
	// ReasoningTokens is as the endpoint reports it, normally part of OutputTokens; not clamped.
	ReasoningTokens *int64
	CostUSD         *float64
	// Outcome is ok or error; ErrorClass a code for the error.
	Outcome    string
	ErrorClass string
	RecordedAt time.Time
}

// PermissionRequest is a permission request as asked: the tool and its permission class, never what it would run.
//
// Table: metering_permission_requests
type PermissionRequest struct {
	ID          string
	SessionID   string
	ProjectID   string
	Seq         int64
	RequestID   string
	Tool        string
	Kind        string
	Mode        string
	RequestedAt time.Time
	RecordedAt  time.Time
}

// PermissionDecision is the decision on a permission request, with the request's facts copied in.
//
// Table: metering_permission_decisions
type PermissionDecision struct {
	ID        string
	SessionID string
	ProjectID string
	Seq       int64
	RequestID string
	Tool      string
	Kind      string
	Decision  string
	// RequestedAt and WaitMs are nil when the request was asked before metering saw it.
	RequestedAt *time.Time
	DecidedAt   time.Time
	WaitMs      *int64
	RecordedAt  time.Time
}

// PullRequest is a pull request a session opened, one row per session, repo and number.
//
// Table: metering_pull_requests
type PullRequest struct {
	ID        string
	SessionID string
	ProjectID string
	Repo      string
	Number    int64
	// Action is always opened.
	Action string
	// Seq is the tool.finished event that named it.
	Seq        *int64
	At         time.Time
	RecordedAt time.Time
}

// FileChange is what a turn changed in one repository, as counts.
//
// Table: metering_file_changes
type FileChange struct {
	ID           string
	SessionID    string
	ProjectID    string
	Seq          int64
	Turn         string
	Repo         string
	Files        int64
	LinesAdded   int64
	LinesRemoved int64
	At           time.Time
	RecordedAt   time.Time
}

// SubagentStart is a subagent tool call as it started: the opening row its finished call is matched with.
//
// Table: metering_subagent_starts
type SubagentStart struct {
	ID        string
	SessionID string
	ProjectID string
	Seq       int64
	Turn      string
	ToolID    string
	// AgentType is the type the call asked for, a category (general-purpose, Explore), as the event's agentType
	// says it, cut to 100 bytes here too.
	AgentType string
	// Background is a call that returned at once and whose task runs on: its finish says the launch worked, not how
	// the task ended.
	Background bool
	At         time.Time
	RecordedAt time.Time
}

// Subagent is one finished subagent tool call: its type, how long it ran and how it ended.
//
// Table: metering_subagents
type Subagent struct {
	ID              string
	SessionID       string
	ProjectID       string
	ParentSessionID *string
	// Seq is the tool.finished event's position in the session's log.
	Seq       int64
	Turn      string
	ToolID    string
	AgentType string
	// Background is copied from the start: for a background call DurationMs and Status are the launch's, not the
	// task's.
	Background bool
	StartedAt  time.Time
	EndedAt    time.Time
	DurationMs int64
	// Tokens is the task end's total count; nil when none was reported.
	Tokens *int64
	// Status is the tool's: ok, error, denied or interrupted.
	Status     string
	RecordedAt time.Time
}

// Commits is the commits a turn added to one worktree's branch, as counts.
//
// Table: metering_commits
type Commits struct {
	ID              string
	SessionID       string
	ProjectID       string
	ParentSessionID *string
	Seq             int64
	Turn            string
	Repo            string
	Commits         int64
	// Ahead is the commits on the branch its base ref does not have, when the turn ended.
	Ahead      int64
	At         time.Time
	RecordedAt time.Time
}

// Limit is a subscription limit window's state as the provider reported it, recorded when it changed. The limit is
// the account's: rows of all sessions form one series per Provider and LimitType.
//
// Table: metering_limits
type Limit struct {
	ID        string
	Provider  string
	LimitType string
	// Utilization is the window's use as a fraction (0..1), nil when the provider reported none.
	Utilization *float64
	// ResetsAt is when the window resets, nil when the provider reported none.
	ResetsAt *time.Time
	Status   string
	// SessionID and Seq are the event that carried the report.
	SessionID  *string
	Seq        *int64
	At         time.Time
	RecordedAt time.Time
}

// Counter is one occurrence of a reliability event (Count > 1 only for a batch).
//
// Table: metering_counters
type Counter struct {
	ID      string
	Counter string
	// Class is the error class, the passed-through message's name or the unknown kind: a code, never a sentence.
	Class      string
	SessionID  *string
	ProjectID  string
	Seq        *int64
	At         time.Time
	Count      int64
	RecordedAt time.Time
}
