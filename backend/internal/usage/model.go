package usage

import "time"

// WindowTurn is one turn's own figures within a usage window.
//
// Table: metering_turns
type WindowTurn struct {
	SessionID        string
	ProjectID        string
	ParentSessionID  *string
	Seq              int64
	Provider         string
	Model            string
	EndedAt          time.Time
	DurationMs       int64
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	CostUSD          *float64
}

// SessionFact is what a window report needs of a session's live row.
//
// Table: sessions
type SessionFact struct {
	Title      string
	Role       string
	ReviewRole string
	WorksIn    *string
	ParentID   *string
	ArchivedAt *time.Time
	// Merges are the times the session's course (course column) stamps a merge (merges).
	Merges []time.Time
}

// GroupMember is one session of a build's spec and build group.
//
// Table: sessions
type GroupMember struct {
	ID string
	// Link is its place in the group: build, spec or revision.
	Link string
}
