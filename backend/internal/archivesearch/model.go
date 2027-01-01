package archivesearch

import "time"

// Embedding is the vector of an archived session's text, one per session: a new one replaces it.
//
// Table: session_embeddings
type Embedding struct {
	SessionID string
	Model     string
	TextHash  string // hex SHA-256 of the text embedded (textOf)
	Vector    []byte // float32 little-endian; nil: the endpoint refused the text
	// EmbeddedAt is when the endpoint answered.
	EmbeddedAt time.Time
}

// Hit is an archived session found.
//
// Table: sessions
type Hit struct {
	SessionID, Title, ProjectID string
	// Project is the project's name.
	Project, Branch string
	// Recap is the whole recap; the caller cuts it.
	Recap      string
	ArchivedAt time.Time
	// Score is the cosine similarity to the query.
	Score float32
	// InHistory: the log was dropped: the thread file exists in the project's .history unless the session predates
	// .history or had no log.
	InHistory bool
}
