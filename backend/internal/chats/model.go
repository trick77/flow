package chats

import "time"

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
	// FollowedSeq is up to which event the chat's follower processed its log.
	FollowedSeq int64
	// AnsweredSeq is the event of the last turn end.
	AnsweredSeq int64
	// SeenSeq is up to which event the owner has seen the chat; answered_seq > seen_seq is unread.
	SeenSeq int64
	// RemovedAt nil is a live chat; set, the row waits for its sandbox cleanup.
	RemovedAt *time.Time
}
