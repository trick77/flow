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
