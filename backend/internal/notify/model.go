package notify

import "time"

// Subscription is one browser's push subscription.
//
// Table: push_subscriptions
type Subscription struct {
	ID string
	// Endpoint is the push service URL for this browser; unique.
	Endpoint string
	// P256dh is the browser's P-256 public key, base64url.
	P256dh string
	// Auth is the browser's authentication secret, base64url.
	Auth string
	// VAPIDKey is the server's public key the browser subscribed with; a row under another key is useless.
	VAPIDKey string
	// UserAgent is the subscribing browser's User-Agent, its first 200 runes, to tell devices apart.
	UserAgent string
	CreatedAt time.Time
	// UpdatedAt is the last time the browser sent the subscription; the 10 newest by it are kept.
	UpdatedAt time.Time
	// LastSuccessAt is the last delivery the push service accepted; nil: none yet.
	LastSuccessAt *time.Time
}
