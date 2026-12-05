//go:build !linux

package supervisor

import "context"

// killSessionProcs ends nothing off Linux (flowd runs only there; cgroups and /proc are Linux's).
func (s *Supervisor) killSessionProcs(context.Context, string, string) error { return nil }
