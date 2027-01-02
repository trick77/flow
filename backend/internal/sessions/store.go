// Package sessions is Flow's side of sessions: creation with worktrees, following every session's event log through
// flowd and mirroring its status into the database (owner: sessions area, docs/ownership.md). The child-session
// rules are decided here (children.go: flowd's control stream), and the reports a started session sends its parent
// (reports.go).
package sessions

import (
	"context"
	"errors"
	"time"
)

// ErrNotFound means no such session.
var ErrNotFound = errors.New("sessions: not found")

// ErrClientIDTaken means Create found a session made with the same message clientId.
var ErrClientIDTaken = errors.New("sessions: client id taken")

// ErrBusy means Update refused to set aside a session that is working, queued or waiting for the owner (approval,
// question, plan), or has a child not archived that is.
var ErrBusy = errors.New("sessions: session or one it started is busy")

// ListFilter narrows List; zero values match everything that is not archived.
type ListFilter struct {
	ProjectID string
	Archived  bool
	// CleanupPending: only sessions whose sandbox still holds their host and worktrees (with Archived).
	CleanupPending bool
}

// Mirror is what following a log changes on a session row, applied in one statement.
type Mirror struct {
	LastSeq int64
	// At is the event's time: the turn's start and the session's last activity. Zero is now.
	At     time.Time
	Status string
	// Unseen marks the session unseen: with a LastSeq only when the owner has not seen that seq (a mark from the
	// session stream may be ahead of the mirror); without one (a turn cut off by a stop, in no event) always. A child
	// is never marked.
	Unseen            bool
	ProviderSessionID string
	TurnStarted       bool
	TurnEnded         bool
	Interrupted       bool // with TurnEnded: the turn ended interrupted
	// Model, Effort, Mode and ModeCap: the settings the log changed (session.settings, an approved plan's mode); ""
	// keeps (the agent's own effort is "default", never "").
	Model   string
	Effort  string
	Mode    string
	ModeCap string
	// LastText is written as last_text when SetLastText (an empty one too): the open turn's latest reply while it
	// runs, the turn's last once it ended.
	LastText    string
	SetLastText bool
	// TurnPrompt is written as turn_prompt when SetTurnPrompt.
	TurnPrompt    string
	SetTurnPrompt bool
	// WaitingFor is written as waiting_for when SetWaitingFor (an empty one too): set at a waiting status, cleared
	// at any other.
	WaitingFor    string
	SetWaitingFor bool
	// Background is written as background_tasks when set (session.background's count); nil keeps.
	Background *int
	// QueuedIDs is written as queued_ids when not nil (an empty one too): the whole queue after the event, so an event
	// applied twice counts once.
	QueuedIDs []string
	// Course is written as course when not empty (a course.updated's data).
	Course string
	// OwnerWrote sets owner_wrote: the event is a message of the owner's other than the session's first.
	OwnerWrote bool
	// SpecApproved writes spec_approved_at (the approval's time); SpecProposed clears it (a new plan of a spec
	// session). Neither keeps it.
	SpecApproved *time.Time
	SpecProposed bool
}

// Patch is what the owner changes on a session row directly; "" keeps a field. A title is the owner's (title_source
// owner, no longer pending). Model and mode are the log's, written by the mirror only. Pinned and Settled: nil keeps; pinning clears
// settled, setting aside clears pinned.
type Patch struct {
	Title           string
	Pinned, Settled *bool
}

// Store keeps session and worktree rows.
type Store interface {
	List(ctx context.Context, f ListFilter) ([]Session, error)
	Get(ctx context.Context, id string) (Session, error)
	// ByClientID is the session created with this message clientId (ErrNotFound: none).
	ByClientID(ctx context.Context, clientID string) (Session, error)
	// Children lists the sessions not archived that this session started (parent_id), oldest first.
	Children(ctx context.Context, parentID string) ([]Session, error)
	// Linked lists the sessions not archived that go with id as its group (groupOf): those started from spec session
	// id (spec_id) and the revisions of build session id (revision_of), oldest first.
	Linked(ctx context.Context, id string) ([]Session, error)
	// PlanReaders lists the plan review sessions (review_role) that session id, its spec session or a revision of it
	// started, oldest first; archived ones included, as a round is ended once its plan is approved.
	PlanReaders(ctx context.Context, id string) ([]Session, error)
	// PlanCheckAt is when the session's plan was first checked: the creation of the earliest session that works in
	// its worktrees as plan-reviewer (review_role), archived and ended ones included; ok false when there is none.
	PlanCheckAt(ctx context.Context, sessionID string) (time.Time, bool, error)
	// BuildingAt is when the session first added commits, as the metering recorded its commits.added; ok false when
	// it added none.
	BuildingAt(ctx context.Context, sessionID string) (time.Time, bool, error)
	// GateAt is when the session's gate first ran, as the checks recorded its check.ran; ok false when it never did.
	GateAt(ctx context.Context, sessionID string) (time.Time, bool, error)
	// RevisionsDue lists the revisions not archived whose plan is approved and not sent to their build session yet,
	// that build not archived (deliverRevision), oldest approval first.
	RevisionsDue(ctx context.Context) ([]Session, error)
	// RevisionSent stamps a revision sent at at; one stamped already keeps its stamp.
	RevisionSent(ctx context.Context, id string, at time.Time) error
	// Create inserts the session and its worktrees; ErrClientIDTaken when a session holds its ClientID.
	Create(ctx context.Context, s Session, worktrees []Worktree) error
	// CreateDone clears create_pending: the first message of the session's create went out.
	CreateDone(ctx context.Context, id string) error
	// HalfMade lists the sessions neither archived nor ended whose create is pending (create_pending), without those
	// a pending schedule or signal target started: its next start retries the create. Oldest first.
	HalfMade(ctx context.Context) ([]Session, error)
	// Update writes only the patch's fields, so it cannot undo a mirror written meanwhile. Settled true on a session
	// that is busy, or has a busy child, writes nothing and is ErrBusy, in the statement's own guard.
	Update(ctx context.Context, id string, p Patch) error
	// HelperTitle replaces a derived title with the helper model's (title_source helper) and ends its pending state,
	// in the statement's own guard: a title the owner gave or changed meanwhile, or an archived session, stays as it
	// is (applied false). A derived title not pending (no helper at its creation) is replaced as well.
	HelperTitle(ctx context.Context, id, title string) (applied bool, err error)
	// ScheduleTitle gives title to the sessions a schedule started (those of its targets) that are not archived and
	// whose title is still the schedule's (title_source parent: an owner's rename made it the owner's): the ids of
	// the sessions it changed, none for those that had it.
	ScheduleTitle(ctx context.Context, scheduleID, title string) (ids []string, err error)
	// EndTitlePending clears title_pending, the derived title then stands; id "" clears every session's (a server
	// start: a call the last shutdown cut off answers nobody). ended false: nothing was pending.
	EndTitlePending(ctx context.Context, id string) (ended bool, err error)
	// OwnerWrote sets owner_wrote for a message of the owner's on its way to the session, unless messageID is the one
	// the session was created with. The mirror sets it again once the message is logged (Mirror.OwnerWrote).
	OwnerWrote(ctx context.Context, id, messageID string) error
	// ApplyMirror records progress through the log; it never moves LastSeq backwards (RewindMirror does).
	ApplyMirror(ctx context.Context, id string, m Mirror) error
	// RewindMirror takes every position of the row in its log that lies past lastSeq back to it: the log ends there now,
	// and its next events carry the seqs after it once more.
	RewindMirror(ctx context.Context, id string, lastSeq int64) error
	// Unreported lists the sessions neither archived nor ended, started by another session, whose status is done, failed or
	// waiting for the owner and not told their parent yet (status_seq > reported_seq), oldest status first.
	Unreported(ctx context.Context) ([]Session, error)
	// StuckReviews lists the review sessions neither archived nor ended that wait for the owner (stuckReview), and, in any
	// status, those started before their signal target ended or their spec's plan was approved. Oldest status first.
	StuckReviews(ctx context.Context) ([]Session, error)
	// MarkReported records that the parent was told the session's status up to seq; it never moves backwards.
	MarkReported(ctx context.Context, id string, seq int64) error
	// AddDeploy records a deploy run the session's own request started; one recorded already stays as it is.
	AddDeploy(ctx context.Context, sessionID string, d OwnDeploy) error
	// Deploys lists the session's own deploy runs, the last started first.
	Deploys(ctx context.Context, sessionID string) ([]OwnDeploy, error)
	// DropDeploys forgets the session's own deploy runs.
	DropDeploys(ctx context.Context, sessionID string) error
	// AddRequest inserts a request in state sent; added false: one with its id exists, nothing is written.
	AddRequest(ctx context.Context, r Request) (added bool, err error)
	// Request is one request (ErrNotFound: none).
	Request(ctx context.Context, id string) (Request, error)
	// DropRequest deletes a request in state sent, whose message was refused; any other is left as it is.
	DropRequest(ctx context.Context, id string) error
	// RequestsSince counts the requests the session sent at or after since.
	RequestsSince(ctx context.Context, from string, since time.Time) (int, error)
	// StartRequest moves a request from sent to started, its message.user at seq; any other id or state is left as it is.
	StartRequest(ctx context.Context, id string, seq int64) error
	// TouchRequest has a request not answered yet (sent or started) count as moved at now.
	TouchRequest(ctx context.Context, id string, now time.Time) error
	// AnswerStarted stores the reply of the started requests to the session (state answered); n is how many.
	AnswerStarted(ctx context.Context, to, outcome, reply string) (n int, err error)
	// AnswerRequest stores the reply of a request not answered yet (sent or started); n is 0 or 1.
	AnswerRequest(ctx context.Context, id, outcome, reply string) (n int, err error)
	// FailRequestsTo answers every request to the session not answered yet as failed.
	FailRequestsTo(ctx context.Context, to, reply string) (n int, err error)
	// StaleRequests lists the requests not answered yet (sent or started) that last moved before before, oldest first.
	StaleRequests(ctx context.Context, before time.Time) ([]Request, error)
	// RequestsDue lists the requests whose reply is stored and not delivered (state answered), oldest first.
	RequestsDue(ctx context.Context) ([]Request, error)
	// RequestDelivered moves a request from answered to delivered; any other id or state is left as it is.
	RequestDelivered(ctx context.Context, id string) error
	MarkSeen(ctx context.Context, id string, seq int64) error
	// OwnerAsked records that the reply of the turn that ended at seq asks the owner; an older seq changes nothing.
	OwnerAsked(ctx context.Context, id string, seq int64) error
	// SettleIdle sets aside (settled_at = now) every session quiet since before that nothing keeps in the main
	// list: no child, not archived, not set aside already, not pinned, seen, idle, done or failed, its last reply
	// not asking the owner, no spec ready to build, not brought back by the owner since before, not in keep, and every
	// child not archived idle, done or failed. Returns their ids.
	SettleIdle(ctx context.Context, before, now time.Time, keep []string) ([]string, error)
	// Archive marks a session archived; cleanupPending: its sandbox was stopped, so its host and worktrees are still
	// there, to be removed at the next bring-up (CleanedUp then). It opens the session's final recap pass
	// (recap_closed 0) and, for a session without a recap, moves the recap cursor back to the log's start.
	Archive(ctx context.Context, id string, cleanupPending bool) error
	// End marks a started session ended for good and takes its row out of any busy status, in one statement;
	// ErrNotFound for a main session and one ended or archived already.
	End(ctx context.Context, id string) error
	// CloseRecap ends an archived session's final recap pass (recap_closed 1): it is never due again.
	CloseRecap(ctx context.Context, id string) error
	CleanedUp(ctx context.Context, id string) error
	// CleanupAgain sets an archived session's cleanup pending again: the sandbox found its archive not finished
	// though the row said so. A live session is ErrNotFound.
	CleanupAgain(ctx context.Context, id string) error
	// LogsDue lists up to limit archived sessions whose log directory is due to go, longest archived first: cleanup
	// done, log not dropped yet, the final recap pass closed and, for a child, its parent's log dropped. recapsOff (no
	// helper model) lists such a child with its pass open too: nothing would close it.
	LogsDue(ctx context.Context, limit int, recapsOff bool) ([]Session, error)
	// LogDropped marks an archived session's log directory removed (log_dropped 1).
	LogDropped(ctx context.Context, id string) error
	// Delete removes a session and its worktree rows: only for a creation that failed, or was cut off, before the
	// session was usable.
	Delete(ctx context.Context, id string) error
	// RecapDue lists the live sessions with a finished turn that no recap entry covers yet (turn_end_seq >
	// recap_seq), either no turn running and their last activity not after quietBefore, or their pending stamp not
	// after pendingBefore (also mid-turn); the live sessions whose running turn (not one a stop cut off: status
	// failed) started not after pendingBefore, with events past the cursor and neither recap_at nor recap_pending_at after pendingBefore (recapInTurn); and the
	// archived sessions whose final recap pass is open (recap_closed 0), whatever their seqs. A child only
	// archived, never live. Longest quiet first.
	RecapDue(ctx context.Context, quietBefore, pendingBefore time.Time) ([]Session, error)
	// AddRecap moves a session's recap cursor from after to to and, in the same transaction, appends an entry
	// covering (after, to] when entry is not "" and replaces the recap when recap is not "" (recap_at = now with either). It
	// applies only while the cursor still is after (applied false otherwise, nothing written): two runs on the same
	// delta write once. archived is the state the run saw: it applies only while the row's archived state still is
	// that, so a live run in flight at the archive cannot move the final pass's cursor. upTo is the turn_end_seq the
	// run read: recap_pending_at restarts at now when to reached it and a turn ended since, and keeps its old value
	// when the run stopped before it. A cursor moved into the running turn (to past turn_end_seq) stamps it now: the
	// turn's next look waits an interval.
	AddRecap(ctx context.Context, id string, archived bool, after, to, upTo int64, entry, recap string, now time.Time) (
		applied bool, err error)
	// RecapPostpone restamps a live session's recap_pending_at to now while its cursor still is after: a small slice
	// waits another interval instead of moving the cursor without an entry.
	RecapPostpone(ctx context.Context, id string, after int64, now time.Time) error
	// RecapEntries lists a session's recap entries, oldest first.
	RecapEntries(ctx context.Context, sessionID string) ([]RecapEntry, error)
	Worktrees(ctx context.Context, sessionID string) ([]Worktree, error)
	// SetBaseSHA records the commit worktree id was cut from.
	SetBaseSHA(ctx context.Context, id, sha string) error
	// SetBranches records the branches flowd renamed (RenameBranch): branch on the session, unless "", and by worktree
	// path on its worktree rows, in one transaction; an archived session's rows stay (applied false).
	SetBranches(ctx context.Context, id, branch string, byPath map[string]string) (applied bool, err error)
	// Branches lists the branches of the project's sessions and their worktrees, archived ones included.
	Branches(ctx context.Context, projectID string) ([]string, error)
	// HoldSettings adds p as the session's latest held change and writes its fields to the row as well, in one
	// transaction.
	HoldSettings(ctx context.Context, p PendingSettings) error
	// PendingSettings lists the session's held changes, oldest first.
	PendingSettings(ctx context.Context, id string) ([]PendingSettings, error)
	// DropPendingSettings removes the held change under cmdID.
	DropPendingSettings(ctx context.Context, id, cmdID string) error
}
