package metering

import "context"

// Store keeps the ledger. Every Record method inserts one row (RecordTurnWork and RecordOpenWork several) and never
// updates one: a row whose id, or whose session and seq, is already there is left as it is, so recording twice is
// recording once. Two exceptions: SetSubagentTokens fills in a subagent row's tokens once, because its task end and its
// tool finish can arrive in either order, and RecordTurnWork deletes the session's open work. Lookups by seq take only rows before it, so a re-follow reads what the first pass read.
type Store interface {
	RecordTurnStart(ctx context.Context, s TurnStart) error
	// TurnStart is the start of the session's turn before seq; ok is false when metering never saw it.
	TurnStart(ctx context.Context, sessionID, turn string, beforeSeq int64) (s TurnStart, ok bool, err error)
	// LastTurnStart is the session's latest turn start before seq.
	LastTurnStart(ctx context.Context, sessionID string, beforeSeq int64) (s TurnStart, ok bool, err error)
	RecordTurn(ctx context.Context, t Turn) error
	RecordTurnModel(ctx context.Context, m TurnModel) error
	// RecordTurnWork inserts an ended turn's rows, possibly none, and deletes the session's open work, all or nothing.
	RecordTurnWork(ctx context.Context, sessionID string, rows ...TurnWork) error
	// RecordOpenWork inserts a running turn's rows, all or none; rows of an id that is no session (the Flow chat, a
	// deleted session) are left out without error.
	RecordOpenWork(ctx context.Context, rows ...OpenWork) error
	// TurnEnded reports whether the ledger holds the session's turn as ended.
	TurnEnded(ctx context.Context, sessionID, turn string) (bool, error)
	// SessionRepos are the session's repositories, owner/name, in worktree order.
	SessionRepos(ctx context.Context, sessionID string) ([]string, error)
	RecordStatusChange(ctx context.Context, c StatusChange) error
	// LastStatusChange is the session's latest transition before seq; ok is false when there is none.
	LastStatusChange(ctx context.Context, sessionID string, beforeSeq int64) (c StatusChange, ok bool, err error)
	RecordWait(ctx context.Context, w Wait) error
	RecordHelperCall(ctx context.Context, c HelperCall) error
	RecordPermissionRequest(ctx context.Context, r PermissionRequest) error
	// PermissionRequest is the session's latest request with requestID before seq (the id is the provider's and
	// can come again); ok is false when metering never saw it.
	PermissionRequest(ctx context.Context, sessionID, requestID string, beforeSeq int64) (r PermissionRequest, ok bool, err error)
	RecordPermissionDecision(ctx context.Context, d PermissionDecision) error
	RecordPullRequest(ctx context.Context, p PullRequest) error
	RecordFileChange(ctx context.Context, c FileChange) error
	RecordSubagentStart(ctx context.Context, s SubagentStart) error
	// SubagentStart is the session's latest start of toolID in turn before seq that no finish already closed (the id
	// is the provider's and can come again); ok is false when metering never saw the call start, or saw it closed.
	SubagentStart(ctx context.Context, sessionID, toolID, turn string, beforeSeq int64) (s SubagentStart, ok bool, err error)
	RecordSubagent(ctx context.Context, s Subagent) error
	// SetSubagentTokens sets the tokens of the newest recorded row of toolID in the session when it has none; ok
	// is false when there is no such row or it already has tokens.
	SetSubagentTokens(ctx context.Context, sessionID, toolID string, tokens int64) (ok bool, err error)
	RecordCommits(ctx context.Context, c Commits) error
	RecordCounter(ctx context.Context, c Counter) error
	// RecordLimit inserts the row unless the series (provider, limit_type) already holds a row at or after l.At, or
	// its latest row before l.At has the same utilization, resets_at and status: a change, not every report.
	RecordLimit(ctx context.Context, l Limit) error
}
