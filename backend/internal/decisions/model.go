package decisions

import "time"

// Decision is the decision model's reading of the final reply of a session's turn: does it leave a decision to the
// owner.
//
// Table: course_decisions
type Decision struct {
	ID        int64
	ProjectID string
	SessionID string
	// Seq is the turn.ended that asked it.
	Seq int64
	// Kind is the session's: spec or build.
	Kind string
	// State is pending, answered or failed.
	State string
	// Input is the text the model read (redacted, cut); "" once older than TextDays.
	Input      string
	ErrorClass string
	// Probability is that of a yes; nil when not answered or refused.
	Probability *float64
	Refused     bool
	AskedAt     time.Time
	AnsweredAt  *time.Time
}

// TextDays is how long a decision keeps its input: long enough to check the answers by hand, not so long that
// session text outlives that use.
const TextDays = 90
