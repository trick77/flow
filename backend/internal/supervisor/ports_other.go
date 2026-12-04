//go:build !linux

package supervisor

import (
	"context"

	"github.com/trick77/flow/internal/flowdproto"
)

// scanListeners finds nothing off Linux (flowd runs only there; /proc is Linux's).
func (s *Supervisor) scanListeners(context.Context) ([]flowdproto.Listener, error) { return nil, nil }
