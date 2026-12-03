package apitokens

import "time"

// Token is a read-only API token; the secret itself is never stored, only its hash.
//
// Table: api_tokens
type Token struct {
	ID   string
	Name string
	// Hash is the hex sha256 of the secret.
	Hash string
	// Prefix is the secret's first 9 characters ("flow_" and 4 more).
	Prefix    string
	CreatedAt time.Time
	// ExpiresAt nil never expires.
	ExpiresAt *time.Time
	// LastUsedAt is the last admitted request, updated at most once a minute; nil: never used.
	LastUsedAt *time.Time
}
