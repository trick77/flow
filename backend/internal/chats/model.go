package chats

import (
	"time"

	"github.com/trick77/flow/internal/apitypes"
)

// Chat is a question-and-answer thread across all projects: it runs in the sandbox like a session but belongs to
// no project and has no row in sessions.
//
// Table: chats
type Chat struct {
	ID        string
	Title     string
	CreatedAt time.Time
	UpdatedAt time.Time
	Running   bool // an answer is being produced
	Failed    bool // the last turn ended with a failure
	// WaitingMsg is the message id of the question the run waits for: its message.user is not on file yet, so no
	// turn end may close the run (the host logs a crash's open turn lost at its next start, which is the next
	// question's). "" : the question is on file, or none is pending.
	WaitingMsg string
	// FollowedSeq is up to which event the chat's follower processed its log.
	FollowedSeq int64
	// AnsweredSeq is the event of the last turn end.
	AnsweredSeq int64
	// SeenSeq is up to which event the owner has seen the chat; answered_seq > seen_seq is unread.
	SeenSeq int64
	// RemovedAt nil is a live chat; set, the row waits for its sandbox cleanup.
	RemovedAt *time.Time
}

// Proposal is an action the chat's agent proposed: Flow resolved its items when the agent asked, and nothing of it
// runs until the owner applies it (Service.Apply), once.
//
// Table: chat_proposals
type Proposal struct {
	ID     string
	ChatID string
	Action apitypes.ChatProposalAction
	// Items are every item the proposal acts on, in its order, never capped. An idea_create item's id is its index.
	Items     []apitypes.ChatProposalItem
	CreatedAt time.Time
	// AppliedAt nil: not applied. Set with Results nil: the apply claimed it and is under way, or a restart cut it off.
	AppliedAt *time.Time
	Results   []apitypes.ChatProposalResult
}
