package system

import (
	"context"
	"time"
)

// Store keeps the samples.
type Store interface {
	// Insert adds s; a sample at the same At is already there and stays as it is.
	Insert(ctx context.Context, s Sample) error
	// Prune deletes the samples before before and returns how many.
	Prune(ctx context.Context, before time.Time) (int64, error)
	// Window is the samples in [from, to), oldest first.
	Window(ctx context.Context, from, to time.Time) ([]Sample, error)
}
