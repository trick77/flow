package decisions

import "time"

// Decision is one question the decision model was asked at a transition of a session's course, its answer, the
// transition Flow expects from it and what the agent did.
//
// Table: course_decisions
type Decision struct {
	ID        int64
	ProjectID string
	SessionID string
	// Seq is the event that asked it.
	Seq      int64
	Question string
	// Kind is the session's: spec or build.
	Kind string
	// State is pending, answered or failed.
	State string
	// Input is the text the model read (redacted, cut); "" once older than TextDays.
	Input      string
	ErrorClass string
	Choice     string
	// Confidence is a choice's, Probability a predicate's; nil when not answered or not that kind of question.
	Confidence  *float64
	Probability *float64
	// Probabilities are a choice's per value, stored as JSON.
	Probabilities map[string]float64
	Refused       bool
	Expected      string
	Actual        string
	AskedAt       time.Time
	AnsweredAt    *time.Time
	ActedAt       *time.Time
}

// TextDays is how long a decision keeps its input: long enough to label the shadow phase's pairs, not so long that
// session text outlives it.
const TextDays = 90

// States of a Decision.
const (
	StatePending  = "pending"
	StateAnswered = "answered"
	StateFailed   = "failed"
)
