package sessions

import "time"

// Session is what Flow keeps of a session: the sidebar's fields and how far Flow has followed its log.
//
// Table: sessions
type Session struct {
	ID        string
	ProjectID string
	ParentID  *string
	Name      string
	Title     string
	// TitleSource is who wrote Title: owner (typed at creation, or a rename), helper (the helper model), derived
	// (the first message's line) or parent (given by what started the session: the session that did, or the
	// schedule, whose name the title of its sessions then follows).
	TitleSource       string
	TitlePending      bool // the helper model is asked for the title, no answer yet: Title is the derived one
	Provider          string
	ClaudeAuth        string
	ProviderSessionID string
	Model             string
	Effort            string
	// Role is standard or orchestrator (a session of a composition), fixed at creation; "" reads as standard.
	Role string
	// Composition is the id of an orchestrator session's composition, fixed at creation; "" for a standard session.
	Composition string
	// Kind is build or spec (writes a checked plan only, on one model, capped at plan), fixed at creation; "" reads as
	// build.
	Kind string
	// SpecApprovedAt is when the owner approved a spec session's plan; nil: not yet, or a build session.
	SpecApprovedAt *time.Time
	// SpecID is the approved spec session this build session was started from, fixed at creation; nil: none, or that
	// session is deleted.
	SpecID *string
	// FromSpec is whether this build session was started from an approved spec session, fixed at creation; unlike
	// SpecID it outlives the spec's delete.
	FromSpec bool
	// BuiltBy is the build session started from this spec session (the oldest, should there be several from before
	// the rule of one), read with the row from the build's spec_id, no column of its own; nil: none, the spec is not
	// built. A build archived while the spec is not does not count (a row from before a build and its spec were
	// archived together): that spec is neither frozen nor built, a build may be made from it. The one definition the
	// freeze, the one-build check and a revision's look all read. A built spec is frozen (frozen).
	BuiltBy *string
	// RevisionOf is the build session whose spec this spec session revises, fixed at creation; nil: no revision, or
	// that build is deleted.
	RevisionOf *string
	// RevisionSentAt is when this revision's approved plan was sent to its build session (deliverRevision); nil: not
	// yet. A revision sent is frozen as a built spec is.
	RevisionSentAt *time.Time
	// WorksIn is the session in whose worktrees (or plain directory, when that one has no repository) this one works:
	// its parent (isWorker), or for a forked build its spec session, with no parent (forkOf); it has no worktree rows.
	// nil: a session in its own directory, which may have none either.
	WorksIn *string
	// ReviewRole is plan-reviewer or reviewer for a session that reviews for the orchestrator it works in, fixed at
	// creation; "" for any other session.
	ReviewRole      string
	Mode            string
	ModeCap         string
	Branch          string
	Status          string
	StatusAt        time.Time
	StatusSeq       int64 // seq of the session.status event that last changed Status; 0 after a status without an event
	ReportedSeq     int64 // the StatusSeq last told the parent, by a report or a wait's answer
	Unseen          bool
	SeenSeq         int64
	LastSeq         int64
	TurnEndSeq      int64      // seq of the last mirrored turn.ended; 0: none yet
	OwnerAskSeq     int64      // seq of the last turn.ended whose reply asks the owner (asksOwner); 0: none
	TurnInterrupted bool       // the last turn ended interrupted, none started since
	Recap           string     // consolidated recap of all entries; "": none yet
	RecapSeq        int64      // the log is recapped up to this seq
	RecapAt         *time.Time // when Recap was last written
	RecapPendingAt  *time.Time // since when uncovered finished turns wait for their recap, or the last look at a running turn; nil: none
	RecapClosed     bool       // an archived session's final recap pass is done; a live one's means nothing
	LastText        string     // last turn's last reply (the open turn's latest while it runs), cut; told the parent
	TurnPrompt      string     // head of the message that started the current or last turn, cut; "": none yet
	WaitingFor      string     // what a session waiting for the owner waits for (waitingFor), cut; "" at any other status
	TurnStartedAt   *time.Time
	LastActivityAt  time.Time
	ArchivedAt      *time.Time
	// EndedAt is when a started session was ended for good (endLocked): its host never starts again, its row stays
	// listed until the session that started it is archived. Its status is never a busy one (restEnded).
	EndedAt        *time.Time
	CleanupPending bool
	// LogDropped: the archived session's log directory in the sandbox is removed (or was not there); a live one's
	// means nothing.
	LogDropped bool
	// BackgroundTasks is the last session.background count: the background tasks that run now, 0 when none or unknown.
	BackgroundTasks int
	// QueuedIDs are the ids of the messages waiting in the session's queue, as its log leaves them (queueAfter); nil: not
	// known, a session from before the column that logged no queue event since. Left as it was by an archive or an end,
	// where nothing waits any more: the summary counts none then.
	QueuedIDs []string
	// Course is the data of the last course.updated (an orchestrator's stamps), "" before any: kept for the sidebar
	// and for after archive, when the log is dropped.
	Course string
	// Pinned: the owner put the session at the top of the sidebar.
	Pinned bool
	// SettledAt is when the session was set aside (nil: it is not): out of the sidebar's main list, not archived.
	// Anything that needs the owner clears it.
	SettledAt *time.Time
	// UnsettledAt is when the owner last brought the session back or pinned it.
	UnsettledAt *time.Time
	// ReopenedAt is when the owner last took the session back from where it was set aside.
	ReopenedAt *time.Time
	// ClientID is the clientId of the message the session was created with ("" without one): a repeated create with
	// it answers this session.
	ClientID string
	// CreatePending: the create is to send the message of ClientID and has not yet. A row that keeps it was left by a
	// create cut off in between: a retry finishes it (finishCreate), and one nobody retries is removed (dropHalfMade).
	// Set too for a message the create holds back, until the host runs.
	CreatePending bool
	// ScheduleTargetID is the schedule run target the session was started for, fixed at creation; nil for a session
	// no schedule started. The row it names may be gone (its schedule deleted, its run pruned).
	ScheduleTargetID *string
	// ScheduleID is the schedule of that target as read with the row (schedule_run_targets), no column of its own:
	// "" for a session no schedule started and once the target is gone. Read in the row's own statement, so a list
	// of sessions costs no query per session for it.
	ScheduleID string
	// SignalTargetID is the signal target the session was started for, fixed at creation; nil for a session no
	// signal started. The row it names may be gone (its delivery or the target pruned).
	SignalTargetID *string
	// SignalID is that target's id as read with the row (signal_targets), no column of its own: "" for a session no
	// signal started and once the target is gone. Read in the row's own statement, as ScheduleID.
	SignalID string
	// OwnerWrote: the owner sent it a message other than the one it was created with (ClientID), written as the
	// message is sent (ownerWrites) and again as it is mirrored. An answer to an approval or a question is none. A schedule's session then is no longer the schedule's to archive.
	OwnerWrote bool
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// RecapEntry is one stage of a session in a few sentences, written once and never changed; the entries of a
// session, oldest first, are what its recap is derived from.
//
// Table: session_recap_entries
type RecapEntry struct {
	ID        int64
	SessionID string
	FromSeq   int64 // first log seq the entry covers
	ToSeq     int64 // last log seq the entry covers
	Text      string
	CreatedAt time.Time
}

// PendingSettings is a settings change made while the session's host was down, waiting for its next start; "" keeps
// a field.
//
// Table: session_pending_settings
type PendingSettings struct {
	Seq       int64 // the order the changes were made in
	SessionID string
	CmdID     string // the session.settings the host logs for it carries this command id
	Model     string
	Effort    string
	Mode      string
}

// Request is a message one session sent another it did not start, and the reply owed for it.
//
// Table: session_requests
type Request struct {
	ID          string // the message id
	FromSession string
	ToSession   string // also after that session is gone
	State       string // sent (queued or on its way), started (its turn runs), answered (reply stored), delivered
	StartedSeq  int64  // seq of its message.user in the target's log; until started, the last seq known when it was sent
	Outcome     string // done or failed, set with answered
	Reply       string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// OwnDeploy is a deploy run a session's own deploy request started, with what the request asked for.
//
// Table: session_deploys
type OwnDeploy struct {
	RunID   string
	Server  string // the deploy server's id
	Project string
	Service string
	Version string // "" when the request named none
}

// Worktree is one repository of a session, on the session's branch.
//
// Table: session_worktrees
type Worktree struct {
	ID        string
	SessionID string
	RepoID    string
	Branch    string
	Path      string
	BaseRef   string
	BaseSHA   string
	CreatedAt time.Time
	UpdatedAt time.Time
}
